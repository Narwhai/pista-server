package models

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const versionThreeInstanceID = "0123456789abcdef0123456789abcdef"

func newVersionThreeTestDatabase(t *testing.T) *sql.DB {
	t.Helper()
	fixture, err := os.ReadFile("testdata/schema-v3.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "version-three.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close version-3 test database: %v", err)
		}
	})
	if _, err := db.Exec(string(fixture)); err != nil {
		t.Fatalf("load immutable version-3 fixture: %v", err)
	}
	return db
}

func TestVersionThreeFixtureIsImmutableAndRecognized(t *testing.T) {
	fixture, err := os.ReadFile("testdata/schema-v3.sql")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(fixture)
	if hex.EncodeToString(digest[:]) != "f8288ea13823b9d48dc6b7c5ccf2577a4ee23f9bec88e95de8063008383b636a" {
		t.Fatal("historical schema-v3.sql changed; do not regenerate it from the current schema")
	}
	assertVersionThreeUnmigrated(t, newVersionThreeTestDatabase(t))
}

func assertVersionThreeUnmigrated(t *testing.T, db *sql.DB) {
	t.Helper()
	inspection, err := InspectDatabase(context.Background(), db)
	if err != nil || inspection.Kind != DatabaseVersionThree || inspection.ApplicationID != ApplicationID || inspection.SchemaVersion != 3 || !inspection.NeedsMigration() {
		t.Fatalf("version-3 inspection = %+v, %v", inspection, err)
	}
	id, err := GetBackendInstanceID(context.Background(), db)
	if err != nil || id != versionThreeInstanceID {
		t.Fatalf("historical instance ID = %q, %v", id, err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_schema WHERE name GLOB 'auth_*'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("version-3 auth objects = %d, %v", count, err)
	}
}

type migrationState struct {
	schema   string
	identity sql.NullString
	appID    int
	version  int
}

func readMigrationState(t *testing.T, db *sql.DB) migrationState {
	t.Helper()
	var state migrationState
	if err := db.QueryRow(`SELECT group_concat(type || ':' || name || ':' || COALESCE(sql, ''), char(10))
		FROM (SELECT * FROM sqlite_schema ORDER BY type, name)`).Scan(&state.schema); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT group_concat(id || ':' || instance_id) FROM backend_instance").Scan(&state.identity); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("PRAGMA application_id").Scan(&state.appID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&state.version); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestVersionThreeRecognitionRejectsUnknownOrMalformedLayoutsWithoutMutation(t *testing.T) {
	for _, test := range []struct {
		name     string
		mutation string
	}{
		{"unknown table", "CREATE TABLE unrelated (value TEXT)"},
		{"unknown auth table", "CREATE TABLE auth_clients (id TEXT)"},
		{"unknown view", "CREATE VIEW unrelated AS SELECT * FROM songs"},
		{"unknown index", "CREATE INDEX unrelated ON songs(title)"},
		{"unknown trigger", "CREATE TRIGGER unrelated AFTER INSERT ON settings BEGIN SELECT 1; END"},
		{"missing identity", "DELETE FROM backend_instance"},
		{"malformed identity", "PRAGMA ignore_check_constraints = ON; UPDATE backend_instance SET instance_id = 'INVALID'"},
		{"missing identity check", "DROP TABLE backend_instance; CREATE TABLE backend_instance (id INTEGER PRIMARY KEY, instance_id TEXT NOT NULL UNIQUE); INSERT INTO backend_instance VALUES (1, '0123456789abcdef0123456789abcdef')"},
		{"missing queue index", "DROP INDEX idx_queues_one_main"},
		{"wrong queue predicate", "DROP INDEX idx_queues_one_main; CREATE UNIQUE INDEX idx_queues_one_main ON queues(is_main) WHERE kind = 'draft' AND is_main = 1"},
		{"wrong queue trigger", "DROP TRIGGER queue_entries_repair_after_delete; CREATE TRIGGER queue_entries_repair_after_delete AFTER DELETE ON queue_entries BEGIN SELECT 1; END"},
		{"unstamped v3", "PRAGMA application_id = 0"},
		{"foreign application", "PRAGMA application_id = 1234"},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newVersionThreeTestDatabase(t)
			db.SetMaxOpenConns(1)
			if _, err := db.Exec(test.mutation); err != nil {
				t.Fatal(err)
			}
			before := readMigrationState(t, db)
			if _, err := InspectDatabase(context.Background(), db); err == nil {
				t.Fatal("recognized malformed historical schema")
			}
			if err := initializeSchema(context.Background(), db, identityEntropyFailure{}); err == nil {
				t.Fatal("migrated malformed historical schema")
			}
			if after := readMigrationState(t, db); after != before {
				t.Fatalf("rejected schema changed: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestVersionThreeMigrationPreservesIdentityCatalogAndQueuesWithoutEntropy(t *testing.T) {
	db := newVersionThreeTestDatabase(t)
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
	// Snapshot every historical application's row as SQLite SQL literals. This
	// includes stable queue entry IDs, duplicate songs, revisions and timestamps.
	before := historicalRows(t, db)
	if err := initializeSchema(context.Background(), db, identityEntropyFailure{}); err != nil {
		t.Fatalf("migration must never regenerate identity: %v", err)
	}
	inspection, err := InspectDatabase(context.Background(), db)
	if err != nil || inspection.Kind != DatabaseCurrent || inspection.SchemaVersion != CurrentSchemaVersion || inspection.NeedsMigration() {
		t.Fatalf("migrated inspection = %+v, %v", inspection, err)
	}
	if after := historicalRows(t, db); after != before {
		t.Fatalf("migration changed historical rows: before=%s after=%s", before, after)
	}
	for table := range authSchemaTables {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("migration issued auth rows in %s: %d, %v", table, count, err)
		}
	}
	if err := initializeSchema(context.Background(), db, identityEntropyFailure{}); err != nil {
		t.Fatalf("current schema restart: %v", err)
	}
	id, err := GetBackendInstanceID(context.Background(), db)
	if err != nil || id != versionThreeInstanceID {
		t.Fatalf("migration replaced identity: %q, %v", id, err)
	}
}

func historicalRows(t *testing.T, db *sql.DB) string {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	snapshot, err := loadSchemaSnapshot(context.Background(), tx)
	if err != nil {
		t.Fatal(err)
	}
	var result strings.Builder
	for _, key := range sortedObjectKeys(snapshot.Objects) {
		object := snapshot.Objects[key]
		if object.ObjectType != "table" {
			continue
		}
		if _, auth := authSchemaTables[object.Name]; auth {
			continue
		}
		var columns []string
		for _, column := range snapshot.Tables[object.Name].Columns {
			columns = append(columns, "quote("+column.Name+")")
		}
		rows, err := tx.Query("SELECT " + strings.Join(columns, " || ',' || ") + " FROM " + object.Name + " ORDER BY rowid")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&result, object.Name)
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&result, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return result.String()
}

func TestVersionThreeMigrationRollsBackAuthDDLAndMetadataOnFinalValidationFailure(t *testing.T) {
	db := newVersionThreeTestDatabase(t)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF;
		INSERT INTO albums (id, name) VALUES (1, 'Broken relationship');
		INSERT INTO album_artists (album_id, artist_id) VALUES (1, 99);
		PRAGMA foreign_keys = ON;`); err != nil {
		t.Fatal(err)
	}
	beforeSchema, beforeRows := readMigrationState(t, db), historicalRows(t, db)
	err := initializeSchema(context.Background(), db, identityEntropyFailure{})
	if err == nil || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("migration error = %v; want final validation failure", err)
	}
	assertVersionThreeUnmigrated(t, db)
	if after := readMigrationState(t, db); after != beforeSchema {
		t.Fatalf("rollback changed schema or identity: before=%+v after=%+v", beforeSchema, after)
	}
	if after := historicalRows(t, db); after != beforeRows {
		t.Fatal("rollback changed historical data")
	}
	if _, err := db.Exec("DELETE FROM album_artists WHERE artist_id = 99"); err != nil {
		t.Fatal(err)
	}
	if err := initializeSchema(context.Background(), db, identityEntropyFailure{}); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}
