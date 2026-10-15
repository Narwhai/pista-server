package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"web-music-player/internal/auth"
	"web-music-player/internal/httpsecurity"
	"web-music-player/internal/jobs"
	"web-music-player/internal/models"
)

func runtimeTestConfig(t *testing.T) Config {
	t.Helper()
	base := t.TempDir()
	libraryRoot := filepath.Join(base, "library")
	if err := os.Mkdir(libraryRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	return Config{
		HTTPDeployment: httpsecurity.Config{
			PublicBaseURL:  "https://music.example.test/",
			Transport:      "trusted-proxy",
			TrustedProxies: []string{"127.0.0.1"},
		},
		DataDir:                   filepath.Join(base, "data"),
		CacheDir:                  filepath.Join(base, "cache"),
		LibraryRoots:              []string{libraryRoot},
		AnalysisWorkers:           1,
		BackgroundTaskConcurrency: 1,
		DraftCleanupInterval:      time.Hour,
		HTTPShutdownTimeout:       time.Second,
		ReadHeaderTimeout:         time.Second,
		IdleTimeout:               time.Second,
		Logger:                    log.New(io.Discard, "", 0),
	}
}

func runtimeTestRequest(method, address string) (*http.Request, error) {
	request, err := http.NewRequest(method, address, nil)
	if err != nil {
		return nil, err
	}
	request.Host = "music.example.test"
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-For", "192.0.2.10")
	return request, nil
}

func runtimeTestGet(client *http.Client, address string) (*http.Response, error) {
	request, err := runtimeTestRequest(http.MethodGet, address)
	if err != nil {
		return nil, err
	}
	return client.Do(request)
}

func runtimeTestListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

type closeErrorListener struct {
	net.Listener
	closeError error
}

func (listener *closeErrorListener) Close() error {
	return errors.Join(listener.Listener.Close(), listener.closeError)
}

func createHistoricalDatabase(t *testing.T, databasePath string) *sql.DB {
	t.Helper()
	db, err := models.OpenDatabase(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadVersionTwoFixture(db); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		DROP TABLE queue_app_state;
		DROP TABLE queue_playback_state;
		DROP TABLE queue_entries;
		DROP TABLE queues;
		DROP TABLE scrobble_queue;
		ALTER TABLE songs DROP COLUMN play_count;
		PRAGMA application_id = 0;
		PRAGMA user_version = 0;
	`); err != nil {
		_ = db.Close()
		t.Fatalf("create historical fixture: %v", err)
	}
	inspection, err := models.InspectDatabase(context.Background(), db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("validate historical fixture: %v", err)
	}
	if inspection.Kind != models.DatabaseLegacyUnversioned {
		_ = db.Close()
		t.Fatalf("historical fixture kind = %q", inspection.Kind)
	}
	return db
}

func createPhaseOneDatabase(t *testing.T, databasePath string) *sql.DB {
	t.Helper()
	db, err := models.OpenDatabase(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadVersionTwoFixture(db); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA application_id = 0; PRAGMA user_version = 1"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	inspection, err := models.InspectDatabase(context.Background(), db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("validate Phase 1 fixture: %v", err)
	}
	if inspection.Kind != models.DatabasePhaseOneUnidentified {
		_ = db.Close()
		t.Fatalf("Phase 1 fixture kind = %q", inspection.Kind)
	}
	return db
}

func shutdownRuntime(t *testing.T, runtime *Runtime) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := runtime.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown runtime: %v", err)
	}
}

func TestRuntimeUsesExplicitPathsFromUnrelatedWorkingDirectory(t *testing.T) {
	config := runtimeTestConfig(t)
	unrelated := t.TempDir()
	t.Chdir(unrelated)

	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 2 * time.Second}
	response, err := runtimeAuthenticatedGet(t, runtime, client, "/api/songs")
	if err != nil {
		shutdownRuntime(t, runtime)
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		shutdownRuntime(t, runtime)
		t.Fatalf("read response: %v; close: %v", readErr, closeErr)
	}
	if response.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "null" {
		shutdownRuntime(t, runtime)
		t.Fatalf("songs response = %d %s", response.StatusCode, body)
	}
	if _, err := os.Stat(filepath.Join(config.DataDir, "music.db")); err != nil {
		shutdownRuntime(t, runtime)
		t.Fatalf("explicit database not created: %v", err)
	}
	for _, directory := range []string{
		filepath.Join(config.CacheDir, "artwork"),
		filepath.Join(config.DataDir, "playlist_covers"),
	} {
		info, err := os.Stat(directory)
		if err != nil || !info.IsDir() {
			shutdownRuntime(t, runtime)
			t.Fatalf("runtime storage directory %q: info=%v err=%v", directory, info, err)
		}
	}
	if _, err := os.Stat(filepath.Join(unrelated, "data", "music.db")); !os.IsNotExist(err) {
		shutdownRuntime(t, runtime)
		t.Fatalf("working-directory database unexpectedly exists: %v", err)
	}

	shutdownRuntime(t, runtime)
	shutdownRuntime(t, runtime)
	if err := runtime.db.Ping(); err == nil {
		t.Fatal("database remained open after shutdown")
	}
}

func TestRuntimeRestartsAgainstCurrentSchema(t *testing.T) {
	config := runtimeTestConfig(t)
	first, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	shutdownRuntime(t, first)
	second, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatalf("restart current schema: %v", err)
	}
	shutdownRuntime(t, second)
}

func TestRuntimeAdoptsPhaseOneDatabaseAndStampsIdentity(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	db := createPhaseOneDatabase(t, databasePath)
	if _, err := db.Exec("INSERT INTO settings (key, value) VALUES ('fixture', 'preserved')"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	var applicationID int
	var version int
	if err := runtime.db.QueryRow("PRAGMA application_id").Scan(&applicationID); err != nil {
		shutdownRuntime(t, runtime)
		t.Fatal(err)
	}
	if err := runtime.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		shutdownRuntime(t, runtime)
		t.Fatal(err)
	}
	if applicationID != models.ApplicationID || version != models.CurrentSchemaVersion {
		shutdownRuntime(t, runtime)
		t.Fatalf("database identity = 0x%08X/v%d", applicationID, version)
	}
	var value string
	if err := runtime.db.QueryRow("SELECT value FROM settings WHERE key = 'fixture'").Scan(&value); err != nil || value != "preserved" {
		shutdownRuntime(t, runtime)
		t.Fatalf("migrated setting = %q, err = %v", value, err)
	}
	backups, err := filepath.Glob(filepath.Join(config.DataDir, "backups", "music-before-v1-*.db"))
	if err != nil || len(backups) != 1 {
		shutdownRuntime(t, runtime)
		t.Fatalf("Phase 1 backups = %v, err = %v", backups, err)
	}
	shutdownRuntime(t, runtime)
}

func TestRuntimeStartupFailureClosesListenerAndReleasesSlot(t *testing.T) {
	config := runtimeTestConfig(t)
	badDataPath := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(badDataPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	config.DataDir = badDataPath
	listener := runtimeTestListener(t)
	if _, err := Start(context.Background(), config, listener); err == nil {
		t.Fatal("startup with a data file unexpectedly succeeded")
	}
	if _, err := listener.Accept(); err == nil {
		t.Fatal("failed startup did not close listener")
	}

	validConfig := runtimeTestConfig(t)
	runtime, err := Start(context.Background(), validConfig, runtimeTestListener(t))
	if err != nil {
		t.Fatalf("runtime slot was not released after failure: %v", err)
	}
	shutdownRuntime(t, runtime)
}

func TestRuntimeJoinsListenerCloseFailureIntoStartupError(t *testing.T) {
	config := runtimeTestConfig(t)
	config.DataDir = "relative"
	closeFailure := errors.New("listener close failure")
	listener := &closeErrorListener{Listener: runtimeTestListener(t), closeError: closeFailure}
	_, err := Start(context.Background(), config, listener)
	if err == nil || !errors.Is(err, closeFailure) || !strings.Contains(err.Error(), "data directory") {
		t.Fatalf("startup error = %v", err)
	}
}

func TestPartialStartupReleasesLeasesAndRemovesNewDatabaseFiles(t *testing.T) {
	config := runtimeTestConfig(t)
	blockingDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	previousDB := models.DB
	models.DB = blockingDB
	_, startErr := Start(context.Background(), config, runtimeTestListener(t))
	models.DB = previousDB
	if closeErr := blockingDB.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if startErr == nil || !strings.Contains(startErr.Error(), "default model database") {
		t.Fatalf("partial startup error = %v", startErr)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	for _, path := range []string{databasePath, databasePath + "-journal", databasePath + "-wal", databasePath + "-shm"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("startup artifact %q survived: %v", path, err)
		}
	}

	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatalf("leases were not released after partial startup: %v", err)
	}
	shutdownRuntime(t, runtime)
}

func TestRemoveDatabaseFilesReportsRemovalFailures(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "music.db")
	for _, path := range []string{databasePath, databasePath + "-wal"} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "keep"), []byte("synthetic"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := removeDatabaseFiles(databasePath)
	if err == nil || !strings.Contains(err.Error(), databasePath) || !strings.Contains(err.Error(), databasePath+"-wal") {
		t.Fatalf("database removal error = %v", err)
	}
}

func TestRuntimeDoesNotCreateDatabaseWhenOwnedStorageIsUnsafe(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(config.DataDir, "playlist_covers")); err != nil {
		t.Fatal(err)
	}
	listener := runtimeTestListener(t)
	if _, err := Start(context.Background(), config, listener); err == nil {
		t.Fatal("startup with symlink cover storage unexpectedly succeeded")
	}
	if _, err := os.Stat(filepath.Join(config.DataDir, "music.db")); !os.IsNotExist(err) {
		t.Fatalf("new database survived failed startup: %v", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unsafe cover target was touched: %v", entries)
	}
	if _, err := listener.Accept(); err == nil {
		t.Fatal("owned-storage startup failure did not close listener")
	}
}

func TestShutdownCallerTimeoutDoesNotCompleteCleanupOrHideLateErrors(t *testing.T) {
	config := runtimeTestConfig(t)
	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	if _, err := runtime.jobs.SubmitTask(jobs.KindNowPlaying, func(context.Context) error {
		close(started)
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-started

	shutdownContext, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	startedAt := time.Now()
	err = runtime.Shutdown(shutdownContext)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bounded shutdown error = %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 500*time.Millisecond {
		t.Fatalf("bounded shutdown took %v", elapsed)
	}
	if err := runtime.db.Ping(); err != nil {
		t.Fatalf("database closed beneath late job: %v", err)
	}

	const callers = 6
	results := make(chan error, callers)
	var callersStarted sync.WaitGroup
	callersStarted.Add(callers)
	for index := 0; index < callers; index++ {
		go func() {
			callersStarted.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			results <- runtime.Shutdown(ctx)
		}()
	}
	callersStarted.Wait()
	lateError := errors.New("late cleanup failure")
	runtime.addError(lateError)
	close(release)

	waitError := runtime.Wait()
	if !errors.Is(waitError, lateError) {
		t.Fatalf("Wait error = %v, want late cleanup error", waitError)
	}
	for index := 0; index < callers; index++ {
		if callerError := <-results; !errors.Is(callerError, lateError) {
			t.Fatalf("concurrent Shutdown error = %v, want late cleanup error", callerError)
		}
	}
	if err := runtime.db.Ping(); err == nil {
		t.Fatal("database remained open after actual cleanup completion")
	}
	repeatedContext, repeatedCancel := context.WithTimeout(context.Background(), time.Second)
	defer repeatedCancel()
	if repeatedErr := runtime.Shutdown(repeatedContext); !errors.Is(repeatedErr, lateError) {
		t.Fatalf("repeated shutdown error = %v", repeatedErr)
	}
}

func TestAcceptedHandlerFinishesBeforeSQLiteCloses(t *testing.T) {
	config := runtimeTestConfig(t)
	config.HTTPShutdownTimeout = 30 * time.Millisecond
	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	requestDatabaseError := make(chan error, 1)
	runtime.gate.next = http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		close(requestStarted)
		<-releaseRequest
		requestDatabaseError <- runtime.db.Ping()
		response.WriteHeader(http.StatusNoContent)
	})
	requestDone := make(chan error, 1)
	go func() {
		response, requestErr := runtimeTestGet(http.DefaultClient, "http://"+runtime.Addr().String()+"/blocking")
		if requestErr != nil {
			requestDone <- requestErr
			return
		}
		requestDone <- response.Body.Close()
	}()
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		close(releaseRequest)
		shutdownRuntime(t, runtime)
		t.Fatal("blocking request did not start")
	}

	shutdownContext, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	shutdownErr := runtime.Shutdown(shutdownContext)
	cancel()
	if !errors.Is(shutdownErr, context.DeadlineExceeded) {
		close(releaseRequest)
		t.Fatalf("shutdown error = %v", shutdownErr)
	}
	if err := runtime.db.Ping(); err != nil {
		close(releaseRequest)
		t.Fatalf("database closed while accepted handler was active: %v", err)
	}
	close(releaseRequest)
	if err := <-requestDatabaseError; err != nil {
		t.Fatalf("handler observed closed database: %v", err)
	}
	if waitErr := runtime.Wait(); waitErr == nil || !strings.Contains(waitErr.Error(), "graceful HTTP shutdown") {
		t.Fatalf("final shutdown error = %v", waitErr)
	}
	if err := runtime.db.Ping(); err == nil {
		t.Fatal("database remained open after accepted handler exited")
	}
	select {
	case <-requestDone:
	case <-time.After(time.Second):
		t.Fatal("HTTP client did not finish after forced close")
	}
}

func TestRuntimePropagatesListenerFailureAndCleansUp(t *testing.T) {
	config := runtimeTestConfig(t)
	listener := runtimeTestListener(t)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	runtime, err := Start(context.Background(), config, listener)
	if err != nil {
		t.Fatal(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- runtime.Wait() }()
	select {
	case err := <-wait:
		if err == nil || !strings.Contains(err.Error(), "serve HTTP") {
			t.Fatalf("listener failure = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not report listener failure")
	}
	if err := runtime.db.Ping(); err == nil {
		t.Fatal("database remained open after listener failure")
	}
}

func TestRuntimeRejectsSecondInstanceBeforeCreatingStorage(t *testing.T) {
	firstConfig := runtimeTestConfig(t)
	first, err := Start(context.Background(), firstConfig, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}

	secondConfig := runtimeTestConfig(t)
	secondListener := runtimeTestListener(t)
	if _, err := Start(context.Background(), secondConfig, secondListener); err == nil || !strings.Contains(err.Error(), "already active") {
		shutdownRuntime(t, first)
		t.Fatalf("second runtime error = %v", err)
	}
	if _, err := os.Stat(secondConfig.DataDir); !os.IsNotExist(err) {
		shutdownRuntime(t, first)
		t.Fatalf("second runtime touched data directory: %v", err)
	}
	shutdownRuntime(t, first)

	second, err := Start(context.Background(), secondConfig, runtimeTestListener(t))
	if err != nil {
		t.Fatalf("second runtime could not start after shutdown: %v", err)
	}
	shutdownRuntime(t, second)
}

func TestRuntimeRejectsLookalikeLegacySchemaWithoutConstraints(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	db, err := sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE albums (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			year INTEGER,
			genre TEXT,
			created_at DATETIME
		);
		CREATE TABLE songs (
			id INTEGER PRIMARY KEY,
			path TEXT NOT NULL,
			title TEXT,
			album_id INTEGER NOT NULL,
			track_number INTEGER,
			duration INTEGER,
			created_at DATETIME
		);
	`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = Start(context.Background(), config, runtimeTestListener(t))
	if err == nil || !strings.Contains(err.Error(), "unrecognized unstamped database") {
		t.Fatalf("lookalike schema error = %v", err)
	}
	db, err = sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var artistsTable int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='artists'").Scan(&artistsTable); err != nil {
		t.Fatal(err)
	}
	if artistsTable != 0 {
		t.Fatal("lookalike schema was silently migrated")
	}
}

func TestRuntimeRejectsIncompleteCurrentSchemaWithoutRepairingIt(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	db, err := sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE albums (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			year INTEGER,
			genre TEXT,
			created_at DATETIME
		);
		CREATE TABLE songs (
			id INTEGER PRIMARY KEY,
			path TEXT UNIQUE NOT NULL,
			title TEXT,
			album_id INTEGER NOT NULL,
			track_number INTEGER,
			duration INTEGER,
			created_at DATETIME,
			FOREIGN KEY (album_id) REFERENCES albums(id)
		);
		PRAGMA user_version = 1;
	`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = Start(context.Background(), config, runtimeTestListener(t))
	if err == nil || !strings.Contains(err.Error(), "invalid Phase 1 version-1 database") {
		t.Fatalf("incomplete schema error = %v", err)
	}
	db, err = sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var artistsTable int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='artists'").Scan(&artistsTable); err != nil {
		t.Fatal(err)
	}
	if artistsTable != 0 {
		t.Fatal("incomplete current schema was silently repaired")
	}
}

func TestRuntimeRejectsUnknownSQLiteDatabaseWithoutMutatingIt(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	db, err := sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE unrelated (value TEXT); INSERT INTO unrelated(value) VALUES ('preserve me')"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = Start(context.Background(), config, runtimeTestListener(t))
	if err == nil || !strings.Contains(err.Error(), "unrecognized unstamped database") {
		t.Fatalf("unknown database error = %v", err)
	}
	db, err = sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err := db.QueryRow("SELECT value FROM unrelated").Scan(&value); err != nil || value != "preserve me" {
		t.Fatalf("unrelated data = %q, err = %v", value, err)
	}
	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journalMode, "delete") {
		t.Fatalf("unknown database journal mode was mutated to %q", journalMode)
	}
	var songsTable int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='songs'").Scan(&songsTable); err != nil {
		t.Fatal(err)
	}
	if songsTable != 0 {
		t.Fatal("unknown database was mutated with application schema")
	}
	backups, err := filepath.Glob(filepath.Join(config.DataDir, "backups", "*.db"))
	if err != nil || len(backups) != 0 {
		t.Fatalf("backups = %v, err = %v", backups, err)
	}
}

func TestRuntimeRejectsSQLiteLookalikeObjectsBeforeMigration(t *testing.T) {
	fixtures := []struct {
		name   string
		create func(*testing.T, string) *sql.DB
	}{
		{name: "unversioned", create: createHistoricalDatabase},
		{name: "version-one", create: createPhaseOneDatabase},
		{name: "version-two", create: createVersionTwoDatabase},
	}
	objects := []struct {
		kind string
		ddl  string
	}{
		{kind: "table", ddl: "CREATE TABLE sqlitex_unrelated (value TEXT)"},
		{kind: "view", ddl: "CREATE VIEW sqlitex_unrelated AS SELECT * FROM songs"},
		{kind: "index", ddl: "CREATE INDEX sqlitex_unrelated ON songs(title)"},
		{
			kind: "trigger",
			ddl: `CREATE TRIGGER sqlitex_reject_settings BEFORE INSERT ON settings
				BEGIN SELECT RAISE(ABORT, 'unexpected trigger'); END`,
		},
	}
	for _, fixture := range fixtures {
		for _, object := range objects {
			t.Run(fixture.name+"/"+object.kind, func(t *testing.T) {
				config := runtimeTestConfig(t)
				if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
					t.Fatal(err)
				}
				databasePath := filepath.Join(config.DataDir, "music.db")
				db := fixture.create(t, databasePath)
				t.Cleanup(func() {
					if err := db.Close(); err != nil {
						t.Errorf("close lookalike-object fixture: %v", err)
					}
				})
				if _, err := db.Exec(object.ddl); err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(databasePath)
				if err != nil {
					t.Fatal(err)
				}

				runtime, err := Start(context.Background(), config, runtimeTestListener(t))
				if err == nil {
					shutdownRuntime(t, runtime)
					t.Fatalf("accepted unknown schema %s", object.kind)
				}
				if !strings.Contains(err.Error(), "unknown schema "+object.kind) {
					t.Fatalf("startup error = %v", err)
				}
				after, err := os.ReadFile(databasePath)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before, after) {
					t.Fatal("rejected database was modified")
				}
				if _, err := os.Stat(filepath.Join(config.DataDir, "backups")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("backup directory was touched before rejection: %v", err)
				}
			})
		}
	}
}

func TestRuntimeMigratesColumnsBeforeIndexesAndCreatesSQLiteBackup(t *testing.T) {
	config := runtimeTestConfig(t)
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	db := createHistoricalDatabase(t, databasePath)
	var err error
	_, err = db.Exec(`
		PRAGMA journal_mode = WAL;
		PRAGMA wal_autocheckpoint = 0;
		INSERT INTO albums (name, year) VALUES ('WAL album', 2026);
	`)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	var sourceJournalMode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&sourceJournalMode); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if !strings.EqualFold(sourceJournalMode, "wal") {
		db.Close()
		t.Fatalf("source journal mode = %q", sourceJournalMode)
	}
	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		shutdownRuntime(t, runtime)
		t.Fatal(err)
	}
	for _, column := range []string{"bpm", "bpm_source", "play_count"} {
		var count int
		if err := runtime.db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('songs') WHERE name = ?", column).Scan(&count); err != nil || count != 1 {
			shutdownRuntime(t, runtime)
			t.Fatalf("column %s count = %d, err = %v", column, count, err)
		}
	}
	var indexCount int
	if err := runtime.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_song_bpm'").Scan(&indexCount); err != nil || indexCount != 1 {
		shutdownRuntime(t, runtime)
		t.Fatalf("BPM index count = %d, err = %v", indexCount, err)
	}
	backups, err := filepath.Glob(filepath.Join(config.DataDir, "backups", "music-before-v0-*.db"))
	if err != nil || len(backups) != 1 {
		shutdownRuntime(t, runtime)
		t.Fatalf("migration backups = %v, err = %v", backups, err)
	}
	backup, err := sql.Open("sqlite3", backups[0])
	if err != nil {
		shutdownRuntime(t, runtime)
		t.Fatal(err)
	}
	var albums int
	queryErr := backup.QueryRow("SELECT COUNT(*) FROM albums").Scan(&albums)
	closeBackupErr := backup.Close()
	if queryErr != nil || closeBackupErr != nil {
		shutdownRuntime(t, runtime)
		t.Fatalf("read SQLite backup: %v; close: %v", queryErr, closeBackupErr)
	}
	if albums != 1 {
		shutdownRuntime(t, runtime)
		t.Fatalf("backup album count = %d, want 1", albums)
	}
	shutdownRuntime(t, runtime)
}

func TestRuntimeRejectsPlaylistCoverAliasesBeforeMigration(t *testing.T) {
	config := runtimeTestConfig(t)
	legacyRoot := t.TempDir()
	coverDirectory := filepath.Join(legacyRoot, "covers")
	if err := os.Mkdir(coverDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	coverPath := filepath.Join(coverDirectory, "cover.png")
	if err := os.WriteFile(coverPath, []byte("synthetic cover"), 0o600); err != nil {
		t.Fatal(err)
	}
	aliasPath := filepath.Join(coverDirectory, "alias.png")
	if err := os.Symlink(coverPath, aliasPath); err != nil {
		t.Fatal(err)
	}
	config.LegacyPathRoot = legacyRoot
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	db := createHistoricalDatabase(t, databasePath)
	for index, storedPath := range []string{filepath.Join("covers", "cover.png"), filepath.Join("covers", "alias.png")} {
		result, err := db.Exec("INSERT INTO playlists (name) VALUES (?)", fmt.Sprintf("Playlist %d", index+1))
		if err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		playlistID, err := result.LastInsertId()
		if err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO playlist_covers (playlist_id, path) VALUES (?, ?)", playlistID, storedPath); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, err := Start(context.Background(), config, runtimeTestListener(t))
	if err == nil || !strings.Contains(err.Error(), "cover paths resolve to the same file") {
		t.Fatalf("playlist cover collision error = %v", err)
	}
	unmodified, err := sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := unmodified.Close(); closeErr != nil {
			t.Errorf("close playlist cover fixture database: %v", closeErr)
		}
	}()
	var applicationID int
	var version int
	if err := unmodified.QueryRow("PRAGMA application_id").Scan(&applicationID); err != nil {
		t.Fatal(err)
	}
	if err := unmodified.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if applicationID != 0 || version != 0 {
		t.Fatalf("failed cover preflight mutated identity: application_id=%d version=%d", applicationID, version)
	}
	backups, err := filepath.Glob(filepath.Join(config.DataDir, "backups", "*.db"))
	if err != nil || len(backups) != 0 {
		t.Fatalf("failed cover preflight backups = %v, err = %v", backups, err)
	}
}

func TestRuntimeResolvesLegacyRelativeMediaPath(t *testing.T) {
	config := runtimeTestConfig(t)
	legacyRoot := t.TempDir()
	libraryRoot := filepath.Join(legacyRoot, "music")
	if err := os.Mkdir(libraryRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	mediaPath := filepath.Join(libraryRoot, "legacy.mp3")
	content := []byte("synthetic media")
	if err := os.WriteFile(mediaPath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	config.LibraryRoots = []string{libraryRoot}
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(config.DataDir, "music.db")
	db := createHistoricalDatabase(t, databasePath)
	result, err := db.Exec("INSERT INTO albums (name) VALUES ('Legacy')")
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	albumID, err := result.LastInsertId()
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	result, err = db.Exec("INSERT INTO songs (path, title, album_id) VALUES (?, 'Legacy song', ?)", filepath.Join("music", "legacy.mp3"), albumID)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	songID, err := result.LastInsertId()
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	withoutLegacyListener := runtimeTestListener(t)
	if _, err := Start(context.Background(), config, withoutLegacyListener); err == nil || !strings.Contains(err.Error(), "legacy path root") {
		t.Fatalf("relative path without legacy root error = %v", err)
	}
	unmodified, err := sql.Open("sqlite3", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	var applicationID int
	var version int
	var queueTables int
	var journalMode string
	if err := unmodified.QueryRow("PRAGMA application_id").Scan(&applicationID); err != nil {
		_ = unmodified.Close()
		t.Fatal(err)
	}
	if err := unmodified.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		_ = unmodified.Close()
		t.Fatal(err)
	}
	if err := unmodified.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		_ = unmodified.Close()
		t.Fatal(err)
	}
	if err := unmodified.QueryRow("SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'queues'").Scan(&queueTables); err != nil {
		_ = unmodified.Close()
		t.Fatal(err)
	}
	if err := unmodified.Close(); err != nil {
		t.Fatal(err)
	}
	if applicationID != 0 || version != 0 || queueTables != 0 || !strings.EqualFold(journalMode, "delete") {
		t.Fatalf("failed preflight mutated database: application_id=%d version=%d queues=%d journal=%q", applicationID, version, queueTables, journalMode)
	}
	backups, err := filepath.Glob(filepath.Join(config.DataDir, "backups", "*.db"))
	if err != nil || len(backups) != 0 {
		t.Fatalf("failed preflight backups = %v, err = %v", backups, err)
	}

	config.LegacyPathRoot = legacyRoot
	t.Chdir(t.TempDir())
	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := runtimeAuthenticatedGet(t, runtime, client, "/api/stream/"+fmtInt(songID))
	if err != nil {
		shutdownRuntime(t, runtime)
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil || response.StatusCode != http.StatusOK || string(body) != string(content) {
		shutdownRuntime(t, runtime)
		t.Fatalf("legacy stream = %d %q, read=%v close=%v", response.StatusCode, body, readErr, closeErr)
	}
	shutdownRuntime(t, runtime)
}

func TestRuntimePreservesMissingStoredPaths(t *testing.T) {
	config := runtimeTestConfig(t)
	config.LegacyPathRoot = config.LibraryRoots[0]
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := createHistoricalDatabase(t, filepath.Join(config.DataDir, "music.db"))
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close missing-path fixture: %v", err)
		}
	})
	const songPath = "missing.mp3"
	coverPath := filepath.Join("covers", "missing.png")
	if _, err := db.Exec(`
		INSERT INTO albums (id, name) VALUES (1, 'Unavailable media');
		INSERT INTO playlists (id, name) VALUES (1, 'Unavailable cover');
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO songs (path, album_id) VALUES (?, 1)", songPath); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO playlist_covers (playlist_id, path) VALUES (1, ?)", coverPath); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, storedPath := range []string{songPath, coverPath} {
		if _, err := os.Stat(filepath.Join(config.LegacyPathRoot, storedPath)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("fixture path %q must be missing: %v", storedPath, err)
		}
	}

	runtime, err := Start(context.Background(), config, runtimeTestListener(t))
	if err != nil {
		t.Fatalf("missing media must not prevent startup: %v", err)
	}
	t.Cleanup(func() { shutdownRuntime(t, runtime) })
	inspection, err := models.InspectDatabase(context.Background(), runtime.db)
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Kind != models.DatabaseCurrent {
		t.Fatalf("missing-path fixture was not migrated: %+v", inspection)
	}
	var storedSong string
	if err := runtime.db.QueryRow("SELECT path FROM songs").Scan(&storedSong); err != nil {
		t.Fatal(err)
	}
	var storedCover string
	if err := runtime.db.QueryRow("SELECT path FROM playlist_covers").Scan(&storedCover); err != nil {
		t.Fatal(err)
	}
	if storedSong != songPath || storedCover != coverPath {
		t.Fatalf("missing paths were rewritten: song=%q cover=%q", storedSong, storedCover)
	}
}

