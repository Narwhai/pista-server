package auth_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"web-music-player/internal/auth"
	"web-music-player/internal/models"
)

// Every fixture owns a file and explicit database handles. None installs models.DB.
type authFixture struct {
	path    string
	db      *sql.DB
	store   *auth.Store
	clock   *testClock
	entropy *faultEntropy
}

type testClock struct{ seconds atomic.Int64 }

func (c *testClock) now() time.Time          { return time.Unix(c.seconds.Load(), 0).UTC() }
func (c *testClock) advance(d time.Duration) { c.seconds.Add(int64(d / time.Second)) }

// A byte budget can fail entropy after earlier transactional writes succeeded.
type faultEntropy struct {
	mu        sync.Mutex
	remaining int
}

func (r *faultEntropy) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.remaining == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if r.remaining > 0 && len(p) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := rand.Read(p)
	if r.remaining > 0 {
		r.remaining -= n
	}
	return n, err
}

func (r *faultEntropy) budget(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.remaining = n
}

func openAuthDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := models.OpenDatabase(context.Background(), path)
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

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth.sqlite")
	db := openAuthDB(t, path)
	if err := models.InitializeSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	clock := &testClock{}
	// Exactly aligned to a minute so fixed-window tests do not depend on wall time.
	clock.seconds.Store(1_800_000_000)
	entropy := &faultEntropy{remaining: -1}
	store, err := auth.NewStore(context.Background(), db, clock.now, entropy)
	if err != nil {
		t.Fatal(err)
	}
	return &authFixture{path: path, db: db, store: store, clock: clock, entropy: entropy}
}

func (f *authFixture) restart(t *testing.T) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	f.db = openAuthDB(t, f.path)
	store, err := auth.NewStore(context.Background(), f.db, f.clock.now, f.entropy)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
}

func issue(t *testing.T, f *authFixture, grants auth.Privileges) auth.PairingCode {
	t.Helper()
	code, err := f.store.IssueCode(context.Background(), grants)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func redeem(t *testing.T, f *authFixture, code auth.PairingCode) auth.Credentials {
	t.Helper()
	credentials, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code.Code, "Living room")
	if err != nil {
		t.Fatal(err)
	}
	return credentials
}

func register(t *testing.T, f *authFixture, grants auth.Privileges) auth.Credentials {
	t.Helper()
	return redeem(t, f, issue(t, f, grants))
}

func requireCredentialError(t *testing.T, got auth.Credentials, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	if got != (auth.Credentials{}) {
		t.Fatal("failed operation returned credentials or client identity")
	}
}

func requireAccess(t *testing.T, store *auth.Store, credentials auth.Credentials) auth.Principal {
	t.Helper()
	principal, err := store.Authenticate(context.Background(), credentials.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if principal.Client != credentials.Client || principal.SessionID != credentials.SessionID {
		t.Fatal("access resolved a different client/session")
	}
	return principal
}

func requireInvalidAccess(t *testing.T, store *auth.Store, token string) {
	t.Helper()
	principal, err := store.Authenticate(context.Background(), token)
	if !errors.Is(err, auth.ErrInvalidCredential) || principal != (auth.Principal{}) {
		t.Fatalf("invalid access: error = %v, returned identity = %t", err, principal != (auth.Principal{}))
	}
}

func scalar(t *testing.T, db *sql.DB, query string, ids ...string) int64 {
	t.Helper()
	var row *sql.Row
	switch len(ids) {
	case 0:
		row = db.QueryRowContext(context.Background(), query)
	case 1:
		row = db.QueryRowContext(context.Background(), query, ids[0])
	default:
		t.Fatal("scalar expects zero or one identifier")
		return 0
	}
	var result int64
	if err := row.Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func execSQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query); err != nil {
		t.Fatal(err)
	}
}

func fakeSecret(size int, value byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{value}, size))
}

func wrongCode(code auth.PairingCode) string {
	_, secret, _ := strings.Cut(code.Code, ".")
	replacement := fakeSecret(16, 0x42)
	if replacement == secret {
		replacement = fakeSecret(16, 0x43)
	}
	return code.ID + "." + replacement
}

