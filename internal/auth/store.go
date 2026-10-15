// Package auth owns instance-bound opaque credentials. It never uses the
// process-global model database or treats a client identifier as a credential.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"web-music-player/internal/models"
)

const (
	PairingLifetime       = 10 * time.Minute
	AccessLifetime        = 5 * time.Minute
	SessionLifetime       = 30 * 24 * time.Hour
	IdleLifetime          = 7 * 24 * time.Hour
	RefreshConflictWindow = 10 * time.Second
	MaxPairingFailures    = 5
	MaxRefreshesPerMinute = 12
)

var (
	ErrInvalidCredential = errors.New("invalid or expired credential")
	ErrInvalidInput      = errors.New("invalid authentication input")
	ErrRefreshConflict   = errors.New("refresh already rotated; obtain a fresh CSRF challenge before retrying")
	ErrRateLimited       = errors.New("authentication rate limit exceeded")
	ErrNotFound          = errors.New("operator target not found")
)

type Privileges uint8

const (
	Playback Privileges = 1 << iota
	Directories
	Scan
	Admin
)

func ParsePrivileges(names []string) (Privileges, error) {
	var result Privileges
	for _, name := range names {
		switch name {
		case "playback":
			result |= Playback
		case "directories":
			result |= Directories
		case "scan":
			result |= Scan
		case "admin":
			result |= Admin
		default:
			return 0, ErrInvalidInput
		}
	}
	if !result.valid() {
		return 0, ErrInvalidInput
	}
	return result, nil
}

func (p Privileges) valid() bool { return p > 0 && p <= Playback|Directories|Scan|Admin }
func (p Privileges) Includes(required Privileges) bool {
	return required.valid() && p.valid() && p&required == required
}
func (p Privileges) Names() []string {
	result := make([]string, 0, 4)
	for _, grant := range []struct {
		bit  Privileges
		name string
	}{
		{Playback, "playback"}, {Directories, "directories"}, {Scan, "scan"}, {Admin, "admin"},
	} {
		if p&grant.bit != 0 {
			result = append(result, grant.name)
		}
	}
	return result
}

type Client struct {
	ID         string
	InstanceID string
	Name       string
	Privileges Privileges
	CreatedAt  int64
	RevokedAt  sql.NullInt64
}

type Principal struct {
	Client    Client
	SessionID string
}

// Credentials is an internal result, not an HTTP response. In particular the
// refresh credential must only leave the browser API in a Secure cookie.
type Credentials struct {
	Client           Client
	SessionID        string
	AccessToken      string
	AccessExpiresAt  time.Time
	RefreshToken     string
	RefreshExpiresAt time.Time
	SessionExpiresAt time.Time
}

type PairingCode struct {
	ID        string
	Code      string
	ExpiresAt time.Time
}

type Store struct {
	db         *sql.DB
	instanceID string
	now        func() time.Time
	entropy    io.Reader
	entropyMu  sync.Mutex
}

func NewStore(ctx context.Context, db *sql.DB, now func() time.Time, entropy io.Reader) (*Store, error) {
	if ctx == nil || db == nil || now == nil || entropy == nil {
		return nil, ErrInvalidInput
	}
	inspection, err := models.InspectDatabase(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("inspect authentication database: %w", err)
	}
	if inspection.Kind != models.DatabaseCurrent {
		return nil, errors.New("authentication requires an existing current-schema database")
	}
	instanceID, err := models.GetBackendInstanceID(ctx, db)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, instanceID: instanceID, now: now, entropy: entropy}, nil
}

func (s *Store) InstanceID() string { return s.instanceID }

