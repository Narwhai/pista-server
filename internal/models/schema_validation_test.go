package models

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func newCurrentSchemaTestDatabase(t *testing.T) *sql.DB {
	t.Helper()
	db, err := OpenDatabase(context.Background(), t.TempDir()+"/schema.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := InitializeSchema(context.Background(), db); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close schema test database after initialization failure: %v", closeErr)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close schema test database: %v", err)
		}
	})
	return db
}

func TestInitializeSchemaStampsCurrentIdentity(t *testing.T) {
	db := newCurrentSchemaTestDatabase(t)
	inspection, err := InspectDatabase(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Kind != DatabaseCurrent || inspection.ApplicationID != ApplicationID || inspection.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("inspection = %+v", inspection)
	}
}

func TestCurrentSchemaValidationRejectsBehaviorChangingDefinitions(t *testing.T) {
	tests := []struct {
		name          string
		mutation      string
		errorContains string
	}{
		{
			name: "no-op queue repair trigger",
			mutation: `
				DROP TRIGGER queue_entries_repair_after_delete;
				CREATE TRIGGER queue_entries_repair_after_delete
				AFTER DELETE ON queue_entries BEGIN SELECT 1; END;
			`,
			errorContains: "required queue repair behavior",
		},
		{
			name: "wrong partial unique predicate",
			mutation: `
				DROP INDEX idx_queue_entries_queued_position;
				CREATE UNIQUE INDEX idx_queue_entries_queued_position
				ON queue_entries(queue_id, queue_position)
				WHERE state = 'history';
			`,
			errorContains: "partial predicate",
		},
		{
			name: "case-changed partial predicate literal",
			mutation: `
				DROP INDEX idx_queue_entries_queued_position;
				CREATE UNIQUE INDEX idx_queue_entries_queued_position
					ON queue_entries(queue_id, queue_position)
					WHERE state = 'QUEUED';
			`,
			errorContains: "partial predicate",
		},
		{
			name: "wrong foreign key delete action",
			mutation: `
				DROP TABLE queue_playback_state;
				CREATE TABLE queue_playback_state (
					queue_id INTEGER PRIMARY KEY,
					resume_position_ms INTEGER NOT NULL DEFAULT 0 CHECK(resume_position_ms >= 0),
					updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
					FOREIGN KEY (queue_id) REFERENCES queues(id) ON DELETE SET NULL
				);
			`,
			errorContains: "foreign keys",
		},
		{
			name: "wrong required default",
			mutation: `
				DROP TABLE queue_playback_state;
				CREATE TABLE queue_playback_state (
					queue_id INTEGER PRIMARY KEY,
					resume_position_ms INTEGER NOT NULL DEFAULT 1 CHECK(resume_position_ms >= 0),
					updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
					FOREIGN KEY (queue_id) REFERENCES queues(id) ON DELETE CASCADE
				);
			`,
			errorContains: "default",
		},
		{
			name: "missing queue check",
			mutation: `
				DROP TABLE queue_playback_state;
				CREATE TABLE queue_playback_state (
					queue_id INTEGER PRIMARY KEY,
					resume_position_ms INTEGER NOT NULL DEFAULT 0,
					updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
					FOREIGN KEY (queue_id) REFERENCES queues(id) ON DELETE CASCADE
				);
			`,
			errorContains: "queue constraints",
		},
		{
			name:          "unknown user table",
			mutation:      "CREATE TABLE unrelated (value TEXT);",
			errorContains: "unknown schema table",
		},
		{
			name:          "user table resembling SQLite prefix",
			mutation:      "CREATE TABLE sqlitex_unrelated (value TEXT);",
			errorContains: "unknown schema table",
		},
		{
			name:          "user view resembling SQLite prefix",
			mutation:      "CREATE VIEW sqlitex_unrelated AS SELECT * FROM songs;",
			errorContains: "unknown schema view",
		},
		{
			name:          "user index resembling SQLite prefix",
			mutation:      "CREATE INDEX sqlitex_unrelated ON songs(title);",
			errorContains: "unknown schema index",
		},
		{
			name: "user trigger resembling SQLite prefix",
			mutation: `
				CREATE TRIGGER sqlitex_reject_settings BEFORE INSERT ON settings
				BEGIN SELECT RAISE(ABORT, 'unexpected trigger'); END;
			`,
			errorContains: "unknown schema trigger",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			db := newCurrentSchemaTestDatabase(t)
			if _, err := db.Exec(test.mutation); err != nil {
				t.Fatalf("mutate schema: %v", err)
			}
			_, err := InspectDatabase(context.Background(), db)
			if err == nil || !strings.Contains(err.Error(), test.errorContains) {
				t.Fatalf("inspection error = %v, want text %q", err, test.errorContains)
			}
		})
	}
}

func TestMismatchedApplicationIdentityIsRejected(t *testing.T) {
	db := newCurrentSchemaTestDatabase(t)
	if _, err := db.Exec("PRAGMA application_id = 1234"); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDatabase(context.Background(), db); err == nil || !strings.Contains(err.Error(), "does not match WMP1") {
		t.Fatalf("mismatched identity error = %v", err)
	}
}

func TestNormalizeDefinitionIgnoresFormattingButPreservesQuotedValues(t *testing.T) {
	first := normalizeDefinition("CREATE INDEX sample ON entries(state) WHERE state = 'queued';")
	formatted := normalizeDefinition("create  index SAMPLE on ENTRIES ( state ) where STATE='queued'")
	if first != formatted {
		t.Fatalf("format-only definitions differ: %q != %q", first, formatted)
	}
	for _, changed := range []string{
		"CREATE INDEX sample ON entries(state) WHERE state = 'QUEUED';",
		"CREATE INDEX sample ON entries(state) WHERE state = 'queued ';",
	} {
		if first == normalizeDefinition(changed) {
			t.Fatalf("behavior-changing quoted value normalized as equivalent: %q", changed)
		}
	}
}
