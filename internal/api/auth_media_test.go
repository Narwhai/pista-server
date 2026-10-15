package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"web-music-player/internal/auth"
	"web-music-player/internal/models"
)

func TestAuthMediaSyntheticGETHEADAndRanges(t *testing.T) {
	server := newTestAPIServer(t)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	directories := authTestCredentials(t, server, auth.Directories)
	roots := server.paths.Roots()
	if len(roots) != 1 {
		t.Fatalf("synthetic library roots=%d, want 1", len(roots))
	}
	albumDirectory := filepath.Join(roots[0], "synthetic-album")
	if err := os.Mkdir(albumDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	// Literal synthetic bytes only: no decoder, live library, or external tool.
	audio := []byte("RIFF\x28\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x40\x1f\x00\x00\x01\x00\x08\x00data\x04\x00\x00\x00\x00\x40\x80\xff")
	track := filepath.Join(albumDirectory, "synthetic.wav")
	if err := os.WriteFile(track, audio, 0o600); err != nil {
		t.Fatal(err)
	}
	var imageBytes bytes.Buffer
	picture := image.NewRGBA(image.Rect(0, 0, 2, 2))
	picture.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	picture.SetRGBA(1, 1, color.RGBA{B: 255, A: 255})
	if err := png.Encode(&imageBytes, picture); err != nil {
		t.Fatal(err)
	}
	cover := filepath.Join(albumDirectory, "cover.png")
	if err := os.WriteFile(cover, imageBytes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	artistID, err := models.GetOrCreateArtist("Synthetic Media Artist", "Synthetic Media Artist")
	if err != nil {
		t.Fatal(err)
	}
	albumID, err := models.GetOrCreateAlbum("Synthetic Media Album", []int{artistID}, 2026, "", "", "", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := server.paths.NormalizeMediaFile(track)
	if err != nil {
		t.Fatal(err)
	}
	result, err := server.db.Exec("INSERT INTO songs (path, title, album_id) VALUES (?, ?, ?)", stored, "Synthetic track", albumID)
	if err != nil {
		t.Fatal(err)
	}
	songID, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	playlist, err := models.CreatePlaylist("Synthetic cover playlist")
	if err != nil {
		t.Fatal(err)
	}
	playlistCover := filepath.Join(server.playlistCovers, "synthetic-cover.png")
	if err := os.WriteFile(playlistCover, imageBytes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := models.SavePlaylistCover(playlist.ID, playlistCover); err != nil {
		t.Fatal(err)
	}
	media := []struct {
		name, path, contentType string
		content                 []byte
	}{
		{"audio", fmt.Sprintf("/api/stream/%d", songID), "audio/", audio},
		{"track-artwork", fmt.Sprintf("/api/artwork/%d", songID), "image/png", imageBytes.Bytes()},
		{"album-artwork-by-id", fmt.Sprintf("/api/album-artwork/%d", albumID), "image/png", imageBytes.Bytes()},
		{"album-artwork-query", "/api/album-artwork?album_artist=Synthetic+Media+Artist&album=Synthetic+Media+Album", "image/png", imageBytes.Bytes()},
		{"playlist-cover", fmt.Sprintf("/api/playlists/%d/cover", playlist.ID), "image/png", imageBytes.Bytes()},
	}
	for _, item := range media {
		t.Run(item.name, func(t *testing.T) {
			for _, method := range []string{"GET", "HEAD"} {
				for _, mutate := range []func(*http.Request){nil, authTestCookie(credentials.RefreshToken)} {
					response := authTestRequest(router, method, item.path, "", mutate)
					authTestStatus(t, response, 401)
					authTestNoCredentials(t, response, credentials.AccessToken, credentials.RefreshToken)
					if bytes.Contains(response.Body.Bytes(), item.content) {
						t.Error("unauthenticated response leaked media bytes")
					}
				}
				authTestStatus(t, authTestRequest(router, method, item.path, "", authTestBearer(directories.AccessToken)), 403)
				response := authTestRequest(router, method, item.path, "", authTestBearer(credentials.AccessToken))
				authTestStatus(t, response, 200)
				if response.Header().Get("Content-Length") != strconv.Itoa(len(item.content)) {
					t.Errorf("%s content length=%q, want %d", method, response.Header().Get("Content-Length"), len(item.content))
				}
				if got := response.Header().Get("Content-Type"); len(got) < len(item.contentType) || got[:len(item.contentType)] != item.contentType {
					t.Errorf("content type=%q, want %q", got, item.contentType)
				}
				if response.Header().Get("Accept-Ranges") != "bytes" {
					t.Error("media does not advertise byte ranges")
				}
				if method == "HEAD" {
					if response.Body.Len() != 0 {
						t.Error("HEAD returned a media body")
					}
				} else if !bytes.Equal(response.Body.Bytes(), item.content) {
					t.Error("GET changed synthetic media bytes")
				}
			}
			headRange := authTestRequest(router, "HEAD", item.path, "", func(r *http.Request) {
				authTestBearer(credentials.AccessToken)(r)
				r.Header.Set("Range", "bytes=0-3")
			})
			authTestStatus(t, headRange, 206)
			if headRange.Body.Len() != 0 || headRange.Header().Get("Content-Length") != "4" || headRange.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-3/%d", len(item.content)) {
				t.Error("HEAD range did not preserve partial-content headers with an empty body")
			}
			for _, tc := range []struct {
				name, header string
				status       int
				begin, end   int
			}{
				{"first-bytes", "bytes=0-3", 206, 0, 4},
				{"open-ended", "bytes=4-", 206, 4, len(item.content)},
				{"suffix", "bytes=-4", 206, len(item.content) - 4, len(item.content)},
				{"unsatisfiable", "bytes=999999-", 416, 0, 0},
				{"malformed", "bytes=invalid", 416, 0, 0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					response := authTestRequest(router, "GET", item.path, "", func(r *http.Request) { authTestBearer(credentials.AccessToken)(r); r.Header.Set("Range", tc.header) })
					authTestStatus(t, response, tc.status)
					if tc.status == 206 {
						if !bytes.Equal(response.Body.Bytes(), item.content[tc.begin:tc.end]) {
							t.Error("range response returned wrong bytes")
						}
						want := fmt.Sprintf("bytes %d-%d/%d", tc.begin, tc.end-1, len(item.content))
						if response.Header().Get("Content-Range") != want {
							t.Errorf("Content-Range=%q, want %q", response.Header().Get("Content-Range"), want)
						}
					} else {
						if bytes.Contains(response.Body.Bytes(), item.content) {
							t.Error("invalid range leaked complete media")
						}
						if tc.name == "unsatisfiable" && response.Header().Get("Content-Range") != fmt.Sprintf("bytes */%d", len(item.content)) {
							t.Error("unsatisfiable range omitted total length")
						}
					}
					unauthenticated := authTestRequest(router, "GET", item.path, "", func(r *http.Request) { r.Header.Set("Range", tc.header) })
					authTestStatus(t, unauthenticated, 401)
				})
			}
		})
	}
	if err := server.auth.RevokeClient(context.Background(), credentials.Client.ID); err != nil {
		t.Fatal(err)
	}
	for _, item := range media {
		for _, method := range []string{"GET", "HEAD"} {
			response := authTestRequest(router, method, item.path, "", func(r *http.Request) { authTestBearer(credentials.AccessToken)(r); r.Header.Set("Range", "bytes=0-3") })
			authTestStatus(t, response, 401)
			authTestNoCredentials(t, response)
		}
	}
}

func TestAuthMediaMissingInvalidIDsAndCapabilityBoundary(t *testing.T) {
	server := newTestAPIServer(t)
	router := authTestRouter(t, server)
	credentials := authTestCredentials(t, server, auth.Playback)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/api/stream/invalid", 400}, {"/api/stream/123456", 404},
		{"/api/artwork/invalid", 400}, {"/api/artwork/123456", 404},
		{"/api/album-artwork/invalid", 400}, {"/api/album-artwork/123456", 404},
		{"/api/album-artwork", 400},
		{"/api/album-artwork?album_artist=missing&album=missing", 404},
		{"/api/playlists/invalid/cover", 400}, {"/api/playlists/123456/cover", 404},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			authTestStatus(t, authTestRequest(router, method, tc.path, "", nil), 401)
			authTestStatus(t, authTestRequest(router, method, tc.path, "", authTestBearer(credentials.AccessToken)), tc.status)
		}
	}
	response := authTestRequest(router, "GET", "/api/server-info", "", nil)
	authTestStatus(t, response, 200)
	var info ServerInfo
	if err := json.Unmarshal(response.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.Capabilities.ClientRegistration || !info.Capabilities.BearerAuthentication || info.Capabilities.MediaTickets || info.Capabilities.ClientOwnedQueues {
		t.Error("capabilities overstate media tickets/client-owned queues or hide implemented bearer auth")
	}
}
