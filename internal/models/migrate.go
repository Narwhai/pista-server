package models

import (
	"context"
	"database/sql"
	"fmt"
)

type columnMigration struct {
	table  string
	column string
	ddl    string
}

var columnMigrations = []columnMigration{
	{table: "albums", column: "record_label", ddl: "ALTER TABLE albums ADD COLUMN record_label TEXT"},
	{table: "albums", column: "release_type", ddl: "ALTER TABLE albums ADD COLUMN release_type TEXT"},
	{table: "albums", column: "original_date", ddl: "ALTER TABLE albums ADD COLUMN original_date TEXT"},
	{table: "albums", column: "total_discs", ddl: "ALTER TABLE albums ADD COLUMN total_discs INTEGER"},
	{table: "songs", column: "disc_number", ddl: "ALTER TABLE songs ADD COLUMN disc_number INTEGER"},
	{table: "songs", column: "total_discs", ddl: "ALTER TABLE songs ADD COLUMN total_discs INTEGER"},
	{table: "songs", column: "original_date", ddl: "ALTER TABLE songs ADD COLUMN original_date TEXT"},
	{table: "songs", column: "record_label", ddl: "ALTER TABLE songs ADD COLUMN record_label TEXT"},
	{table: "songs", column: "release_type", ddl: "ALTER TABLE songs ADD COLUMN release_type TEXT"},
	{table: "songs", column: "release_country", ddl: "ALTER TABLE songs ADD COLUMN release_country TEXT"},
	{table: "songs", column: "bpm", ddl: "ALTER TABLE songs ADD COLUMN bpm REAL"},
	{table: "songs", column: "bpm_source", ddl: "ALTER TABLE songs ADD COLUMN bpm_source TEXT"},
	{table: "songs", column: "play_count", ddl: "ALTER TABLE songs ADD COLUMN play_count INTEGER NOT NULL DEFAULT 0"},
}

type migrationOperations struct {
	columnExists func(string, string) (bool, error)
	exec         func(string) error
}

func migrateColumns(ctx context.Context, tx *sql.Tx) error {
	return runColumnMigrations(migrationOperations{
		columnExists: func(table string, column string) (bool, error) {
			return columnExistsTx(ctx, tx, table, column)
		},
		exec: func(ddl string) error {
			_, err := tx.ExecContext(ctx, ddl)
			return err
		},
	})
}

func runColumnMigrations(operations migrationOperations) error {
	for _, migration := range columnMigrations {
		exists, err := operations.columnExists(migration.table, migration.column)
		if err != nil {
			return fmt.Errorf("checking %s.%s: %w", migration.table, migration.column, err)
		}
		if !exists {
			if err := operations.exec(migration.ddl); err != nil {
				return fmt.Errorf("adding %s.%s: %w", migration.table, migration.column, err)
			}
		}
	}
	if err := operations.exec("CREATE INDEX IF NOT EXISTS idx_song_bpm ON songs(bpm)"); err != nil {
		return fmt.Errorf("creating songs BPM index: %w", err)
	}
	return nil
}

func columnExistsTx(ctx context.Context, tx *sql.Tx, table string, column string) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?",
		table,
		column,
	).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}