func TestPrivilegesAreExplicitIndependentGrants(t *testing.T) {
	grants := []struct {
		name string
		bit  auth.Privileges
	}{{"playback", auth.Playback}, {"directories", auth.Directories}, {"scan", auth.Scan}, {"admin", auth.Admin}}
	for _, grant := range grants {
		t.Run(grant.name, func(t *testing.T) {
			parsed, err := auth.ParsePrivileges([]string{grant.name})
			if err != nil || parsed != grant.bit || !reflect.DeepEqual(parsed.Names(), []string{grant.name}) {
				t.Fatalf("explicit grant did not round-trip: %v", err)
			}
			f := newAuthFixture(t)
			credentials := register(t, f, parsed)
			principal := requireAccess(t, f.store, credentials)
			for _, required := range grants {
				if principal.Client.Privileges.Includes(required.bit) != (grant.bit == required.bit) {
					t.Fatalf("%s unexpectedly implies or omits %s", grant.name, required.name)
				}
			}
			if principal.Client.Privileges.Includes(0) || principal.Client.Privileges.Includes(16) {
				t.Fatal("invalid grant was authorized")
			}
		})
	}
	for _, names := range [][]string{nil, {}, {""}, {"administrator"}, {"playback", "unknown"}, {"Admin"}} {
		if _, err := auth.ParsePrivileges(names); !errors.Is(err, auth.ErrInvalidInput) {
			t.Fatalf("invalid grants accepted: %v", names)
		}
	}
	combined, err := auth.ParsePrivileges([]string{"admin", "scan"})
	if err != nil || !combined.Includes(auth.Admin|auth.Scan) || combined.Includes(auth.Playback) || combined.Includes(auth.Directories) {
		t.Fatalf("combined grants were broadened: %v", err)
	}
	f := newAuthFixture(t)
	for _, invalid := range []auth.Privileges{0, 16, 255} {
		if _, err := f.store.IssueCode(context.Background(), invalid); !errors.Is(err, auth.ErrInvalidInput) {
			t.Fatalf("invalid issuance grant accepted: %d", invalid)
		}
	}
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_pairing_codes"); n != 0 {
		t.Fatal("invalid issuance persisted state")
	}
}

func TestPairingCodeExpiryBoundary(t *testing.T) {
	for _, delta := range []time.Duration{10*time.Minute - time.Second, 10 * time.Minute, 10*time.Minute + time.Second} {
		t.Run(delta.String(), func(t *testing.T) {
			f := newAuthFixture(t)
			created := f.clock.now()
			code := issue(t, f, auth.Playback)
			if !code.ExpiresAt.Equal(created.Add(10 * time.Minute)) {
				t.Fatal("pairing deadline is not ten minutes")
			}
			f.clock.advance(delta)
			got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code.Code, "Boundary")
			if delta < 10*time.Minute {
				if err != nil {
					t.Fatal(err)
				}
				requireAccess(t, f.store, got)
			} else {
				requireCredentialError(t, got, err, auth.ErrInvalidCredential)
				if n := scalar(t, f.db, "SELECT count(*) FROM auth_clients"); n != 0 {
					t.Fatal("expired code registered a client")
				}
			}
		})
	}
}

