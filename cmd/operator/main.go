// Command operator manages authentication through an explicitly selected local
// database. Filesystem access is the operator boundary; there is no HTTP issuer.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"web-music-player/internal/auth"
)

const usage = `Usage:
  operator -database /absolute/existing/music.db issue -grant playback [-grant directories ...]
  operator -database /absolute/existing/music.db revoke-code -id PUBLIC_CODE_ID
  operator -database /absolute/existing/music.db clients list
  operator -database /absolute/existing/music.db revoke-client -id PUBLIC_CLIENT_ID
  operator -help

The database must be a regular, non-symlink, existing current-schema SQLite file.
No database is created, initialized, migrated, or configured for WAL. The server
may remain running. Filesystem permissions authorize these local operations.

Grants are explicit and independent: playback, directories, scan, admin.
Repeat -grant for each required privilege; no privilege implies another.
Issue prints JSON {id,code,expires_at}; protect terminal/output capture because
this is the only deliberate secret output. Codes expire after 10 minutes.
Revocation accepts only public IDs, never pairing codes or other credentials.
Clients list prints JSON identities, names, grants, and timestamps, never secrets.
`

type grants []string

func (g *grants) String() string { return strings.Join(*g, ",") }
func (g *grants) Set(value string) error {
	*g = append(*g, value)
	return nil
}

type command struct {
	database   string
	name       string
	id         string
	privileges auth.Privileges
}

type issuedCode struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Keep listing an explicit allowlist rather than serializing store records.
type listedClient struct {
	ID         string     `json:"id"`
	InstanceID string     `json:"instance_id"`
	Name       string     `json:"name"`
	Grants     []string   `json:"grants"`
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func newFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	// Flag errors can echo arbitrary argument values. Only static errors/help
	// may cross the operator output boundary.
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	return flags
}

func parseCommand(args []string) (command, error) {
	var cmd command
	root := newFlags("operator")
	root.StringVar(&cmd.database, "database", "", "absolute existing database path")
	if err := root.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return cmd, flag.ErrHelp
		}
		return cmd, errors.New("invalid operator flags; use -help")
	}
	rest := root.Args()
	if len(rest) == 0 {
		return cmd, errors.New("a command is required; use -help")
	}
	cmd.name, rest = rest[0], rest[1:]
	flags := newFlags(cmd.name)
	var explicitGrants grants
	switch cmd.name {
	case "issue":
		flags.Var(&explicitGrants, "grant", "explicit privilege; repeat for multiple grants")
	case "revoke-code", "revoke-client":
		flags.StringVar(&cmd.id, "id", "", "public identifier")
	case "clients":
		if len(rest) == 1 && (rest[0] == "-help" || rest[0] == "--help" || rest[0] == "-h") {
			return cmd, flag.ErrHelp
		}
		if len(rest) == 0 || rest[0] != "list" {
			return cmd, errors.New("clients requires the list subcommand; use -help")
		}
		rest = rest[1:]
	default:
		return cmd, errors.New("unknown operator command; use -help")
	}
	if err := flags.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return cmd, flag.ErrHelp
		}
		return cmd, errors.New("invalid command flags; use -help")
	}
	if flags.NArg() != 0 {
		return cmd, errors.New("unexpected command arguments; use -help")
	}
	if cmd.database == "" || !filepath.IsAbs(cmd.database) {
		return cmd, errors.New("-database must explicitly name an absolute existing current-schema SQLite file")
	}
	if cmd.name == "issue" {
		var err error
		cmd.privileges, err = auth.ParsePrivileges(explicitGrants)
		if err != nil {
			return cmd, errors.New("issue requires one or more explicit -grant values: playback, directories, scan, admin")
		}
	}
	if (cmd.name == "revoke-code" || cmd.name == "revoke-client") && !publicID(cmd.id) {
		return cmd, errors.New("-id must be a public identifier: 32 lowercase hexadecimal characters, not a credential")
	}
	return cmd, nil
}

