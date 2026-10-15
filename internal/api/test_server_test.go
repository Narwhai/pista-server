package api

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/artwork"
	"web-music-player/internal/auth"
	"web-music-player/internal/httpsecurity"
	"web-music-player/internal/jobs"
	"web-music-player/internal/library"
	"web-music-player/internal/models"
	"web-music-player/internal/scanner"

	"github.com/gin-gonic/gin"
)

func newTestAPIServer(t *testing.T) *Server {
	t.Helper()
	if models.DB == nil {
		db, err := models.OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "api.db"))
		if err != nil {
			t.Fatal(err)
		}
		if err := models.InitializeSchema(context.Background(), db); err != nil {
			if closeErr := db.Close(); closeErr != nil {
				t.Errorf("close API test database after schema failure: %v", closeErr)
			}
			t.Fatal(err)
		}
		models.DB = db
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Errorf("close API test database: %v", err)
			}
			if models.DB == db {
				models.DB = nil
			}
		})
	}

	root := filepath.Join(t.TempDir(), "library")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	resolver, err := library.NewResolver([]string{root}, root)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(t.TempDir(), "cache")
	coverDir := filepath.Join(t.TempDir(), "covers")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cache, err := artwork.NewCache(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	logger := log.New(io.Discard, "", 0)
	manager, err := jobs.New(context.Background(), jobs.Config{
		Scan:            func(context.Context, scanner.ScanOptions, scanner.ProgressReporter) error { return nil },
		Analyze:         func(context.Context, *analyzer.AnalysisProgress) error { return nil },
		TaskConcurrency: 2,
		Logger:          logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown API test job manager: %v", err)
		}
	})
	policy, err := httpsecurity.New(httpsecurity.Config{
		PublicBaseURL: "https://test.example/", Transport: "trusted-proxy", TrustedProxies: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(Services{
		DB:             models.DB,
		HTTPPolicy:     policy,
		Paths:          resolver,
		Artwork:        cache,
		PlaylistCovers: coverDir,
		LegacyPathRoot: root,
		Jobs:           manager,
		Logger:         logger,
		AubioAvailable: analyzer.IsAubioAvailable,
		DetectSongBPM:  analyzer.DetectBPMWithAubioContext,
	})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func testRouter(t *testing.T) *gin.Engine {
	t.Helper()
	router := gin.New()
	registerHandlerTestRoutes(t, router, newTestAPIServer(t))
	return router
}

func setTestProxyHeaders(request *http.Request) {
	request.RemoteAddr = "127.0.0.1:12345"
	request.Host = "test.example"
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-For", "192.0.2.10")
}

// Existing handler-focused regressions use actual persisted credentials. Auth
// boundary tests use NewRouter directly and never install this test adapter.
func registerHandlerTestRoutes(t *testing.T, router *gin.Engine, server *Server) {
	t.Helper()
	code, err := server.auth.IssueCode(context.Background(), auth.Playback|auth.Directories|auth.Scan|auth.Admin)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := server.auth.Redeem(context.Background(), server.auth.InstanceID(), code.Code, "Handler regression client")
	if err != nil {
		t.Fatal(err)
	}
	router.Use(func(c *gin.Context) {
		setTestProxyHeaders(c.Request)
		c.Request.Header.Set("Authorization", "Bearer "+credentials.AccessToken)
		c.Next()
	})
	server.RegisterRoutes(router)
}
