package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"web-music-player/internal/api"
	"web-music-player/internal/models"
)

func loadVersionTwoFixture(db *sql.DB) error {
	fixture, err := os.ReadFile(filepath.Join("..", "models", "testdata", "schema-v2.sql"))
	if err != nil {
		return fmt.Errorf("read version-2 fixture: %w", err)
	}
	if _, err := db.Exec(string(fixture)); err != nil {
		return fmt.Errorf("load version-2 fixture: %w", err)
	}
	return nil
}

func createVersionTwoDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := models.OpenDatabase(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close version-2 fixture database: %v", err)
		}
	})
	if err := loadVersionTwoFixture(db); err != nil {
		t.Fatal(err)
	}
	return db
}

func getRuntimeServerInfo(t *testing.T, runtime *Runtime) api.ServerInfo {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := runtimeTestGet(client, "http://"+runtime.listener.Addr().String()+"/api/server-info")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close runtime server-info response: %v", err)
		}
	}()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("server-info status = %d", response.StatusCode)
	}
	var info api.ServerInfo
	if err := json.NewDecoder(response.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if len(info.InstanceID) != 32 {
		t.Fatalf("invalid runtime instance identity = %q", info.InstanceID)
	}
	return info
}

func TestRuntimeBackendIdentitySurvivesPortAndCacheChanges(t *testing.T) {
	config := runtimeTestConfig(t)
	first, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdownRuntime(t, first) })
	firstInfo := getRuntimeServerInfo(t, first)
	// Reserve a different live port before stopping the first listener.
	secondListener := runtimeTestListener(t)
	t.Cleanup(func() {
		if err := secondListener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close reserved listener: %v", err)
		}
	})
	shutdownRuntime(t, first)
	config.CacheDir = filepath.Join(t.TempDir(), "different-cache")
	second, err := Start(context.Background(), config, secondListener)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdownRuntime(t, second) })
	secondInfo := getRuntimeServerInfo(t, second)
	if secondInfo.InstanceID != firstInfo.InstanceID {
		t.Fatalf("port/cache change replaced identity: %q != %q", secondInfo.InstanceID, firstInfo.InstanceID)
	}
	if _, err := os.Stat(filepath.Join(config.DataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("current-schema restart created backups: %v", err)
	}
}

func TestRuntimeBacksUpWALVersionTwoBeforeIdentityMigration(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := createVersionTwoDatabase(t, filepath.Join(config.DataDir, "music.db"))
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		PRAGMA journal_mode = WAL;
		PRAGMA wal_autocheckpoint = 0;
		INSERT INTO albums (id, name) VALUES (1, 'Committed WAL album');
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
	info := getRuntimeServerInfo(t, runtime)
	backups, err := filepath.Glob(filepath.Join(config.DataDir, "backups", "music-before-v2-*.db"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("version-2 backups = %v, %v", backups, err)
	}
	backup, err := models.OpenDatabase(context.Background(), backups[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := backup.Close(); err != nil {
			t.Errorf("close version-2 backup: %v", err)
		}
	})
	inspection, err := models.InspectDatabase(context.Background(), backup)
	if err != nil || inspection.Kind != models.DatabaseVersionTwo || inspection.SchemaVersion != 2 || inspection.ApplicationID != models.ApplicationID {
		t.Fatalf("backup inspection = %+v, %v", inspection, err)
	}
	if _, err := models.GetBackendInstanceID(context.Background(), backup); err == nil {
		t.Fatal("pre-migration backup contains a Phase 2 identity")
	}
	for _, storedDB := range []*sql.DB{backup, runtime.db} {
		var name string
		if err := storedDB.QueryRow("SELECT name FROM albums WHERE id = 1").Scan(&name); err != nil || name != "Committed WAL album" {
			t.Fatalf("committed WAL album = %q, %v", name, err)
		}
		var active, resume, revision, entries int
		if err := storedDB.QueryRow(`
			SELECT app.active_queue_id, p.resume_position_ms, q.content_revision,
				(SELECT COUNT(*) FROM queue_entries WHERE queue_id = q.id)
			FROM queues q JOIN queue_playback_state p ON p.queue_id = q.id
			JOIN queue_app_state app ON app.active_queue_id = q.id WHERE q.id = 4
		`).Scan(&active, &resume, &revision, &entries); err != nil {
			t.Fatal(err)
		}
		if active != 4 || resume != 4200 || revision != 9 || entries != 2 {
			t.Fatalf("queue not preserved: active=%d resume=%d revision=%d entries=%d", active, resume, revision, entries)
		}
	}
	shutdownRuntime(t, runtime)
	restarted, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdownRuntime(t, restarted) })
	if restored := getRuntimeServerInfo(t, restarted); restored.InstanceID != info.InstanceID {
		t.Fatalf("migration identity changed across restart: %q != %q", restored.InstanceID, info.InstanceID)
	}
	backups, err = filepath.Glob(filepath.Join(config.DataDir, "backups", "*.db"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("restart created additional backups: %v, %v", backups, err)
	}
}

func TestRuntimeRejectsMissingCurrentIdentityWithoutMutation(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.DataDir, "music.db")
	db, err := models.OpenDatabase(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close malformed identity database: %v", err)
		}
	})
	if err := models.InitializeSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM backend_instance"); err != nil {
		t.Fatal(err)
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
		t.Fatal("started runtime with a missing backend identity")
	}
	if err == nil || !strings.Contains(err.Error(), "backend instance identity") {
		t.Fatalf("missing identity error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("startup repaired or mutated a missing current identity")
	}
	if _, err := os.Stat(filepath.Join(config.DataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid current identity created a backup directory: %v", err)
	}
}

func TestVersionTwoStartupFailuresDoNotMigrateIdentity(t *testing.T) {
	for _, failure := range []string{"path preflight", "backup directory"} {
		t.Run(failure, func(t *testing.T) {
			config := runtimeTestConfig(t)
			if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(config.DataDir, "music.db")
			db := createVersionTwoDatabase(t, path)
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
				t.Fatalf("%s failure mutated the historical database", failure)
			}
		})
	}
}
