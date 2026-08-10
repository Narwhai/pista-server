package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"web-music-player/internal/lastfm"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

func setupSettingsTestDB(t *testing.T) func() {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dbPath := "test_api_settings_" + strings.ReplaceAll(t.Name(), "/", "_") + ".db"

	var err error
	models.DB, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}

	if _, err := models.DB.Exec(`
		CREATE TABLE settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	return func() {
		models.DB.Close()
		os.Remove(dbPath)
	}
}

func TestGetSettingsMasksSensitiveKeys(t *testing.T) {
	cleanup := setupSettingsTestDB(t)
	defer cleanup()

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
	r.GET("/api/settings", getSettings)
	r.GET("/api/settings/:key", getSetting)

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
