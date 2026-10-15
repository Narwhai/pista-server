package models

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func TestAuthSchemaRecognitionComparesCompleteDefinitions(t *testing.T) {
	for _, test := range []struct {
		table string
		from  string
		to    string
	}{
		{"auth_pairing_codes", "length(id) = 32", "length(id) >= 1"},
		{"auth_pairing_codes", "typeof(id) = 'text' AND ", ""},
		{"auth_pairing_codes", "id NOT GLOB '*[^0-9a-f]*'", "id NOT GLOB '*[^0-9A-Fa-f]*'"},
		{"auth_pairing_codes", "typeof(secret_hash) = 'blob' AND ", ""},
		{"auth_pairing_codes", "length(secret_hash) = 32", "length(secret_hash) > 0"},
		{"auth_pairing_codes", "privileges BETWEEN 1 AND 15", "privileges BETWEEN 0 AND 15"},
		{"auth_pairing_codes", "created_at >= 0", "created_at >= -1"},
		{"auth_pairing_codes", "expires_at > created_at", "expires_at >= created_at"},
		{"auth_pairing_codes", "failed_attempts BETWEEN 0 AND 5", "failed_attempts BETWEEN 0 AND 6"},
		{"auth_pairing_codes", "BLOB NOT NULL UNIQUE", "BLOB NOT NULL"},
		{"auth_pairing_codes", "REFERENCES backend_instance(instance_id)", "REFERENCES backend_instance(instance_id) ON DELETE CASCADE"},
		{"auth_clients", "length(id) = 32", "length(id) >= 1"},
		{"auth_clients", "typeof(id) = 'text' AND ", ""},
		{"auth_clients", "length(name) BETWEEN 1 AND 100", "length(name) BETWEEN 0 AND 100"},
		{"auth_clients", "privileges BETWEEN 1 AND 15", "privileges BETWEEN 1 AND 16"},
		{"auth_clients", "created_at >= 0", "created_at >= -1"},
		{"auth_clients", "UNIQUE(id, instance_id)", "UNIQUE(instance_id, id)"},
		{"auth_clients", "name TEXT NOT NULL", "name TEXT"},
		{"auth_sessions", "length(id) = 32", "length(id) >= 1"},
		{"auth_sessions", "typeof(id) = 'text' AND ", ""},
		{"auth_sessions", "created_at >= 0", "created_at >= -1"},
		{"auth_sessions", "expires_at > created_at", "expires_at >= created_at"},
		{"auth_sessions", "last_used_at >= created_at", "last_used_at >= 0"},
		{"auth_sessions", "refresh_window >= 0", "refresh_window >= -1"},
		{"auth_sessions", "refresh_count BETWEEN 0 AND 12", "refresh_count BETWEEN 0 AND 13"},
		{"auth_sessions", "FOREIGN KEY (client_id, instance_id) REFERENCES auth_clients(id, instance_id)", "FOREIGN KEY (client_id) REFERENCES auth_clients(id)"},
		{"auth_sessions", "ON DELETE CASCADE", "ON DELETE SET NULL"},
		{"auth_access_tokens", "typeof(secret_hash) = 'blob' AND ", ""},
		{"auth_access_tokens", "length(secret_hash) = 32", "length(secret_hash) > 0"},
		{"auth_access_tokens", "PRIMARY KEY NOT NULL", "PRIMARY KEY"},
		{"auth_access_tokens", "created_at >= 0", "created_at >= -1"},
		{"auth_access_tokens", "expires_at > created_at", "expires_at >= created_at"},
		{"auth_access_tokens", "ON DELETE CASCADE", "ON DELETE SET NULL"},
		{"auth_refresh_credentials", "typeof(secret_hash) = 'blob' AND ", ""},
		{"auth_refresh_credentials", "length(secret_hash) = 32", "length(secret_hash) > 0"},
		{"auth_refresh_credentials", "PRIMARY KEY NOT NULL", "PRIMARY KEY"},
		{"auth_refresh_credentials", "created_at >= 0", "created_at >= -1"},
		{"auth_refresh_credentials", "ON DELETE CASCADE", "ON DELETE SET NULL"},
	} {
		t.Run(test.table+"/"+test.from, func(t *testing.T) {
			db := newCurrentSchemaTestDatabase(t)
			replaceAuthTableDefinition(t, db, test.table, test.from, test.to)
			assertAuthSchemaRejectedWithoutMutation(t, db)
		})
	}
}

