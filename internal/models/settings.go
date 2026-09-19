package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const settingsCancellationBusyTimeoutMillis = 100

type Setting struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	UpdatedAt string `json:"updated_at"`
}

func GetAllSettings() ([]Setting, error) {
	return GetAllSettingsContext(context.Background(), DB)
}

func GetAllSettingsContext(ctx context.Context, db *sql.DB) ([]Setting, error) {
	if ctx == nil {
		return nil, errors.New("settings context is required")
	}
	if db == nil {
		return nil, errors.New("settings database is required")
	}
	settings := make([]Setting, 0)
	err := withSettingsConnection(ctx, db, func(connection *sql.Conn) error {
		rows, err := connection.QueryContext(ctx, "SELECT key, value, updated_at FROM settings ORDER BY key")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var setting Setting
			if err := rows.Scan(&setting.Key, &setting.Value, &setting.UpdatedAt); err != nil {
				return err
			}
			settings = append(settings, setting)
		}
		return rows.Err()
	})
	return settings, err
}

func GetAllSettingsMap() (map[string]string, error) {
	return GetAllSettingsMapContext(context.Background(), DB)
}

func GetAllSettingsMapContext(ctx context.Context, db *sql.DB) (map[string]string, error) {
	if ctx == nil {
		return nil, errors.New("settings context is required")
	}
	if db == nil {
		return nil, errors.New("settings database is required")
	}
	settings := make(map[string]string)
	err := withSettingsConnection(ctx, db, func(connection *sql.Conn) error {
		rows, err := connection.QueryContext(ctx, "SELECT key, value FROM settings")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			var value string
			if err := rows.Scan(&key, &value); err != nil {
				return err
			}
			settings[key] = value
		}
		return rows.Err()
	})
	return settings, err
}

func GetSetting(key string) (*Setting, error) {
	return GetSettingContext(context.Background(), DB, key)
}

func GetSettingContext(ctx context.Context, db *sql.DB, key string) (*Setting, error) {
	if ctx == nil {
		return nil, errors.New("settings context is required")
	}
	if db == nil {
		return nil, errors.New("settings database is required")
	}
	var setting *Setting
	err := withSettingsConnection(ctx, db, func(connection *sql.Conn) error {
		candidate := &Setting{}
		err := connection.QueryRowContext(ctx, "SELECT key, value, updated_at FROM settings WHERE key = ?", key).
			Scan(&candidate.Key, &candidate.Value, &candidate.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		setting = candidate
		return nil
	})
	return setting, err
}

func SetSetting(key string, value string) error {
	return SetSettingContext(context.Background(), DB, key, value)
}

func SetSettingContext(ctx context.Context, db *sql.DB, key string, value string) error {
	if ctx == nil {
		return errors.New("settings context is required")
	}
	if db == nil {
		return errors.New("settings database is required")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return withSettingsConnection(ctx, db, func(connection *sql.Conn) error {
		_, err := connection.ExecContext(ctx, `
			INSERT INTO settings (key, value, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
		`, key, value, now)
		return err
	})
}

func SetSettings(settings map[string]string) error {
	return SetSettingsContext(context.Background(), DB, settings)
}

func SetSettingsContext(ctx context.Context, db *sql.DB, settings map[string]string) error {
	if ctx == nil {
		return errors.New("settings context is required")
	}
	if db == nil {
		return errors.New("settings database is required")
	}
	return withSettingsConnection(ctx, db, func(connection *sql.Conn) error {
		transaction, err := connection.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer transaction.Rollback()
		statement, err := transaction.PrepareContext(ctx, `
			INSERT INTO settings (key, value, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
		`)
		if err != nil {
			return err
		}
		defer statement.Close()
		now := time.Now().UTC().Format(time.RFC3339)
		for key, value := range settings {
			if _, err := statement.ExecContext(ctx, key, value, now); err != nil {
				return err
			}
		}
		return transaction.Commit()
	})
}

func DeleteSetting(key string) error {
	return DeleteSettingContext(context.Background(), DB, key)
}

func DeleteSettingContext(ctx context.Context, db *sql.DB, key string) error {
	if ctx == nil {
		return errors.New("settings context is required")
	}
	if db == nil {
		return errors.New("settings database is required")
	}
	return withSettingsConnection(ctx, db, func(connection *sql.Conn) error {
		_, err := connection.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", key)
		return err
	})
}

// go-sqlite3's busy handler can remain inside C until its full timeout after a
// context is cancelled. Settings operations use a short connection-local busy
// interval when cancellation is possible, then restore the pool connection.
func withSettingsConnection(ctx context.Context, db *sql.DB, operation func(*sql.Conn) error) (returnErr error) {
	connection, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close settings database connection: %w", closeErr))
		}
	}()
	if ctx.Done() == nil {
		return operation(connection)
	}
	var originalBusyTimeout int
	if err := connection.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&originalBusyTimeout); err != nil {
		return err
	}
	if _, err := connection.ExecContext(ctx, "PRAGMA busy_timeout = "+strconv.Itoa(settingsCancellationBusyTimeoutMillis)); err != nil {
		return err
	}
	operationErr := operation(connection)
	_, restoreErr := connection.ExecContext(context.Background(), "PRAGMA busy_timeout = "+strconv.Itoa(originalBusyTimeout))
	if contextErr := ctx.Err(); contextErr != nil && operationErr != nil {
		operationErr = contextErr
	}
	if restoreErr != nil {
		operationErr = errors.Join(operationErr, fmt.Errorf("restore SQLite busy timeout: %w", restoreErr))
	}
	return operationErr
}
