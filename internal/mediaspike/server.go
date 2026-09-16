// Package mediaspike is an isolated Phase 0 harness, not the library runtime.
// It exposes only explicitly supplied files; it never opens the music database.
package mediaspike

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/media"
)

type Track struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	URL           string `json:"url"`
	ContentType   string `json:"content_type"`
	Size          int64  `json:"size"`
	Duration      *int   `json:"duration"`
	DurationError string `json:"duration_error"`
	path          string
}

type Config struct {
	AutoRun  bool                 `json:"auto_run"`
	Platform string               `json:"platform"`
	Tracks   []Track              `json:"tracks"`
	FFprobe  media.ToolCapability `json:"ffprobe"`
	Aubio    media.ToolCapability `json:"aubio"`
}

type TrackResult struct {
	ID                     int      `json:"id"`
	Duration               *float64 `json:"duration"`
	Played                 bool     `json:"played"`
	SeekForward            bool     `json:"seek_forward"`
	SeekBackward           bool     `json:"seek_backward"`
	Ended                  bool     `json:"ended"`
	TransitionFromPrevious *bool    `json:"transition_from_previous"`
	Error                  string   `json:"error"`
}

type Report struct {
	UserAgent string        `json:"user_agent"`
	Results   []TrackResult `json:"results"`
}

type RequestRecord struct {
	TrackID int    `json:"track_id"`
	Method  string `json:"method"`
	Range   string `json:"range"`
	Status  int    `json:"status"`
	Bytes   int64  `json:"bytes"`
}

type Evidence struct {
	Config   Config          `json:"config"`
	Report   Report          `json:"report"`
	Requests []RequestRecord `json:"requests"`
}

type Server struct {
	Config   Config
	Reports  chan Report
	Errors   chan error
	server   *http.Server
	mu       sync.Mutex
	requests []RequestRecord
}

// Start binds loopback on an OS-assigned port. A random, per-process capability
// path protects media even from other browser origins; the token is never logged.
func Start(ctx context.Context, paths []string, autoRun bool) (*Server, error) {
	if len(paths) == 0 || len(paths) > 32 {
		return nil, errors.New("supply between 1 and 32 media files explicitly")
	}
	tracks := make([]Track, 0, len(paths))
	for id, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%q is not a regular file", path)
		}
		contentType, err := mediaType(resolved)
		if err != nil {
			return nil, err
		}
		track := Track{ID: id, Name: filepath.Base(resolved), ContentType: contentType, Size: info.Size(), path: resolved}
		duration, err := media.ReadDuration(ctx, resolved)
		if err != nil {
			track.DurationError = err.Error()
		} else {
			track.Duration = &duration
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tracks = append(tracks, track)
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	host := listener.Addr().String()
	prefix := "/" + hex.EncodeToString(token) + "/media/"
	for i := range tracks {
		tracks[i].URL = "http://" + host + prefix + strconv.Itoa(tracks[i].ID)
	}
	s := &Server{
		Config: Config{AutoRun: autoRun, Platform: runtime.GOOS + "/" + runtime.GOARCH, Tracks: tracks,
			FFprobe: media.FFprobeCapability(), Aubio: analyzer.AubioCapability()},
		Reports: make(chan Report, 1), Errors: make(chan error, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+prefix+"{id}", s.serveMedia)
	s.server = &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != host {
				http.Error(w, "unexpected host", http.StatusForbidden)
				return
			}
			mux.ServeHTTP(w, r)
		}),
	}
	go func() {
		if err := s.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.Errors <- err
		}
	}()
	return s, nil
}

func mediaType(path string) (string, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp3":
		return "audio/mpeg", nil
	case ".flac":
		return "audio/flac", nil
	case ".ogg":
		return "audio/ogg", nil
	case ".m4a":
		return "audio/mp4", nil
	default:
		return "", fmt.Errorf("unsupported media extension: %q", filepath.Ext(path))
	}
}

func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 0 || id >= len(s.Config.Tracks) {
		http.NotFound(w, r)
		return
	}
	track := s.Config.Tracks[id]
	file, err := os.Open(track.path)
	if err != nil {
		http.Error(w, "test file unavailable", http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "test file is not readable regular media", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", track.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	recorder := &responseRecord{ResponseWriter: w, status: http.StatusOK}
	// ServeContent streams from the seekable file. No audio goes through JSON,
	// generated bindings, or a JavaScript buffer; GET/HEAD/ranges stay ordinary HTTP.
	http.ServeContent(recorder, r, track.Name, info.ModTime(), file)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) < 4096 {
		s.requests = append(s.requests, RequestRecord{id, r.Method, r.Header.Get("Range"), recorder.status, recorder.bytes})
	}
}

type responseRecord struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *responseRecord) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseRecord) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	w.bytes += int64(n)
	return n, err
}

// Assets is served by Wails' asset transport, separate from loopback media.
// There are no library routes, filesystem administration, or generated bindings.
func (s *Server) Assets(assets fs.FS) (http.Handler, error) {
	if _, err := fs.Stat(assets, "index.html"); err != nil {
		return nil, fmt.Errorf("compiled Angular spike assets missing; run the desktop build task: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /spike/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(w).Encode(s.Config); err != nil {
			return // The WebView disconnected; no server state was mutated.
		}
	})
	mux.HandleFunc("POST /spike/report", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var report Report
		if err := decoder.Decode(&report); err != nil || len(report.Results) != len(s.Config.Tracks) || report.UserAgent == "" {
			http.Error(w, "invalid media report", http.StatusBadRequest)
			return
		}
		for i, result := range report.Results {
			if result.ID != s.Config.Tracks[i].ID {
				http.Error(w, "report track order mismatch", http.StatusBadRequest)
				return
			}
		}
		select {
		case s.Reports <- report:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "report has not been consumed", http.StatusConflict)
		}
	})
	mux.Handle("GET /", http.FileServerFS(assets))
	return mux, nil
}

// Evidence removes the per-process media capability URLs from shareable reports.
func (s *Server) Evidence(report Report) Evidence {
	s.mu.Lock()
	defer s.mu.Unlock()
	config := s.Config
	config.Tracks = append([]Track(nil), config.Tracks...)
	for i := range config.Tracks {
		config.Tracks[i].URL = ""
	}
	return Evidence{Config: config, Report: report, Requests: append([]RequestRecord(nil), s.requests...)}
}

func (s *Server) Close(ctx context.Context) error {
	if err := s.server.Shutdown(ctx); err != nil {
		_ = s.server.Close()
		return err
	}
	return nil
}
