package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "github.com/mattn/go-sqlite3"
)

const (
	ApplicationID        = 0x574D5031
	CurrentSchemaVersion = 3
)

// DB remains the default model store while the model layer is incrementally
// converted to explicit stores. RuntimeDatabaseLease guarantees that a
// reusable application runtime never silently replaces another runtime's DB.
var DB *sql.DB

var defaultDatabase = struct {
	sync.Mutex
	leased bool
}{}

// OpenDatabase opens and verifies an explicitly located SQLite database.
// It does not mutate the process-wide default model store.
func OpenDatabase(ctx context.Context, path string) (*sql.DB, error) {
	if ctx == nil {
		return nil, errors.New("database context is required")
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("database path must be absolute: %q", path)
	}

	databaseURL := &url.URL{Scheme: "file", Path: filepath.Clean(path)}
	query := databaseURL.Query()
	query.Set("_busy_timeout", "5000")
	query.Set("_foreign_keys", "on")
	databaseURL.RawQuery = query.Encode()

	db, err := sql.Open("sqlite3", databaseURL.String())
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	db.SetMaxIdleConns(2)
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(
			fmt.Errorf("ping database %s: %w", path, err),
			closeDatabaseAfterOpenFailure(db),
		)
	}

	var foreignKeys int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		return nil, errors.Join(
			fmt.Errorf("verify database foreign keys: %w", err),
			closeDatabaseAfterOpenFailure(db),
		)
	}
	if foreignKeys != 1 {
		return nil, errors.Join(
			errors.New("sqlite foreign key enforcement is disabled"),
			closeDatabaseAfterOpenFailure(db),
		)
	}
	return db, nil
}

func closeDatabaseAfterOpenFailure(db *sql.DB) error {
	if err := db.Close(); err != nil {
		return fmt.Errorf("close database after open failure: %w", err)
	}
	return nil
}

// ConfigureRuntimeDatabase enables persistent runtime pragmas only after the
// database has been identified, backed up when needed, and migrated safely.
func ConfigureRuntimeDatabase(ctx context.Context, db *sql.DB) error {
	if ctx == nil {
		return errors.New("database configuration context is required")
	}
	if db == nil {
		return errors.New("database configuration handle is required")
	}
	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&journalMode); err != nil {
		return fmt.Errorf("enable SQLite WAL mode: %w", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		return fmt.Errorf("enable SQLite WAL mode: SQLite selected %q", journalMode)
	}
	return nil
}

// AcquireRuntimeDatabase installs db as the default store for legacy model
// functions. Only one runtime may hold the lease in a process.
func AcquireRuntimeDatabase(db *sql.DB) (func(), error) {
	if db == nil {
		return nil, errors.New("runtime database is required")
	}
	defaultDatabase.Lock()
	defer defaultDatabase.Unlock()
	if defaultDatabase.leased || DB != nil {
		return nil, errors.New("a default model database is already active")
	}
	defaultDatabase.leased = true
	DB = db
	resetPlaylistUndoStore()

	var once sync.Once
	return func() {
		once.Do(func() {
			defaultDatabase.Lock()
			DB = nil
			defaultDatabase.leased = false
			resetPlaylistUndoStore()
			defaultDatabase.Unlock()
		})
	}, nil
}

