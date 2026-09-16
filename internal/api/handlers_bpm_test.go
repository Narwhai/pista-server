package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

func setupBPMAPITestDB(t *testing.T) func() {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dbPath := "test_api_bpm_" + strings.ReplaceAll(t.Name(), "/", "_") + ".db"

	var err error
	models.DB, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}

	_, err = models.DB.Exec(`
		CREATE TABLE songs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			path TEXT UNIQUE NOT NULL,
			title TEXT,
			album_id INTEGER,
			bpm REAL,
			bpm_source TEXT
		)
	`)
	if err != nil {
		t.Fatalf("failed to create songs table: %v", err)
	}

	bpmProgress = &analyzer.AnalysisProgress{}
	aubioAvailable = analyzer.IsAubioAvailable
	detectSongBPM = analyzer.DetectBPMWithAubioContext

	return func() {
		aubioAvailable = analyzer.IsAubioAvailable
		detectSongBPM = analyzer.DetectBPMWithAubioContext
		_ = models.DB.Close()
		_ = os.Remove(dbPath)
	}
}

func insertTestBPMSong(t *testing.T, path, title string, bpm *float64, source *string) int {
	t.Helper()
	result, err := models.DB.Exec(
		"INSERT INTO songs (path, title, album_id, bpm, bpm_source) VALUES (?, ?, ?, ?, ?)",
		path, title, 1, bpm, source,
	)
	if err != nil {
		t.Fatalf("failed to insert song: %v", err)
	}
	id, _ := result.LastInsertId()
	return int(id)
}

func testRouter() *gin.Engine {
	r := gin.New()
	RegisterRoutes(r)
	return r
}

func TestSearchSongsByBPMRangeEndpoint(t *testing.T) {
	cleanup := setupBPMAPITestDB(t)
	defer cleanup()

	tag := "tag"
	aubio := "aubio"
	insertTestBPMSong(t, "/a.mp3", "A", floatPtr(95), &tag)
	insertTestBPMSong(t, "/b.mp3", "B", floatPtr(120), &aubio)
	insertTestBPMSong(t, "/c.mp3", "C", floatPtr(128.5), &aubio)
	insertTestBPMSong(t, "/d.mp3", "D", nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/songs/bpm?min=100&max=130", nil)
	w := httptest.NewRecorder()
	testRouter().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var songs []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &songs); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if len(songs) != 2 {
		t.Fatalf("expected 2 songs, got %d: %s", len(songs), w.Body.String())
	}
}

func TestUpdateSongBPMEndpoint(t *testing.T) {
	cleanup := setupBPMAPITestDB(t)
	defer cleanup()

	songID := insertTestBPMSong(t, "/manual.mp3", "Manual", nil, nil)
	r := testRouter()

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPatch, "/api/songs/"+itoa(songID)+"/bpm", strings.NewReader(`{"bpm":123.4}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var bpm sql.NullFloat64
	var source sql.NullString
	if err := models.DB.QueryRow("SELECT bpm, bpm_source FROM songs WHERE id = ?", songID).Scan(&bpm, &source); err != nil {
		t.Fatalf("failed to query song bpm: %v", err)
	}
	if !bpm.Valid || bpm.Float64 != 123.4 {
		t.Fatalf("expected bpm 123.4, got %#v", bpm)
	}
	if !source.Valid || source.String != "manual" {
		t.Fatalf("expected bpm_source manual, got %#v", source)
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPatch, "/api/songs/"+itoa(songID)+"/bpm", strings.NewReader(`{"bpm":null}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on clear, got %d: %s", w.Code, w.Body.String())
	}

	if err := models.DB.QueryRow("SELECT bpm, bpm_source FROM songs WHERE id = ?", songID).Scan(&bpm, &source); err != nil {
		t.Fatalf("failed to query cleared song bpm: %v", err)
	}
	if bpm.Valid || source.Valid {
		t.Fatalf("expected bpm and source cleared, got %#v %#v", bpm, source)
	}
}

func TestAnalyzeSongBPMEndpoint(t *testing.T) {
	cleanup := setupBPMAPITestDB(t)
	defer cleanup()

	songID := insertTestBPMSong(t, "/analyze.mp3", "Analyze", nil, nil)
	aubioAvailable = func() bool { return true }
	detectSongBPM = func(_ context.Context, path string) (float64, error) {
		if path != "/analyze.mp3" {
			t.Fatalf("unexpected path %q", path)
		}
		return 101.7, nil
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/songs/"+itoa(songID)+"/bpm/analyze", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	testRouter().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var bpm sql.NullFloat64
	var source sql.NullString
	if err := models.DB.QueryRow("SELECT bpm, bpm_source FROM songs WHERE id = ?", songID).Scan(&bpm, &source); err != nil {
		t.Fatalf("failed to query analyzed song bpm: %v", err)
	}
	if !bpm.Valid || bpm.Float64 != 101.7 {
		t.Fatalf("expected bpm 101.7, got %#v", bpm)
	}
	if !source.Valid || source.String != "aubio" {
		t.Fatalf("expected bpm_source aubio, got %#v", source)
	}
}

func TestGetBPMStatusEndpoint(t *testing.T) {
	cleanup := setupBPMAPITestDB(t)
	defer cleanup()

	tag := "tag"
	aubio := "aubio"
	manual := "manual"
	insertTestBPMSong(t, "/a.mp3", "A", floatPtr(95), &tag)
	insertTestBPMSong(t, "/b.mp3", "B", floatPtr(120), &aubio)
	insertTestBPMSong(t, "/c.mp3", "C", floatPtr(111), &manual)
	insertTestBPMSong(t, "/d.mp3", "D", nil, nil)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/bpm/status", nil)
	testRouter().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var payload map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("failed to decode status: %v", err)
	}
	if payload["total"].(float64) != 4 || payload["analyzed"].(float64) != 3 || payload["pending"].(float64) != 1 {
		t.Fatalf("unexpected status payload: %v", payload)
	}
}

func TestGetBPMDistributionEndpoint(t *testing.T) {
	cleanup := setupBPMAPITestDB(t)
	defer cleanup()

	tag := "tag"
	insertTestBPMSong(t, "/a.mp3", "A", floatPtr(72), &tag)
	insertTestBPMSong(t, "/b.mp3", "B", floatPtr(95), &tag)
	insertTestBPMSong(t, "/c.mp3", "C", floatPtr(128), &tag)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/bpm/distribution", nil)
	testRouter().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var payload map[string]int
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("failed to decode distribution: %v", err)
	}
	if payload["60-79"] != 1 || payload["80-99"] != 1 || payload["120-139"] != 1 {
		t.Fatalf("unexpected distribution payload: %v", payload)
	}
}

func TestTriggerBPMAnalysisUnavailableEndpoint(t *testing.T) {
	cleanup := setupBPMAPITestDB(t)
	defer cleanup()

	aubioAvailable = func() bool { return false }

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/bpm/analyze", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	testRouter().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when aubio unavailable, got %d: %s", w.Code, w.Body.String())
	}
}

func floatPtr(v float64) *float64 { return &v }

func itoa(v int) string { return strconv.Itoa(v) }
