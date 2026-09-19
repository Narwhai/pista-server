package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"web-music-player/internal/artwork"
	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

type createPlaylistRequest struct {
	Name string `json:"name"`
}

type renamePlaylistRequest struct {
	Name string `json:"name"`
}

type addPlaylistItemsRequest struct {
	SongIDs []int `json:"song_ids"`
}

type reorderPlaylistRequest struct {
	SongIDs []int `json:"song_ids"`
}

func getPlaylists(c *gin.Context) {
	playlists, err := models.GetPlaylists()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, playlists)
}

func searchPlaylists(c *gin.Context) {
	query := c.Query("q")
	if query == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Query parameter 'q' is required"})
		return
	}

	playlists, err := models.SearchPlaylists(query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, playlists)
}

func getPlaylistByID(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	playlist, err := models.GetPlaylistByID(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Playlist not found"})
		return
	}

	c.JSON(http.StatusOK, playlist)
}

func createPlaylist(c *gin.Context) {
	var req createPlaylistRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	if req.Name == "" {
		req.Name = "Untitled Playlist"
	}

	playlist, err := models.CreatePlaylist(req.Name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusCreated, playlist)
}

func renamePlaylist(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var req renamePlaylistRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	if req.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Name is required"})
		return
	}

	playlist, err := models.RenamePlaylist(id, req.Name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, playlist)
}

func (s *Server) deletePlaylist(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	s.playlistCoverMu.Lock()
	defer s.playlistCoverMu.Unlock()

	storedCover, coverErr := models.GetPlaylistCoverPath(id)
	if err := models.DeletePlaylist(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if coverErr == nil {
		if coverPath, resolveErr := s.resolvePlaylistCoverPath(storedCover); resolveErr == nil {
			if removeErr := os.Remove(coverPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				s.logger.Printf("remove deleted playlist %d cover: %v", id, removeErr)
			}
		}
	}

	c.Status(http.StatusNoContent)
}

func addPlaylistItems(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var req addPlaylistItemsRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	if err := models.AddSongsToPlaylist(id, req.SongIDs); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	playlist, err := models.GetPlaylistByID(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, playlist)
}

func removePlaylistItem(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	songID, err := strconv.Atoi(c.Param("song_id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid song ID"})
		return
	}

	if err := models.RemoveSongFromPlaylist(id, songID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	playlist, err := models.GetPlaylistByID(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, playlist)
}

func reorderPlaylist(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var req reorderPlaylistRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	if err := models.ReorderPlaylist(id, req.SongIDs); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	playlist, err := models.GetPlaylistByID(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, playlist)
}

func undoPlaylist(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	if err := models.UndoPlaylist(id); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	playlist, err := models.GetPlaylistByID(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, playlist)
}

func (s *Server) getPlaylistCover(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	storedPath, err := models.GetPlaylistCoverPath(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Cover not found"})
		return
	}
	path, err := s.resolvePlaylistCoverPath(storedPath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}

	targetSize, wantResize := artwork.ParseSizeParam(c.Query("size"))
	if !wantResize {
		c.File(path)
		return
	}

	cachePath, err := s.artwork.GetOrCreateResizedFile(path, targetSize)
	if err != nil {
		c.File(path)
		return
	}

	c.Header("Content-Type", "image/jpeg")
	c.File(cachePath)
}

func (s *Server) uploadPlaylistCover(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}
	s.playlistCoverMu.Lock()
	defer s.playlistCoverMu.Unlock()
	if playlist, err := models.GetPlaylistByID(id); err != nil || playlist == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Playlist not found"})
		return
	}

	header, err := c.FormFile("cover")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cover file is required"})
		return
	}
	source, err := header.Open()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot open cover upload"})
		return
	}
	defer source.Close()

	extension := strings.ToLower(filepath.Ext(header.Filename))
	switch extension {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "cover filename must use a supported image extension"})
		return
	}
	temporary, err := os.CreateTemp(s.playlistCovers, fmt.Sprintf(".playlist-%d-*", id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create cover file"})
		return
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if _, err := io.Copy(temporary, source); err != nil {
		_ = temporary.Close()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save cover image"})
		return
	}
	if err := temporary.Close(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to close cover image"})
		return
	}
	coverPath := temporaryPath + extension
	if err := os.Rename(temporaryPath, coverPath); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to publish cover image"})
		return
	}
	removeTemporary = false

	oldStoredPath, oldPathErr := models.GetPlaylistCoverPath(id)
	if err := models.SavePlaylistCover(id, coverPath); err != nil {
		_ = os.Remove(coverPath)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save cover record"})
		return
	}
	if oldPathErr == nil {
		if oldPath, resolveErr := s.resolvePlaylistCoverPath(oldStoredPath); resolveErr == nil && oldPath != coverPath {
			if removeErr := os.Remove(oldPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				s.logger.Printf("remove replaced playlist %d cover: %v", id, removeErr)
			}
		}
	}

	playlist, err := models.GetPlaylistByID(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, playlist)
}

func (s *Server) resolvePlaylistCoverPath(storedPath string) (string, error) {
	if strings.TrimSpace(storedPath) == "" {
		return "", errors.New("playlist cover path is empty")
	}
	candidate := storedPath
	if !filepath.IsAbs(candidate) {
		if filepath.Base(candidate) == candidate {
			candidate = filepath.Join(s.playlistCovers, candidate)
		} else {
			if s.legacyPathRoot == "" {
				return "", fmt.Errorf("relative playlist cover path %q requires an explicit legacy path root", storedPath)
			}
			candidate = filepath.Join(s.legacyPathRoot, candidate)
		}
	}
	candidate = filepath.Clean(candidate)
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		candidate = filepath.Clean(resolved)
	}
	if pathWithin(s.playlistCovers, candidate) || (s.legacyPathRoot != "" && pathWithin(s.legacyPathRoot, candidate)) {
		return candidate, nil
	}
	return "", fmt.Errorf("playlist cover path is outside configured storage: %q", candidate)
}

func pathWithin(root string, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}
