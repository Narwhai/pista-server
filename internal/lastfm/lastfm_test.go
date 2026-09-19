package lastfm

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"web-music-player/internal/models"

	_ "github.com/mattn/go-sqlite3"
)

func setupTestDB(t *testing.T) {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "lastfm.db")
	previousDB := models.DB

	var err error
	models.DB, err = sql.Open("sqlite3", dbPath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	testDB := models.DB
	t.Cleanup(func() {
		if err := testDB.Close(); err != nil {
			t.Errorf("close Last.fm test database: %v", err)
		}
		models.DB = previousDB
	})

	// Minimal schema: only what the lastfm package reads or writes.
	_, err = models.DB.Exec(`
		CREATE TABLE settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE artists (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT UNIQUE NOT NULL,
			sort_name TEXT NOT NULL
		);
		CREATE TABLE album_artists (
			album_id INTEGER NOT NULL,
			artist_id INTEGER NOT NULL,
			position INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (album_id, artist_id)
		);
		CREATE TABLE scrobble_queue (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			song_id INTEGER NOT NULL,
			played_at INTEGER NOT NULL,
			artist TEXT NOT NULL,
			track TEXT NOT NULL,
			album TEXT NOT NULL,
			album_artist TEXT NOT NULL,
			track_number INTEGER NOT NULL,
			duration INTEGER NOT NULL,
			status TEXT NOT NULL,
			attempts INTEGER NOT NULL,
			next_retry_at INTEGER NOT NULL,
			last_error TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(song_id, played_at)
		);
	`)
	if err != nil {
		t.Fatalf("failed to create schema: %v", err)
	}

}

func testSong() models.Song {
	duration := 200
	return models.Song{
		ID:          1,
		Title:       "Mercy",
		AlbumID:     10,
		Album:       "Mercy",
		TrackNumber: 3,
		Duration:    &duration,
		PrimaryArtists: []models.Artist{
			{Name: "Armand Hammer"},
			{Name: "The Alchemist"},
		},
	}
}

// linkAlbumArtist inserts an artist and links them to an album.
func linkAlbumArtist(t *testing.T, albumID int, name string, position int) {
	t.Helper()
	res, err := models.DB.Exec("INSERT INTO artists (name, sort_name) VALUES (?, ?)", name, name)
	if err != nil {
		t.Fatalf("failed to insert artist: %v", err)
	}
	artistID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("failed to read artist id: %v", err)
	}
	if _, err := models.DB.Exec(
		"INSERT INTO album_artists (album_id, artist_id, position) VALUES (?, ?, ?)",
		albumID, artistID, position,
	); err != nil {
		t.Fatalf("failed to link album artist: %v", err)
	}
}

func queueCount(t *testing.T, where string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := models.DB.QueryRow("SELECT COUNT(*) FROM scrobble_queue "+where, args...).Scan(&n); err != nil {
		t.Fatalf("failed to count queue rows: %v", err)
	}
	return n
}

func queueEntryByID(t *testing.T, id int) QueueEntry {
	t.Helper()
	var e QueueEntry
	var playedAt, nextRetryAt int64
	err := models.DB.QueryRow(`
		SELECT id, song_id, played_at, artist, track, album, album_artist,
		       track_number, duration, status, attempts, next_retry_at, last_error
		FROM scrobble_queue WHERE id = ?
	`, id).Scan(&e.ID, &e.SongID, &playedAt,
		&e.Payload.Artist, &e.Payload.Track, &e.Payload.Album, &e.Payload.AlbumArtist,
		&e.Payload.TrackNumber, &e.Payload.Duration,
		&e.Status, &e.Attempts, &nextRetryAt, &e.LastError)
	if err != nil {
		t.Fatalf("failed to read queue entry: %v", err)
	}
	e.PlayedAt = time.Unix(playedAt, 0).UTC()
	e.NextRetryAt = time.Unix(nextRetryAt, 0).UTC()
	e.Payload.PlayedAt = e.PlayedAt
	return e
}

