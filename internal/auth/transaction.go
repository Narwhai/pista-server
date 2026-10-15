package auth

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/mattn/go-sqlite3"
)

// Acquire SQLite's write reservation before reading credentials. This avoids
// deferred-transaction read/upgrade races across API requests and operator
// processes. Only admission is retried; an operation is never run twice.
func (s *Store) write(ctx context.Context, operation func(*sql.Conn) error) (returnErr error) {
	if ctx == nil || operation == nil {
		return ErrInvalidInput
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, conn.Close()) }()
	var originalTimeout int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&originalTimeout); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 100"); err != nil {
		return err
	}
	begun, committed := false, false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var cleanupErr error
		if begun && !committed {
			_, cleanupErr = conn.ExecContext(cleanup, "ROLLBACK")
		}
		_, restoreErr := conn.ExecContext(cleanup, "PRAGMA busy_timeout = "+strconv.Itoa(originalTimeout))
		cleanupErr = errors.Join(cleanupErr, restoreErr)
		if cleanupErr != nil {
			// Never return a connection with an open transaction or modified
			// cancellation policy to the pool.
			discardErr := conn.Raw(func(interface{}) error { return driver.ErrBadConn })
			if errors.Is(discardErr, driver.ErrBadConn) {
				discardErr = nil
			}
			returnErr = errors.Join(returnErr, fmt.Errorf("clean up authentication transaction: %w", cleanupErr), discardErr)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		if err == nil {
			begun = true
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var sqliteErr sqlite3.Error
		if !errors.As(err, &sqliteErr) || (sqliteErr.Code != sqlite3.ErrBusy && sqliteErr.Code != sqlite3.ErrLocked) || time.Now().After(deadline) {
			return err
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	if err := operation(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}
