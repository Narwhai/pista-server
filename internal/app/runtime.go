package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/api"
	"web-music-player/internal/artwork"
	"web-music-player/internal/httpsecurity"
	"web-music-player/internal/jobs"
	"web-music-player/internal/lastfm"
	"web-music-player/internal/library"
	"web-music-player/internal/models"
	"web-music-player/internal/scanner"
)

var runtimeSlot = struct {
	sync.Mutex
	active bool
}{}

func acquireRuntimeSlot() (func(), error) {
	runtimeSlot.Lock()
	defer runtimeSlot.Unlock()
	if runtimeSlot.active {
		return nil, errors.New("a backend runtime is already active in this process")
	}
	runtimeSlot.active = true
	var once sync.Once
	return func() {
		once.Do(func() {
			runtimeSlot.Lock()
			runtimeSlot.active = false
			runtimeSlot.Unlock()
		})
	}, nil
}

// Runtime owns the database, API, HTTP server, and every background lifetime.
type Runtime struct {
	config       Config
	db           *sql.DB
	listener     net.Listener
	server       *http.Server
	gate         *requestGate
	jobs         *jobs.Manager
	lastfmWorker *lastfm.Worker
	releaseDB    func()
	releaseSlot  func()

	ctx    context.Context
	cancel context.CancelFunc

	workers   sync.WaitGroup
	serveDone chan struct{}

	shutdownOnce sync.Once
	cleanupDone  chan struct{}
	errorMu      sync.Mutex
	finalError   error
}