func replaceAuthTableDefinition(t *testing.T, db *sql.DB, table, from, to string) {
	t.Helper()
	var ddl string
	if err := db.QueryRow("SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = ?", table).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if strings.Count(ddl, from) != 1 {
		t.Fatalf("table %s must contain exactly one mutation anchor %q", table, from)
	}
	rows, err := db.Query("SELECT sql FROM sqlite_schema WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL ORDER BY name", table)
	if err != nil {
		t.Fatal(err)
	}
	var indexes []string
	for rows.Next() {
		var index string
		if err := rows.Scan(&index); err != nil {
			t.Fatal(err)
		}
		indexes = append(indexes, index)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE " + table + ";" + strings.Replace(ddl, from, to, 1) + ";" + strings.Join(indexes, ";")); err != nil {
		t.Fatal(err)
	}
}

func assertAuthSchemaRejectedWithoutMutation(t *testing.T, db *sql.DB) {
	t.Helper()
	before := readMigrationState(t, db)
	if _, err := InspectDatabase(context.Background(), db); err == nil {
		t.Fatal("recognized a changed auth schema")
	}
	if err := InitializeSchema(context.Background(), db); err == nil {
		t.Fatal("repaired a changed auth schema")
	}
	if after := readMigrationState(t, db); after != before {
		t.Fatal("rejected auth schema was mutated")
	}
}

func TestAuthRefreshCurrentIndexRecognitionIsStrict(t *testing.T) {
	for _, replacement := range []string{
		"",
		"CREATE INDEX idx_auth_refresh_credentials_current ON auth_refresh_credentials(session_id) WHERE used_at IS NULL",
		"CREATE UNIQUE INDEX idx_auth_refresh_credentials_current ON auth_refresh_credentials(session_id) WHERE used_at IS NOT NULL",
		"CREATE UNIQUE INDEX idx_auth_refresh_credentials_current ON auth_refresh_credentials(secret_hash) WHERE used_at IS NULL",
		"CREATE UNIQUE INDEX idx_auth_refresh_credentials_current ON auth_refresh_credentials(session_id)",
	} {
		t.Run(replacement, func(t *testing.T) {
			db := newCurrentSchemaTestDatabase(t)
			if _, err := db.Exec("DROP INDEX idx_auth_refresh_credentials_current;" + replacement); err != nil {
				t.Fatal(err)
			}
			assertAuthSchemaRejectedWithoutMutation(t, db)
		})
	}
}