func (s *Store) random(bytes int, identifier bool) (string, error) {
	data := make([]byte, bytes)
	s.entropyMu.Lock()
	_, err := io.ReadFull(s.entropy, data)
	s.entropyMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("generate authentication entropy: %w", err)
	}
	if identifier {
		return hex.EncodeToString(data), nil
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func (s *Store) digest(kind, credential string) [32]byte {
	return sha256.Sum256([]byte("wmp-auth-v1\x00" + kind + "\x00" + s.instanceID + "\x00" + credential))
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validSecret(secret string, size int) bool {
	if len(secret) != base64.RawURLEncoding.EncodedLen(size) {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(secret)
	return err == nil && len(decoded) == size && base64.RawURLEncoding.EncodeToString(decoded) == secret
}

func validName(name string) bool {
	if !utf8.ValidString(name) || strings.TrimSpace(name) != name || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 100 {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

func (s *Store) timestamp() (int64, error) {
	now := s.now().Unix()
	if now < 0 {
		return 0, errors.New("authentication clock precedes Unix epoch")
	}
	return now, nil
}

func (s *Store) IssueCode(ctx context.Context, privileges Privileges) (PairingCode, error) {
	if !privileges.valid() {
		return PairingCode{}, ErrInvalidInput
	}
	id, err := s.random(16, true)
	if err != nil {
		return PairingCode{}, err
	}
	secret, err := s.random(16, false)
	if err != nil {
		return PairingCode{}, err
	}
	digest := s.digest("pairing", secret)
	var expiry int64
	err = s.write(ctx, func(conn *sql.Conn) error {
		now, err := s.timestamp()
		if err != nil {
			return err
		}
		expiry = now + int64(PairingLifetime/time.Second)
		_, err = conn.ExecContext(ctx, `INSERT INTO auth_pairing_codes
			(id, instance_id, secret_hash, privileges, created_at, expires_at, failed_attempts)
			VALUES (?, ?, ?, ?, ?, ?, 0)`, id, s.instanceID, digest[:], privileges, now, expiry)
		return err
	})
	if err != nil {
		return PairingCode{}, err
	}
	return PairingCode{ID: id, Code: id + "." + secret, ExpiresAt: time.Unix(expiry, 0).UTC()}, nil
}

func (s *Store) RevokeCode(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrInvalidInput
	}
	return s.write(ctx, func(conn *sql.Conn) error {
		now, err := s.timestamp()
		if err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `UPDATE auth_pairing_codes SET revoked_at = COALESCE(revoked_at, ?)
			WHERE id = ? AND instance_id = ?`, now, id, s.instanceID)
		return changedTarget(result, err)
	})
}

func changedTarget(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) Redeem(ctx context.Context, instanceID, code, name string) (Credentials, error) {
	if instanceID != s.instanceID {
		return Credentials{}, ErrInvalidCredential
	}
	if !validName(name) || len(code) > 128 {
		return Credentials{}, ErrInvalidInput
	}
	id, secret, found := strings.Cut(code, ".")
	if !found || !validID(id) {
		return Credentials{}, ErrInvalidCredential
	}
	var credentials Credentials
	outcome := ErrInvalidCredential
	err := s.write(ctx, func(conn *sql.Conn) error {
		now, err := s.timestamp()
		if err != nil {
			return err
		}
		var expected []byte
		var privileges Privileges
		var created, expires int64
		var failures int
		var consumed, revoked sql.NullInt64
		err = conn.QueryRowContext(ctx, `SELECT secret_hash, privileges, created_at, expires_at, failed_attempts, consumed_at, revoked_at
			FROM auth_pairing_codes WHERE id = ? AND instance_id = ?`, id, s.instanceID).
			Scan(&expected, &privileges, &created, &expires, &failures, &consumed, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if now < created || now >= expires || failures >= MaxPairingFailures || consumed.Valid || revoked.Valid {
			return nil
		}
		supplied := s.digest("pairing", secret)
		if subtle.ConstantTimeCompare(expected, supplied[:]) != 1 || !validSecret(secret, 16) {
			_, err := conn.ExecContext(ctx, "UPDATE auth_pairing_codes SET failed_attempts = failed_attempts + 1 WHERE id = ?", id)
			return err
		}
		clientID, err := s.random(16, true)
		if err != nil {
			return err
		}
		client := Client{ID: clientID, InstanceID: s.instanceID, Name: name, Privileges: privileges, CreatedAt: now}
		if _, err := conn.ExecContext(ctx, `INSERT INTO auth_clients (id, instance_id, name, privileges, created_at)
			VALUES (?, ?, ?, ?, ?)`, clientID, s.instanceID, name, privileges, now); err != nil {
			return err
		}
		credentials, err = s.newSession(ctx, conn, client, now)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "UPDATE auth_pairing_codes SET consumed_at = ? WHERE id = ?", now, id); err != nil {
			return err
		}
		outcome = nil
		return nil
	})
	if err != nil {
		return Credentials{}, fmt.Errorf("redeem pairing code: %w", err)
	}
	if outcome != nil {
		return Credentials{}, outcome
	}
	return credentials, nil
}

func (s *Store) newSession(ctx context.Context, conn *sql.Conn, client Client, now int64) (Credentials, error) {
	id, err := s.random(16, true)
	if err != nil {
		return Credentials{}, err
	}
	expires := now + int64(SessionLifetime/time.Second)
	if _, err := conn.ExecContext(ctx, `INSERT INTO auth_sessions
		(id, client_id, instance_id, created_at, expires_at, last_used_at, refresh_window, refresh_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0)`, id, client.ID, s.instanceID, now, expires, now, now/60*60); err != nil {
		return Credentials{}, err
	}
	return s.issueCredentials(ctx, conn, client, id, now, expires)
}

func (s *Store) issueCredentials(ctx context.Context, conn *sql.Conn, client Client, sessionID string, now, sessionExpiry int64) (Credentials, error) {
	access, err := s.random(32, false)
	if err != nil {
		return Credentials{}, err
	}
	refresh, err := s.random(32, false)
	if err != nil {
		return Credentials{}, err
	}
	accessDigest, refreshDigest := s.digest("access", access), s.digest("refresh", refresh)
	accessExpiry := min(now+int64(AccessLifetime/time.Second), sessionExpiry)
	if _, err := conn.ExecContext(ctx, `INSERT INTO auth_access_tokens (secret_hash, session_id, created_at, expires_at)
		VALUES (?, ?, ?, ?)`, accessDigest[:], sessionID, now, accessExpiry); err != nil {
		return Credentials{}, err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO auth_refresh_credentials (secret_hash, session_id, created_at)
		VALUES (?, ?, ?)`, refreshDigest[:], sessionID, now); err != nil {
		return Credentials{}, err
	}
	return Credentials{Client: client, SessionID: sessionID, AccessToken: access, AccessExpiresAt: time.Unix(accessExpiry, 0).UTC(),
		RefreshToken: refresh, RefreshExpiresAt: time.Unix(min(now+int64(IdleLifetime/time.Second), sessionExpiry), 0).UTC(),
		SessionExpiresAt: time.Unix(sessionExpiry, 0).UTC()}, nil
}

type sessionRecord struct {
	principal                    Principal
	created, expires, lastUsed   int64
	revoked, clientRevoked, used sql.NullInt64
	window                       int64
	count                        int
}

func (r sessionRecord) active(now int64) bool {
	return !r.revoked.Valid && !r.clientRevoked.Valid && now >= r.created && now >= r.lastUsed && now < r.expires && now < r.lastUsed+int64(IdleLifetime/time.Second) && r.principal.Client.Privileges.valid()
}

func (s *Store) Authenticate(ctx context.Context, token string) (Principal, error) {
	if ctx == nil {
		return Principal{}, ErrInvalidInput
	}
	if !validSecret(token, 32) {
		return Principal{}, ErrInvalidCredential
	}
	digest := s.digest("access", token)
	var row sessionRecord
	var accessCreated, accessExpires int64
	err := s.db.QueryRowContext(ctx, `SELECT c.id, c.instance_id, c.name, c.privileges, c.created_at, c.revoked_at,
		s.id, s.created_at, s.expires_at, s.last_used_at, s.revoked_at, a.created_at, a.expires_at
		FROM auth_access_tokens a JOIN auth_sessions s ON s.id = a.session_id
		JOIN auth_clients c ON c.id = s.client_id AND c.instance_id = s.instance_id
		WHERE a.secret_hash = ? AND s.instance_id = ?`, digest[:], s.instanceID).
		Scan(&row.principal.Client.ID, &row.principal.Client.InstanceID, &row.principal.Client.Name, &row.principal.Client.Privileges,
			&row.principal.Client.CreatedAt, &row.clientRevoked, &row.principal.SessionID, &row.created, &row.expires, &row.lastUsed, &row.revoked, &accessCreated, &accessExpires)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, ErrInvalidCredential
	}
	if err != nil {
		return Principal{}, fmt.Errorf("validate access credential: %w", err)
	}
	now, err := s.timestamp()
	if err != nil {
		return Principal{}, err
	}
	if !row.active(now) || now < accessCreated || now >= accessExpires {
		return Principal{}, ErrInvalidCredential
	}
	return row.principal, nil
}

func (s *Store) readRefresh(ctx context.Context, queryer refreshQuerier, token string) (sessionRecord, error) {
	digest := s.digest("refresh", token)
	var row sessionRecord
	err := queryer.QueryRowContext(ctx, `SELECT c.id, c.instance_id, c.name, c.privileges, c.created_at, c.revoked_at,
		s.id, s.created_at, s.expires_at, s.last_used_at, s.revoked_at, s.refresh_window, s.refresh_count, r.used_at
		FROM auth_refresh_credentials r JOIN auth_sessions s ON s.id = r.session_id
		JOIN auth_clients c ON c.id = s.client_id AND c.instance_id = s.instance_id
		WHERE r.secret_hash = ? AND s.instance_id = ?`, digest[:], s.instanceID).
		Scan(&row.principal.Client.ID, &row.principal.Client.InstanceID, &row.principal.Client.Name, &row.principal.Client.Privileges,
			&row.principal.Client.CreatedAt, &row.clientRevoked, &row.principal.SessionID, &row.created, &row.expires, &row.lastUsed, &row.revoked, &row.window, &row.count, &row.used)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionRecord{}, ErrInvalidCredential
	}
	return row, err
}

type refreshQuerier interface {
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}

func (s *Store) RefreshCSRF(ctx context.Context, token string) (string, error) {
	if ctx == nil {
		return "", ErrInvalidInput
	}
	if !validSecret(token, 32) {
		return "", ErrInvalidCredential
	}
	row, err := s.readRefresh(ctx, s.db, token)
	if err != nil {
		return "", err
	}
	now, err := s.timestamp()
	if err != nil {
		return "", err
	}
	if !row.active(now) || row.used.Valid {
		return "", ErrInvalidCredential
	}
	return s.csrf(token), nil
}

func (s *Store) csrf(token string) string {
	digest := s.digest("csrf", token)
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func (s *Store) VerifyCSRF(token, csrf string) bool {
	return validSecret(token, 32) && subtle.ConstantTimeCompare([]byte(s.csrf(token)), []byte(csrf)) == 1
}

func (s *Store) Refresh(ctx context.Context, token string) (Credentials, error) {
	if !validSecret(token, 32) {
		return Credentials{}, ErrInvalidCredential
	}
	var credentials Credentials
	outcome := ErrInvalidCredential
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := s.readRefresh(ctx, conn, token)
		if errors.Is(err, ErrInvalidCredential) {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := s.timestamp()
		if err != nil {
			return err
		}
		if !row.active(now) {
			return nil
		}
		if row.used.Valid {
			if now < row.used.Int64+int64(RefreshConflictWindow/time.Second) {
				outcome = ErrRefreshConflict
				return nil
			}
			_, err := conn.ExecContext(ctx, "UPDATE auth_sessions SET revoked_at = ? WHERE id = ?", now, row.principal.SessionID)
			return err
		}
		window := now / 60 * 60
		count := row.count
		if window != row.window {
			count = 0
		}
		if count >= MaxRefreshesPerMinute {
			outcome = ErrRateLimited
			return nil
		}
		digest := s.digest("refresh", token)
		if _, err := conn.ExecContext(ctx, "UPDATE auth_refresh_credentials SET used_at = ? WHERE secret_hash = ?", now, digest[:]); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE auth_sessions SET last_used_at = ?, refresh_window = ?, refresh_count = ? WHERE id = ?`, now, window, count+1, row.principal.SessionID); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "DELETE FROM auth_access_tokens WHERE session_id = ? AND expires_at <= ?", row.principal.SessionID, now); err != nil {
			return err
		}
		credentials, err = s.issueCredentials(ctx, conn, row.principal.Client, row.principal.SessionID, now, row.expires)
		if err != nil {
			return err
		}
		outcome = nil
		return nil
	})
	if err != nil {
		return Credentials{}, fmt.Errorf("rotate refresh credential: %w", err)
	}
	if outcome != nil {
		return Credentials{}, outcome
	}
	return credentials, nil
}