// Start validates configuration and starts serving on an already-bound
// listener. Taking a listener rather than an address guarantees bind failures
// occur before the database is opened or migrated.
func Start(parent context.Context, config Config, listener net.Listener) (started *Runtime, returnErr error) {
	if listener == nil {
		return nil, errors.New("runtime listener is required")
	}
	startupFailed := true
	defer func() {
		if startupFailed {
			if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				returnErr = errors.Join(returnErr, fmt.Errorf("close listener after startup failure: %w", err))
			}
		}
	}()
	if parent == nil {
		return nil, errors.New("runtime parent context is required")
	}
	if err := parent.Err(); err != nil {
		return nil, fmt.Errorf("runtime parent context: %w", err)
	}
	if err := config.validate(); err != nil {
		return nil, err
	}
	policy, err := httpsecurity.New(config.HTTPDeployment)
	if err != nil {
		return nil, err
	}
	if err := policy.ValidateListener(listener.Addr()); err != nil {
		return nil, err
	}
	releaseSlot, err := acquireRuntimeSlot()
	if err != nil {
		return nil, err
	}
	releaseSlotOnFailure := true
	defer func() {
		if releaseSlotOnFailure {
			releaseSlot()
		}
	}()

	prepared, resolver, err := prepareFilesystem(config)
	if err != nil {
		return nil, err
	}
	config = prepared
	databasePath := filepath.Join(config.DataDir, "music.db")
	databaseExisted := true
	if databaseInfo, err := os.Lstat(databasePath); errors.Is(err, os.ErrNotExist) {
		databaseExisted = false
		for _, sidecar := range []string{databasePath + "-journal", databasePath + "-wal", databasePath + "-shm"} {
			if _, sidecarErr := os.Lstat(sidecar); sidecarErr == nil {
				return nil, fmt.Errorf("database file is missing but SQLite sidecar exists: %s", sidecar)
			} else if !errors.Is(sidecarErr, os.ErrNotExist) {
				return nil, fmt.Errorf("inspect SQLite sidecar %s: %w", sidecar, sidecarErr)
			}
		}
	} else if err != nil {
		return nil, fmt.Errorf("inspect database path: %w", err)
	} else if databaseInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("database path must not be a symbolic link: %s", databasePath)
	} else if !databaseInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("database path is not a regular file: %s", databasePath)
	}
	db, err := models.OpenDatabase(parent, databasePath)
	if err != nil {
		if !databaseExisted {
			return nil, errors.Join(err, removeDatabaseFiles(databasePath))
		}
		return nil, err
	}
	closeDB := true
	defer func() {
		if closeDB {
			if err := db.Close(); err != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("close database after startup failure: %w", err))
			}
			if !databaseExisted {
				returnErr = errors.Join(returnErr, removeDatabaseFiles(databasePath))
			}
		}
	}()

	inspection, err := models.InspectDatabase(parent, db)
	if err != nil {
		return nil, err
	}
	if databaseExisted && inspection.Kind == models.DatabaseEmpty {
		return nil, errors.New("existing database file is empty and cannot be adopted implicitly")
	}
	if inspection.Kind != models.DatabaseEmpty {
		if err := validateStoredPaths(parent, db, resolver, config); err != nil {
			return nil, err
		}
	}
	if inspection.NeedsMigration() {
		if err := backupBeforeMigration(parent, db, config.DataDir, inspection.SchemaVersion); err != nil {
			return nil, err
		}
	}
	if err := models.InitializeSchema(parent, db); err != nil {
		return nil, err
	}
	if err := models.ConfigureRuntimeDatabase(parent, db); err != nil {
		return nil, err
	}

	releaseDB, err := models.AcquireRuntimeDatabase(db)
	if err != nil {
		return nil, err
	}
	releaseOnFailure := true
	defer func() {
		if releaseOnFailure {
			releaseDB()
		}
	}()

	if _, err := models.CleanupExpiredDraftQueuesAtContext(parent, db, time.Now().UTC()); err != nil {
		return nil, fmt.Errorf("initial draft queue cleanup: %w", err)
	}

	artworkCache, err := artwork.NewCache(filepath.Join(config.CacheDir, "artwork"))
	if err != nil {
		return nil, err
	}
	runtimeContext, cancel := context.WithCancel(parent)
	manager, err := jobs.New(runtimeContext, jobs.Config{
		Scan: func(ctx context.Context, options scanner.ScanOptions, report scanner.ProgressReporter) error {
			return scanner.ScanWithOptionsContext(ctx, resolver, options, report)
		},
		Analyze: func(ctx context.Context, progress *analyzer.AnalysisProgress) error {
			if !analyzer.IsAubioAvailable() {
				return nil
			}
			return analyzer.AnalyzeBatchContext(ctx, db, resolver, config.AnalysisWorkers, progress)
		},
		TaskConcurrency: config.BackgroundTaskConcurrency,
		Logger:          config.Logger,
	})
	if err != nil {
		cancel()
		return nil, err
	}
	cleanupManager := true
	defer func() {
		if cleanupManager {
			cancel()
			if err := manager.Shutdown(context.Background()); err != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("stop jobs after startup failure: %w", err))
			}
		}
	}()
	lastfmWorker, err := lastfm.NewWorker(db)
	if err != nil {
		return nil, err
	}

	apiServer, err := api.NewServer(api.Services{
		HTTPPolicy:     policy,
		DB:             db,
		Paths:          resolver,
		Artwork:        artworkCache,
		PlaylistCovers: filepath.Join(config.DataDir, "playlist_covers"),
		LegacyPathRoot: config.LegacyPathRoot,
		Jobs:           manager,
		Logger:         config.Logger,
		AubioAvailable: analyzer.IsAubioAvailable,
		DetectSongBPM:  analyzer.DetectBPMWithAubioContext,
	})
	if err != nil {
		return nil, err
	}
	router, err := api.NewRouter(apiServer)
	if err != nil {
		return nil, err
	}
	gate := newRequestGate(router)
	httpServer := &http.Server{
		Handler:           gate,
		ReadHeaderTimeout: config.ReadHeaderTimeout,
		IdleTimeout:       config.IdleTimeout,
	}

	runtime := &Runtime{
		config:       config,
		db:           db,
		listener:     listener,
		server:       httpServer,
		gate:         gate,
		jobs:         manager,
		lastfmWorker: lastfmWorker,
		releaseDB:    releaseDB,
		releaseSlot:  releaseSlot,
		ctx:          runtimeContext,
		cancel:       cancel,
		serveDone:    make(chan struct{}),
		cleanupDone:  make(chan struct{}),
	}

	runtime.startWorkers()
	go runtime.serve()
	go func() {
		<-runtimeContext.Done()
		runtime.beginShutdown()
	}()

	startupFailed = false
	closeDB = false
	releaseOnFailure = false
	releaseSlotOnFailure = false
	cleanupManager = false
	return runtime, nil
}

// Handler exposes the same guarded HTTP handler used by the owned server.
func (r *Runtime) Handler() http.Handler { return r.gate }

func (r *Runtime) Addr() net.Addr { return r.listener.Addr() }

func (r *Runtime) DatabasePath() string { return filepath.Join(r.config.DataDir, "music.db") }

func (r *Runtime) startWorkers() {
	r.workers.Add(2)
	go func() {
		defer r.workers.Done()
		if err := r.lastfmWorker.Run(r.ctx); err != nil && r.ctx.Err() == nil {
			r.addError(fmt.Errorf("Last.fm worker: %w", err))
		}
	}()
	go func() {
		defer r.workers.Done()
		err := models.RunDraftQueueCleanup(r.ctx, r.db, r.config.DraftCleanupInterval, func(err error) {
			r.config.Logger.Printf("draft queue cleanup failed: %v", err)
		})
		if err != nil && r.ctx.Err() == nil {
			r.addError(fmt.Errorf("draft queue cleanup worker: %w", err))
		}
	}()
}

func (r *Runtime) serve() {
	err := r.server.Serve(r.listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		r.addError(fmt.Errorf("serve HTTP: %w", err))
		r.beginShutdown()
	}
	close(r.serveDone)
}

