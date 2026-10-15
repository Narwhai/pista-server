package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

func setupQueueAPITestDB(t *testing.T) func() {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previousDB := models.DB
	var err error
	models.DB, err = models.OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "queue-api.db"))
	if err != nil {
		t.Fatalf("initialize queue api test database: %v", err)
	}
	var foreignKeysEnabled int
	if err := models.DB.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		t.Fatalf("check queue api test foreign keys: %v", err)
	}
	if foreignKeysEnabled != 1 {
		t.Fatalf("foreign keys = %d, want 1", foreignKeysEnabled)
	}
	if err := models.InitializeSchema(context.Background(), models.DB); err != nil {
		t.Fatalf("migrate queue api test database: %v", err)
	}
	return func() {
		if err := models.DB.Close(); err != nil {
			t.Errorf("close queue api test database: %v", err)
		}
		models.DB = previousDB
	}
}

func insertQueueAPITestSong(t *testing.T) int {
	t.Helper()
	album, err := models.DB.Exec("INSERT INTO albums (name, year) VALUES ('Queue API album', 2026)")
	if err != nil {
		t.Fatalf("insert test album: %v", err)
	}
	albumID, err := album.LastInsertId()
	if err != nil {
		t.Fatalf("read test album id: %v", err)
	}
	song, err := models.DB.Exec(`
		INSERT INTO songs (path, title, album_id, track_number, duration, disc_number, total_discs)
		VALUES ('/music/queue-api.mp3', 'Queue API song', ?, 1, 180, 1, 1)
	`, albumID)
	if err != nil {
		t.Fatalf("insert test song: %v", err)
	}
	songID, err := song.LastInsertId()
	if err != nil {
		t.Fatalf("read test song id: %v", err)
	}
	return int(songID)
}

func queueAPIRequest(t *testing.T, router *gin.Engine, method string, path string, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestQueueEndpointsCreateAndEnforceRevision(t *testing.T) {
	cleanup := setupQueueAPITestDB(t)
	defer cleanup()

	songID := insertQueueAPITestSong(t)
	router := gin.New()
	registerHandlerTestRoutes(t, router, newTestAPIServer(t))

	response := queueAPIRequest(t, router, http.MethodPost, "/api/queues/drafts", `{"song_ids":[`+itoa(songID)+`]}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("create draft status = %d, body = %s", response.Code, response.Body.String())
	}
	var queue models.Queue
	if err := json.Unmarshal(response.Body.Bytes(), &queue); err != nil {
		t.Fatalf("decode draft queue: %v", err)
	}
	if len(queue.Entries) != 1 || queue.Entries[0].Song.ID != songID {
		t.Fatalf("created draft entries = %#v", queue.Entries)
	}

	response = queueAPIRequest(t, router, http.MethodPost, "/api/queues/"+itoa(queue.ID)+"/advance", `{}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("advance without revision status = %d, want 400", response.Code)
	}

	response = queueAPIRequest(t, router, http.MethodPost, "/api/queues/"+itoa(queue.ID)+"/advance", `{"expected_entry_id":`+itoa(queue.Entries[0].EntryID)+`,"revision":99}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("advance with stale revision status = %d, want 409; body = %s", response.Code, response.Body.String())
	}

	response = queueAPIRequest(t, router, http.MethodPost, "/api/queues/"+itoa(queue.ID)+"/advance", `{"expected_entry_id":`+itoa(queue.Entries[0].EntryID)+`,"revision":0}`)
	if response.Code != http.StatusOK {
		t.Fatalf("advance status = %d, want 200; body = %s", response.Code, response.Body.String())
	}

	response = queueAPIRequest(t, router, http.MethodGet, "/api/queues/active", "")
	if response.Code != http.StatusOK {
		t.Fatalf("active queue status = %d, want 200", response.Code)
	}
}

func TestQueueItemsNextRejectsAnEmptyQueue(t *testing.T) {
	cleanup := setupQueueAPITestDB(t)
	defer cleanup()

	songID := insertQueueAPITestSong(t)
	router := gin.New()
	registerHandlerTestRoutes(t, router, newTestAPIServer(t))

	response := queueAPIRequest(t, router, http.MethodPost, "/api/queues", `{"name":"Empty"}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("create saved queue status = %d, body = %s", response.Code, response.Body.String())
	}
	var queue models.Queue
	if err := json.Unmarshal(response.Body.Bytes(), &queue); err != nil {
		t.Fatalf("decode saved queue: %v", err)
	}

	response = queueAPIRequest(t, router, http.MethodPost, "/api/queues/"+itoa(queue.ID)+"/items", `{"song_ids":[`+itoa(songID)+`],"placement":"next","revision":0}`)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("Play Next into empty queue status = %d, want 422; body = %s", response.Code, response.Body.String())
	}
}
