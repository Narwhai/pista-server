# Web Music Player backend

The Go backend serves the catalog, queues, artwork, media ranges, scanning, analysis, and Last.fm APIs. Its reusable runtime is in `internal/app`; the headless launcher is `cmd/server`.

## Configuration

Mutable and library paths are mandatory and must be absolute. The server does not derive them from its executable or working directory.

| Flag | Environment | Purpose |
| --- | --- | --- |
| `-listen` | `WMP_LISTEN_ADDR` (or `PORT`) | Literal loopback HTTP upstream address, with explicit port |
| `-public-base-url` | `WMP_PUBLIC_BASE_URL` | Canonical slash-terminated public HTTPS URL, including any prefix |
| `-transport` | `WMP_TRANSPORT` | Required explicit value: `trusted-proxy` |
| `-trusted-proxy` | `WMP_TRUSTED_PROXIES` | Individual literal loopback proxy peers; repeat flag or comma-separate environment values |
| `-data-dir` | `WMP_DATA_DIR` | SQLite database and uploaded playlist covers |
| `-cache-dir` | `WMP_CACHE_DIR` | Disposable resized-artwork cache |
| `-library-root` | `WMP_LIBRARY_ROOTS` | Allowed music root; repeat the flag or use the OS path-list separator |
| `-legacy-path-root` | `WMP_LEGACY_PATH_ROOT` | Original working root used only to resolve existing relative song/cover paths |

Illustrative reverse-proxy upstream configuration (replace the public URL with the operator-approved endpoint):

```sh
export GOTOOLCHAIN=go1.25.4
export CGO_ENABLED=1
go run ./cmd/server \
  -listen 127.0.0.1:8080 \
  -public-base-url https://music.nas.example/music/ \
  -transport trusted-proxy \
  -trusted-proxy 127.0.0.1 \
  -data-dir /absolute/path/to/app-data \
  -cache-dir /absolute/path/to/app-cache \
  -library-root /absolute/path/to/music
```

To reuse the former `backend/data/music.db`, pass the existing `backend/data` directory as `-data-dir`. If that database contains paths stored relative to the old backend working directory, also pass that old directory as `-legacy-path-root` and configure library roots containing the resolved files. The operator-controlled procedure for eventually removing that setting is documented in [the legacy stored-path conversion plan](../docs/desktop-legacy-path-conversion.md).

SQLite databases are accepted only when empty and newly created, when they exactly match a recognized historical application schema, or when they carry the fixed `WMP1` application identity and supported schema version. Recognized historical databases are backed up with SQLite `VACUUM INTO` under `<data-dir>/backups/` before one transactional migration. Unknown or malformed databases are rejected without being stamped, migrated, or switched to WAL. Do not replace the backup with a copy of a live WAL database's main file.

## Lifecycle

The runtime owns scans, BPM analysis, draft cleanup, Last.fm work, HTTP serving, and SQLite. `Shutdown(ctx)` idempotently starts cleanup and waits only until actual completion or the caller's deadline; a caller timeout does not mark cleanup complete. `Wait()` always waits for jobs, workers, accepted HTTP handlers, SQLite, and process-wide leases to finish and returns the complete final error set.

The headless launcher gives delayed cooperative cleanup a separate final deadline after its first bounded shutdown call. If that final deadline is exhausted it returns an explicit hard-timeout error and the process exits; cleanup cannot continue in-process after exit. Only one runtime may use the legacy process-wide model store in a process.

## Phase 2 deployment and authentication