func (r *Runtime) beginShutdown() {
	r.shutdownOnce.Do(func() {
		go r.runShutdown()
	})
}

func (r *Runtime) runShutdown() {
	// Stop admission before cancellation so no request or job can enter after
	// the owned work set has been fixed.
	r.gate.stopAccepting()
	r.jobs.StopAccepting()
	r.cancel()

	if err := r.jobs.Shutdown(context.Background()); err != nil {
		r.addError(fmt.Errorf("join runtime jobs: %w", err))
	}
	r.workers.Wait()

	httpContext, cancelHTTP := context.WithTimeout(context.Background(), r.config.HTTPShutdownTimeout)
	if err := r.server.Shutdown(httpContext); err != nil {
		r.addError(fmt.Errorf("graceful HTTP shutdown: %w", err))
		if closeErr := r.server.Close(); closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
			r.addError(fmt.Errorf("force HTTP close: %w", closeErr))
		}
	}
	cancelHTTP()
	<-r.serveDone
	r.gate.wait()

	if err := r.db.Close(); err != nil {
		r.addError(fmt.Errorf("close database: %w", err))
	}
	r.releaseDB()
	r.releaseSlot()
	close(r.cleanupDone)
}

// Shutdown idempotently starts cleanup and waits for either actual completion
// or the caller's context. A caller timeout never marks cleanup complete.
func (r *Runtime) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return errors.New("shutdown context is required")
	}
	r.beginShutdown()
	select {
	case <-r.cleanupDone:
		return r.err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Wait blocks until all owned work, HTTP activity, SQLite, and leases have
// actually finished cleanup, then returns the complete final error set.
func (r *Runtime) Wait() error {
	<-r.cleanupDone
	return r.err()
}

func (r *Runtime) addError(err error) {
	if err == nil {
		return
	}
	r.errorMu.Lock()
	r.finalError = errors.Join(r.finalError, err)
	r.errorMu.Unlock()
	r.config.Logger.Printf("runtime cleanup error: %v", err)
}

func (r *Runtime) err() error {
	r.errorMu.Lock()
	defer r.errorMu.Unlock()
	return r.finalError
}

func prepareFilesystem(config Config) (Config, *library.Resolver, error) {
	for _, directory := range []string{config.DataDir, config.CacheDir} {
		if err := ensureWritableDirectory(directory); err != nil {
			return Config{}, nil, err
		}
	}
	dataDir, err := filepath.EvalSymlinks(filepath.Clean(config.DataDir))
	if err != nil {
		return Config{}, nil, fmt.Errorf("resolve data directory: %w", err)
	}
	cacheDir, err := filepath.EvalSymlinks(filepath.Clean(config.CacheDir))
	if err != nil {
		return Config{}, nil, fmt.Errorf("resolve cache directory: %w", err)
	}
	config.DataDir = dataDir
	config.CacheDir = cacheDir

	resolver, err := library.NewResolver(config.LibraryRoots, config.LegacyPathRoot)
	if err != nil {
		return Config{}, nil, err
	}
	config.LibraryRoots = resolver.Roots()
	if config.LegacyPathRoot != "" {
		legacyRoot, resolveErr := filepath.EvalSymlinks(filepath.Clean(config.LegacyPathRoot))
		if resolveErr != nil {
			return Config{}, nil, fmt.Errorf("resolve legacy path root: %w", resolveErr)
		}
		config.LegacyPathRoot = legacyRoot
	}
	for _, root := range config.LibraryRoots {
		if pathsOverlap(config.DataDir, root) || pathsOverlap(config.CacheDir, root) {
			return Config{}, nil, fmt.Errorf("mutable application directory overlaps library root %q", root)
		}
	}
	if pathsOverlap(config.DataDir, config.CacheDir) {
		return Config{}, nil, errors.New("data and cache directories must not overlap")
	}

	for _, directory := range []struct {
		parent string
		path   string
	}{
		{parent: config.DataDir, path: filepath.Join(config.DataDir, "playlist_covers")},
		{parent: config.CacheDir, path: filepath.Join(config.CacheDir, "artwork")},
	} {
		if err := ensureOwnedDirectory(directory.parent, directory.path); err != nil {
			return Config{}, nil, err
		}
	}
	return config, resolver, nil
}

func ensureWritableDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create directory %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("configured directory is not a directory: %s", path)
	}
	probe, err := os.CreateTemp(path, ".write-test-*")
	if err != nil {
		return fmt.Errorf("verify directory is writable %s: %w", path, err)
	}
	name := probe.Name()
	if err := probe.Close(); err != nil {
		closeErr := fmt.Errorf("close write probe in %s: %w", path, err)
		if removeErr := os.Remove(name); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(closeErr, fmt.Errorf("remove failed write probe in %s: %w", path, removeErr))
		}
		return closeErr
	}
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("remove write probe in %s: %w", path, err)
	}
	return nil
}