// insertPendingEntry inserts a queue row directly and returns its ID.
func insertPendingEntry(t *testing.T, songID int, playedAt time.Time, nextRetryAt time.Time) int {
	t.Helper()
	res, err := models.DB.Exec(`
		INSERT INTO scrobble_queue
			(song_id, played_at, artist, track, album, album_artist, track_number, duration,
			 status, attempts, next_retry_at, last_error)
		VALUES (?, ?, 'A & B', 'Track', 'Album', 'A & B', 1, 200, ?, 0, ?, '')
	`, songID, playedAt.Unix(), StatusPending, nextRetryAt.Unix())
	if err != nil {
		t.Fatalf("failed to insert queue entry: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("failed to read entry id: %v", err)
	}
	return int(id)
}

func setActiveConfig(t *testing.T) {
	t.Helper()
	for key, value := range map[string]string{
		SettingKeyAPIKey:     "key",
		SettingKeyAPISecret:  "secret",
		SettingKeySessionKey: "session",
		SettingKeyEnabled:    "true",
	} {
		if err := models.SetSetting(key, value); err != nil {
			t.Fatalf("failed to set %s: %v", key, err)
		}
	}
}

type fakeScrobbler struct {
	calls    [][]TrackPayload
	outcomes []ScrobbleOutcome
	err      error
	called   chan struct{}
	callOnce sync.Once
}

func (f *fakeScrobbler) UpdateNowPlaying(context.Context, TrackPayload) error { return nil }

func (f *fakeScrobbler) ScrobbleBatch(_ context.Context, payloads []TrackPayload) ([]ScrobbleOutcome, error) {
	f.calls = append(f.calls, payloads)
	if f.called != nil {
		f.callOnce.Do(func() { close(f.called) })
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.outcomes, nil
}

func workerWith(fake Scrobbler, now time.Time) *Worker {
	return &Worker{
		db:              models.DB,
		scrobblerFor:    func(Config) (Scrobbler, error) { return fake, nil },
		now:             func() time.Time { return now },
		pollingInterval: pollInterval,
	}
}

// ─── Payload building ────────────────────────────────────────────────────────

func TestPayloadForSongJoinsArtistsWithAmpersand(t *testing.T) {
	setupTestDB(t)
	linkAlbumArtist(t, 10, "Armand Hammer", 0)
	linkAlbumArtist(t, 10, "The Alchemist", 1)

	payload, err := PayloadForSong(testSong())
	if err != nil {
		t.Fatalf("PayloadForSong failed: %v", err)
	}

	if payload.Artist != "Armand Hammer & The Alchemist" {
		t.Errorf("artist = %q, want %q", payload.Artist, "Armand Hammer & The Alchemist")
	}
	if payload.AlbumArtist != "Armand Hammer & The Alchemist" {
		t.Errorf("album artist = %q, want %q", payload.AlbumArtist, "Armand Hammer & The Alchemist")
	}
	if payload.Track != "Mercy" || payload.Album != "Mercy" || payload.TrackNumber != 3 || payload.Duration != 200 {
		t.Errorf("unexpected payload: %+v", payload)
	}
}

func TestPayloadForSongRequiresTitle(t *testing.T) {
	setupTestDB(t)
	song := testSong()
	song.Title = ""
	if _, err := PayloadForSong(song); err == nil {
		t.Fatal("expected error for missing title")
	}
}

func TestPayloadForSongRequiresPrimaryArtist(t *testing.T) {
	setupTestDB(t)
	song := testSong()
	song.PrimaryArtists = nil
	if _, err := PayloadForSong(song); err == nil {
		t.Fatal("expected error for missing primary artists")
	}
}

// ─── Enqueue ─────────────────────────────────────────────────────────────────

func TestEnqueueRejectsShortTracks(t *testing.T) {
	setupTestDB(t)
	song := testSong()
	duration := MinScrobbleDurationSeconds
	song.Duration = &duration

	if err := Enqueue(song, time.Now()); err == nil {
		t.Fatal("expected error for track not longer than 30s")
	}
	if n := queueCount(t, ""); n != 0 {
		t.Errorf("queue has %d rows, want 0", n)
	}
}

func TestEnqueueStoresPendingSnapshot(t *testing.T) {
	setupTestDB(t)
	linkAlbumArtist(t, 10, "Armand Hammer", 0)
	linkAlbumArtist(t, 10, "The Alchemist", 1)

	playedAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := Enqueue(testSong(), playedAt); err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}

	entries, err := dueEntries(time.Now(), batchSize)
	if err != nil {
		t.Fatalf("dueEntries failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d due entries, want 1", len(entries))
	}

	e := entries[0]
	if e.Status != StatusPending {
		t.Errorf("status = %q, want %q", e.Status, StatusPending)
	}
	if e.PlayedAt != playedAt.UTC() {
		t.Errorf("played_at = %v, want %v", e.PlayedAt, playedAt.UTC())
	}
	if e.Payload.Artist != "Armand Hammer & The Alchemist" || e.Payload.Track != "Mercy" {
		t.Errorf("unexpected payload snapshot: %+v", e.Payload)
	}
}

func TestEnqueueDeduplicatesSamePlay(t *testing.T) {
	setupTestDB(t)
	linkAlbumArtist(t, 10, "Armand Hammer", 0)

	playedAt := time.Now().Truncate(time.Second)
	if err := Enqueue(testSong(), playedAt); err != nil {
		t.Fatalf("first Enqueue failed: %v", err)
	}
	if err := Enqueue(testSong(), playedAt); err != nil {
		t.Fatalf("second Enqueue failed: %v", err)
	}

	if n := queueCount(t, ""); n != 1 {
		t.Errorf("queue has %d rows, want 1 (duplicate ignored)", n)
	}
}

func TestDueEntriesRespectsRetryTime(t *testing.T) {
	setupTestDB(t)
	now := time.Now().Truncate(time.Second)
	insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(time.Hour)) // not yet due
	insertPendingEntry(t, 2, now.Add(-time.Hour), now.Add(-time.Hour))

	entries, err := dueEntries(now, batchSize)
	if err != nil {
		t.Fatalf("dueEntries failed: %v", err)
	}
	if len(entries) != 1 || entries[0].SongID != 2 {
		t.Errorf("got %+v, want only the due entry for song 2", entries)
	}
}

