package models

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newVersionTwoTestDatabase(t *testing.T) *sql.DB {
	t.Helper()
	fixture, err := os.ReadFile("testdata/schema-v2.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "version-two.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close version-2 test database: %v", err)
		}
	})
	if _, err := db.Exec(string(fixture)); err != nil {
		t.Fatalf("load immutable version-2 fixture: %v", err)
	}
	return db
}

func TestVersionTwoFixtureIsImmutableAndRecognized(t *testing.T) {
	fixture, err := os.ReadFile("testdata/schema-v2.sql")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(fixture)
	if hex.EncodeToString(digest[:]) != "b3092485f2a9a6b51982d75c0c0f7ae18e0868cacd5edd5541ccb5ee61657f1d" {
		t.Fatal("historical schema-v2.sql changed; do not regenerate it from the current schema")
	}
	db := newVersionTwoTestDatabase(t)
	assertVersionTwoUnmigrated(t, db)
}

func assertVersionTwoUnmigrated(t *testing.T, db *sql.DB) {
	t.Helper()
	inspection, err := InspectDatabase(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Kind != DatabaseVersionTwo || inspection.ApplicationID != ApplicationID || inspection.SchemaVersion != 2 || !inspection.NeedsMigration() {
		t.Fatalf("version-2 inspection = %+v", inspection)
	}
	var identities int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_schema WHERE name = 'backend_instance'").Scan(&identities); err != nil {
		t.Fatal(err)
	}
	if identities != 0 {
		t.Fatal("version-2 database was mutated with a backend identity table")
	}
}

