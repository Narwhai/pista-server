package api

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

func TestPlaylistCoverUsesConfiguredStorageFromUnrelatedWorkingDirectory(t *testing.T) {
	cleanup := setupQueueAPITestDB(t)
	defer cleanup()
	playlist, err := models.CreatePlaylist("Configured cover")
	if err != nil {
		t.Fatal(err)
	}
	server := newTestAPIServer(t)
	router := gin.New()
	registerHandlerTestRoutes(t, router, server)
	t.Chdir(t.TempDir())

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("cover", "cover.jpg")
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("synthetic cover")
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/playlists/"+itoa(playlist.ID)+"/cover", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("upload status = %d: %s", response.Code, response.Body.String())
	}

	storedPath, err := models.GetPlaylistCoverPath(playlist.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(storedPath) || !pathWithin(server.playlistCovers, storedPath) {
		t.Fatalf("stored cover path = %q, configured directory = %q", storedPath, server.playlistCovers)
	}
	storedContent, err := os.ReadFile(storedPath)
	if err != nil || !bytes.Equal(storedContent, content) {
		t.Fatalf("stored cover = %q, err = %v", storedContent, err)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/playlists/"+itoa(playlist.ID)+"/cover", nil)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	result := response.Result()
	served, readErr := io.ReadAll(result.Body)
	closeErr := result.Body.Close()
	if response.Code != http.StatusOK || readErr != nil || closeErr != nil || !bytes.Equal(served, content) {
		t.Fatalf("served cover = %d %q, read=%v close=%v", response.Code, served, readErr, closeErr)
	}

	request = httptest.NewRequest(http.MethodDelete, "/api/playlists/"+itoa(playlist.ID), nil)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d: %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(storedPath); !os.IsNotExist(err) {
		t.Fatalf("deleted playlist cover still exists: %v", err)
	}
}

func TestConcurrentPlaylistCoverUploadsDoNotLeaveOrphans(t *testing.T) {
	cleanup := setupQueueAPITestDB(t)
	defer cleanup()
	playlist, err := models.CreatePlaylist("Concurrent cover")
	if err != nil {
		t.Fatal(err)
	}
	server := newTestAPIServer(t)
	router := gin.New()
	registerHandlerTestRoutes(t, router, server)

	contents := [][]byte{[]byte("first cover"), []byte("second cover")}
	requests := make([]*http.Request, len(contents))
	for index, content := range contents {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("cover", "cover.jpg")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPut, "/api/playlists/"+itoa(playlist.ID)+"/cover", &body)
		request.Header.Set("Content-Type", writer.FormDataContentType())
		requests[index] = request
	}

	responses := make([]*httptest.ResponseRecorder, len(requests))
	var wait sync.WaitGroup
	wait.Add(len(requests))
	for index, request := range requests {
		go func() {
			defer wait.Done()
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			responses[index] = response
		}()
	}
	wait.Wait()
	for index, response := range responses {
		if response.Code != http.StatusOK {
			t.Fatalf("upload %d status = %d: %s", index, response.Code, response.Body.String())
		}
	}
	storedPath, err := models.GetPlaylistCoverPath(playlist.ID)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(server.playlistCovers, ".playlist-"+itoa(playlist.ID)+"-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != storedPath {
		t.Fatalf("cover files = %v, stored path = %q", files, storedPath)
	}
}
