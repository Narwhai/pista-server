package models

import (
	"testing"
	"time"
)

// insertTestAlbum inserts a minimal album and returns its ID.
func insertTestAlbumForHistory(t *testing.T, name string) int {
	t.Helper()
	result, err := DB.Exec("INSERT INTO albums (name, year) VALUES (?, 2026)", name)
	if err != nil {
		t.Fatalf("failed to insert album: %v", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("failed to read album id: %v", err)
	}
	return int(id)
}

func TestRecordPlayStoresPlayedAt(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	albumID := insertTestAlbumForHistory(t, "Album")
	songID := insertTestSong(t, "/music/a.mp3", "Song A", albumID, 1, 200, "")

	playedAt := time.Date(2026, 8, 10, 20, 30, 15, 0, time.UTC)
	if err := RecordPlay(songID, playedAt); err != nil {
		t.Fatalf("RecordPlay failed: %v", err)
	}

	entries, err := GetPlayHistory(10, 0)
	if err != nil {
		t.Fatalf("GetPlayHistory failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if !entries[0].PlayedAt.Equal(playedAt) {
		t.Errorf("played_at = %v, want %v", entries[0].PlayedAt, playedAt)
	}
	if entries[0].ScrobbleStatus != nil {
		t.Errorf("scrobble_status = %q, want nil without a queue entry", *entries[0].ScrobbleStatus)
	}
}

func TestGetPlayHistoryJoinsScrobbleStatus(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	albumID := insertTestAlbumForHistory(t, "Album")
	songID := insertTestSong(t, "/music/a.mp3", "Song A", albumID, 1, 200, "")

	playedAt := time.Date(2026, 8, 10, 20, 30, 15, 0, time.UTC)
	if err := RecordPlay(songID, playedAt); err != nil {
		t.Fatalf("RecordPlay failed: %v", err)
	}

	// A scrobble queued for a different play must not match.
	if _, err := DB.Exec(`
		INSERT INTO scrobble_queue
			(song_id, played_at, artist, track, album, album_artist, track_number, duration,
			 status, attempts, next_retry_at, last_error)
		VALUES (?, ?, 'A', 'T', 'AL', 'A', 1, 200, 'failed', 0, 0, 'x')
	`, songID, playedAt.Add(-time.Hour).Unix()); err != nil {
		t.Fatalf("failed to insert unrelated queue entry: %v", err)
	}

	if _, err := DB.Exec(`
		INSERT INTO scrobble_queue
			(song_id, played_at, artist, track, album, album_artist, track_number, duration,
			 status, attempts, next_retry_at, last_error)
		VALUES (?, ?, 'A', 'T', 'AL', 'A', 1, 200, 'scrobbled', 0, 0, '')
	`, songID, playedAt.Unix()); err != nil {
		t.Fatalf("failed to insert queue entry: %v", err)
	}

	entries, err := GetPlayHistory(10, 0)
	if err != nil {
		t.Fatalf("GetPlayHistory failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if entries[0].ScrobbleStatus == nil || *entries[0].ScrobbleStatus != "scrobbled" {
		t.Errorf("scrobble_status = %v, want %q", entries[0].ScrobbleStatus, "scrobbled")
	}
}
