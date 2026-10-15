package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"web-music-player/internal/auth"
	"web-music-player/internal/models"
)

func openTestDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	location := url.URL{Scheme: "file", Path: path}
	query := location.Query()
	query.Set("_foreign_keys", "on")
	location.RawQuery = query.Encode()
	db, err := sql.Open("sqlite3", location.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func newTestDatabase(t *testing.T) (string, *sql.DB) {
	t.Helper()
	// URI punctuation must remain part of the filename, not SQLite options.
	path := filepath.Join(t.TempDir(), "synthetic?#&.sqlite")
	db := openTestDatabase(t, path)
	if err := models.InitializeSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return path, db
}

func testStore(t *testing.T, db *sql.DB) *auth.Store {
	t.Helper()
	store, err := auth.NewStore(context.Background(), db, time.Now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func argsFor(path string, args ...string) []string {
	return append([]string{"-database", path}, args...)
}

func issueCode(t *testing.T, path string, grants ...string) issuedCode {
	t.Helper()
	args := argsFor(path, "issue")
	for _, grant := range grants {
		args = append(args, "-grant", grant)
	}
	var output bytes.Buffer
	before := time.Now().UTC().Truncate(time.Second)
	if err := run(context.Background(), args, &output); err != nil {
		t.Fatal(err)
	}
	var code issuedCode
	decoder := json.NewDecoder(&output)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&code); err != nil {
		t.Fatal(err)
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		t.Fatal("issuance output contained trailing data")
	}
	if !publicID(code.ID) || !strings.HasPrefix(code.Code, code.ID+".") || len(code.Code) != 55 {
		t.Fatal("issuance did not return a public ID and pairing credential")
	}
	if code.ExpiresAt.Before(before.Add(auth.PairingLifetime)) || code.ExpiresAt.After(time.Now().Add(auth.PairingLifetime)) {
		t.Fatal("issuance expiry is not ten minutes from issuance")
	}
	return code
}

func redeemCode(t *testing.T, store *auth.Store, code issuedCode, name string) auth.Credentials {
	t.Helper()
	credentials, err := store.Redeem(context.Background(), store.InstanceID(), code.Code, name)
	if err != nil {
		t.Fatal(err)
	}
	return credentials
}

func TestHelpDescribesExplicitLocalOperations(t *testing.T) {
	for _, args := range [][]string{
		{"-help"}, {"-h"}, {"issue", "-help"}, {"revoke-code", "-help"},
		{"clients", "-help"}, {"clients", "list", "-help"}, {"revoke-client", "-help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out bytes.Buffer
			if err := run(context.Background(), args, &out); err != nil {
				t.Fatal(err)
			}
			for _, required := range []string{"-database", "-grant", "playback", "directories", "scan", "admin", "revoke-code", "clients list", "revoke-client", "never pairing codes", "never secrets", "server", "10 minutes"} {
				if !strings.Contains(out.String(), required) {
					t.Errorf("help missing %q", required)
				}
			}
		})
	}
}

func TestInvalidConfigurationNeverCreatesFilesOrEchoesArguments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "absent.sqlite")
	const sensitive = "DO_NOT_ECHO_CREDENTIAL_OR_ARGUMENT"
	for _, args := range [][]string{
		nil,
		{"issue", "-grant", "playback"},
		{"clients", "list"},
		{"revoke-code", "-id", strings.Repeat("a", 32)},
		{"revoke-client", "-id", strings.Repeat("a", 32)},
		{"-database", "relative.sqlite", "issue", "-grant", "playback"},
		{"-database", sensitive, "clients", "list"},
		argsFor(path, "issue"),
		argsFor(path, "issue", "-grant", ""),
		argsFor(path, "issue", "-grant", "playback,admin"),
		argsFor(path, "issue", "-grant", "playback", "-grant", sensitive),
		argsFor(path, "issue", "-code", sensitive),
		argsFor(path, "issue", "-grant", "playback", sensitive),
		argsFor(path, sensitive),
		argsFor(path, "clients"),
		argsFor(path, "clients", sensitive),
		argsFor(path, "clients", "list", sensitive),
		argsFor(path, "revoke-code"),
		argsFor(path, "revoke-code", "-id", strings.Repeat("a", 32)+"."+sensitive),
		argsFor(path, "revoke-client", "-id", sensitive),
		argsFor(path, "revoke-client", "-id", strings.Repeat("A", 32)),
		{"-" + sensitive},
	} {
		var out bytes.Buffer
		err := run(context.Background(), args, &out)
		if err == nil || out.Len() != 0 {
			t.Fatalf("invalid configuration returned error=%v, output bytes=%d", err, out.Len())
		}
		if strings.Contains(err.Error(), sensitive) {
			t.Fatal("configuration error echoed untrusted input")
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("invalid configuration created files: %v, %v", entries, err)
	}
}