func TestPairingFailuresPersistAndLockAtFive(t *testing.T) {
	for _, attempts := range []int{4, 5} {
		t.Run(string(rune('0'+attempts)), func(t *testing.T) {
			f := newAuthFixture(t)
			code := issue(t, f, auth.Playback)
			for i := 0; i < attempts; i++ {
				got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), wrongCode(code), "Wrong secret")
				requireCredentialError(t, got, err, auth.ErrInvalidCredential)
				if n := scalar(t, f.db, "SELECT failed_attempts FROM auth_pairing_codes WHERE id = ?", code.ID); n != int64(i+1) {
					t.Fatalf("failed attempts = %d, want %d", n, i+1)
				}
				f.restart(t)
			}
			got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code.Code, "Correct secret")
			if attempts == 4 {
				if err != nil {
					t.Fatal(err)
				}
				requireAccess(t, f.store, got)
			} else {
				requireCredentialError(t, got, err, auth.ErrInvalidCredential)
				got, err = f.store.Redeem(context.Background(), f.store.InstanceID(), wrongCode(code), "Still locked")
				requireCredentialError(t, got, err, auth.ErrInvalidCredential)
				if n := scalar(t, f.db, "SELECT failed_attempts FROM auth_pairing_codes WHERE id = ?", code.ID); n != 5 {
					t.Fatalf("locked attempt count changed: %d", n)
				}
			}
		})
	}
}

func TestRevokedConsumedAndUnknownPairingCodes(t *testing.T) {
	f := newAuthFixture(t)
	revoked := issue(t, f, auth.Playback)
	if err := f.store.RevokeCode(context.Background(), revoked.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RevokeCode(context.Background(), revoked.ID); err != nil {
		t.Fatal("revocation should be idempotent:", err)
	}
	consumed := issue(t, f, auth.Playback)
	credentials := redeem(t, f, consumed)
	f.restart(t)
	for _, code := range []string{revoked.Code, consumed.Code, strings.Repeat("f", 32) + "." + fakeSecret(16, 1)} {
		got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code, "Must not register")
		requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	}
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_clients"); n != 1 {
		t.Fatalf("replay/unknown/revoked code changed registrations: %d", n)
	}
	requireAccess(t, f.store, credentials)
}

func TestCredentialsAreInstanceBoundAndPersistAcrossRestart(t *testing.T) {
	f := newAuthFixture(t)
	other := newAuthFixture(t)
	if f.store.InstanceID() == other.store.InstanceID() {
		t.Fatal("independent databases share an instance")
	}
	code := issue(t, f, auth.Admin)
	got, err := f.store.Redeem(context.Background(), other.store.InstanceID(), code.Code, "Wrong expected instance")
	requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	if n := scalar(t, f.db, "SELECT failed_attempts FROM auth_pairing_codes WHERE id = ?", code.ID); n != 0 {
		t.Fatal("instance mismatch burned a pairing attempt")
	}
	got, err = other.store.Redeem(context.Background(), other.store.InstanceID(), code.Code, "Foreign code")
	requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	credentials := redeem(t, f, code)
	csrf, err := f.store.RefreshCSRF(context.Background(), credentials.RefreshToken)
	if err != nil || csrf == "" || !f.store.VerifyCSRF(credentials.RefreshToken, csrf) {
		t.Fatalf("valid CSRF challenge rejected: %v", err)
	}
	if f.store.VerifyCSRF(credentials.RefreshToken, csrf+"x") || f.store.VerifyCSRF(fakeSecret(32, 2), csrf) || other.store.VerifyCSRF(credentials.RefreshToken, csrf) {
		t.Fatal("CSRF not bound to exact refresh credential and instance")
	}
	requireInvalidAccess(t, other.store, credentials.AccessToken)
	got, err = other.store.Refresh(context.Background(), credentials.RefreshToken)
	requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	if challenge, err := other.store.RefreshCSRF(context.Background(), credentials.RefreshToken); !errors.Is(err, auth.ErrInvalidCredential) || challenge != "" {
		t.Fatalf("foreign refresh obtained CSRF: %v", err)
	}
	instance := f.store.InstanceID()
	f.restart(t)
	if f.store.InstanceID() != instance {
		t.Fatal("restart replaced backend identity")
	}
	requireAccess(t, f.store, credentials)
	challenge, err := f.store.RefreshCSRF(context.Background(), credentials.RefreshToken)
	if err != nil || challenge != csrf {
		t.Fatalf("restart invalidated CSRF challenge: %v", err)
	}
	rotated, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	requireAccess(t, f.store, credentials) // Rotation must not invalidate unexpired access.
	requireAccess(t, f.store, rotated)
	got, err = f.store.Refresh(context.Background(), credentials.RefreshToken)
	requireCredentialError(t, got, err, auth.ErrRefreshConflict)
}