func createJunctionTableSchema(ctx context.Context, db *sql.Tx) error {
	schema := `
	-- Artists table
	CREATE TABLE IF NOT EXISTS artists (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT UNIQUE NOT NULL,
		sort_name TEXT NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_artist_name ON artists(name);
	CREATE INDEX IF NOT EXISTS idx_artist_sort_name ON artists(sort_name);

	-- Albums table (no artist_id column)
	CREATE TABLE IF NOT EXISTS albums (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		year INTEGER,
		genre TEXT,
		record_label TEXT,
		release_type TEXT,
		original_date TEXT,
		total_discs INTEGER,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_album_name ON albums(name);
	CREATE INDEX IF NOT EXISTS idx_album_year ON albums(year);

	-- Songs table (no artist_id, no featured_artists columns)
	CREATE TABLE IF NOT EXISTS songs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		path TEXT UNIQUE NOT NULL,
		title TEXT,
		album_id INTEGER NOT NULL,
		track_number INTEGER,
		duration INTEGER,
		disc_number INTEGER,
		total_discs INTEGER,
		original_date TEXT,
		record_label TEXT,
		release_type TEXT,
		release_country TEXT,
		bpm REAL,
		bpm_source TEXT,
		play_count INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (album_id) REFERENCES albums(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_song_title ON songs(title);
	CREATE INDEX IF NOT EXISTS idx_song_album_id ON songs(album_id);
	CREATE INDEX IF NOT EXISTS idx_song_track_number ON songs(track_number);

	-- Album-Artist junction table
	CREATE TABLE IF NOT EXISTS album_artists (
		album_id INTEGER NOT NULL,
		artist_id INTEGER NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (album_id, artist_id),
		FOREIGN KEY (album_id) REFERENCES albums(id) ON DELETE CASCADE,
		FOREIGN KEY (artist_id) REFERENCES artists(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_album_artists_album_id ON album_artists(album_id);
	CREATE INDEX IF NOT EXISTS idx_album_artists_artist_id ON album_artists(artist_id);

	-- Song-Artist junction table
	CREATE TABLE IF NOT EXISTS song_artists (
		song_id INTEGER NOT NULL,
		artist_id INTEGER NOT NULL,
		is_primary BOOLEAN NOT NULL DEFAULT 1,
		position INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (song_id, artist_id),
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE,
		FOREIGN KEY (artist_id) REFERENCES artists(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_song_artists_song_id ON song_artists(song_id);
	CREATE INDEX IF NOT EXISTS idx_song_artists_artist_id ON song_artists(artist_id);
	CREATE INDEX IF NOT EXISTS idx_song_artists_is_primary ON song_artists(is_primary);

	-- Song-Producers junction table
	CREATE TABLE IF NOT EXISTS song_producers (
		song_id INTEGER NOT NULL,
		artist_id INTEGER NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (song_id, artist_id),
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE,
		FOREIGN KEY (artist_id) REFERENCES artists(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_song_producers_song_id ON song_producers(song_id);
	CREATE INDEX IF NOT EXISTS idx_song_producers_artist_id ON song_producers(artist_id);

	-- Song-Engineers junction table
	CREATE TABLE IF NOT EXISTS song_engineers (
		song_id INTEGER NOT NULL,
		artist_id INTEGER NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (song_id, artist_id),
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE,
		FOREIGN KEY (artist_id) REFERENCES artists(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_song_engineers_song_id ON song_engineers(song_id);
	CREATE INDEX IF NOT EXISTS idx_song_engineers_artist_id ON song_engineers(artist_id);

	-- Song-Composers junction table
	CREATE TABLE IF NOT EXISTS song_composers (
		song_id INTEGER NOT NULL,
		artist_id INTEGER NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (song_id, artist_id),
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE,
		FOREIGN KEY (artist_id) REFERENCES artists(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_song_composers_song_id ON song_composers(song_id);
	CREATE INDEX IF NOT EXISTS idx_song_composers_artist_id ON song_composers(artist_id);

	-- Song-Lyricists junction table
	CREATE TABLE IF NOT EXISTS song_lyricists (
		song_id INTEGER NOT NULL,
		artist_id INTEGER NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (song_id, artist_id),
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE,
		FOREIGN KEY (artist_id) REFERENCES artists(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_song_lyricists_song_id ON song_lyricists(song_id);
	CREATE INDEX IF NOT EXISTS idx_song_lyricists_artist_id ON song_lyricists(artist_id);

	-- Song-Languages junction table
	CREATE TABLE IF NOT EXISTS song_languages (
		song_id INTEGER NOT NULL,
		language TEXT NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (song_id, language),
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_song_languages_song_id ON song_languages(song_id);
	CREATE INDEX IF NOT EXISTS idx_song_languages_language ON song_languages(language);

	-- Labels table
	CREATE TABLE IF NOT EXISTS labels (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT UNIQUE NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_label_name ON labels(name);

	-- Album-Label junction table
	CREATE TABLE IF NOT EXISTS album_labels (
		album_id INTEGER NOT NULL,
		label_id INTEGER NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (album_id, label_id),
		FOREIGN KEY (album_id) REFERENCES albums(id) ON DELETE CASCADE,
		FOREIGN KEY (label_id) REFERENCES labels(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_album_labels_album_id ON album_labels(album_id);
	CREATE INDEX IF NOT EXISTS idx_album_labels_label_id ON album_labels(label_id);

	-- Playlists table
	CREATE TABLE IF NOT EXISTS playlists (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_playlists_name ON playlists(name);

	-- Playlist items junction table
	CREATE TABLE IF NOT EXISTS playlist_items (
		playlist_id INTEGER NOT NULL,
		song_id INTEGER NOT NULL,
		position INTEGER NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (playlist_id, song_id),
		UNIQUE(playlist_id, position),
		FOREIGN KEY (playlist_id) REFERENCES playlists(id) ON DELETE CASCADE,
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_playlist_items_playlist_id ON playlist_items(playlist_id);
	CREATE INDEX IF NOT EXISTS idx_playlist_items_song_id ON playlist_items(song_id);
	CREATE INDEX IF NOT EXISTS idx_playlist_items_position ON playlist_items(playlist_id, position);

	-- Playlist covers table
	CREATE TABLE IF NOT EXISTS playlist_covers (
		playlist_id INTEGER PRIMARY KEY,
		path TEXT NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (playlist_id) REFERENCES playlists(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_playlist_covers_playlist_id ON playlist_covers(playlist_id);

	-- Settings table (key-value store for user preferences)
	CREATE TABLE IF NOT EXISTS settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	-- Play history table (tracks individual listen events)
	CREATE TABLE IF NOT EXISTS play_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		song_id INTEGER NOT NULL,
		played_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		play_duration INTEGER,
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_play_history_song_id ON play_history(song_id);
	CREATE INDEX IF NOT EXISTS idx_play_history_played_at ON play_history(played_at);

	-- Listening queues are session-oriented and deliberately separate from
	-- playlists: a queue entry has its own stable identity so duplicate songs
	-- can occur in the same remaining queue.
	CREATE TABLE IF NOT EXISTS queues (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		kind TEXT NOT NULL CHECK(kind IN ('draft', 'saved')),
		name TEXT,
		is_main INTEGER NOT NULL DEFAULT 0 CHECK(is_main IN (0, 1)),
		source_kind TEXT,
		source_id INTEGER,
		source_display TEXT,
		content_revision INTEGER NOT NULL DEFAULT 0 CHECK(content_revision >= 0),
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		last_activity_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		saved_at DATETIME,
		CHECK(
			(kind = 'draft' AND name IS NULL AND is_main = 0 AND saved_at IS NULL)
			OR
			(kind = 'saved' AND name IS NOT NULL AND length(trim(name)) > 0 AND saved_at IS NOT NULL)
		)
	);
	CREATE INDEX IF NOT EXISTS idx_queues_kind_activity ON queues(kind, last_activity_at DESC);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_queues_one_main
		ON queues(is_main)
		WHERE kind = 'saved' AND is_main = 1;

	CREATE TABLE IF NOT EXISTS queue_entries (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		queue_id INTEGER NOT NULL,
		song_id INTEGER NOT NULL,
		state TEXT NOT NULL CHECK(state IN ('queued', 'history')),
		queue_position INTEGER,
		history_sequence INTEGER,
		added_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		moved_to_history_at DATETIME,
		CHECK(
			(state = 'queued' AND queue_position IS NOT NULL AND queue_position >= 0
				AND history_sequence IS NULL AND moved_to_history_at IS NULL)
			OR
			(state = 'history' AND queue_position IS NULL AND history_sequence IS NOT NULL
				AND history_sequence >= 0 AND moved_to_history_at IS NOT NULL)
		),
		FOREIGN KEY (queue_id) REFERENCES queues(id) ON DELETE CASCADE,
		FOREIGN KEY (song_id) REFERENCES songs(id) ON DELETE CASCADE
	);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_queue_entries_queued_position
		ON queue_entries(queue_id, queue_position)
		WHERE state = 'queued';
	CREATE UNIQUE INDEX IF NOT EXISTS idx_queue_entries_history_sequence
		ON queue_entries(queue_id, history_sequence)
		WHERE state = 'history';
	CREATE INDEX IF NOT EXISTS idx_queue_entries_active_read
		ON queue_entries(queue_id, state, queue_position);
	CREATE INDEX IF NOT EXISTS idx_queue_entries_song_id ON queue_entries(song_id);

	CREATE TABLE IF NOT EXISTS queue_playback_state (
		queue_id INTEGER PRIMARY KEY,
		resume_position_ms INTEGER NOT NULL DEFAULT 0 CHECK(resume_position_ms >= 0),
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (queue_id) REFERENCES queues(id) ON DELETE CASCADE
	);

	-- The singleton keeps queue selection relational rather than storing it in
	-- the generic settings table. last_expired_* lets the client explain a
	-- cleanup-driven loss of the active draft without retaining the draft itself.
	CREATE TABLE IF NOT EXISTS queue_app_state (
		id INTEGER PRIMARY KEY CHECK(id = 1),
		active_queue_id INTEGER,
		last_expired_queue_id INTEGER,
		last_expired_at DATETIME,
		FOREIGN KEY (active_queue_id) REFERENCES queues(id) ON DELETE SET NULL
	);
	INSERT OR IGNORE INTO queue_app_state (id, active_queue_id) VALUES (1, NULL);

	-- A song can disappear during a library scan. Cascading queue-entry deletes
	-- must leave contiguous remaining positions and an accurate resume state.
	CREATE TRIGGER IF NOT EXISTS queue_entries_repair_after_delete
	AFTER DELETE ON queue_entries
	WHEN OLD.state = 'queued'
	BEGIN
		UPDATE queue_entries
		SET queue_position = queue_position + 1000000
		WHERE queue_id = OLD.queue_id AND state = 'queued'
			AND queue_position > OLD.queue_position;
		UPDATE queue_entries
		SET queue_position = queue_position - 1000001
		WHERE queue_id = OLD.queue_id AND state = 'queued'
			AND queue_position > OLD.queue_position;
		UPDATE queue_playback_state
		SET resume_position_ms = 0, updated_at = CURRENT_TIMESTAMP
		WHERE queue_id = OLD.queue_id AND OLD.queue_position = 0;
		UPDATE queues
		SET content_revision = content_revision + 1,
			updated_at = CURRENT_TIMESTAMP,
			last_activity_at = CURRENT_TIMESTAMP
		WHERE id = OLD.queue_id;
	END;

	-- Scrobble queue table (pending Last.fm scrobbles with payload snapshots;
	-- played_at and next_retry_at are unix seconds)
	CREATE TABLE IF NOT EXISTS scrobble_queue (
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
	CREATE INDEX IF NOT EXISTS idx_scrobble_queue_due ON scrobble_queue(status, next_retry_at);
	`

	_, err := db.ExecContext(ctx, schema)
	return err
}

// BackupDatabase uses SQLite's VACUUM INTO operation, which includes committed
// WAL contents. The destination must not already exist.
func BackupDatabase(ctx context.Context, db *sql.DB, destination string) error {
	if !filepath.IsAbs(destination) {
		return fmt.Errorf("database backup path must be absolute: %q", destination)
	}
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("database backup destination already exists: %s", destination)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect database backup destination %s: %w", destination, err)
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", destination); err != nil {
		backupErr := fmt.Errorf("back up database to %s: %w", destination, err)
		if removeErr := os.Remove(destination); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(backupErr, fmt.Errorf("remove incomplete database backup %s: %w", destination, removeErr))
		}
		return backupErr
	}
	return nil
}
