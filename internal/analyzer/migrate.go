package analyzer

import (
	"database/sql"
	"fmt"
)

// MigrateSchema adds the bpm and bpm_source columns to the songs table
// if they don't already exist. Safe to call multiple times (idempotent).
//
// Uses pragma_table_info to check column existence before ALTER TABLE,
// since SQLite does not support IF NOT EXISTS on ALTER TABLE ADD COLUMN.
func MigrateSchema(db *sql.DB) error {
	migrations := []struct {
		column string
		table  string
		ddl    string
	}{
		{"bpm", "songs", "ALTER TABLE songs ADD COLUMN bpm REAL"},
		{"bpm_source", "songs", "ALTER TABLE songs ADD COLUMN bpm_source TEXT"},
	}

	for _, m := range migrations {
		exists, err := columnExists(db, m.table, m.column)
		if err != nil {
			return fmt.Errorf("checking column %s.%s: %w", m.table, m.column, err)
		}
		if !exists {
			if _, err := db.Exec(m.ddl); err != nil {
				return fmt.Errorf("adding column %s.%s: %w", m.table, m.column, err)
			}
		}
	}

	// Create index for BPM range queries (WHERE bpm BETWEEN ? AND ?)
	_, err := db.Exec("CREATE INDEX IF NOT EXISTS idx_song_bpm ON songs(bpm)")
	if err != nil {
		return fmt.Errorf("creating BPM index: %w", err)
	}

	return nil
}

// columnExists checks if a column exists in a table using pragma_table_info.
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
