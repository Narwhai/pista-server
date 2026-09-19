package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// DraftQueueRetention is intentionally server-enforced.
const DraftQueueRetention = 14 * 24 * time.Hour

func CleanupExpiredDraftQueues() ([]int, error) {
	return CleanupExpiredDraftQueuesAt(time.Now().UTC())
}

func CleanupExpiredDraftQueuesAt(now time.Time) ([]int, error) {
	if DB == nil {
		return nil, errors.New("default model database is not initialized")
	}
	return CleanupExpiredDraftQueuesAtContext(context.Background(), DB, now)
}

// CleanupExpiredDraftQueuesAtContext runs one cancellable cleanup transaction.
func CleanupExpiredDraftQueuesAtContext(ctx context.Context, db *sql.DB, now time.Time) ([]int, error) {
	if ctx == nil {
		return nil, errors.New("draft queue cleanup context is required")
	}
	if db == nil {
		return nil, errors.New("draft queue cleanup database is required")
	}
	cutoff := now.UTC().Add(-DraftQueueRetention)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin draft queue cleanup: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, last_activity_at
		FROM queues
		WHERE kind = 'draft'
	`)
	if err != nil {
		return nil, fmt.Errorf("query draft queues for cleanup: %w", err)
	}

	expiredIDs := make([]int, 0)
	for rows.Next() {
		var queueID int
		var lastActivityAt time.Time
		if err := rows.Scan(&queueID, &lastActivityAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan draft queue for cleanup: %w", err)
		}
		if !lastActivityAt.After(cutoff) {
			expiredIDs = append(expiredIDs, queueID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate draft queues for cleanup: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close draft queue cleanup query: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE queue_app_state
		SET last_expired_queue_id = NULL, last_expired_at = NULL
		WHERE id = 1 AND active_queue_id IS NOT NULL
	`); err != nil {
		return nil, fmt.Errorf("clear stale expired queue marker: %w", err)
	}
	if len(expiredIDs) == 0 {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit empty draft queue cleanup: %w", err)
		}
		return []int{}, nil
	}

	var activeQueueID sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
		SELECT active_queue_id
		FROM queue_app_state
		WHERE id = 1
	`).Scan(&activeQueueID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load active queue for cleanup: %w", err)
	}

	for _, queueID := range expiredIDs {
		if activeQueueID.Valid && int(activeQueueID.Int64) == queueID {
			if _, err := tx.ExecContext(ctx, `
				UPDATE queue_app_state
				SET active_queue_id = NULL, last_expired_queue_id = ?, last_expired_at = ?
				WHERE id = 1
			`, queueID, now.UTC()); err != nil {
				return nil, fmt.Errorf("record expired active queue: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM queues WHERE id = ?", queueID); err != nil {
			return nil, fmt.Errorf("delete expired draft queue: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit draft queue cleanup: %w", err)
	}
	return expiredIDs, nil
}

// RunDraftQueueCleanup runs a joinable cleanup loop owned by its caller.
func RunDraftQueueCleanup(ctx context.Context, db *sql.DB, interval time.Duration, report func(error)) error {
	if ctx == nil {
		return errors.New("draft queue cleanup context is required")
	}
	if db == nil {
		return errors.New("draft queue cleanup database is required")
	}
	if interval <= 0 {
		return errors.New("draft queue cleanup interval must be positive")
	}
	if report == nil {
		return errors.New("draft queue cleanup error reporter is required")
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			if ctx.Err() != nil {
				return nil
			}
			if _, err := CleanupExpiredDraftQueuesAtContext(ctx, db, now.UTC()); err != nil && ctx.Err() == nil {
				report(err)
			}
		}
	}
}
