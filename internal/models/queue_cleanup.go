package models

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// DraftQueueRetention is intentionally server-enforced: browser inactivity must
// not decide whether a listening session survives a reload.
const DraftQueueRetention = 14 * 24 * time.Hour

// CleanupExpiredDraftQueues removes drafts inactive for at least fourteen days.
func CleanupExpiredDraftQueues() ([]int, error) {
	return CleanupExpiredDraftQueuesAt(time.Now().UTC())
}

// CleanupExpiredDraftQueuesAt accepts a clock value so retention behavior can be
// tested without relying on wall-clock time.
func CleanupExpiredDraftQueuesAt(now time.Time) ([]int, error) {
	cutoff := now.UTC().Add(-DraftQueueRetention)

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin draft queue cleanup: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.Query(`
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
	if _, err := tx.Exec(`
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
	if err := tx.QueryRow(`
		SELECT active_queue_id
		FROM queue_app_state
		WHERE id = 1
	`).Scan(&activeQueueID); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("load active queue for cleanup: %w", err)
	}

	for _, queueID := range expiredIDs {
		if activeQueueID.Valid && int(activeQueueID.Int64) == queueID {
			if _, err := tx.Exec(`
				UPDATE queue_app_state
				SET active_queue_id = NULL, last_expired_queue_id = ?, last_expired_at = ?
				WHERE id = 1
			`, queueID, now.UTC()); err != nil {
				return nil, fmt.Errorf("record expired active queue: %w", err)
			}
		}
		if _, err := tx.Exec("DELETE FROM queues WHERE id = ?", queueID); err != nil {
			return nil, fmt.Errorf("delete expired draft queue: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit draft queue cleanup: %w", err)
	}
	return expiredIDs, nil
}

// StartDraftQueueCleanup runs cleanup on a fixed backend interval until ctx is
// cancelled. report is required so cleanup failures are never silently lost.
func StartDraftQueueCleanup(ctx context.Context, interval time.Duration, report func(error)) error {
	if ctx == nil {
		return fmt.Errorf("draft queue cleanup context is required")
	}
	if interval <= 0 {
		return fmt.Errorf("draft queue cleanup interval must be positive")
	}
	if report == nil {
		return fmt.Errorf("draft queue cleanup error reporter is required")
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := CleanupExpiredDraftQueues(); err != nil {
					report(err)
				}
			}
		}
	}()
	return nil
}
