package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"web-music-player/internal/lastfm"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

func setupSettingsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previousDB := models.DB
	dbPath := filepath.Join(t.TempDir(), "settings.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	models.DB = db
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close settings test database: %v", err)
		}
		models.DB = previousDB
	})

	if _, err := db.Exec(`
		CREATE TABLE settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	return db
}

func TestGetSettingsMasksSensitiveKeys(t *testing.T) {
	db := setupSettingsTestDB(t)

	for key, value := range map[string]string{
		lastfm.SettingKeyAPIKey:     "public-api-key",
		lastfm.SettingKeyAPISecret:  "supersecretvalue",
		lastfm.SettingKeySessionKey: "sk",
		"theme":                     "dark",
	} {
		if err := models.SetSetting(key, value); err != nil {
			t.Fatalf("failed to set %s: %v", key, err)
		}
	}

	r := gin.New()
	server := &Server{db: db}
	r.GET("/api/settings", server.getSettings)
	r.GET("/api/settings/:key", server.getSetting)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/settings returned %d", w.Code)
	}

	var m map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if got := m[lastfm.SettingKeyAPISecret]; got != "••••alue" {
		t.Errorf("api secret = %q, want masked with last 4 chars", got)
	}
	if got := m[lastfm.SettingKeySessionKey]; got != "••••" {
		t.Errorf("short session key = %q, want fully masked", got)
	}
	if got := m[lastfm.SettingKeyAPIKey]; got != "public-api-key" {
		t.Errorf("api key = %q, want unmasked", got)
	}
	if got := m["theme"]; got != "dark" {
		t.Errorf("theme = %q, want unmasked", got)
	}

	// Single-key endpoint applies the same masking.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/settings/"+lastfm.SettingKeySessionKey, nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/settings/:key returned %d", w.Code)
	}
	var single struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &single); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if single.Value != "••••" {
		t.Errorf("single session key = %q, want masked", single.Value)
	}
}