- The only implemented deployment mode is **same-host HTTPS reverse proxy → literal loopback backend**. Missing configuration, wildcard listeners, non-loopback proxy peers, and unsupported transport modes fail before opening storage. No direct TLS, native-loopback bootstrap, browser HTTP exception, or cross-origin browser connection is implemented by this slice.
- The public URL must use canonical lowercase authority, omit the default `:443` port, and have an explicit slash-terminated prefix (use `/` for the root). Credentials, queries, fragments, ambiguous/encoded paths and IPv4-mapped IPv6 public authorities are rejected. A dedicated hostname is recommended; a prefix is not isolation from sibling applications sharing an origin.
- The proxy must preserve public Host and the full configured path prefix, overwrite `X-Forwarded-Proto` with exactly `https`, overwrite `X-Forwarded-For` with exactly one client IP, and remove `Forwarded`, `X-Forwarded-Host`, and `X-Forwarded-Prefix`. The backend rejects untrusted peers and ambiguous metadata rather than guessing. Multi-hop and cross-machine proxy configurations require separate support, not extra trusted networks.
- Serve the UI and API from that same HTTPS origin. Establish certificate trust properly; do not disable certificate verification. Configure proxy body/connection timeouts and request limits, disable shared caching of protected responses, and preserve HEAD, byte ranges, cancellation and streaming. Logs/diagnostics must omit query strings, credentials, Cookie/Set-Cookie and request bodies. The backend logs only HTTP method, route template and status and suppresses request/panic dumps. It emits no CORS permissions in this mode.
- Unauthenticated `GET <prefix>/api/server-info` reports API **2.0**, persistent instance identity, registration/bearer capabilities true, and media-ticket/client-owned-queue capabilities false. Requiring bearer/grants is a breaking change from the bootstrap-era unauthenticated APIs, hence the major version increase. This metadata is not proof of server trust, authorization, or browser readiness.
- The current SQLite schema is **4**, still `WMP1`. Ordered 2→3→4 migrations retain path preflight, SQLite-safe backup, transactional rollback, strict historical/current recognition and persistent instance identity. Immutable version-2 and version-3 fixtures remain separate from the evolving current schema.
- All ordinary API/media routes now require a revocable bearer credential; refresh cookies and arbitrary client IDs never authenticate them. Independent explicit grants protect playback, directory browsing, scan/analysis and administrative settings/Last.fm linking. Native audio/image media tickets and Angular authentication/bootstrap are still pending, so the existing frontend is **not compatible with this backend-only increment**. There is no anonymous compatibility switch; do not deploy this as a completed Phase 2 browser release.
- See the [authentication/deployment protocol](../docs/desktop-phase-2-auth-protocol.md) for pairing, CSRF, cookie scope, expiry, rotation/reuse, concurrent-tab trade-offs, rate limits, endpoints, and proxy requirements. Browser/WebView and real proxy qualification are still required; Go HTTP tests do not establish them.

## Local operator commands

Build `./cmd/operator` separately from the server. Run it only with an explicitly selected existing current-schema database and operator-authorized filesystem permissions; the server may remain running. It never creates or migrates a database, starts workers, or touches a library.

```sh
go run ./cmd/operator -database /absolute/path/to/app-data/music.db issue -grant playback
go run ./cmd/operator -database /absolute/path/to/app-data/music.db issue -grant playback -grant directories -grant scan -grant admin
go run ./cmd/operator -database /absolute/path/to/app-data/music.db revoke-code -id PUBLIC_CODE_ID
go run ./cmd/operator -database /absolute/path/to/app-data/music.db clients list
go run ./cmd/operator -database /absolute/path/to/app-data/music.db revoke-client -id PUBLIC_CLIENT_ID
```

Issuance deliberately prints a secret code once; protect the terminal/output capture. Codes expire after ten minutes, lock after five failed-secret attempts, and are consumed atomically with registration. No grant implies another, no client chooses its grants, and there is no HTTP issuer or automatic administrator. Revocation uses public identifiers, never secrets; listings contain no credentials. Revoking a client invalidates all its sessions on the next validation, without deleting its registration or changing any queues.

## Validation

```sh
go mod verify
go build -mod=readonly -o bin/server ./cmd/server
go list -deps ./cmd/server
go test -mod=readonly ./...
go test -race -mod=readonly ./...
```

The headless dependency graph must not include Wails, GTK, or WebKit packages. Optional `ffprobe` and aubio executables remain user-installed.