func TestInspectDatabaseUsesOneConnectionAndHonorsCancellation(t *testing.T) {
	db := newVersionTwoTestDatabase(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	inspection, err := InspectDatabase(ctx, db)
	if err != nil || inspection.Kind != DatabaseVersionTwo {
		t.Fatalf("single-connection inspection = %+v, %v", inspection, err)
	}
	cancel()
	if _, err := InspectDatabase(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled inspection error = %v", err)
	}
}

func TestBackendIdentityIsCreatedOnceAndDistinctPerDatabase(t *testing.T) {
	first := newCurrentSchemaTestDatabase(t)
	firstID, err := GetBackendInstanceID(context.Background(), first)
	if err != nil || !validBackendInstanceID(firstID) {
		t.Fatalf("first backend identity = %q, %v", firstID, err)
	}
	// A restart must not need entropy or create another identity.
	if err := initializeSchema(context.Background(), first, identityEntropyFailure{}); err != nil {
		t.Fatalf("revalidate current database: %v", err)
	}
	restoredID, err := GetBackendInstanceID(context.Background(), first)
	if err != nil || restoredID != firstID {
		t.Fatalf("restored identity = %q, %v; want %q", restoredID, err, firstID)
	}
	secondID, err := GetBackendInstanceID(context.Background(), newCurrentSchemaTestDatabase(t))
	if err != nil || secondID == firstID {
		t.Fatalf("independent identity = %q, %v; first = %q", secondID, err, firstID)
	}
}

func TestVersionTwoMigrationPreservesLibraryAndQueueState(t *testing.T) {
	db := newVersionTwoTestDatabase(t)
	if _, err := db.Exec(`
		INSERT INTO albums (id, name) VALUES (11, 'Historical album');
		INSERT INTO songs (id, path, title, album_id, duration, play_count)
			VALUES (21, '/synthetic/missing.flac', 'Unknown duration', 11, NULL, 3);
		INSERT INTO playlists (id, name) VALUES (7, 'Existing playlist');
		INSERT INTO playlist_items (playlist_id, song_id, position) VALUES (7, 21, 0);
		INSERT INTO playlist_covers (playlist_id, path) VALUES (7, 'existing-cover.png');
		INSERT INTO queues (id, kind, content_revision) VALUES (4, 'draft', 9);
		INSERT INTO queue_entries (id, queue_id, song_id, state, queue_position)
			VALUES (30, 4, 21, 'queued', 0), (31, 4, 21, 'queued', 1);
		INSERT INTO queue_entries (id, queue_id, song_id, state, history_sequence, moved_to_history_at)
			VALUES (32, 4, 21, 'history', 0, CURRENT_TIMESTAMP);
		INSERT INTO queue_playback_state (queue_id, resume_position_ms) VALUES (4, 4200);
		UPDATE queue_app_state SET active_queue_id = 4 WHERE id = 1;
		INSERT INTO settings (key, value) VALUES ('preserved', 'original');
	`); err != nil {
		t.Fatal(err)
	}
	if err := InitializeSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	inspection, err := InspectDatabase(context.Background(), db)
	if err != nil || inspection.Kind != DatabaseCurrent || inspection.SchemaVersion != CurrentSchemaVersion || inspection.ApplicationID != ApplicationID || inspection.NeedsMigration() {
		t.Fatalf("migrated inspection = %+v, %v", inspection, err)
	}
	instanceID, err := GetBackendInstanceID(context.Background(), db)
	if err != nil || !validBackendInstanceID(instanceID) {
		t.Fatalf("migrated backend identity = %q, %v", instanceID, err)
	}
	var path string
	var duration sql.NullInt64
	var playCount int
	if err := db.QueryRow("SELECT path, duration, play_count FROM songs WHERE id = 21").Scan(&path, &duration, &playCount); err != nil {
		t.Fatal(err)
	}
	if path != "/synthetic/missing.flac" || duration.Valid || playCount != 3 {
		t.Fatalf("song changed: path=%q duration=%v play_count=%d", path, duration, playCount)
	}
	var revision, activeQueue, resume, entries int
	if err := db.QueryRow(`
		SELECT q.content_revision, app.active_queue_id, p.resume_position_ms,
			(SELECT COUNT(*) FROM queue_entries WHERE queue_id = q.id)
		FROM queues q JOIN queue_playback_state p ON p.queue_id = q.id
		JOIN queue_app_state app ON app.active_queue_id = q.id WHERE q.id = 4
	`).Scan(&revision, &activeQueue, &resume, &entries); err != nil {
		t.Fatal(err)
	}
	if revision != 9 || activeQueue != 4 || resume != 4200 || entries != 3 {
		t.Fatalf("queue changed: revision=%d active=%d resume=%d entries=%d", revision, activeQueue, resume, entries)
	}
	for _, entry := range []struct {
		id       int
		state    string
		position int
	}{
		{id: 30, state: "queued", position: 0},
		{id: 31, state: "queued", position: 1},
		{id: 32, state: "history", position: 0},
	} {
		var state string
		var position int
		if err := db.QueryRow(`SELECT state, COALESCE(queue_position, history_sequence)
			FROM queue_entries WHERE id = ? AND song_id = 21`, entry.id).Scan(&state, &position); err != nil {
			t.Fatal(err)
		}
		if state != entry.state || position != entry.position {
			t.Fatalf("entry %d changed: state=%q position=%d", entry.id, state, position)
		}
	}
	var coverPath, setting string
	if err := db.QueryRow("SELECT path FROM playlist_covers WHERE playlist_id = 7").Scan(&coverPath); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM settings WHERE key = 'preserved'").Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if coverPath != "existing-cover.png" || setting != "original" {
		t.Fatalf("stored data changed: cover=%q setting=%q", coverPath, setting)
	}
}

type identityEntropyFailure struct{}

func (identityEntropyFailure) Read([]byte) (int, error) {
	return 0, io.ErrUnexpectedEOF
}

func TestVersionTwoMigrationRollsBackIdentityDDLOnEntropyFailure(t *testing.T) {
	db := newVersionTwoTestDatabase(t)
	err := initializeSchema(context.Background(), db, identityEntropyFailure{})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("migration error = %v; want entropy failure", err)
	}
	assertVersionTwoUnmigrated(t, db)
	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil || journalMode != "delete" {
		t.Fatalf("journal mode after rollback = %q, %v", journalMode, err)
	}
	// Recovery can retry the same historical database; no partial table remains.
	if err := InitializeSchema(context.Background(), db); err != nil {
		t.Fatalf("retry migration after rollback: %v", err)
	}
}