func fmtInt(value int64) string {
	return fmt.Sprintf("%d", value)
}

func TestRuntimeRejectsUnsafeDeploymentBeforeCreatingStorage(t *testing.T) {
	for _, failure := range []string{"missing", "transport", "public URL", "proxy", "wildcard listener"} {
		t.Run(failure, func(t *testing.T) {
			config := runtimeTestConfig(t)
			var listener net.Listener
			if failure == "wildcard listener" {
				var err error
				listener, err = net.Listen("tcp4", "0.0.0.0:0")
				if err != nil {
					t.Fatal(err)
				}
			} else {
				listener = runtimeTestListener(t)
				switch failure {
				case "missing":
					config.HTTPDeployment = httpsecurity.Config{}
				case "transport":
					config.HTTPDeployment.Transport = "http"
				case "public URL":
					config.HTTPDeployment.PublicBaseURL = "https://music.example.test/../"
				case "proxy":
					config.HTTPDeployment.TrustedProxies = []string{"192.0.2.1"}
				}
			}
			started, err := Start(context.Background(), config, listener)
			if started != nil {
				shutdownRuntime(t, started)
				t.Fatal("runtime accepted an unsafe deployment")
			}
			if err == nil {
				t.Fatal("unsafe deployment had no error")
			}
			if _, err := listener.Accept(); err == nil {
				t.Fatal("failed startup did not close listener")
			}
			for _, directory := range []string{config.DataDir, config.CacheDir} {
				if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unsafe deployment touched mutable storage: %v", err)
				}
			}
		})
	}
}

// Existing runtime/path tests send real persisted playback credentials. They
// never disable production authentication or access a development backend.
func runtimeAuthenticatedGet(t *testing.T, runtime *Runtime, client *http.Client, path string) (*http.Response, error) {
	t.Helper()
	store, err := auth.NewStore(context.Background(), runtime.db, time.Now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	code, err := store.IssueCode(context.Background(), auth.Playback)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := store.Redeem(context.Background(), store.InstanceID(), code.Code, "Runtime regression client")
	if err != nil {
		t.Fatal(err)
	}
	request, err := runtimeTestRequest(http.MethodGet, "http://"+runtime.Addr().String()+path)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+credentials.AccessToken)
	return client.Do(request)
}
