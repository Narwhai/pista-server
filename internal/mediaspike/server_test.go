package mediaspike

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func startTestServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("FFPROBE_BIN", filepath.Join(t.TempDir(), "missing-probe"))
	path := filepath.Join(t.TempDir(), "Unicode 音楽.m4a")
	if err := os.WriteFile(path, bytes.Repeat([]byte("12345678"), 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Start(context.Background(), []string{path}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestLoopbackMediaHTTP(t *testing.T) {
	s := startTestServer(t)
	track := s.Config.Tracks[0]
	if track.Duration != nil || track.DurationError == "" || s.Config.FFprobe.Available {
		t.Fatal("missing ffprobe must be explicit; the track must still be available")
	}
	parsed, err := url.Parse(track.URL)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" {
		t.Fatalf("not an ephemeral loopback URL: %v", err)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	for _, test := range []struct {
		name, method, byteRange string
		status, length          int
		contentRange            string
	}{
		{"get", "GET", "", 200, 8192, ""},
		{"head", "HEAD", "", 200, 0, ""},
		{"range", "GET", "bytes=1024-1031", 206, 8, "bytes 1024-1031/8192"},
		{"suffix", "GET", "bytes=-8", 206, 8, "bytes 8184-8191/8192"},
		{"unsatisfiable", "GET", "bytes=8192-", 416, -1, "bytes */8192"},
		{"malformed", "GET", "bytes=wat", 416, -1, ""},
		{"mutation", "POST", "", 405, -1, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(test.method, track.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Range", test.byteRange)
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != test.status || (test.length >= 0 && len(body) != test.length) {
				t.Fatalf("status/length = %d/%d, want %d/%d", response.StatusCode, len(body), test.status, test.length)
			}
			if got := response.Header.Get("Content-Range"); got != test.contentRange {
				t.Fatalf("Content-Range = %q, want %q", got, test.contentRange)
			}
			if test.status < 300 && response.Header.Get("Content-Type") != "audio/mp4" {
				t.Fatal("media MIME must not depend on the OS MIME database")
			}
			if test.length == 8 && string(body) != "12345678" {
				t.Fatalf("incorrect byte range: %q", body)
			}
		})
	}
	for _, path := range []string{"/media/0", "/wrong-token/media/0", "/../../etc/passwd"} {
		response, err := client.Get("http://" + parsed.Host + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: status %d", path, response.StatusCode)
		}
	}
	request, err := http.NewRequest("GET", track.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "attacker.example"
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatal("unexpected Host was not rejected")
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Get(track.URL); err == nil {
		t.Fatal("listener still accepts requests after shutdown")
	}
}

func TestPackagedAssetsAndReport(t *testing.T) {
	s := startTestServer(t)
	if _, err := s.Assets(fstest.MapFS{}); err == nil {
		t.Fatal("missing Angular build must fail")
	}
	assets := fstest.MapFS{"index.html": {Data: []byte("compiled Angular")}, "main.js": {Data: []byte("/* app */")}}
	handler, err := s.Assets(assets)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path   string
		status int
	}{
		{"/", 200}, {"/main.js", 200}, {"/spike/config", 200}, {"/api/not-a-route", 404}, {"/missing.js", 404},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", test.path, nil))
		if response.Code != test.status {
			t.Fatalf("%s: got %d", test.path, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("POST", "/spike/report", strings.NewReader(`{"user_agent":"Native test","results":[{"id":0,"error":"codec unavailable"}]}`)))
	if response.Code != http.StatusNoContent {
		t.Fatal(response.Body.String())
	}
	report := <-s.Reports
	if report.Results[0].Played || report.Results[0].Error != "codec unavailable" {
		t.Fatal("failure was not preserved")
	}
	encoded, err := json.Marshal(s.Evidence(report))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(s.Config.Tracks[0].URL)) {
		t.Fatal("shareable evidence leaked the media capability URL")
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("POST", "/spike/report", strings.NewReader(`{"user_agent":"x","results":[]}`)))
	if response.Code != http.StatusBadRequest {
		t.Fatal("incomplete report accepted")
	}
}

func TestExplicitFilesRequired(t *testing.T) {
	if _, err := Start(context.Background(), nil, false); err == nil {
		t.Fatal("missing explicit files accepted")
	}
	if _, err := Start(context.Background(), []string{t.TempDir()}, false); err == nil {
		t.Fatal("directory accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	path := filepath.Join(t.TempDir(), "file.mp3")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(ctx, []string{path}, false); err == nil {
		t.Fatal("cancelled startup accepted")
	}
}
