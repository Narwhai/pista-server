package analyzer

import (
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestMigrateSchema(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	defer db.Close()

	// Create a minimal songs table (like our production schema)
	_, err = db.Exec(`CREATE TABLE songs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		path TEXT UNIQUE NOT NULL,
		title TEXT,
		album_id INTEGER,
		track_number INTEGER,
		duration INTEGER
	)`)
	if err != nil {
		t.Fatalf("failed to create songs table: %v", err)
	}

	// Run migration — should add bpm and bpm_source columns
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("MigrateSchema() error: %v", err)
	}

	// Verify bpm column exists and works
	_, err = db.Exec("INSERT INTO songs (path, title, bpm, bpm_source) VALUES (?, ?, ?, ?)",
		"/test.mp3", "Test", 120.5, "tag")
	if err != nil {
		t.Fatalf("failed to insert with bpm: %v", err)
	}

	var bpm float64
	var source string
	err = db.QueryRow("SELECT bpm, bpm_source FROM songs WHERE path = ?", "/test.mp3").
		Scan(&bpm, &source)
	if err != nil {
		t.Fatalf("failed to read bpm: %v", err)
	}
	if bpm != 120.5 {
		t.Errorf("bpm = %v, want 120.5", bpm)
	}
	if source != "tag" {
		t.Errorf("bpm_source = %q, want %q", source, "tag")
	}

	// Verify BPM range query works with the index
	rows, err := db.Query("SELECT path FROM songs WHERE bpm BETWEEN ? AND ?", 100, 130)
	if err != nil {
		t.Fatalf("BPM range query failed: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		var path string
		rows.Scan(&path)
	}
	if count != 1 {
		t.Errorf("expected 1 song in BPM range, got %d", count)
	}

	// Run migration again — should be idempotent (no error)
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("MigrateSchema() second call error: %v", err)
	}

	// Verify NULL BPM for un-analyzed songs
	_, err = db.Exec("INSERT INTO songs (path, title) VALUES (?, ?)",
		"/test2.mp3", "Test 2")
	if err != nil {
		t.Fatalf("failed to insert without bpm: %v", err)
	}

	var nullBPM sql.NullFloat64
	err = db.QueryRow("SELECT bpm FROM songs WHERE path = ?", "/test2.mp3").Scan(&nullBPM)
	if err != nil {
		t.Fatalf("failed to read null bpm: %v", err)
	}
	if nullBPM.Valid {
		t.Errorf("expected NULL bpm for un-analyzed song, got %v", nullBPM.Float64)
	}
}

func TestColumnExists(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	defer db.Close()

	_, err = db.Exec("CREATE TABLE test (id INTEGER, name TEXT)")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		table, column string
		expected      bool
	}{
		{"test", "id", true},
		{"test", "name", true},
		{"test", "nonexistent", false},
	}

	for _, tt := range tests {
		result, err := columnExists(db, tt.table, tt.column)
		if err != nil {
			t.Errorf("columnExists(%q, %q) error: %v", tt.table, tt.column, err)
		}
		if result != tt.expected {
			t.Errorf("columnExists(%q, %q) = %v, want %v", tt.table, tt.column, result, tt.expected)
		}
	}
}