func (s *Store) RevokeSession(ctx context.Context, principal Principal) error {
	if !validID(principal.SessionID) || !validID(principal.Client.ID) || principal.Client.InstanceID != s.instanceID {
		return ErrInvalidInput
	}
	return s.write(ctx, func(conn *sql.Conn) error {
		now, err := s.timestamp()
		if err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `UPDATE auth_sessions SET revoked_at = COALESCE(revoked_at, ?)
			WHERE id = ? AND client_id = ? AND instance_id = ?`, now, principal.SessionID, principal.Client.ID, s.instanceID)
		return changedTarget(result, err)
	})
}

func (s *Store) RevokeClient(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrInvalidInput
	}
	return s.write(ctx, func(conn *sql.Conn) error {
		now, err := s.timestamp()
		if err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `UPDATE auth_clients SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ? AND instance_id = ?`, now, id, s.instanceID)
		return changedTarget(result, err)
	})
}

func (s *Store) ListClients(ctx context.Context) ([]Client, error) {
	if ctx == nil {
		return nil, ErrInvalidInput
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, instance_id, name, privileges, created_at, revoked_at FROM auth_clients WHERE instance_id = ? ORDER BY created_at, id`, s.instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	clients := make([]Client, 0)
	for rows.Next() {
		var client Client
		if err := rows.Scan(&client.ID, &client.InstanceID, &client.Name, &client.Privileges, &client.CreatedAt, &client.RevokedAt); err != nil {
			return nil, err
		}
		clients = append(clients, client)
	}
	return clients, rows.Err()
}