func TestCredentialShapeAndDomainSeparatedHashesAtRest(t *testing.T) {
	f := newAuthFixture(t)
	code := issue(t, f, auth.Playback|auth.Scan)
	credentials := redeem(t, f, code)
	for _, id := range []string{code.ID, credentials.Client.ID, credentials.SessionID} {
		if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
			t.Fatal("public identifier is not 128-bit lowercase hex")
		}
	}
	if code.ID == credentials.Client.ID || code.ID == credentials.SessionID || credentials.Client.ID == credentials.SessionID {
		t.Fatal("identifiers were reused across object types")
	}
	prefix, pairingSecret, found := strings.Cut(code.Code, ".")
	if !found || prefix != code.ID {
		t.Fatal("pairing code does not contain its public identifier")
	}
	secrets := []struct {
		kind, raw, query string
		size             int
	}{
		{"pairing", pairingSecret, "SELECT secret_hash FROM auth_pairing_codes", 16},
		{"access", credentials.AccessToken, "SELECT secret_hash FROM auth_access_tokens", 32},
		{"refresh", credentials.RefreshToken, "SELECT secret_hash FROM auth_refresh_credentials", 32},
	}
	var stored [][]byte
	for _, secret := range secrets {
		decoded, err := base64.RawURLEncoding.Strict().DecodeString(secret.raw)
		if err != nil || len(decoded) != secret.size || base64.RawURLEncoding.EncodeToString(decoded) != secret.raw {
			t.Fatalf("%s credential has incorrect entropy encoding", secret.kind)
		}
		var hash []byte
		if err := f.db.QueryRowContext(context.Background(), secret.query).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		want := sha256.Sum256([]byte("wmp-auth-v1\x00" + secret.kind + "\x00" + f.store.InstanceID() + "\x00" + secret.raw))
		if !bytes.Equal(hash, want[:]) || bytes.Equal(hash, decoded) || bytes.Equal(hash, []byte(secret.raw)) {
			t.Fatalf("%s is not stored exclusively as the instance/kind-separated digest", secret.kind)
		}
		stored = append(stored, hash)
	}
	if bytes.Equal(stored[0], stored[1]) || bytes.Equal(stored[1], stored[2]) || credentials.AccessToken == credentials.RefreshToken {
		t.Fatal("credentials or digests were reused")
	}
	// Check all persisted file bytes, not just the intended secret_hash columns.
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(f.path + "*")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range secrets {
			decoded, err := base64.RawURLEncoding.DecodeString(secret.raw)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte(secret.raw)) || bytes.Contains(data, decoded) {
				t.Fatalf("plaintext %s credential persisted in database files", secret.kind)
			}
		}
	}
}

func TestAccessLifetimeExactBoundary(t *testing.T) {
	f := newAuthFixture(t)
	created := f.clock.now()
	credentials := register(t, f, auth.Playback)
	if !credentials.AccessExpiresAt.Equal(created.Add(5*time.Minute)) || !credentials.SessionExpiresAt.Equal(created.Add(30*24*time.Hour)) || !credentials.RefreshExpiresAt.Equal(created.Add(7*24*time.Hour)) {
		t.Fatal("issued lifetimes differ from protocol")
	}
	f.clock.advance(5*time.Minute - time.Second)
	requireAccess(t, f.store, credentials)
	f.clock.advance(time.Second)
	requireInvalidAccess(t, f.store, credentials.AccessToken)
	// Access expiry alone must not expire refresh.
	rotated, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	requireAccess(t, f.store, rotated)
}

