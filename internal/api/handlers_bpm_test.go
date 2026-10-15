package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

func setupBPMAPITestDB(t *testing.T) func() {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dbPath := filepath.Join(t.TempDir(), "api-bpm.db")
	previousDB := models.DB

	var err error
	models.DB, err = models.OpenDatabase(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}

	err = models.InitializeSchema(context.Background(), models.DB)
	if err == nil {
		_, err = models.DB.Exec("INSERT INTO albums (id, name) VALUES (1, 'Synthetic BPM album')")
	}
	if err != nil {
		closeErr := models.DB.Close()
		models.DB = previousDB
		t.Fatalf("failed to create songs table: %v; close test database: %v", err, closeErr)
	}

	return func() {
		if err := models.DB.Close(); err != nil {
			t.Errorf("close BPM API test database: %v", err)
		}
		models.DB = previousDB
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
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("read inserted BPM song id: %v", err)
	}
	return int(id)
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
	testRouter(t).ServeHTTP(w, req)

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
	r := testRouter(t)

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

	server := newTestAPIServer(t)
	analyzePath := filepath.Join(server.paths.Roots()[0], "analyze.mp3")
	songID := insertTestBPMSong(t, analyzePath, "Analyze", nil, nil)
	server.aubioAvailable = func() bool { return true }
	server.detectSongBPM = func(_ context.Context, path string) (float64, error) {
		if path != analyzePath {
			t.Fatalf("unexpected path %q", path)
		}
		return 101.7, nil
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/songs/"+itoa(songID)+"/bpm/analyze", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router := gin.New()
	registerHandlerTestRoutes(t, router, server)
	router.ServeHTTP(w, req)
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

func TestAnalyzeSongBPMDoesNotOverwriteConcurrentManualUpdate(t *testing.T) {
	cleanup := setupBPMAPITestDB(t)
	defer cleanup()

	server := newTestAPIServer(t)
	analyzePath := filepath.Join(server.paths.Roots()[0], "analyze.mp3")
	songID := insertTestBPMSong(t, analyzePath, "Analyze", nil, nil)
	server.aubioAvailable = func() bool { return true }
	server.detectSongBPM = func(context.Context, string) (float64, error) {
		if _, err := models.DB.Exec("UPDATE songs SET bpm = 130, bpm_source = 'manual' WHERE id = ?", songID); err != nil {
			t.Fatal(err)
		}
		return 101.7, nil
	}
	router := gin.New()
	registerHandlerTestRoutes(t, router, server)
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/songs/"+itoa(songID)+"/bpm/analyze", nil)
	router.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	var bpm float64
	var source string
	if err := models.DB.QueryRow("SELECT bpm, bpm_source FROM songs WHERE id = ?", songID).Scan(&bpm, &source); err != nil {
		t.Fatal(err)
	}
	if bpm != 130 || source != "manual" {
		t.Fatalf("BPM = %v from %q", bpm, source)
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
	testRouter(t).ServeHTTP(w, req)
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
	testRouter(t).ServeHTTP(w, req)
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

	server := newTestAPIServer(t)
	server.aubioAvailable = func() bool { return false }

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/bpm/analyze", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router := gin.New()
	registerHandlerTestRoutes(t, router, server)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when aubio unavailable, got %d: %s", w.Code, w.Body.String())
	}
}

func floatPtr(v float64) *float64 { return &v }

func itoa(v int) string { return strconv.Itoa(v) }