func TestDatabasePathRejectsAbsentNonregularAndSymlink(t *testing.T) {
	path, db := newTestDatabase(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "link.sqlite")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(dir, "dangling.sqlite")
	missing := filepath.Join(dir, "absent.sqlite")
	if err := os.Symlink(missing, dangling); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, rejected := range []string{missing, dir, link, dangling} {
		var out bytes.Buffer
		if err := run(context.Background(), argsFor(rejected, "issue", "-grant", "playback"), &out); err == nil || out.Len() != 0 {
			t.Fatal("accepted absent/nonregular/symlink database")
		}
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created absent database")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected symlink changed target database")
	}
}

func TestRejectedSchemasRemainByteIdenticalWithoutSidecars(t *testing.T) {
	for _, variant := range []string{"v2", "v3", "empty", "unknown", "foreign", "missing identity", "unknown current table", "corrupt"} {
		t.Run(variant, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "rejected.sqlite")
			db := openTestDatabase(t, path)
			switch variant {
			case "v2", "v3":
				fixture, err := os.ReadFile(filepath.Join("..", "..", "internal", "models", "testdata", "schema-"+variant+".sql"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(string(fixture)); err != nil {
					t.Fatal(err)
				}
			case "empty":
				if err := db.Ping(); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				if _, err := db.Exec("CREATE TABLE unknown (value TEXT)"); err != nil {
					t.Fatal(err)
				}
			case "foreign", "missing identity", "unknown current table":
				if err := models.InitializeSchema(context.Background(), db); err != nil {
					t.Fatal(err)
				}
				mutation := "PRAGMA application_id = 1234"
				if variant == "missing identity" {
					mutation = "DELETE FROM backend_instance"
				} else if variant == "unknown current table" {
					mutation = "CREATE TABLE unknown (value TEXT)"
				}
				if _, err := db.Exec(mutation); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if variant == "corrupt" {
				if err := os.WriteFile(path, []byte("not SQLite: SENSITIVE_DATABASE_CONTENT"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, command := range [][]string{
				{"issue", "-grant", "playback"}, {"clients", "list"},
				{"revoke-code", "-id", strings.Repeat("a", 32)}, {"revoke-client", "-id", strings.Repeat("a", 32)},
			} {
				var out bytes.Buffer
				err := run(context.Background(), argsFor(path, command...), &out)
				if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "SENSITIVE_DATABASE_CONTENT") {
					t.Fatal("rejected database was accepted or leaked content")
				}
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("rejected database was modified")
				}
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
					t.Fatalf("rejected database produced backups/sidecars: %v, %v", entries, err)
				}
			}
		})
	}
}

func TestExplicitGrantsPersistAndRedeemThroughIndependentStore(t *testing.T) {
	for _, names := range [][]string{
		{"playback"}, {"directories"}, {"scan"}, {"admin"},
		{"playback", "directories"}, {"scan", "playback", "scan"},
		{"playback", "directories", "scan", "admin"},
	} {
		t.Run(strings.Join(names, "+"), func(t *testing.T) {
			path, db := newTestDatabase(t)
			// Hold the independent server-like connection open during CLI writes.
			store := testStore(t, db)
			code := issueCode(t, path, names...)
			expected, err := auth.ParsePrivileges(names)
			if err != nil {
				t.Fatal(err)
			}
			var persisted auth.Privileges
			if err := db.QueryRow("SELECT privileges FROM auth_pairing_codes WHERE id = ?", code.ID).Scan(&persisted); err != nil || persisted != expected {
				t.Fatalf("persisted grants = %v, error=%v", persisted, err)
			}
			credentials := redeemCode(t, store, code, "Synthetic client")
			if credentials.Client.Privileges != expected {
				t.Fatal("redemption added or removed explicit grants")
			}
			if _, err := store.Authenticate(context.Background(), credentials.AccessToken); err != nil {
				t.Fatal("independently redeemed access credential is unusable")
			}
			var mode string
			if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "delete" {
				t.Fatalf("operator configured journal mode: %q, %v", mode, err)
			}
		})
	}
}

func TestRevokeCodeWhileIndependentConnectionOpen(t *testing.T) {
	path, db := newTestDatabase(t)
	store := testStore(t, db)
	code := issueCode(t, path, "directories")
	for range 2 {
		var out bytes.Buffer
		if err := run(context.Background(), argsFor(path, "revoke-code", "-id", code.ID), &out); err != nil || out.Len() != 0 {
			t.Fatalf("revoke-code error=%v, output bytes=%d", err, out.Len())
		}
	}
	if _, err := store.Redeem(context.Background(), store.InstanceID(), code.Code, "Cannot register"); !errors.Is(err, auth.ErrInvalidCredential) {
		t.Fatalf("revoked code could redeem: %v", err)
	}
}

func TestRevokeClientInvalidatesOnlyTargetClient(t *testing.T) {
	path, db := newTestDatabase(t)
	store := testStore(t, db)
	first := redeemCode(t, store, issueCode(t, path, "playback"), "First")
	other := redeemCode(t, store, issueCode(t, path, "scan"), "Other")
	for range 2 {
		var out bytes.Buffer
		if err := run(context.Background(), argsFor(path, "revoke-client", "-id", first.Client.ID), &out); err != nil || out.Len() != 0 {
			t.Fatalf("revoke-client error=%v, output bytes=%d", err, out.Len())
		}
	}
	if _, err := store.Authenticate(context.Background(), first.AccessToken); !errors.Is(err, auth.ErrInvalidCredential) {
		t.Fatalf("revoked client's access still valid: %v", err)
	}
	if _, err := store.Refresh(context.Background(), first.RefreshToken); !errors.Is(err, auth.ErrInvalidCredential) {
		t.Fatalf("revoked client's refresh still valid: %v", err)
	}
	if _, err := store.Authenticate(context.Background(), other.AccessToken); err != nil {
		t.Fatal("client revocation affected a different client")
	}
}

func TestUnknownRevocationTargetsReturnNonsecretError(t *testing.T) {
	path, _ := newTestDatabase(t)
	for _, command := range []string{"revoke-code", "revoke-client"} {
		var out bytes.Buffer
		err := run(context.Background(), argsFor(path, command, "-id", strings.Repeat("0", 32)), &out)
		if err == nil || !strings.Contains(err.Error(), "not found") || out.Len() != 0 {
			t.Fatal("unknown public ID did not return an actionable nonsecret failure")
		}
	}
}

func TestClientsListOnlyNonsecretTypedJSONAndEscapesNames(t *testing.T) {
	path, db := newTestDatabase(t)
	store := testStore(t, db)
	code := issueCode(t, path, "playback", "directories")
	const name = `<script>"quoted" & \\ name</script>`
	credentials := redeemCode(t, store, code, name)
	unused := issueCode(t, path, "admin")
	var out bytes.Buffer
	if err := run(context.Background(), argsFor(path, "clients", "list"), &out); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{code.Code, unused.Code, credentials.AccessToken, credentials.RefreshToken, "secret_hash", "<script>"} {
		if strings.Contains(out.String(), forbidden) {
			t.Fatal("listing leaked a credential, internal hash field, or unescaped markup")
		}
	}
	var listed []listedClient
	decoder := json.NewDecoder(&out)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 {
		t.Fatalf("listed %d clients, wanted 1", len(listed))
	}
	client := listed[0]
	if client.ID != credentials.Client.ID || client.InstanceID != store.InstanceID() || client.Name != name || !reflect.DeepEqual(client.Grants, []string{"playback", "directories"}) || client.CreatedAt.IsZero() || client.RevokedAt != nil {
		t.Fatal("listing lost nonsecret identity, name, grants, or timestamps")
	}
	if err := run(context.Background(), argsFor(path, "revoke-client", "-id", client.ID), io.Discard); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(context.Background(), argsFor(path, "clients", "list"), &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].RevokedAt == nil {
		t.Fatal("listing omitted revoked registration or revocation time")
	}
}

func TestEmptyClientsListIsJSONArray(t *testing.T) {
	path, _ := newTestDatabase(t)
	var out bytes.Buffer
	if err := run(context.Background(), argsFor(path, "clients", "list"), &out); err != nil || out.String() != "[]\n" {
		t.Fatalf("empty listing error=%v, output=%q", err, out.String())
	}
}

type failingEntropy struct{}

func (failingEntropy) Read([]byte) (int, error) {
	return 0, errors.New("SENSITIVE_ENTROPY_ERROR")
}

func TestEntropyFailureIsSanitizedAndPersistsNoCode(t *testing.T) {
	path, db := newTestDatabase(t)
	var out bytes.Buffer
	err := execute(context.Background(), argsFor(path, "issue", "-grant", "playback"), &out, time.Now, failingEntropy{})
	if err == nil || strings.Contains(err.Error(), "SENSITIVE_ENTROPY_ERROR") || out.Len() != 0 {
		t.Fatal("entropy failure escaped operator error boundary")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM auth_pairing_codes").Scan(&count); err != nil || count != 0 {
		t.Fatalf("entropy failure left issued codes: %d, %v", count, err)
	}
}

func TestSQLiteErrorsNeverEscapeOperatorBoundary(t *testing.T) {
	_, db := newTestDatabase(t)
	store := testStore(t, db)
	// Inject after validation to simulate an operational SQLite failure whose
	// error text contains a secret. Production never accepts arbitrary SQL.
	if _, err := db.Exec(`CREATE TRIGGER injected_failure BEFORE INSERT ON auth_pairing_codes
		BEGIN SELECT RAISE(ABORT, 'SENSITIVE_SQL_ARGUMENT'); END`); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := executeCommand(context.Background(), command{name: "issue", privileges: auth.Playback}, store, &out)
	if err == nil || strings.Contains(err.Error(), "SENSITIVE_SQL_ARGUMENT") || out.Len() != 0 {
		t.Fatal("SQL error escaped operator issuance boundary")
	}
	if _, err := db.Exec("DROP TABLE auth_clients"); err != nil {
		t.Fatal(err)
	}
	err = executeCommand(context.Background(), command{name: "clients"}, store, &out)
	if err == nil || strings.Contains(err.Error(), "auth_clients") || strings.Contains(err.Error(), "no such table") || out.Len() != 0 {
		t.Fatal("SQL error escaped operator listing boundary")
	}
}

type failingOutput struct{ captured bytes.Buffer }

func (w *failingOutput) Write(p []byte) (int, error) {
	_, _ = w.captured.Write(p)
	// Some writers include the failed payload in their error. The operator
	// must not send that error (and its issued credential) to ordinary logs.
	return 0, errors.New("SENSITIVE_OUTPUT_ERROR: " + string(p))
}

func TestOutputFailuresAreSanitizedIncludingIssuedCredential(t *testing.T) {
	path, db := newTestDatabase(t)
	for _, args := range [][]string{
		argsFor(path, "issue", "-grant", "playback"), argsFor(path, "clients", "list"), {"-help"},
	} {
		writer := &failingOutput{}
		err := run(context.Background(), args, writer)
		if err == nil || strings.Contains(err.Error(), "SENSITIVE_OUTPUT_ERROR") || strings.Contains(err.Error(), writer.captured.String()) {
			t.Fatal("output failure echoed writer error or failed payload")
		}
		if strings.Contains(writer.captured.String(), `"code"`) {
			var code issuedCode
			if err := json.Unmarshal(writer.captured.Bytes(), &code); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(err.Error(), code.Code) {
				t.Fatal("output failure leaked issued credential")
			}
		}
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM auth_pairing_codes").Scan(&count); err != nil || count != 1 {
		t.Fatalf("output failure must report a possibly committed issuance: count=%d, %v", count, err)
	}
}

type failingClose struct{}

func (failingClose) Close() error { return errors.New("SENSITIVE_CLOSE_ERROR") }

func TestCloseFailureIsObservableAndSanitized(t *testing.T) {
	err := closeDatabase(failingClose{})
	if err == nil || !strings.Contains(err.Error(), "close failed") || strings.Contains(err.Error(), "SENSITIVE_CLOSE_ERROR") {
		t.Fatal("close failure was ignored or leaked underlying data")
	}
}

func TestCanceledContextDoesNotIssueCode(t *testing.T) {
	path, db := newTestDatabase(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := run(ctx, argsFor(path, "issue", "-grant", "playback"), &out); err == nil || out.Len() != 0 {
		t.Fatal("canceled command returned success or output")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM auth_pairing_codes").Scan(&count); err != nil || count != 0 {
		t.Fatal("canceled command persisted a pairing code")
	}
}