func TestIdleLifetimeExactBoundaryAndChallengeDoesNotExtendIt(t *testing.T) {
	for _, boundary := range []time.Duration{7*24*time.Hour - time.Second, 7 * 24 * time.Hour} {
		t.Run(boundary.String(), func(t *testing.T) {
			f := newAuthFixture(t)
			credentials := register(t, f, auth.Playback)
			created := f.clock.now()
			f.clock.advance(6 * 24 * time.Hour)
			if _, err := f.store.RefreshCSRF(context.Background(), credentials.RefreshToken); err != nil {
				t.Fatal(err)
			}
			if last := scalar(t, f.db, "SELECT last_used_at FROM auth_sessions"); last != created.Unix() {
				t.Fatal("CSRF challenge extended inactivity deadline")
			}
			f.clock.advance(boundary - 6*24*time.Hour)
			got, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
			if boundary < 7*24*time.Hour {
				if err != nil {
					t.Fatal(err)
				}
				if !got.RefreshExpiresAt.Equal(f.clock.now().Add(7*24*time.Hour)) || got.SessionExpiresAt != credentials.SessionExpiresAt {
					t.Fatal("refresh did not slide idle deadline while preserving absolute deadline")
				}
				requireAccess(t, f.store, got)
			} else {
				requireCredentialError(t, got, err, auth.ErrInvalidCredential)
				if challenge, err := f.store.RefreshCSRF(context.Background(), credentials.RefreshToken); challenge != "" || !errors.Is(err, auth.ErrInvalidCredential) {
					t.Fatalf("idle-expired session obtained CSRF: %v", err)
				}
			}
		})
	}
}

func TestAbsoluteLifetimeIsNotExtendedByRefresh(t *testing.T) {
	f := newAuthFixture(t)
	credentials := register(t, f, auth.Scan)
	deadline := credentials.SessionExpiresAt
	for i := 0; i < 4; i++ {
		f.clock.advance(6 * 24 * time.Hour)
		rotated, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
		if err != nil {
			t.Fatal(err)
		}
		if rotated.SessionExpiresAt != deadline || rotated.Client.Privileges != auth.Scan {
			t.Fatal("rotation extended absolute lifetime or escalated grants")
		}
		credentials = rotated
	}
	f.clock.advance(6*24*time.Hour - time.Second)
	last, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if last.AccessExpiresAt != deadline || last.RefreshExpiresAt != deadline || last.SessionExpiresAt != deadline {
		t.Fatal("access/cookie deadlines were not clamped to session absolute expiry")
	}
	requireAccess(t, f.store, last)
	f.clock.advance(time.Second)
	requireInvalidAccess(t, f.store, last.AccessToken)
	got, err := f.store.Refresh(context.Background(), last.RefreshToken)
	requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	if challenge, err := f.store.RefreshCSRF(context.Background(), last.RefreshToken); challenge != "" || !errors.Is(err, auth.ErrInvalidCredential) {
		t.Fatalf("absolute-expired session obtained CSRF: %v", err)
	}
}

