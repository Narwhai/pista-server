# Web Music Player backend

The Go backend serves the catalog, queues, artwork, media ranges, scanning, analysis, and Last.fm APIs. Its reusable runtime is in `internal/app`; the headless launcher is `cmd/server`.

## Configuration

Mutable and library paths are mandatory and must be absolute. The server does not derive them from its executable or working directory.

| Flag | Environment | Purpose |
| --- | --- | --- |
| `-listen` | `WMP_LISTEN_ADDR` (or `PORT`) | HTTP listen address |
| `-data-dir` | `WMP_DATA_DIR` | SQLite database and uploaded playlist covers |
| `-cache-dir` | `WMP_CACHE_DIR` | Disposable resized-artwork cache |
| `-library-root` | `WMP_LIBRARY_ROOTS` | Allowed music root; repeat the flag or use the OS path-list separator |
| `-legacy-path-root` | `WMP_LEGACY_PATH_ROOT` | Original working root used only to resolve existing relative song/cover paths |

Example:

```sh
export GOTOOLCHAIN=go1.25.4
export CGO_ENABLED=1
go run ./cmd/server \
  -listen 127.0.0.1:8080 \
  -data-dir /absolute/path/to/app-data \
  -cache-dir /absolute/path/to/app-cache \
  -library-root /absolute/path/to/music
```

To reuse the former `backend/data/music.db`, pass the existing `backend/data` directory as `-data-dir`. If that database contains paths stored relative to the old backend working directory, also pass that old directory as `-legacy-path-root` and configure library roots containing the resolved files. The operator-controlled procedure for eventually removing that setting is documented in [the legacy stored-path conversion plan](../docs/desktop-legacy-path-conversion.md).

SQLite databases are accepted only when empty and newly created, when they exactly match a recognized historical application schema, or when they carry the fixed `WMP1` application identity and supported schema version. Recognized historical databases are backed up with SQLite `VACUUM INTO` under `<data-dir>/backups/` before one transactional migration. Unknown or malformed databases are rejected without being stamped, migrated, or switched to WAL. Do not replace the backup with a copy of a live WAL database's main file.

## Lifecycle

The runtime owns scans, BPM analysis, draft cleanup, Last.fm work, HTTP serving, and SQLite. `Shutdown(ctx)` idempotently starts cleanup and waits only until actual completion or the caller's deadline; a caller timeout does not mark cleanup complete. `Wait()` always waits for jobs, workers, accepted HTTP handlers, SQLite, and process-wide leases to finish and returns the complete final error set.

The headless launcher gives delayed cooperative cleanup a separate final deadline after its first bounded shutdown call. If that final deadline is exhausted it returns an explicit hard-timeout error and the process exits; cleanup cannot continue in-process after exit. Only one runtime may use the legacy process-wide model store in a process.

## Validation

```sh
go mod verify
go build -mod=readonly -o bin/server ./cmd/server
go list -deps ./cmd/server
go test -mod=readonly ./...
go test -race -mod=readonly ./...
```

The headless dependency graph must not include Wails, GTK, or WebKit packages. Optional `ffprobe` and aubio executables remain user-installed.
