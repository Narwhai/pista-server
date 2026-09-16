package lastfm

import (
	"database/sql"
	"fmt"
	"time"

	"web-music-player/internal/models"
)

// Queue entry statuses.
const (
	StatusPending   = "pending"
	StatusScrobbled = "scrobbled"
	StatusFailed    = "failed"
)

// QueueEntry is a persisted scrobble intent with a snapshot of the track
// payload, so retries scrobble exactly what was played even if library
// metadata changes later.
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

// Enqueue validates a song against Last.fm's scrobble rules and stores a
// pending scrobble. Duplicates (same song, same playback start) are ignored.
func Enqueue(song models.Song, playedAt time.Time) error {
	payload, err := PayloadForSong(song)
	if err != nil {
		return err
	}
	if payload.Duration <= MinScrobbleDurationSeconds {
		return fmt.Errorf("song %d is %ds long; last.fm requires tracks longer than %ds",
			song.ID, payload.Duration, MinScrobbleDurationSeconds)
	}

	_, err = models.DB.Exec(`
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

// dueEntries returns pending entries whose retry time has come, oldest first.
func dueEntries(now time.Time, limit int) ([]QueueEntry, error) {
	rows, err := models.DB.Query(`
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

	var entries []QueueEntry
	for rows.Next() {
		var e QueueEntry
		var playedAt, nextRetryAt int64
		if err := rows.Scan(&e.ID, &e.SongID, &playedAt,
			&e.Payload.Artist, &e.Payload.Track, &e.Payload.Album, &e.Payload.AlbumArtist,
			&e.Payload.TrackNumber, &e.Payload.Duration,
			&e.Status, &e.Attempts, &nextRetryAt, &e.LastError); err != nil {
			return nil, fmt.Errorf("failed to scan scrobble queue entry: %w", err)
		}
		e.PlayedAt = time.Unix(playedAt, 0).UTC()
		e.NextRetryAt = time.Unix(nextRetryAt, 0).UTC()
		e.Payload.PlayedAt = e.PlayedAt
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// ScrobbleStatusFor returns the queue status for a (song_id, played_at) pair,
// or nil when no scrobble was queued for it.
func ScrobbleStatusFor(songID int, playedAt time.Time) (*string, error) {
	var status string
	err := models.DB.QueryRow(
		"SELECT status FROM scrobble_queue WHERE song_id = ? AND played_at = ?",
		songID, playedAt.Unix(),
	).Scan(&status)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query scrobble status: %w", err)
	}
	return &status, nil
}

func markScrobbled(id int) error {
	_, err := models.DB.Exec(
		"UPDATE scrobble_queue SET status = ?, last_error = '' WHERE id = ?",
		StatusScrobbled, id)
	return err
}

// markFailed permanently marks an entry as failed (ignored by Last.fm, too
// old to scrobble, or out of retries).
func markFailed(id int, reason string) error {
	_, err := models.DB.Exec(
		"UPDATE scrobble_queue SET status = ?, last_error = ? WHERE id = ?",
		StatusFailed, reason, id)
	return err
}

// reschedule sets the next retry time after a transient submission failure.
func reschedule(id int, attempts int, nextRetryAt time.Time, lastErr string) error {
	_, err := models.DB.Exec(`
		UPDATE scrobble_queue
		SET attempts = ?, next_retry_at = ?, last_error = ?
		WHERE id = ?
	`, attempts, nextRetryAt.Unix(), lastErr, id)
	return err
}