func TestRefreshReplayBoundaryRevokesWholeSessionButUnknownNeverDoes(t *testing.T) {
	f := newAuthFixture(t)
	original := register(t, f, auth.Playback)
	unrelated := register(t, f, auth.Playback)
	csrf, err := f.store.RefreshCSRF(context.Background(), original.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := f.store.Refresh(context.Background(), original.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if original.RefreshToken == rotated.RefreshToken || original.AccessToken == rotated.AccessToken || original.Client != rotated.Client || original.SessionID != rotated.SessionID {
		t.Fatal("rotation failed to replace secrets while retaining identity")
	}
	if challenge, err := f.store.RefreshCSRF(context.Background(), original.RefreshToken); challenge != "" || !errors.Is(err, auth.ErrInvalidCredential) {
		t.Fatalf("spent refresh obtained a new challenge: %v", err)
	}
	freshCSRF, err := f.store.RefreshCSRF(context.Background(), rotated.RefreshToken)
	if err != nil || freshCSRF == csrf || f.store.VerifyCSRF(rotated.RefreshToken, csrf) || !f.store.VerifyCSRF(rotated.RefreshToken, freshCSRF) {
		t.Fatalf("CSRF did not rotate with credential: %v", err)
	}
	f.clock.advance(9 * time.Second)
	got, err := f.store.Refresh(context.Background(), original.RefreshToken)
	requireCredentialError(t, got, err, auth.ErrRefreshConflict)
	f.restart(t)
	for _, token := range []string{fakeSecret(32, 0x91), "", "not-a-token", original.Client.ID, original.AccessToken} {
		got, err := f.store.Refresh(context.Background(), token)
		requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	}
	requireAccess(t, f.store, original)
	requireAccess(t, f.store, rotated)
	f.clock.advance(time.Second) // At exactly ten seconds the conflict grace has ended.
	got, err = f.store.Refresh(context.Background(), original.RefreshToken)
	requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	f.restart(t)
	requireInvalidAccess(t, f.store, original.AccessToken)
	requireInvalidAccess(t, f.store, rotated.AccessToken)
	got, err = f.store.Refresh(context.Background(), rotated.RefreshToken)
	requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	requireAccess(t, f.store, unrelated)
}

func TestRefreshLimitPersistsAndResetsOnlyAtNextFixedMinute(t *testing.T) {
	f := newAuthFixture(t)
	credentials := register(t, f, auth.Playback)
	unrelated := register(t, f, auth.Playback)
	for i := 0; i < 12; i++ {
		rotated, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
		if err != nil {
			t.Fatalf("refresh %d failed: %v", i+1, err)
		}
		credentials = rotated
		f.restart(t)
	}
	for _, advance := range []time.Duration{0, 59 * time.Second} {
		f.clock.advance(advance)
		got, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
		requireCredentialError(t, got, err, auth.ErrRateLimited)
		requireAccess(t, f.store, credentials)
		if _, err := f.store.RefreshCSRF(context.Background(), credentials.RefreshToken); err != nil {
			t.Fatal("rate limit consumed current refresh:", err)
		}
	}
	if _, err := f.store.Refresh(context.Background(), unrelated.RefreshToken); err != nil {
		t.Fatal("one session's rate limit affected another:", err)
	}
	f.clock.advance(time.Second)
	rotated, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
	if err != nil {
		t.Fatal("next fixed minute did not reset limit:", err)
	}
	requireAccess(t, f.store, rotated)
	if count := scalar(t, f.db, "SELECT refresh_count FROM auth_sessions WHERE id = ?", rotated.SessionID); count != 1 {
		t.Fatalf("new-window refresh count = %d", count)
	}
}

func TestSessionAndClientRevocationPersistWithoutAffectingOtherClients(t *testing.T) {
	for _, scope := range []string{"session", "client"} {
		t.Run(scope, func(t *testing.T) {
			f := newAuthFixture(t)
			credentials := register(t, f, auth.Admin)
			other := register(t, f, auth.Playback)
			rotated, err := f.store.Refresh(context.Background(), credentials.RefreshToken)
			if err != nil {
				t.Fatal(err)
			}
			principal := requireAccess(t, f.store, credentials)
			if scope == "session" {
				err = f.store.RevokeSession(context.Background(), principal)
			} else {
				err = f.store.RevokeClient(context.Background(), credentials.Client.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.restart(t)
			requireInvalidAccess(t, f.store, credentials.AccessToken)
			requireInvalidAccess(t, f.store, rotated.AccessToken)
			for _, token := range []string{credentials.RefreshToken, rotated.RefreshToken} {
				got, err := f.store.Refresh(context.Background(), token)
				requireCredentialError(t, got, err, auth.ErrInvalidCredential)
				if challenge, err := f.store.RefreshCSRF(context.Background(), token); challenge != "" || !errors.Is(err, auth.ErrInvalidCredential) {
					t.Fatalf("revoked session obtained CSRF: %v", err)
				}
			}
			requireAccess(t, f.store, other)
			clients, err := f.store.ListClients(context.Background())
			if err != nil || len(clients) != 2 {
				t.Fatalf("client registrations lost on revocation: %v", err)
			}
			for _, client := range clients {
				if client.ID == credentials.Client.ID && client.RevokedAt.Valid != (scope == "client") {
					t.Fatal("session revocation altered client, or client revocation was not persisted")
				}
			}
			replacement := register(t, f, auth.Playback)
			if replacement.Client.ID == credentials.Client.ID || replacement.Client.Privileges != auth.Playback {
				t.Fatal("re-pairing resurrected old identity/grants")
			}
		})
	}
}

func TestIdentifiersAndRefreshAreNotBearerCredentials(t *testing.T) {
	f := newAuthFixture(t)
	code := issue(t, f, auth.Playback)
	credentials := redeem(t, f, code)
	for _, token := range []string{credentials.Client.ID, credentials.SessionID, credentials.RefreshToken, code.ID, code.Code, "", "Bearer " + credentials.AccessToken} {
		requireInvalidAccess(t, f.store, token)
	}
	requireAccess(t, f.store, credentials)
}

func TestMalformedPairingNameDoesNotConsumeCode(t *testing.T) {
	f := newAuthFixture(t)
	code := issue(t, f, auth.Playback)
	for _, name := range []string{"", " leading", "trailing ", "line\nbreak", "control\x00", strings.Repeat("界", 101), string([]byte{0xff})} {
		got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code.Code, name)
		requireCredentialError(t, got, err, auth.ErrInvalidInput)
	}
	got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code.Code, strings.Repeat("界", 100))
	if err != nil {
		t.Fatal("valid unicode name rejected:", err)
	}
	requireAccess(t, f.store, got)
}

func TestNewStoreRequiresExplicitInputsAndExistingCurrentSchema(t *testing.T) {
	f := newAuthFixture(t)
	for _, test := range []struct {
		name string
		open func() (*auth.Store, error)
	}{
		{"context", func() (*auth.Store, error) { return auth.NewStore(nil, f.db, f.clock.now, f.entropy) }},
		{"database", func() (*auth.Store, error) { return auth.NewStore(context.Background(), nil, f.clock.now, f.entropy) }},
		{"clock", func() (*auth.Store, error) { return auth.NewStore(context.Background(), f.db, nil, f.entropy) }},
		{"entropy", func() (*auth.Store, error) { return auth.NewStore(context.Background(), f.db, f.clock.now, nil) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, err := test.open()
			if !errors.Is(err, auth.ErrInvalidInput) || store != nil {
				t.Fatalf("missing explicit dependency did not fail closed: %v", err)
			}
		})
	}
	empty := openAuthDB(t, filepath.Join(t.TempDir(), "empty.sqlite"))
	store, err := auth.NewStore(context.Background(), empty, f.clock.now, f.entropy)
	if err == nil || store != nil {
		t.Fatal("empty database was accepted")
	}
	if scalar(t, empty, "SELECT count(*) FROM sqlite_schema") != 0 || scalar(t, empty, "PRAGMA user_version") != 0 {
		t.Fatal("NewStore initialized or migrated an empty database")
	}
	if err := empty.Close(); err != nil {
		t.Fatal(err)
	}
	if store, err := auth.NewStore(context.Background(), empty, f.clock.now, f.entropy); err == nil || store != nil {
		t.Fatal("closed database accepted")
	}
}

// Pairing currently creates one session per registration. Seed an additional
// valid persisted session to distinguish session-wide from client-wide revoke.
func siblingSession(t *testing.T, f *authFixture, original auth.Credentials) auth.Credentials {
	t.Helper()
	credentials := original
	credentials.SessionID = strings.Repeat("a", 32)
	if credentials.SessionID == original.SessionID {
		credentials.SessionID = strings.Repeat("b", 32)
	}
	credentials.AccessToken = fakeSecret(32, 0x71)
	credentials.RefreshToken = fakeSecret(32, 0x72)
	accessHash := sha256.Sum256([]byte("wmp-auth-v1\x00access\x00" + f.store.InstanceID() + "\x00" + credentials.AccessToken))
	refreshHash := sha256.Sum256([]byte("wmp-auth-v1\x00refresh\x00" + f.store.InstanceID() + "\x00" + credentials.RefreshToken))
	ctx := context.Background()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO auth_sessions
		(id, client_id, instance_id, created_at, expires_at, last_used_at, refresh_window, refresh_count)
		SELECT ?, client_id, instance_id, created_at, expires_at, last_used_at, refresh_window, 0
		FROM auth_sessions WHERE id = ?`, credentials.SessionID, original.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO auth_access_tokens (secret_hash, session_id, created_at, expires_at)
		VALUES (?, ?, ?, ?)`, accessHash[:], credentials.SessionID, f.clock.now().Unix(), credentials.AccessExpiresAt.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO auth_refresh_credentials (secret_hash, session_id, created_at)
		VALUES (?, ?, ?)`, refreshHash[:], credentials.SessionID, f.clock.now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return credentials
}

func TestSessionRevocationDoesNotRevokeSiblingButClientRevocationDoes(t *testing.T) {
	f := newAuthFixture(t)
	original := register(t, f, auth.Playback)
	sibling := siblingSession(t, f, original)
	otherClient := register(t, f, auth.Scan)
	principal := requireAccess(t, f.store, original)
	requireAccess(t, f.store, sibling)
	// A principal cannot use its own client ID to revoke another client's session.
	forged := principal
	forged.SessionID = otherClient.SessionID
	if err := f.store.RevokeSession(context.Background(), forged); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("session/client ownership not checked: %v", err)
	}
	requireAccess(t, f.store, otherClient)
	if err := f.store.RevokeSession(context.Background(), principal); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	requireInvalidAccess(t, f.store, original.AccessToken)
	requireAccess(t, f.store, sibling)
	rotated, err := f.store.Refresh(context.Background(), sibling.RefreshToken)
	if err != nil {
		t.Fatal("session revoke incorrectly invalidated a sibling session:", err)
	}
	if err := f.store.RevokeClient(context.Background(), original.Client.ID); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	requireInvalidAccess(t, f.store, sibling.AccessToken)
	requireInvalidAccess(t, f.store, rotated.AccessToken)
	got, err := f.store.Refresh(context.Background(), rotated.RefreshToken)
	requireCredentialError(t, got, err, auth.ErrInvalidCredential)
	requireAccess(t, f.store, otherClient)
}

func TestOperatorTargetsAreValidatedAndNeverInferred(t *testing.T) {
	f := newAuthFixture(t)
	credentials := register(t, f, auth.Playback)
	for _, id := range []string{"", "123", strings.Repeat("A", 32), strings.Repeat("g", 32)} {
		if err := f.store.RevokeCode(context.Background(), id); !errors.Is(err, auth.ErrInvalidInput) {
			t.Fatalf("invalid code ID accepted: %v", err)
		}
		if err := f.store.RevokeClient(context.Background(), id); !errors.Is(err, auth.ErrInvalidInput) {
			t.Fatalf("invalid client ID accepted: %v", err)
		}
	}
	unknown := strings.Repeat("f", 32)
	if unknown == credentials.Client.ID {
		t.Fatal("test requires an absent target")
	}
	if err := f.store.RevokeClient(context.Background(), unknown); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("unknown client target was not reported: %v", err)
	}
	if err := f.store.RevokeCode(context.Background(), unknown); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("unknown code target was not reported: %v", err)
	}
	if err := f.store.RevokeSession(context.Background(), auth.Principal{}); !errors.Is(err, auth.ErrInvalidInput) {
		t.Fatalf("missing session identity accepted: %v", err)
	}
	principal := requireAccess(t, f.store, credentials)
	principal.Client.InstanceID = strings.Repeat("0", 32)
	if principal.Client.InstanceID == f.store.InstanceID() {
		t.Fatal("test requires a foreign instance")
	}
	if err := f.store.RevokeSession(context.Background(), principal); !errors.Is(err, auth.ErrInvalidInput) {
		t.Fatalf("foreign principal accepted for session revocation: %v", err)
	}
	requireAccess(t, f.store, credentials)
}