// ─── Worker ──────────────────────────────────────────────────────────────────

func TestDrainMarksAcceptedScrobbles(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)

	now := time.Now().Truncate(time.Second)
	id := insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(-time.Hour))

	fake := &fakeScrobbler{outcomes: []ScrobbleOutcome{{}}}
	if err := workerWith(fake, now).Drain(); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}

	if len(fake.calls) != 1 || len(fake.calls[0]) != 1 {
		t.Fatalf("scrobbler calls = %+v, want one batch of one", fake.calls)
	}
	if got := queueEntryByID(t, id).Status; got != StatusScrobbled {
		t.Errorf("status = %q, want %q", got, StatusScrobbled)
	}
}

func TestDrainMarksIgnoredScrobblesFailed(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)

	now := time.Now().Truncate(time.Second)
	id := insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(-time.Hour))

	fake := &fakeScrobbler{outcomes: []ScrobbleOutcome{{Ignored: true, Reason: "timestamp too old"}}}
	if err := workerWith(fake, now).Drain(); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}

	e := queueEntryByID(t, id)
	if e.Status != StatusFailed {
		t.Errorf("status = %q, want %q", e.Status, StatusFailed)
	}
	if !strings.Contains(e.LastError, "timestamp too old") {
		t.Errorf("last_error = %q, want ignore reason", e.LastError)
	}
}