func insertValidAuthConstraintRows(t *testing.T, db *sql.DB) {
	t.Helper()
	id, err := GetBackendInstanceID(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO auth_pairing_codes
		(id, instance_id, secret_hash, privileges, created_at, expires_at, failed_attempts)
		VALUES ('33333333333333333333333333333333', ?, zeroblob(32), 15, 100, 101, 0)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO auth_clients (id, instance_id, name, privileges, created_at)
		VALUES ('11111111111111111111111111111111', ?, 'Synthetic client', 1, 100)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO auth_sessions
		(id, client_id, instance_id, created_at, expires_at, last_used_at, refresh_window, refresh_count)
		VALUES ('22222222222222222222222222222222', '11111111111111111111111111111111', ?, 100, 101, 100, 0, 0)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO auth_access_tokens (secret_hash, session_id, created_at, expires_at)
		VALUES (zeroblob(32), '22222222222222222222222222222222', 100, 101);
		INSERT INTO auth_refresh_credentials (secret_hash, session_id, created_at)
		VALUES (zeroblob(32), '22222222222222222222222222222222', 100);
	`); err != nil {
		t.Fatal(err)
	}
}

func TestAuthStorageRejectsInvalidValues(t *testing.T) {
	db := newCurrentSchemaTestDatabase(t)
	insertValidAuthConstraintRows(t, db)
	for _, table := range []string{"auth_pairing_codes", "auth_clients", "auth_sessions"} {
		for _, value := range []string{"NULL", "zeroblob(32)", "'short'", "'ABCDEF0123456789abcdef0123456789'", "'gggggggggggggggggggggggggggggggg'"} {
			if _, err := db.Exec("UPDATE " + table + " SET id = " + value); err == nil {
				t.Fatalf("accepted invalid %s.id = %s", table, value)
			}
		}
	}
	for _, table := range []string{"auth_pairing_codes", "auth_access_tokens", "auth_refresh_credentials"} {
		for _, value := range []string{"NULL", "zeroblob(31)", "zeroblob(33)", "'0123456789abcdef0123456789abcdef'"} {
			if _, err := db.Exec("UPDATE " + table + " SET secret_hash = " + value); err == nil {
				t.Fatalf("accepted invalid %s.secret_hash = %s", table, value)
			}
		}
	}
	for _, table := range []string{"auth_pairing_codes", "auth_clients", "auth_sessions", "auth_access_tokens", "auth_refresh_credentials"} {
		for _, value := range []string{"NULL", "-1"} {
			if _, err := db.Exec("UPDATE " + table + " SET created_at = " + value); err == nil {
				t.Fatalf("accepted invalid %s.created_at = %s", table, value)
			}
		}
	}
	for _, statement := range []string{
		"UPDATE auth_pairing_codes SET privileges = 0",
		"UPDATE auth_pairing_codes SET privileges = 16",
		"UPDATE auth_pairing_codes SET expires_at = created_at",
		"UPDATE auth_pairing_codes SET failed_attempts = -1",
		"UPDATE auth_pairing_codes SET failed_attempts = 6",
		"UPDATE auth_pairing_codes SET instance_id = 'ffffffffffffffffffffffffffffffff'",
		"UPDATE auth_clients SET name = ''",
		"UPDATE auth_clients SET name = replace(hex(zeroblob(51)), '0', 'x')",
		"UPDATE auth_clients SET privileges = 0",
		"UPDATE auth_clients SET privileges = 16",
		"UPDATE auth_clients SET instance_id = 'ffffffffffffffffffffffffffffffff'",
		"UPDATE auth_sessions SET client_id = 'ffffffffffffffffffffffffffffffff'",
		"UPDATE auth_sessions SET instance_id = 'ffffffffffffffffffffffffffffffff'",
		"UPDATE auth_sessions SET expires_at = created_at",
		"UPDATE auth_sessions SET last_used_at = created_at - 1",
		"UPDATE auth_sessions SET refresh_window = -1",
		"UPDATE auth_sessions SET refresh_count = -1",
		"UPDATE auth_sessions SET refresh_count = 13",
		"UPDATE auth_access_tokens SET expires_at = created_at",
		"UPDATE auth_access_tokens SET session_id = 'ffffffffffffffffffffffffffffffff'",
		"UPDATE auth_refresh_credentials SET session_id = 'ffffffffffffffffffffffffffffffff'",
		"INSERT INTO auth_pairing_codes SELECT '44444444444444444444444444444444', instance_id, secret_hash, privileges, created_at, expires_at, failed_attempts, consumed_at, revoked_at FROM auth_pairing_codes",
		"INSERT INTO auth_clients SELECT * FROM auth_clients",
		"INSERT INTO auth_sessions SELECT * FROM auth_sessions",
		"INSERT INTO auth_access_tokens SELECT * FROM auth_access_tokens",
		"INSERT INTO auth_refresh_credentials SELECT * FROM auth_refresh_credentials",
		"UPDATE backend_instance SET instance_id = 'ffffffffffffffffffffffffffffffff'",
	} {
		if _, err := db.Exec(statement); err == nil {
			t.Fatalf("accepted invalid auth data: %s", statement)
		}
	}
	// Inclusive bounds and nullable lifecycle markers are valid.
	if _, err := db.Exec(`UPDATE auth_pairing_codes SET failed_attempts = 5, privileges = 1, consumed_at = 101, revoked_at = 101;
		UPDATE auth_clients SET privileges = 15, name = replace(hex(zeroblob(50)), '0', 'x'), revoked_at = 101;
		UPDATE auth_sessions SET refresh_count = 12, last_used_at = 101, revoked_at = 101;`); err != nil {
		t.Fatalf("rejected valid auth boundaries: %v", err)
	}
}

func TestAuthRefreshIndexAndCascades(t *testing.T) {
	for _, deletion := range []string{"DELETE FROM auth_sessions", "DELETE FROM auth_clients"} {
		t.Run(deletion, func(t *testing.T) {
			db := newCurrentSchemaTestDatabase(t)
			insertValidAuthConstraintRows(t, db)
			insert := `INSERT INTO auth_refresh_credentials (secret_hash, session_id, created_at)
				VALUES (CAST(replace(hex(zeroblob(16)), '0', '1') AS BLOB), '22222222222222222222222222222222', 100)`
			if _, err := db.Exec(insert); err == nil {
				t.Fatal("allowed two unspent refresh credentials for one session")
			}
			if _, err := db.Exec("UPDATE auth_refresh_credentials SET used_at = 101;" + insert); err != nil {
				t.Fatalf("cannot retain spent credential during rotation: %v", err)
			}
			if _, err := db.Exec(`UPDATE auth_refresh_credentials SET used_at = 101;
				INSERT INTO auth_refresh_credentials (secret_hash, session_id, created_at)
				VALUES (CAST(replace(hex(zeroblob(16)), '0', '2') AS BLOB), '22222222222222222222222222222222', 100)`); err != nil {
				t.Fatalf("cannot retain multiple spent tombstones: %v", err)
			}
			if _, err := db.Exec(deletion); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"auth_sessions", "auth_access_tokens", "auth_refresh_credentials"} {
				var count int
				if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("cascade left %s rows: %d, %v", table, count, err)
				}
			}
			var codes int
			if err := db.QueryRow("SELECT COUNT(*) FROM auth_pairing_codes").Scan(&codes); err != nil || codes != 1 {
				t.Fatalf("cascade changed independent pairing code: %d, %v", codes, err)
			}
		})
	}
}
