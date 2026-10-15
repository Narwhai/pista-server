// Package app assembles the reusable headless backend runtime.
package app

import (
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"time"

	"web-music-player/internal/httpsecurity"
)

// Config contains every mutable location and lifecycle policy required by a
// runtime. No path is inferred from the process working directory.
type Config struct {
	HTTPDeployment            httpsecurity.Config
	DataDir                   string
	CacheDir                  string
	LibraryRoots              []string
	LegacyPathRoot            string
	AnalysisWorkers           int
	BackgroundTaskConcurrency int
	DraftCleanupInterval      time.Duration
	HTTPShutdownTimeout       time.Duration
	ReadHeaderTimeout         time.Duration
	IdleTimeout               time.Duration
	Logger                    *log.Logger
}

func (c Config) validate() error {
	if _, err := httpsecurity.New(c.HTTPDeployment); err != nil {
		return err
	}
	if c.DataDir == "" || !filepath.IsAbs(c.DataDir) {
		return fmt.Errorf("data directory must be an explicit absolute path: %q", c.DataDir)
	}
	if c.CacheDir == "" || !filepath.IsAbs(c.CacheDir) {
		return fmt.Errorf("cache directory must be an explicit absolute path: %q", c.CacheDir)
	}
	if filepath.Clean(c.DataDir) == filepath.Clean(c.CacheDir) {
		return errors.New("data and cache directories must be different")
	}
	if len(c.LibraryRoots) == 0 {
		return errors.New("at least one library root is required")
	}
	for _, root := range c.LibraryRoots {
		if root == "" || !filepath.IsAbs(root) {
			return fmt.Errorf("library root must be an explicit absolute path: %q", root)
		}
	}
	if c.LegacyPathRoot != "" && !filepath.IsAbs(c.LegacyPathRoot) {
		return fmt.Errorf("legacy path root must be absolute: %q", c.LegacyPathRoot)
	}
	if c.AnalysisWorkers <= 0 {
		return errors.New("analysis worker count must be positive")
	}
	if c.BackgroundTaskConcurrency <= 0 {
		return errors.New("background task concurrency must be positive")
	}
	if c.DraftCleanupInterval <= 0 {
		return errors.New("draft cleanup interval must be positive")
	}
	if c.HTTPShutdownTimeout <= 0 {
		return errors.New("HTTP shutdown timeout must be positive")
	}
	if c.ReadHeaderTimeout <= 0 {
		return errors.New("HTTP read-header timeout must be positive")
	}
	if c.IdleTimeout <= 0 {
		return errors.New("HTTP idle timeout must be positive")
	}
	if c.Logger == nil {
		return errors.New("runtime logger is required")
	}
	return nil
}
