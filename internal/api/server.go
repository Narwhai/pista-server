package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"web-music-player/internal/artwork"
	"web-music-player/internal/auth"
	"web-music-player/internal/httpsecurity"
	"web-music-player/internal/jobs"
	"web-music-player/internal/library"

	"github.com/gin-gonic/gin"
)

type Services struct {
	DB             *sql.DB
	HTTPPolicy     *httpsecurity.Policy
	Paths          *library.Resolver
	Artwork        *artwork.Cache
	PlaylistCovers string
	LegacyPathRoot string
	Jobs           *jobs.Manager
	Logger         *log.Logger
	AubioAvailable func() bool
	DetectSongBPM  func(context.Context, string) (float64, error)
}

type Server struct {
	db              *sql.DB
	httpPolicy      *httpsecurity.Policy
	auth            *auth.Store
	pairingLimiter  redemptionLimiter
	now             func() time.Time
	paths           *library.Resolver
	artwork         *artwork.Cache
	playlistCovers  string
	legacyPathRoot  string
	jobs            *jobs.Manager
	logger          *log.Logger
	aubioAvailable  func() bool
	detectSongBPM   func(context.Context, string) (float64, error)
	playlistCoverMu sync.Mutex
}

func NewServer(services Services) (*Server, error) {
	if services.DB == nil {
		return nil, errors.New("API database is required")
	}
	if services.HTTPPolicy == nil {
		return nil, errors.New("API HTTP deployment policy is required")
	}
	if services.Paths == nil {
		return nil, errors.New("API library path resolver is required")
	}
	if services.Artwork == nil {
		return nil, errors.New("API artwork cache is required")
	}
	if !filepath.IsAbs(services.PlaylistCovers) {
		return nil, errors.New("API playlist cover directory must be absolute")
	}
	playlistCovers := filepath.Clean(services.PlaylistCovers)
	if services.LegacyPathRoot != "" && !filepath.IsAbs(services.LegacyPathRoot) {
		return nil, errors.New("API legacy path root must be absolute when configured")
	}
	if services.Jobs == nil {
		return nil, errors.New("API background job manager is required")
	}
	if services.Logger == nil {
		return nil, errors.New("API logger is required")
	}
	if services.AubioAvailable == nil {
		return nil, errors.New("API aubio capability function is required")
	}
	if services.DetectSongBPM == nil {
		return nil, errors.New("API BPM detector is required")
	}
	credentials, err := auth.NewStore(context.Background(), services.DB, time.Now, rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("open API authentication store: %w", err)
	}
	if err := os.MkdirAll(playlistCovers, 0o700); err != nil {
		return nil, fmt.Errorf("create API playlist cover directory: %w", err)
	}
	coverInfo, err := os.Lstat(playlistCovers)
	if err != nil {
		return nil, fmt.Errorf("inspect API playlist cover directory: %w", err)
	}
	if !coverInfo.IsDir() {
		return nil, fmt.Errorf("API playlist cover path is not a directory: %q", playlistCovers)
	}
	probe, err := os.CreateTemp(playlistCovers, ".write-test-*")
	if err != nil {
		return nil, fmt.Errorf("verify API playlist cover directory is writable: %w", err)
	}
	probePath := probe.Name()
	if err := probe.Close(); err != nil {
		closeErr := fmt.Errorf("close API playlist cover write probe: %w", err)
		if removeErr := os.Remove(probePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return nil, errors.Join(closeErr, fmt.Errorf("remove failed API playlist cover write probe: %w", removeErr))
		}
		return nil, closeErr
	}
	if err := os.Remove(probePath); err != nil {
		return nil, fmt.Errorf("remove API playlist cover write probe: %w", err)
	}
	legacyPathRoot := ""
	if services.LegacyPathRoot != "" {
		legacyPathRoot = filepath.Clean(services.LegacyPathRoot)
	}
	return &Server{
		db:             services.DB,
		httpPolicy:     services.HTTPPolicy,
		auth:           credentials,
		now:            time.Now,
		paths:          services.Paths,
		artwork:        services.Artwork,
		playlistCovers: playlistCovers,
		legacyPathRoot: legacyPathRoot,
		jobs:           services.Jobs,
		logger:         services.Logger,
		aubioAvailable: services.AubioAvailable,
		detectSongBPM:  services.DetectSongBPM,
	}, nil
}

func NewRouter(server *Server) (*gin.Engine, error) {
	if server == nil {
		return nil, errors.New("API server is required")
	}
	router := gin.New()
	router.RedirectTrailingSlash = false
	router.RedirectFixedPath = false
	router.Use(server.safeLogger(), server.recoverRequest())
	server.RegisterRoutes(router)
	return router, nil
}
