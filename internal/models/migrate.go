package models

import (
	"database/sql"
	"fmt"
)

// MigrateSchema runs all incremental schema migrations that cannot be expressed
// as CREATE TABLE IF NOT EXISTS (e.g. adding columns to existing tables).
// Safe to call multiple times — each step is idempotent.
func MigrateSchema(db *sql.DB) error {
	migrations := []struct {
		table  string
		column string
		ddl    string
	}{
		// Track total play count directly on each song for O(1) reads in the tracklist.
		{
			table:  "songs",
			column: "play_count",
			ddl:    "ALTER TABLE songs ADD COLUMN play_count INTEGER NOT NULL DEFAULT 0",
		},
	}

	for _, m := range migrations {
		exists, err := columnExists(db, m.table, m.column)
		if err != nil {
			return fmt.Errorf("checking %s.%s: %w", m.table, m.column, err)
		}
		if !exists {
			if _, err := db.Exec(m.ddl); err != nil {
				return fmt.Errorf("adding %s.%s: %w", m.table, m.column, err)
			}
		}
	}

	return nil
}

// columnExists checks whether a column is present in a table using pragma_table_info.
func columnExists(db *sql.DB, table, column string) (bool, error) {
	var count int
	err := db.QueryRow(
		"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?",
		table, column,
	).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}