func TestDrainReschedulesTransientFailures(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)

	now := time.Now().Truncate(time.Second)
	id := insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(-time.Hour))

	fake := &fakeScrobbler{err: errors.New("connection refused")}
	if err := workerWith(fake, now).Drain(); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}

	e := queueEntryByID(t, id)
	if e.Status != StatusPending {
		t.Errorf("status = %q, want %q", e.Status, StatusPending)
	}
	if e.Attempts != 1 {
		t.Errorf("attempts = %d, want 1", e.Attempts)
	}
	if !e.NextRetryAt.After(now) {
		t.Errorf("next_retry_at = %v, want a time after %v", e.NextRetryAt, now)
	}
	if !strings.Contains(e.LastError, "connection refused") {
		t.Errorf("last_error = %q, want the transient error", e.LastError)
	}
}

func TestDrainFailsEntryAfterMaxAttempts(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)

	now := time.Now().Truncate(time.Second)
	id := insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(-time.Hour))
	if _, err := models.DB.Exec("UPDATE scrobble_queue SET attempts = ? WHERE id = ?", maxAttempts-1, id); err != nil {
		t.Fatalf("failed to set attempts: %v", err)
	}

	fake := &fakeScrobbler{err: errors.New("connection refused")}
	if err := workerWith(fake, now).Drain(); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}

	if got := queueEntryByID(t, id).Status; got != StatusFailed {
		t.Errorf("status = %q, want %q", got, StatusFailed)
	}
}

func TestDrainFailsTooOldEntriesWithoutAPICall(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)

	now := time.Now().Truncate(time.Second)
	tooOld := now.Add(-maxScrobbleAge - time.Hour)
	id := insertPendingEntry(t, 1, tooOld, now.Add(-time.Hour))

	fake := &fakeScrobbler{}
	if err := workerWith(fake, now).Drain(); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}

	if len(fake.calls) != 0 {
		t.Errorf("scrobbler called %d times, want 0 for aged-out entries", len(fake.calls))
	}
	if got := queueEntryByID(t, id).Status; got != StatusFailed {
		t.Errorf("status = %q, want %q", got, StatusFailed)
	}
}

func TestDrainNoOpWhenInactive(t *testing.T) {
	setupTestDB(t)
	// No settings: not configured, not connected, not enabled.
	now := time.Now().Truncate(time.Second)
	insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(-time.Hour))

	fake := &fakeScrobbler{}
	if err := workerWith(fake, now).Drain(); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	if len(fake.calls) != 0 {
		t.Errorf("scrobbler called %d times, want 0 while inactive", len(fake.calls))
	}
	if n := queueCount(t, "WHERE status = ?", StatusPending); n != 1 {
		t.Errorf("pending rows = %d, want 1 (untouched)", n)
	}
}

// ─── Status lookup ───────────────────────────────────────────────────────────

func TestScrobbleStatusFor(t *testing.T) {
	setupTestDB(t)
	playedAt := time.Now().Truncate(time.Second)
	insertPendingEntry(t, 1, playedAt, playedAt)

	status, err := ScrobbleStatusFor(1, playedAt)
	if err != nil {
		t.Fatalf("ScrobbleStatusFor failed: %v", err)
	}
	if status == nil || *status != StatusPending {
		t.Errorf("status = %v, want %q", status, StatusPending)
	}

	status, err = ScrobbleStatusFor(1, playedAt.Add(time.Second))
	if err != nil {
		t.Fatalf("ScrobbleStatusFor failed: %v", err)
	}
	if status != nil {
		t.Errorf("status = %q, want nil for unknown play", *status)
	}
}

func TestUnknownDurationRefusesLastfmSubmission(t *testing.T) {
	setupTestDB(t)
	zero, negative := 0, -1
	for _, duration := range []*int{nil, &zero, &negative} {
		song := testSong()
		song.Duration = duration
		if _, err := PayloadForSong(song); err == nil || !strings.Contains(err.Error(), "unknown duration") {
			t.Fatalf("payload error = %v, want explicit unknown duration refusal", err)
		}
		if err := Enqueue(song, time.Now()); err == nil || !strings.Contains(err.Error(), "unknown duration") {
			t.Fatalf("enqueue error = %v, want explicit unknown duration refusal", err)
		}
	}
	if n := queueCount(t, ""); n != 0 {
		t.Fatalf("unknown tracks queued %d scrobbles", n)
	}
}