func ensureOwnedDirectory(parent string, path string) error {
	if !pathContains(parent, path) {
		return fmt.Errorf("owned directory is outside configured storage: %s", path)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create owned directory %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect owned directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("owned directory must not be a symbolic link or non-directory: %s", path)
	}
	return ensureWritableDirectory(path)
}

func backupBeforeMigration(ctx context.Context, db *sql.DB, dataDir string, version int) error {
	backupDir := filepath.Join(dataDir, "backups")
	if err := ensureOwnedDirectory(dataDir, backupDir); err != nil {
		return err
	}
	resolvedBackupDir, err := filepath.EvalSymlinks(backupDir)
	if err != nil {
		return fmt.Errorf("resolve database backup directory: %w", err)
	}
	if !pathContains(dataDir, resolvedBackupDir) {
		return fmt.Errorf("database backup directory is outside configured data storage: %s", resolvedBackupDir)
	}
	name := fmt.Sprintf("music-before-v%d-%s-%d.db", version, time.Now().UTC().Format("20060102T150405Z"), time.Now().UnixNano())
	return models.BackupDatabase(ctx, db, filepath.Join(resolvedBackupDir, name))
}

func removeDatabaseFiles(databasePath string) error {
	var removalError error
	for _, path := range []string{databasePath, databasePath + "-journal", databasePath + "-wal", databasePath + "-shm"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			removalError = errors.Join(removalError, fmt.Errorf("remove database after startup failure %s: %w", path, err))
		}
	}
	return removalError
}

func validateStoredPaths(ctx context.Context, db *sql.DB, resolver *library.Resolver, config Config) (returnErr error) {
	rows, err := db.QueryContext(ctx, "SELECT id, path FROM songs")
	if err != nil {
		return fmt.Errorf("query stored media paths: %w", err)
	}
	resolvedSongs := make(map[string]string)
	for rows.Next() {
		var id int
		var storedPath string
		if err := rows.Scan(&id, &storedPath); err != nil {
			rows.Close()
			return fmt.Errorf("scan stored media path: %w", err)
		}
		resolvedPath, err := resolver.ResolveStored(storedPath)
		if err != nil {
			rows.Close()
			return fmt.Errorf("song %d path: %w", id, err)
		}
		if existing, exists := resolvedSongs[resolvedPath]; exists && existing != storedPath {
			rows.Close()
			return fmt.Errorf("stored song paths %q and %q resolve to the same file %q", existing, storedPath, resolvedPath)
		}
		resolvedSongs[resolvedPath] = storedPath
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate stored media paths: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close stored media path query: %w", err)
	}

	coverDir := filepath.Join(config.DataDir, "playlist_covers")
	coverRows, err := db.QueryContext(ctx, "SELECT playlist_id, path FROM playlist_covers")
	if err != nil {
		return fmt.Errorf("query playlist cover paths: %w", err)
	}
	defer func() {
		if closeErr := coverRows.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close playlist cover path query: %w", closeErr))
		}
	}()
	resolvedCovers := make(map[string]int)
	for coverRows.Next() {
		var playlistID int
		var storedPath string
		if err := coverRows.Scan(&playlistID, &storedPath); err != nil {
			return fmt.Errorf("scan playlist cover path: %w", err)
		}
		candidate := storedPath
		if !filepath.IsAbs(candidate) {
			if filepath.Base(candidate) == candidate {
				candidate = filepath.Join(coverDir, candidate)
			} else if config.LegacyPathRoot != "" {
				candidate = filepath.Join(config.LegacyPathRoot, candidate)
			} else {
				return fmt.Errorf("playlist %d relative cover path %q requires an explicit legacy path root", playlistID, storedPath)
			}
		}
		candidate = filepath.Clean(candidate)
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
			candidate = filepath.Clean(resolved)
		}
		if !pathContains(coverDir, candidate) && (config.LegacyPathRoot == "" || !pathContains(config.LegacyPathRoot, candidate)) {
			return fmt.Errorf("playlist %d cover path is outside configured storage: %q", playlistID, candidate)
		}
		if existingPlaylistID, exists := resolvedCovers[candidate]; exists {
			return fmt.Errorf("playlist %d and playlist %d cover paths resolve to the same file %q", existingPlaylistID, playlistID, candidate)
		}
		resolvedCovers[candidate] = playlistID
	}
	if err := coverRows.Err(); err != nil {
		return fmt.Errorf("iterate playlist cover paths: %w", err)
	}
	return nil
}

func pathsOverlap(first string, second string) bool {
	return pathContains(first, second) || pathContains(second, first)
}

func pathContains(root string, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}
