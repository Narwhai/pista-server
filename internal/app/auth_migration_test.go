package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"web-music-player/internal/models"
)

const authMigrationInstanceID = "0123456789abcdef0123456789abcdef"

func createAuthMigrationVersionThreeDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	fixture, err := os.ReadFile(filepath.Join("..", "models", "testdata", "schema-v3.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := models.OpenDatabase(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close version-3 fixture database: %v", err)
		}
	})
	if _, err := db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestRuntimeBacksUpWALVersionThreeBeforeAuthMigration(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := createAuthMigrationVersionThreeDatabase(t, filepath.Join(config.DataDir, "music.db"))
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		PRAGMA journal_mode = WAL;
		PRAGMA wal_autocheckpoint = 0;
		INSERT INTO albums (id, name) VALUES (1, 'Committed pre-auth WAL album');
		INSERT INTO queues (id, kind, content_revision) VALUES (4, 'draft', 9);
		INSERT INTO queue_playback_state (queue_id, resume_position_ms) VALUES (4, 4200);
		UPDATE queue_app_state SET active_queue_id = 4 WHERE id = 1;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO songs (id, path, album_id, duration) VALUES (21, ?, 1, NULL)", filepath.Join(config.LibraryRoots[0], "missing.flac")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO queue_entries (id, queue_id, song_id, state, queue_position)
		VALUES (30, 4, 21, 'queued', 0), (31, 4, 21, 'queued', 1)`); err != nil {
		t.Fatal(err)
	}
	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdownRuntime(t, runtime) })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(filepath.Join(config.DataDir, "backups", "music-before-v3-*.db"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("version-3 backups = %v, %v", backups, err)
	}
	backup, err := models.OpenDatabase(context.Background(), backups[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := backup.Close(); err != nil {
			t.Errorf("close version-3 backup: %v", err)
		}
	})
	inspection, err := models.InspectDatabase(context.Background(), backup)
	if err != nil || inspection.Kind != models.DatabaseVersionThree || inspection.SchemaVersion != 3 || inspection.ApplicationID != models.ApplicationID {
		t.Fatalf("backup inspection = %+v, %v", inspection, err)
	}
	inspection, err = models.InspectDatabase(context.Background(), runtime.db)
	if err != nil || inspection.Kind != models.DatabaseCurrent || inspection.SchemaVersion != models.CurrentSchemaVersion {
		t.Fatalf("runtime inspection = %+v, %v", inspection, err)
	}
	for _, storedDB := range []*sql.DB{backup, runtime.db} {
		id, err := models.GetBackendInstanceID(context.Background(), storedDB)
		if err != nil || id != authMigrationInstanceID {
			t.Fatalf("auth migration replaced identity: %q, %v", id, err)
		}
		var name string
		if err := storedDB.QueryRow("SELECT name FROM albums WHERE id = 1").Scan(&name); err != nil || name != "Committed pre-auth WAL album" {
			t.Fatalf("WAL album = %q, %v", name, err)
		}
		var active, resume, revision, entries int
		if err := storedDB.QueryRow(`SELECT app.active_queue_id, p.resume_position_ms, q.content_revision,
			(SELECT COUNT(*) FROM queue_entries WHERE queue_id = q.id)
			FROM queues q JOIN queue_playback_state p ON p.queue_id = q.id
			JOIN queue_app_state app ON app.active_queue_id = q.id WHERE q.id = 4
		`).Scan(&active, &resume, &revision, &entries); err != nil {
			t.Fatal(err)
		}
		if active != 4 || resume != 4200 || revision != 9 || entries != 2 {
			t.Fatalf("queue changed: active=%d resume=%d revision=%d entries=%d", active, resume, revision, entries)
		}
	}
	var authRows int
	if err := runtime.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM auth_pairing_codes) + (SELECT COUNT(*) FROM auth_clients) +
		(SELECT COUNT(*) FROM auth_sessions) + (SELECT COUNT(*) FROM auth_access_tokens) +
		(SELECT COUNT(*) FROM auth_refresh_credentials)`).Scan(&authRows); err != nil || authRows != 0 {
		t.Fatalf("migration issued auth rows = %d, %v", authRows, err)
	}
	shutdownRuntime(t, runtime)
	restarted, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdownRuntime(t, restarted) })
	id, err := models.GetBackendInstanceID(context.Background(), restarted.db)
	if err != nil || id != authMigrationInstanceID {
		t.Fatalf("restart changed identity: %q, %v", id, err)
	}
	backups, err = filepath.Glob(filepath.Join(config.DataDir, "backups", "*.db"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("restart created more backups = %v, %v", backups, err)
	}
}

func TestVersionThreeStartupFailuresDoNotMigrateAuth(t *testing.T) {
	for _, failure := range []string{"path preflight", "backup directory", "unknown table", "missing identity"} {
		t.Run(failure, func(t *testing.T) {
			config := runtimeTestConfig(t)
			if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(config.DataDir, "music.db")
			db := createAuthMigrationVersionThreeDatabase(t, path)
			switch failure {
			case "path preflight":
				if _, err := db.Exec(`INSERT INTO albums (id, name) VALUES (1, 'Relative path');
					INSERT INTO songs (path, album_id) VALUES ('relative.flac', 1)`); err != nil {
					t.Fatal(err)
				}
			case "backup directory":
				if err := os.WriteFile(filepath.Join(config.DataDir, "backups"), []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "unknown table":
				if _, err := db.Exec("CREATE TABLE auth_clients (id TEXT)"); err != nil {
					t.Fatal(err)
				}
			case "missing identity":
				if _, err := db.Exec("DELETE FROM backend_instance"); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			started, err := Start(context.Background(), config, runtimeTestListener(t))
			if started != nil {
				shutdownRuntime(t, started)
				t.Fatalf("started runtime despite %s failure", failure)
			}
			if err == nil {
				t.Fatalf("no error for %s failure", failure)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("%s failure mutated version-3 database", failure)
			}
			if failure != "backup directory" {
				if _, err := os.Stat(filepath.Join(config.DataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("rejected preflight created backups: %v", err)
				}
			}
		})
	}
}