func TestVersionTwoMigrationRollsBackMetadataAfterFinalValidationFailure(t *testing.T) {
	db := newVersionTwoTestDatabase(t)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		PRAGMA foreign_keys = OFF;
		INSERT INTO albums (id, name) VALUES (1, 'Broken historical relationship');
		INSERT INTO album_artists (album_id, artist_id) VALUES (1, 99);
		PRAGMA foreign_keys = ON;
	`); err != nil {
		t.Fatal(err)
	}
	err := InitializeSchema(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("migration error = %v; want final validation failure", err)
	}
	assertVersionTwoUnmigrated(t, db)
	var relationships int
	if err := db.QueryRow("SELECT COUNT(*) FROM album_artists WHERE artist_id = 99").Scan(&relationships); err != nil || relationships != 1 {
		t.Fatalf("historical data after rollback = %d, %v", relationships, err)
	}
}

func TestCurrentSchemaRejectsMissingOrMalformedIdentityWithoutRepair(t *testing.T) {
	for _, test := range []struct {
		name     string
		mutation string
	}{
		{name: "missing row", mutation: "DELETE FROM backend_instance"},
		{name: "malformed id", mutation: "PRAGMA ignore_check_constraints = ON; UPDATE backend_instance SET instance_id = 'INVALID'"},
		{name: "wrong singleton id", mutation: "PRAGMA ignore_check_constraints = ON; UPDATE backend_instance SET id = 2"},
		{name: "extra row", mutation: "PRAGMA ignore_check_constraints = ON; INSERT INTO backend_instance (id, instance_id) VALUES (2, '0123456789abcdef0123456789abcdef')"},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newCurrentSchemaTestDatabase(t)
			db.SetMaxOpenConns(1)
			if _, err := db.Exec(test.mutation); err != nil {
				t.Fatal(err)
			}
			var before sql.NullString
			if err := db.QueryRow("SELECT group_concat(id || ':' || instance_id) FROM backend_instance").Scan(&before); err != nil {
				t.Fatal(err)
			}
			if _, err := InspectDatabase(context.Background(), db); err == nil {
				t.Fatal("inspection accepted a missing or malformed backend identity")
			}
			if err := InitializeSchema(context.Background(), db); err == nil {
				t.Fatal("initialization repaired a missing or malformed backend identity")
			}
			var after sql.NullString
			if err := db.QueryRow("SELECT group_concat(id || ':' || instance_id) FROM backend_instance").Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("rejected identity changed from %v to %v", before, after)
			}
		})
	}
}

func TestBackendIdentityConstraintsAndHistoricalAllowlistRemainStrict(t *testing.T) {
	t.Run("constraints", func(t *testing.T) {
		db := newCurrentSchemaTestDatabase(t)
		for _, statement := range []string{
			"INSERT INTO backend_instance (id, instance_id) VALUES (2, '0123456789abcdef0123456789abcdef')",
			"UPDATE backend_instance SET instance_id = 'short'",
			"UPDATE backend_instance SET instance_id = 'ABCDEF0123456789abcdef0123456789'",
		} {
			if _, err := db.Exec(statement); err == nil {
				t.Fatalf("accepted invalid identity: %s", statement)
			}
		}
	})
	t.Run("missing check", func(t *testing.T) {
		db := newCurrentSchemaTestDatabase(t)
		if _, err := db.Exec(`DROP TABLE backend_instance;
			CREATE TABLE backend_instance (id INTEGER PRIMARY KEY, instance_id TEXT NOT NULL UNIQUE)`); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectDatabase(context.Background(), db); err == nil || !strings.Contains(err.Error(), "backend identity constraints") {
			t.Fatalf("missing identity constraint error = %v", err)
		}
	})
	t.Run("version two with identity table", func(t *testing.T) {
		db := newVersionThreeTestDatabase(t)
		if _, err := db.Exec("PRAGMA user_version = 2"); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectDatabase(context.Background(), db); err == nil || !strings.Contains(err.Error(), "unknown schema table") {
			t.Fatalf("version-2 allowlist error = %v", err)
		}
	})
	t.Run("unstamped version two", func(t *testing.T) {
		db := newVersionTwoTestDatabase(t)
		if _, err := db.Exec("PRAGMA application_id = 0"); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectDatabase(context.Background(), db); err == nil || !strings.Contains(err.Error(), "unsupported user_version 2") {
			t.Fatalf("unstamped version-2 error = %v", err)
		}
	})
}

func TestBackendIdentityReadRequiresValidDependenciesAndContext(t *testing.T) {
	db := newCurrentSchemaTestDatabase(t)
	if _, err := GetBackendInstanceID(nil, db); err == nil {
		t.Fatal("accepted missing context")
	}
	if _, err := GetBackendInstanceID(context.Background(), nil); err == nil {
		t.Fatal("accepted missing database")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := GetBackendInstanceID(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled identity read = %v", err)
	}
}
