package analyzer

import (
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func setupTestDBWithBPM(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}

	// Create songs table with BPM columns
	_, err = db.Exec(`CREATE TABLE songs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		path TEXT UNIQUE NOT NULL,
		title TEXT,
		album_id INTEGER DEFAULT 1,
		bpm REAL,
		bpm_source TEXT
	)`)
	if err != nil {
		t.Fatalf("failed to create songs table: %v", err)
	}

	// Insert test data across various BPM ranges
	testSongs := []struct {
		path, title string
		bpm         *float64
		source      *string
	}{
		{"/a.mp3", "Slow Ballad", ptr(72.0), strPtr("aubio")},
		{"/b.mp3", "Chill Groove", ptr(95.5), strPtr("tag")},
		{"/c.mp3", "Pop Hit", ptr(120.0), strPtr("aubio")},
		{"/d.mp3", "Dance Track", ptr(128.3), strPtr("aubio")},
		{"/e.mp3", "Fast Punk", ptr(175.0), strPtr("tag")},
		{"/f.mp3", "Drum & Bass", ptr(174.0), strPtr("aubio")},
		{"/g.mp3", "Unanalyzed", nil, nil},
		{"/h.mp3", "Very Fast", ptr(200.0), strPtr("aubio")},
	}

	for _, s := range testSongs {
		if s.bpm != nil {
			_, err = db.Exec("INSERT INTO songs (path, title, bpm, bpm_source) VALUES (?, ?, ?, ?)",
				s.path, s.title, *s.bpm, *s.source)
		} else {
			_, err = db.Exec("INSERT INTO songs (path, title) VALUES (?, ?)", s.path, s.title)
		}
		if err != nil {
			t.Fatalf("failed to insert test song %s: %v", s.title, err)
		}
	}

	return db
}

func ptr(f float64) *float64 { return &f }
func strPtr(s string) *string { return &s }

func TestGetSongsByBPMRange(t *testing.T) {
	db := setupTestDBWithBPM(t)
	defer db.Close()

	tests := []struct {
		name     string
		min, max float64
		wantLen  int
	}{
		{"100-130 BPM", 100, 130, 2},       // Pop Hit (120), Dance Track (128.3)
		{"170-180 BPM", 170, 180, 2},       // Fast Punk (175), Drum & Bass (174)
		{"60-100 BPM", 60, 100, 2},         // Slow Ballad (72), Chill Groove (95.5)
		{"0-300 all songs", 0, 300, 7},     // All with BPM (excludes NULL)
		{"exact match 120", 120, 120, 1},   // Pop Hit
		{"no results", 300, 400, 0},
		{"swapped min/max", 130, 100, 2},   // Should auto-swap to 100-130
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			songs, err := GetSongsByBPMRange(db, tt.min, tt.max)
			if err != nil {
				t.Fatalf("GetSongsByBPMRange(%v, %v) error: %v", tt.min, tt.max, err)
			}
			if len(songs) != tt.wantLen {
				t.Errorf("got %d songs, want %d", len(songs), tt.wantLen)
				for _, s := range songs {
					t.Logf("  %s (BPM: %v)", s.Title, s.BPM)
				}
			}
		})
	}
}

func TestGetBPMDistribution(t *testing.T) {
	db := setupTestDBWithBPM(t)
	defer db.Close()

	dist, err := GetBPMDistribution(db)
	if err != nil {
		t.Fatalf("GetBPMDistribution() error: %v", err)
	}

	// Check expected buckets
	if dist["60-79"] != 1 { // Slow Ballad (72)
		t.Errorf("60-79 bucket = %d, want 1", dist["60-79"])
	}
	if dist["80-99"] != 1 { // Chill Groove (95.5)
		t.Errorf("80-99 bucket = %d, want 1", dist["80-99"])
	}
	if dist["120-139"] != 2 { // Pop Hit (120), Dance Track (128.3)
		t.Errorf("120-139 bucket = %d, want 2", dist["120-139"])
	}
	if dist["160-179"] != 2 { // Fast Punk (175), Drum & Bass (174)
		t.Errorf("160-179 bucket = %d, want 2", dist["160-179"])
	}

	// Total songs with BPM should be 7
	total := 0
	for _, v := range dist {
		total += v
	}
	if total != 7 {
		t.Errorf("total songs in distribution = %d, want 7", total)
	}
}
