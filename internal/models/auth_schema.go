package models

import (
	"context"
	"database/sql"
)

// migrateVersionThreeToFour adds credential storage without issuing credentials
// or changing the existing backend identity, catalog, or queues.
func migrateVersionThreeToFour(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		CREATE TABLE auth_pairing_codes (
			id TEXT PRIMARY KEY NOT NULL CHECK(typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
			instance_id TEXT NOT NULL,
			secret_hash BLOB NOT NULL UNIQUE CHECK(typeof(secret_hash) = 'blob' AND length(secret_hash) = 32),
			privileges INTEGER NOT NULL CHECK(privileges BETWEEN 1 AND 15),
			created_at INTEGER NOT NULL CHECK(created_at >= 0),
			expires_at INTEGER NOT NULL CHECK(expires_at > created_at),
			failed_attempts INTEGER NOT NULL CHECK(failed_attempts BETWEEN 0 AND 5),
			consumed_at INTEGER,
			revoked_at INTEGER,
			FOREIGN KEY (instance_id) REFERENCES backend_instance(instance_id)
		);
		CREATE INDEX idx_auth_pairing_codes_instance ON auth_pairing_codes(instance_id);

		CREATE TABLE auth_clients (
			id TEXT PRIMARY KEY NOT NULL CHECK(typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
			instance_id TEXT NOT NULL,
			name TEXT NOT NULL CHECK(length(name) BETWEEN 1 AND 100),
			privileges INTEGER NOT NULL CHECK(privileges BETWEEN 1 AND 15),
			created_at INTEGER NOT NULL CHECK(created_at >= 0),
			revoked_at INTEGER,
			UNIQUE(id, instance_id),
			FOREIGN KEY (instance_id) REFERENCES backend_instance(instance_id)
		);
		CREATE INDEX idx_auth_clients_instance ON auth_clients(instance_id);

		CREATE TABLE auth_sessions (
			id TEXT PRIMARY KEY NOT NULL CHECK(typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
			client_id TEXT NOT NULL,
			instance_id TEXT NOT NULL,
			created_at INTEGER NOT NULL CHECK(created_at >= 0),
			expires_at INTEGER NOT NULL CHECK(expires_at > created_at),
			last_used_at INTEGER NOT NULL CHECK(last_used_at >= created_at),
			revoked_at INTEGER,
			refresh_window INTEGER NOT NULL CHECK(refresh_window >= 0),
			refresh_count INTEGER NOT NULL CHECK(refresh_count BETWEEN 0 AND 12),
			FOREIGN KEY (client_id, instance_id) REFERENCES auth_clients(id, instance_id) ON DELETE CASCADE
		);
		CREATE INDEX idx_auth_sessions_client_instance ON auth_sessions(client_id, instance_id);

		CREATE TABLE auth_access_tokens (
			secret_hash BLOB PRIMARY KEY NOT NULL CHECK(typeof(secret_hash) = 'blob' AND length(secret_hash) = 32),
			session_id TEXT NOT NULL,
			created_at INTEGER NOT NULL CHECK(created_at >= 0),
			expires_at INTEGER NOT NULL CHECK(expires_at > created_at),
			FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE
		);
		CREATE INDEX idx_auth_access_tokens_session ON auth_access_tokens(session_id);

		CREATE TABLE auth_refresh_credentials (
			secret_hash BLOB PRIMARY KEY NOT NULL CHECK(typeof(secret_hash) = 'blob' AND length(secret_hash) = 32),
			session_id TEXT NOT NULL,
			created_at INTEGER NOT NULL CHECK(created_at >= 0),
			used_at INTEGER,
			FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE
		);
		CREATE UNIQUE INDEX idx_auth_refresh_credentials_current
			ON auth_refresh_credentials(session_id) WHERE used_at IS NULL;
		CREATE INDEX idx_auth_refresh_credentials_session ON auth_refresh_credentials(session_id);
	`)
	return err
}