func TestDrainCancellationInterruptsLockedDatabaseUpdate(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)
	now := time.Now().Truncate(time.Second)
	insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(-time.Hour))

	var sequence int
	var databaseName string
	var databasePath string
	if err := models.DB.QueryRow("PRAGMA database_list").Scan(&sequence, &databaseName, &databasePath); err != nil {
		t.Fatalf("read Last.fm test database path: %v", err)
	}
	locker, err := sql.Open("sqlite3", databasePath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := locker.Close(); err != nil {
			t.Errorf("close Last.fm lock database: %v", err)
		}
	})
	lockTransaction, err := locker.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockTransaction.Exec("UPDATE settings SET value = value WHERE key = ?", SettingKeyAPIKey); err != nil {
		_ = lockTransaction.Rollback()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lockTransaction.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("roll back Last.fm lock transaction: %v", err)
		}
	})

	fake := &fakeScrobbler{
		outcomes: []ScrobbleOutcome{{}},
		called:   make(chan struct{}),
	}
	worker := workerWith(fake, now)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- worker.DrainContext(ctx) }()
	select {
	case <-fake.called:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("worker did not reach the locked queue update")
	}
	time.Sleep(25 * time.Millisecond)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("locked drain error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("locked Last.fm drain did not stop promptly after cancellation")
	}
}

func TestDrainCancellationInterruptsLockedSettingsQuery(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)
	var sequence int
	var databaseName string
	var databasePath string
	if err := models.DB.QueryRow("PRAGMA database_list").Scan(&sequence, &databaseName, &databasePath); err != nil {
		t.Fatal(err)
	}
	locker, err := sql.Open("sqlite3", databasePath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	lockConnection, err := locker.Conn(context.Background())
	if err != nil {
		_ = locker.Close()
		t.Fatal(err)
	}
	if _, err := lockConnection.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
		_ = lockConnection.Close()
		_ = locker.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := lockConnection.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Errorf("roll back exclusive Last.fm lock: %v", err)
		}
		if err := lockConnection.Close(); err != nil {
			t.Errorf("close exclusive Last.fm lock connection: %v", err)
		}
		if err := locker.Close(); err != nil {
			t.Errorf("close exclusive Last.fm lock database: %v", err)
		}
	})

	worker := workerWith(&fakeScrobbler{}, time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- worker.DrainContext(ctx) }()
	time.Sleep(25 * time.Millisecond)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("locked settings query error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("locked settings query did not stop promptly after cancellation")
	}
}

func TestWorkerRunJoinsAfterLockedDrainCancellation(t *testing.T) {
	setupTestDB(t)
	setActiveConfig(t)
	now := time.Now().Truncate(time.Second)
	insertPendingEntry(t, 1, now.Add(-time.Hour), now.Add(-time.Hour))
	var sequence int
	var databaseName string
	var databasePath string
	if err := models.DB.QueryRow("PRAGMA database_list").Scan(&sequence, &databaseName, &databasePath); err != nil {
		t.Fatal(err)
	}
	locker, err := sql.Open("sqlite3", databasePath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	lockTransaction, err := locker.Begin()
	if err != nil {
		_ = locker.Close()
		t.Fatal(err)
	}
	if _, err := lockTransaction.Exec("UPDATE settings SET value = value WHERE key = ?", SettingKeyAPIKey); err != nil {
		_ = lockTransaction.Rollback()
		_ = locker.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lockTransaction.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("roll back worker lock transaction: %v", err)
		}
		if err := locker.Close(); err != nil {
			t.Errorf("close worker lock database: %v", err)
		}
	})

	fake := &fakeScrobbler{outcomes: []ScrobbleOutcome{{}}, called: make(chan struct{})}
	worker := workerWith(fake, now)
	worker.pollingInterval = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	select {
	case <-fake.called:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("worker did not begin the locked drain")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("worker run error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker owner could not join after cancellation")
	}
}
