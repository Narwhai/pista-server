package models

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// GetBackendInstanceID reads the persistent, non-secret identity of this
// backend's data. It never creates or repairs an identity on a read path.
// SQLite's application_id identifies our file format, not this instance.
func GetBackendInstanceID(ctx context.Context, db *sql.DB) (string, error) {
	if ctx == nil {
		return "", errors.New("backend identity context is required")
	}
	if db == nil {
		return "", errors.New("backend identity database is required")
	}
	return readBackendInstanceID(ctx, db)
}

func readBackendInstanceID(ctx context.Context, queryer schemaQuerier) (string, error) {
	var count int
	var id sql.NullInt64
	var instanceID sql.NullString
	if err := queryer.QueryRowContext(ctx, `
		SELECT COUNT(*), MIN(id), MIN(instance_id) FROM backend_instance
	`).Scan(&count, &id, &instanceID); err != nil {
		return "", fmt.Errorf("read backend instance identity: %w", err)
	}
	if count != 1 || !id.Valid || id.Int64 != 1 {
		return "", errors.New("backend instance identity must contain exactly one row with id=1")
	}
	if !instanceID.Valid || !validBackendInstanceID(instanceID.String) {
		return "", errors.New("backend instance identity must be 32 lowercase hexadecimal characters")
	}
	return instanceID.String, nil
}

func validBackendInstanceID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func createBackendInstanceSchema(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		CREATE TABLE backend_instance (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			instance_id TEXT NOT NULL UNIQUE CHECK(
				length(instance_id) = 32 AND instance_id NOT GLOB '*[^0-9a-f]*'
			)
		);
	`)
	if err != nil {
		return fmt.Errorf("create backend instance schema: %w", err)
	}
	return nil
}

// migrateVersionTwoToThree runs inside the schema transaction, after legacy
// layouts have been normalized to the complete version-2 schema.
func migrateVersionTwoToThree(ctx context.Context, tx *sql.Tx, entropy io.Reader) error {
	if entropy == nil {
		return errors.New("backend identity entropy source is required")
	}
	if err := createBackendInstanceSchema(ctx, tx); err != nil {
		return err
	}
	var identity [16]byte
	if _, err := io.ReadFull(entropy, identity[:]); err != nil {
		return fmt.Errorf("generate backend instance identity: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO backend_instance (id, instance_id) VALUES (1, ?)", hex.EncodeToString(identity[:]),
	); err != nil {
		return fmt.Errorf("persist backend instance identity: %w", err)
	}
	return nil
}
