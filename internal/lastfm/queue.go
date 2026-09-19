package lastfm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"web-music-player/internal/models"
)

const (
	StatusPending                = "pending"
	StatusScrobbled              = "scrobbled"
	StatusFailed                 = "failed"
	cancellableBusyTimeoutMillis = 100
)

type QueueEntry struct {
	ID          int
	SongID      int
	PlayedAt    time.Time
	Payload     TrackPayload
	Status      string
	Attempts    int
	NextRetryAt time.Time
	LastError   string
}

func Enqueue(song models.Song, playedAt time.Time) error {
	return EnqueueContext(context.Background(), models.DB, song, playedAt)
}

// EnqueueContext validates a track and persists its payload snapshot through
// the explicitly supplied runtime store.
func EnqueueContext(ctx context.Context, db *sql.DB, song models.Song, playedAt time.Time) error {
	if ctx == nil {
		return errors.New("scrobble enqueue context is required")
	}
	if db == nil {
		return errors.New("scrobble enqueue database is required")
	}
	payload, err := PayloadForSongContext(ctx, db, song)
	if err != nil {
		return err
	}
	if payload.Duration <= MinScrobbleDurationSeconds {
		return fmt.Errorf("song %d is %ds long; last.fm requires tracks longer than %ds",
			song.ID, payload.Duration, MinScrobbleDurationSeconds)
	}
	_, err = execQueueContext(ctx, db, `
		INSERT OR IGNORE INTO scrobble_queue
			(song_id, played_at, artist, track, album, album_artist, track_number, duration,
			 status, attempts, next_retry_at, last_error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, '')
	`, song.ID, playedAt.Unix(), payload.Artist, payload.Track, payload.Album,
		payload.AlbumArtist, payload.TrackNumber, payload.Duration,
		StatusPending, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("failed to enqueue scrobble: %w", err)
	}
	return nil
}

func dueEntries(now time.Time, limit int) ([]QueueEntry, error) {
	return dueEntriesContext(context.Background(), models.DB, now, limit)
}

func dueEntriesContext(ctx context.Context, db *sql.DB, now time.Time, limit int) ([]QueueEntry, error) {
	if ctx == nil {
		return nil, errors.New("scrobble queue context is required")
	}
	if db == nil {
		return nil, errors.New("scrobble queue database is required")
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, song_id, played_at, artist, track, album, album_artist,
		       track_number, duration, status, attempts, next_retry_at, last_error
		FROM scrobble_queue
		WHERE status = ? AND next_retry_at <= ?
		ORDER BY played_at
		LIMIT ?
	`, StatusPending, now.Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query due scrobbles: %w", err)
	}
	defer rows.Close()

	entries := make([]QueueEntry, 0)
	for rows.Next() {
		var entry QueueEntry
		var playedAt int64
		var nextRetryAt int64
		if err := rows.Scan(&entry.ID, &entry.SongID, &playedAt,
			&entry.Payload.Artist, &entry.Payload.Track, &entry.Payload.Album, &entry.Payload.AlbumArtist,
			&entry.Payload.TrackNumber, &entry.Payload.Duration,
			&entry.Status, &entry.Attempts, &nextRetryAt, &entry.LastError); err != nil {
			return nil, fmt.Errorf("failed to scan scrobble queue entry: %w", err)
		}
		entry.PlayedAt = time.Unix(playedAt, 0).UTC()
		entry.NextRetryAt = time.Unix(nextRetryAt, 0).UTC()
		entry.Payload.PlayedAt = entry.PlayedAt
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func ScrobbleStatusFor(songID int, playedAt time.Time) (*string, error) {
	return ScrobbleStatusForContext(context.Background(), models.DB, songID, playedAt)
}

func ScrobbleStatusForContext(ctx context.Context, db *sql.DB, songID int, playedAt time.Time) (*string, error) {
	if ctx == nil {
		return nil, errors.New("scrobble status context is required")
	}
	if db == nil {
		return nil, errors.New("scrobble status database is required")
	}
	var status string
	err := db.QueryRowContext(ctx,
		"SELECT status FROM scrobble_queue WHERE song_id = ? AND played_at = ?",
		songID, playedAt.Unix(),
	).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query scrobble status: %w", err)
	}
	return &status, nil
}

func markScrobbledContext(ctx context.Context, db *sql.DB, id int) error {
	_, err := execQueueContext(ctx, db,
		"UPDATE scrobble_queue SET status = ?, last_error = '' WHERE id = ?",
		StatusScrobbled, id)
	return err
}

func markFailedContext(ctx context.Context, db *sql.DB, id int, reason string) error {
	_, err := execQueueContext(ctx, db,
		"UPDATE scrobble_queue SET status = ?, last_error = ? WHERE id = ?",
		StatusFailed, reason, id)
	return err
}

func rescheduleContext(ctx context.Context, db *sql.DB, id int, attempts int, nextRetryAt time.Time, lastErr string) error {
	_, err := execQueueContext(ctx, db, `
		UPDATE scrobble_queue
		SET attempts = ?, next_retry_at = ?, last_error = ?
		WHERE id = ?
	`, attempts, nextRetryAt.Unix(), lastErr, id)
	return err
}

// SQLite's busy handler can otherwise remain inside a C call for the full
// connection busy timeout even after ExecContext is cancelled. Runtime-owned
// writes use a short, connection-local busy interval and then translate a
// cancelled wait back to the context error. The original interval is restored
// before the connection returns to the pool.
func execQueueContext(ctx context.Context, db *sql.DB, query string, arguments ...interface{}) (result sql.Result, returnErr error) {
	if ctx.Done() == nil {
		return db.ExecContext(ctx, query, arguments...)
	}
	connection, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close scrobble queue database connection: %w", closeErr))
		}
	}()
	var originalBusyTimeout int
	if err := connection.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&originalBusyTimeout); err != nil {
		return nil, err
	}
	if _, err := connection.ExecContext(ctx, "PRAGMA busy_timeout = "+strconv.Itoa(cancellableBusyTimeoutMillis)); err != nil {
		return nil, err
	}
	result, operationErr := connection.ExecContext(ctx, query, arguments...)
	_, restoreErr := connection.ExecContext(context.Background(), "PRAGMA busy_timeout = "+strconv.Itoa(originalBusyTimeout))
	if contextErr := ctx.Err(); contextErr != nil {
		operationErr = contextErr
	}
	if restoreErr != nil {
		operationErr = errors.Join(operationErr, fmt.Errorf("restore SQLite busy timeout: %w", restoreErr))
	}
	return result, operationErr
}
