package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"web-music-player/internal/lastfm"
	"web-music-player/internal/media"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

func TestMediaCapabilitiesEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := testRouter(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("FFPROBE_BIN", "")
	t.Setenv("AUBIO_BIN", "")
	check := func(available bool) {
		t.Helper()
		response := queueAPIRequest(t, router, http.MethodGet, "/api/media/capabilities", "")
		if response.Code != http.StatusOK {
			t.Fatalf("capabilities = %d: %s", response.Code, response.Body.String())
		}
		var tools map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &tools); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"ffprobe", "aubio"} {
			var capability media.ToolCapability
			if err := json.Unmarshal(tools[name], &capability); err != nil {
				t.Fatal(err)
			}
			if capability.Available != available || (capability.Reason == "") != available {
				t.Fatalf("%s capability = %+v, want available=%t with explicit reason when unavailable", name, capability, available)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(tools[name], &fields); err != nil {
				t.Fatal(err)
			}
			if _, exists := fields["available"]; !exists {
				t.Fatal("available must be present")
			}
			if _, exists := fields["reason"]; !exists {
				t.Fatal("reason must be present")
			}
		}
	}
	check(false)
	for _, name := range []string{"ffprobe", "aubio"} {
		tool := name
		if runtime.GOOS == "windows" {
			tool += ".exe"
		}
		// Capability lookup checks executability; it does not execute a tool.
		if err := os.WriteFile(filepath.Join(dir, tool), []byte("test tool"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
	t.Setenv("FFPROBE_BIN", filepath.Join(dir, "missing-probe"))
	t.Setenv("AUBIO_BIN", filepath.Join(dir, "missing-aubio"))
	check(false) // invalid configured tools must not use the available PATH tools
	for _, tool := range []struct{ env, name string }{{"FFPROBE_BIN", "probe.exe"}, {"AUBIO_BIN", "aubio.exe"}} {
		path := filepath.Join(t.TempDir(), tool.name)
		if err := os.WriteFile(path, []byte("test tool"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(tool.env, path)
	}
	check(true)
}

func TestAPINullableDurationsAndScrobbleRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Chdir(t.TempDir())
	previousDB := models.DB
	var err error
	models.DB, err = models.OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "media-api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := models.DB.Close(); err != nil {
			t.Error(err)
		}
		models.DB = previousDB
	})
	if err := models.InitializeSchema(context.Background(), models.DB); err != nil {
		t.Fatal(err)
	}
	artistID, err := models.GetOrCreateArtist("Duration Artist", "Duration Artist")
	if err != nil {
		t.Fatal(err)
	}
	albumID, err := models.GetOrCreateAlbum("Duration Album", []int{artistID}, 2026, "", "", "", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	zero, negative, known := 0, -1, 180
	var songIDs []int
	for index, duration := range []*int{nil, &zero, &negative, &known} {
		result, err := models.DB.Exec(`
			INSERT INTO songs (path, title, album_id, track_number, duration, disc_number, total_discs)
			VALUES (?, 'Duration song', ?, ?, ?, 1, 1)
		`, filepath.Join("test", strconv.Itoa(index)+".flac"), albumID, index+1, duration)
		if err != nil {
			t.Fatal(err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		songIDs = append(songIDs, int(id))
	}
	router := testRouter(t)
	for _, path := range []string{"/api/songs", "/api/search?q=Duration"} {
		response := queueAPIRequest(t, router, http.MethodGet, path, "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", path, response.Code, response.Body.String())
		}
		var songs []struct {
			ID       int             `json:"id"`
			Duration json.RawMessage `json:"duration"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &songs); err != nil {
			t.Fatal(err)
		}
		if len(songs) != 4 {
			t.Fatalf("%s dropped tracks: %s", path, response.Body.String())
		}
		for _, song := range songs {
			want := "null"
			if song.ID == songIDs[3] {
				want = "180"
			}
			if string(song.Duration) != want {
				t.Fatalf("song %d duration = %s, want %s", song.ID, song.Duration, want)
			}
		}
	}
	playlist, err := models.CreatePlaylist("Duration Playlist")
	if err != nil {
		t.Fatal(err)
	}
	if err := models.AddSongsToPlaylist(playlist.ID, songIDs); err != nil {
		t.Fatal(err)
	}
	queue, err := models.CreateDraftQueue(models.CreateDraftQueueInput{SongIDs: songIDs})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/api/albums/detail/" + strconv.Itoa(albumID),
		"/api/playlists/" + strconv.Itoa(playlist.ID),
		"/api/queues/" + strconv.Itoa(queue.ID),
	} {
		response := queueAPIRequest(t, router, http.MethodGet, path, "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", path, response.Code, response.Body.String())
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["duration"]) != "null" {
			t.Fatalf("%s total = %s, want null", path, fields["duration"])
		}
	}
	for key, value := range map[string]string{
		lastfm.SettingKeyAPIKey: "test-key", lastfm.SettingKeyAPISecret: "test-secret",
		lastfm.SettingKeySessionKey: "test-session", lastfm.SettingKeyEnabled: "true",
	} {
		if err := models.SetSetting(key, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, songID := range songIDs[:3] {
		response := queueAPIRequest(t, router, http.MethodPost, "/api/lastfm/scrobble",
			`{"song_id":`+strconv.Itoa(songID)+`,"played_at":1700000000}`)
		if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "unknown duration") {
			t.Fatalf("unknown scrobble = %d: %s", response.Code, response.Body.String())
		}
	}
	var count int
	if err := models.DB.QueryRow("SELECT COUNT(*) FROM scrobble_queue").Scan(&count); err != nil || count != 0 {
		t.Fatalf("scrobble count = %d, %v; want zero", count, err)
	}
}
