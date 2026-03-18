package api

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
)

type directoryEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type browseResponse struct {
	Current     string           `json:"current"`
	Parent      string           `json:"parent"`
	Directories []directoryEntry `json:"directories"`
}

// GET /api/browse?path=... — list subdirectories at the given path.
// If no path is given, returns the user's home directory contents.
func browseDirectories(c *gin.Context) {
	requestedPath := c.Query("path")

	// Default to user home directory
	if requestedPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Cannot determine home directory"})
			return
		}
		requestedPath = home
	}

	// Clean and resolve the path
	absPath, err := filepath.Abs(requestedPath)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid path"})
		return
	}

	// Check that the path exists and is a directory
	info, err := os.Stat(absPath)
	if os.IsNotExist(err) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Path does not exist"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Cannot access path"})
		return
	}
	if !info.IsDir() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Path is not a directory"})
		return
	}

	// Compute parent
	parent := filepath.Dir(absPath)
	if parent == absPath {
		// We're at a root — no parent
		parent = ""
	}

	// Read directory entries
	entries, err := os.ReadDir(absPath)
	if err != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "Cannot read directory"})
		return
	}

	// Collect only directories, skip hidden ones
	var dirs []directoryEntry
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if isHiddenEntry(name) {
			continue
		}
		dirs = append(dirs, directoryEntry{
			Name: name,
			Path: filepath.Join(absPath, name),
		})
	}

	// Sort alphabetically, case-insensitive
	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})

	if dirs == nil {
		dirs = []directoryEntry{}
	}

	c.JSON(http.StatusOK, browseResponse{
		Current:     absPath,
		Parent:      parent,
		Directories: dirs,
	})
}

// isHiddenEntry returns true for entries that should be hidden in the browser.
func isHiddenEntry(name string) bool {
	// Unix hidden files/dirs
	if strings.HasPrefix(name, ".") {
		return true
	}
	// Windows system directories
	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(name)
		switch upper {
		case "$RECYCLE.BIN", "SYSTEM VOLUME INFORMATION", "RECOVERY":
			return true
		}
	}
	return false
}