func publicID(id string) bool {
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

func run(ctx context.Context, args []string, out io.Writer) error {
	return execute(ctx, args, out, time.Now, rand.Reader)
}

func execute(ctx context.Context, args []string, out io.Writer, now func() time.Time, entropy io.Reader) (returnErr error) {
	if ctx == nil || out == nil || now == nil || entropy == nil {
		return errors.New("operator context, output, clock, and entropy source are required")
	}
	cmd, err := parseCommand(args)
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(out, usage); err != nil {
			return errors.New("cannot write operator help; check the output destination")
		}
		return nil
	}
	if err != nil {
		return err
	}
	info, err := os.Lstat(cmd.database)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("database must be an accessible existing regular file, not a symlink; check -database and filesystem permissions")
	}
	location := url.URL{Scheme: "file", Path: cmd.database}
	query := location.Query()
	query.Set("mode", "rw") // Never create an absent database, even after a path race.
	query.Set("_foreign_keys", "on")
	query.Set("_busy_timeout", "5000")
	location.RawQuery = query.Encode()
	db, err := sql.Open("sqlite3", location.String())
	if err != nil {
		return errors.New("cannot open existing database; check -database and filesystem permissions")
	}
	defer func() { returnErr = errors.Join(returnErr, closeDatabase(db)) }()
	db.SetMaxOpenConns(1)
	store, err := auth.NewStore(ctx, db, now, entropy)
	if err != nil {
		return errors.New("cannot validate current authentication schema; select an accessible current-schema database (operator never migrates)")
	}
	return executeCommand(ctx, cmd, store, out)
}

func closeDatabase(db io.Closer) error {
	if err := db.Close(); err != nil {
		return errors.New("database close failed; verify database health before retrying")
	}
	return nil
}

func executeCommand(ctx context.Context, cmd command, store *auth.Store, out io.Writer) error {
	switch cmd.name {
	case "issue":
		code, err := store.IssueCode(ctx, cmd.privileges)
		if err != nil {
			return errors.New("cannot issue pairing code; check database writability, lock contention, and system entropy")
		}
		if err := json.NewEncoder(out).Encode(issuedCode{ID: code.ID, Code: code.Code, ExpiresAt: code.ExpiresAt}); err != nil {
			return errors.New("cannot write issuance output; protect partial output, revoke by public ID if available, and issue a new code")
		}
	case "revoke-code", "revoke-client":
		var err error
		if cmd.name == "revoke-code" {
			err = store.RevokeCode(ctx, cmd.id)
		} else {
			err = store.RevokeClient(ctx, cmd.id)
		}
		if errors.Is(err, auth.ErrNotFound) {
			return errors.New("public identifier not found; check the target database and public ID")
		}
		if err != nil {
			return errors.New("cannot revoke target; check the public ID, database writability, and lock contention")
		}
	case "clients":
		clients, err := store.ListClients(ctx)
		if err != nil {
			return errors.New("cannot list clients; check database health and lock contention")
		}
		listed := make([]listedClient, 0, len(clients))
		for _, client := range clients {
			var revokedAt *time.Time
			if client.RevokedAt.Valid {
				timestamp := time.Unix(client.RevokedAt.Int64, 0).UTC()
				revokedAt = &timestamp
			}
			listed = append(listed, listedClient{
				ID: client.ID, InstanceID: client.InstanceID, Name: client.Name,
				Grants: client.Privileges.Names(), CreatedAt: time.Unix(client.CreatedAt, 0).UTC(), RevokedAt: revokedAt,
			})
		}
		if err := json.NewEncoder(out).Encode(listed); err != nil {
			return errors.New("cannot write client listing; check the output destination")
		}
	default:
		return errors.New("unknown operator command; use -help")
	}
	return nil
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		// run returns only static, actionable messages, never underlying errors
		// that might contain SQL arguments, credentials, or hostile flag values.
		log.SetFlags(0)
		log.Print(err)
		os.Exit(1)
	}
}
