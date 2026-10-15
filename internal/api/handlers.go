package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/artwork"
	"web-music-player/internal/auth"
	"web-music-player/internal/jobs"
	"web-music-player/internal/models"
	"web-music-player/internal/scanner"

	"github.com/dhowden/tag"
	"github.com/gin-gonic/gin"
	"slices"
)

// ScanRequest represents the request body for the scan endpoint
type ScanRequest struct {
	Path    string `json:"path"`
	Mode    string `json:"mode"`     // "quick", "full", or "album"
	AlbumID int    `json:"album_id"` // Only used when mode is "album"
}

type SongBPMUpdateRequest struct {
	BPM *float64 `json:"bpm"`
}

var errSongBPMChanged = errors.New("song BPM changed while analysis was running")

func (s *Server) RegisterRoutes(r *gin.Engine) {
	r.Use(s.enforceHTTPPolicy())
	api := r.Group(s.httpPolicy.Prefix() + "/api")
	{
		// Read-only connection bootstrap; identity is not authentication.
		api.GET("/server-info", s.getServerInfo)
		api.POST("/auth/pair", s.pairClient)
		api.GET("/auth/refresh", s.refreshChallenge)
		api.POST("/auth/refresh", s.refreshSession)
		api.DELETE("/auth/session", s.revokeSession)

		// Header-authenticated media is an intermediate step; resource-scoped
		// tickets and native audio/image transport remain a separate slice.
		api.HEAD("/stream/:id", s.authorize(auth.Playback), s.streamSong)
		api.HEAD("/artwork/:id", s.authorize(auth.Playback), s.getArtwork)
		api.HEAD("/album-artwork", s.authorize(auth.Playback), s.getAlbumArtwork)
		api.HEAD("/album-artwork/:id", s.authorize(auth.Playback), s.getAlbumArtworkByID)
		api.HEAD("/playlists/:id/cover", s.authorize(auth.Playback), s.getPlaylistCover)

		// Optional user-installed media tools
		api.GET("/media/capabilities", s.authorize(auth.Playback), getMediaCapabilities)

		// Song endpoints
		api.GET("/songs", s.authorize(auth.Playback), getSongs)
		api.PATCH("/songs/:id/bpm", s.authorize(auth.Scan), updateSongBPM)
		api.POST("/songs/:id/bpm/analyze", s.authorize(auth.Scan), s.analyzeSongBPM)
		api.GET("/stream/:id", s.authorize(auth.Playback), s.streamSong)
		api.GET("/search", s.authorize(auth.Playback), searchSongs)

		// Album endpoints
		api.GET("/albums", s.authorize(auth.Playback), getAlbums)
		api.GET("/albums/detail/:id", s.authorize(auth.Playback), getAlbumByID)
		api.GET("/albums/:artist/:album", s.authorize(auth.Playback), getAlbum)
		api.GET("/albums/search", s.authorize(auth.Playback), searchAlbums)

		// Artist endpoints
		api.GET("/artists", s.authorize(auth.Playback), getArtists)
		api.GET("/artists/:name", s.authorize(auth.Playback), getArtist)
		api.GET("/artists/:name/featured-songs", s.authorize(auth.Playback), getArtistFeaturedSongs)
		api.GET("/artists/:name/as-producer", s.authorize(auth.Playback), getArtistAsProducer)
		api.GET("/artists/:name/as-engineer", s.authorize(auth.Playback), getArtistAsEngineer)
		api.GET("/artists/:name/as-composer", s.authorize(auth.Playback), getArtistAsComposer)
		api.GET("/artists/:name/as-lyricist", s.authorize(auth.Playback), getArtistAsLyricist)
		api.GET("/artists/:name/credits", s.authorize(auth.Playback), getArtistCredits)
		api.GET("/artists/search", s.authorize(auth.Playback), searchArtists)

		// Label endpoints
		api.GET("/labels/:name/albums", s.authorize(auth.Playback), getAlbumsByLabel)

		// Language endpoints
		api.GET("/languages", s.authorize(auth.Playback), getLanguages)
		api.GET("/languages/:lang/songs", s.authorize(auth.Playback), getSongsByLanguage)

		// Artwork endpoints
		api.GET("/artwork/:id", s.authorize(auth.Playback), s.getArtwork)
		api.GET("/album-artwork", s.authorize(auth.Playback), s.getAlbumArtwork)
		api.GET("/album-artwork/:id", s.authorize(auth.Playback), s.getAlbumArtworkByID)

		// Playlist endpoints
		api.GET("/playlists", s.authorize(auth.Playback), getPlaylists)
		api.GET("/playlists/search", s.authorize(auth.Playback), searchPlaylists)
		api.GET("/playlists/:id", s.authorize(auth.Playback), getPlaylistByID)
		api.GET("/playlists/:id/cover", s.authorize(auth.Playback), s.getPlaylistCover)
		api.POST("/playlists", s.authorize(auth.Playback), createPlaylist)
		api.PATCH("/playlists/:id", s.authorize(auth.Playback), renamePlaylist)
		api.PUT("/playlists/:id/cover", s.authorize(auth.Playback), s.uploadPlaylistCover)
		api.DELETE("/playlists/:id", s.authorize(auth.Playback), s.deletePlaylist)
		api.POST("/playlists/:id/items", s.authorize(auth.Playback), addPlaylistItems)
		api.DELETE("/playlists/:id/items/:song_id", s.authorize(auth.Playback), removePlaylistItem)
		api.PATCH("/playlists/:id/reorder", s.authorize(auth.Playback), reorderPlaylist)
		api.POST("/playlists/:id/undo", s.authorize(auth.Playback), undoPlaylist)

		// Listening queue endpoints
		api.GET("/queues", s.authorize(auth.Playback), getQueues)
		api.GET("/queues/active", s.authorize(auth.Playback), getActiveQueue)
		api.POST("/queues", s.authorize(auth.Playback), createQueue)
		api.POST("/queues/drafts", s.authorize(auth.Playback), createDraftQueue)
		api.GET("/queues/:id", s.authorize(auth.Playback), getQueueByID)
		api.POST("/queues/:id/activate", s.authorize(auth.Playback), activateQueue)
		api.PATCH("/queues/:id", s.authorize(auth.Playback), updateQueue)
		api.POST("/queues/:id/save", s.authorize(auth.Playback), saveDraftQueue)
		api.DELETE("/queues/:id", s.authorize(auth.Playback), deleteQueue)
		api.POST("/queues/:id/items", s.authorize(auth.Playback), addQueueItems)
		api.DELETE("/queues/:id/items/:entry_id", s.authorize(auth.Playback), removeQueueItem)
		api.PATCH("/queues/:id/reorder", s.authorize(auth.Playback), reorderQueue)
		api.POST("/queues/:id/advance", s.authorize(auth.Playback), advanceQueue)
		api.POST("/queues/:id/previous", s.authorize(auth.Playback), previousQueue)
		api.PATCH("/queues/:id/playback-state", s.authorize(auth.Playback), updateQueuePlaybackState)

		// Filesystem browsing
		api.GET("/browse", s.authorize(auth.Directories), s.browseDirectories)

		// Settings endpoints
		api.GET("/settings", s.authorize(auth.Admin), s.getSettings)
		api.PUT("/settings", s.authorize(auth.Admin), s.putSettings)
		api.GET("/settings/:key", s.authorize(auth.Admin), s.getSetting)
		api.PUT("/settings/:key", s.authorize(auth.Admin), s.putSetting)
		api.DELETE("/settings/:key", s.authorize(auth.Admin), s.deleteSetting)

		// Last.fm scrobbling endpoints
		api.GET("/lastfm/status", s.authorize(auth.Playback), s.getLastfmStatus)
		api.GET("/lastfm/auth-url", s.authorize(auth.Admin), s.getLastfmAuthURL)
		api.POST("/lastfm/auth", s.authorize(auth.Admin), s.postLastfmAuth)
		api.DELETE("/lastfm/auth", s.authorize(auth.Admin), s.deleteLastfmAuth)
		api.POST("/lastfm/now-playing", s.authorize(auth.Playback), s.postLastfmNowPlaying)
		api.POST("/lastfm/scrobble", s.authorize(auth.Playback), s.postLastfmScrobble)

		// Library management
		api.POST("/scan", s.authorize(auth.Scan), s.triggerScan)

		// BPM analysis endpoints
		api.GET("/songs/bpm", s.authorize(auth.Playback), s.searchSongsByBPMRange)
		api.POST("/bpm/analyze", s.authorize(auth.Scan), s.triggerBPMAnalysis)
		api.GET("/bpm/status", s.authorize(auth.Scan), s.getBPMStatus)
		api.GET("/bpm/distribution", s.authorize(auth.Playback), s.getBPMDistribution)

		// Runtime-owned background job status
		api.GET("/jobs/:id", s.authorize(auth.Scan), s.getJobStatus)

		// Play history endpoints
		api.POST("/play-history", s.authorize(auth.Playback), recordPlay)
		api.GET("/play-history", s.authorize(auth.Playback), getPlayHistory)
		api.GET("/play-history/recent-songs", s.authorize(auth.Playback), getRecentSongs)
		api.GET("/play-history/recent-albums", s.authorize(auth.Playback), getRecentAlbums)
	}
}

func getSongs(c *gin.Context) {
	songs, err := models.GetAllSongs()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func updateSongBPM(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid song id"})
		return
	}

	var req SongBPMUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if req.BPM != nil && *req.BPM <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bpm must be greater than 0"})
		return
	}

	if err := models.SetSongManualBPM(id, req.BPM); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if req.BPM == nil {
		c.JSON(http.StatusOK, gin.H{"id": id, "bpm": nil, "bpm_source": nil})
		return
	}

	c.JSON(http.StatusOK, gin.H{"id": id, "bpm": *req.BPM, "bpm_source": "manual"})
}

func (s *Server) analyzeSongBPM(c *gin.Context) {
	if !s.aubioAvailable() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":   "aubio is not installed",
			"install": "sudo pacman -S aubio (Arch) / sudo apt install aubio-tools (Debian/Ubuntu) / brew install aubio (macOS)",
		})
		return
	}

	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid song id"})
		return
	}

	var storedPath string
	var originalBPM sql.NullFloat64
	var originalSource string
	err = s.db.QueryRowContext(c.Request.Context(), `
		SELECT path, bpm, COALESCE(bpm_source, '')
		FROM songs
		WHERE id = ?
	`, id).Scan(&storedPath, &originalBPM, &originalSource)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "song not found"})
		return
	}
	path, err := s.paths.ResolveStored(storedPath)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}

	var bpm float64
	err = s.jobs.RunExclusiveAnalysis(c.Request.Context(), func(ctx context.Context) error {
		var detectErr error
		bpm, detectErr = s.detectSongBPM(ctx, path)
		if detectErr != nil {
			return detectErr
		}
		result, updateErr := s.db.ExecContext(ctx, `
			UPDATE songs
			SET bpm = ?, bpm_source = 'aubio'
			WHERE id = ?
				AND COALESCE(bpm_source, '') = ?
				AND ((? = 0 AND bpm IS NULL) OR (? = 1 AND bpm = ?))
		`, bpm, id, originalSource, originalBPM.Valid, originalBPM.Valid, originalBPM.Float64)
		if updateErr != nil {
			return updateErr
		}
		updated, updateErr := result.RowsAffected()
		if updateErr != nil {
			return updateErr
		}
		if updated != 1 {
			return errSongBPMChanged
		}
		return nil
	})
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, jobs.ErrAnalysisActive) || errors.Is(err, jobs.ErrScanRunning) || errors.Is(err, errSongBPMChanged) {
			status = http.StatusConflict
		} else if errors.Is(err, jobs.ErrStopping) {
			status = http.StatusServiceUnavailable
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"id": id, "bpm": bpm, "bpm_source": "aubio"})
}

func (s *Server) streamSong(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var storedPath string
	err = s.db.QueryRowContext(c.Request.Context(), "SELECT path FROM songs WHERE id = ?", id).Scan(&storedPath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Song not found"})
		return
	}
	path, err := s.paths.ResolveStored(storedPath)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	if _, err := os.Stat(path); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Song file not found"})
		return
	}

	// Gin delegates to http.ServeFile, preserving byte-range behavior.
	c.File(path)
}

func (s *Server) getArtwork(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var storedPath string
	err = s.db.QueryRowContext(c.Request.Context(), "SELECT path FROM songs WHERE id = ?", id).Scan(&storedPath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Song not found"})
		return
	}
	path, err := s.paths.ResolveStored(storedPath)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	targetSize, wantResize := artwork.ParseSizeParam(c.Query("size"))

	f, err := os.Open(path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	defer f.Close()

	m, err := tag.ReadFrom(f)
	if err == nil && m.Picture() != nil {
		// Embedded artwork found
		picture := m.Picture()
		if wantResize {
			resized, err := s.artwork.GetOrCreateResizedData(picture.Data, path, targetSize)
			if err == nil {
				c.Data(http.StatusOK, "image/jpeg", resized)
				return
			}
			// Fall back to original on resize error.
		}
		c.Data(http.StatusOK, picture.MIMEType, picture.Data)
		return
	}

	// No embedded artwork, check for folder images
	dir := filepath.Dir(path)

	// Preferred cover filenames (case-insensitive)
	preferredNames := []string{"cover", "folder", "album", "front"}
	imageExts := []string{".jpg", ".jpeg", ".png", ".gif", ".webp"}

	// First, try preferred filenames
	for _, name := range preferredNames {
		for _, ext := range imageExts {
			coverPath := filepath.Join(dir, name+strings.ToLower(ext))
			if _, err := os.Stat(coverPath); err == nil {
				s.serveFileWithOptionalResize(c, coverPath, targetSize, wantResize)
				return
			}
		}
	}

	// If no preferred names found, use any image file in the directory
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				ext := strings.ToLower(filepath.Ext(entry.Name()))
				if slices.Contains(imageExts, ext) {
					s.serveFileWithOptionalResize(c, filepath.Join(dir, entry.Name()), targetSize, wantResize)
					return
				}
			}
		}
	}

	c.Status(http.StatusNotFound)
}

func (s *Server) getAlbumArtwork(c *gin.Context) {
	albumArtist := c.Query("album_artist")
	album := c.Query("album")

	if albumArtist == "" || album == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "album_artist and album parameters required"})
		return
	}

	// Find any song from this album to get the directory path
	// Updated query to work with new schema using JOINs
	var path string
	query := `
		SELECT s.path 
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		INNER JOIN album_artists aa ON al.id = aa.album_id
		INNER JOIN artists a ON aa.artist_id = a.id
		WHERE al.name = ? AND a.name = ?
		LIMIT 1
	`
	err := s.db.QueryRowContext(c.Request.Context(), query, album, albumArtist).Scan(&path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	path, err = s.paths.ResolveStored(path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	targetSize, wantResize := artwork.ParseSizeParam(c.Query("size"))
	s.serveAlbumArtworkFromPath(c, path, targetSize, wantResize)
}

func (s *Server) getAlbumArtworkByID(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid album ID"})
		return
	}

	// Find any song from this album to get the directory path
	var path string
	err = s.db.QueryRowContext(c.Request.Context(), "SELECT path FROM songs WHERE album_id = ? LIMIT 1", id).Scan(&path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	path, err = s.paths.ResolveStored(path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	targetSize, wantResize := artwork.ParseSizeParam(c.Query("size"))
	s.serveAlbumArtworkFromPath(c, path, targetSize, wantResize)
}

func (s *Server) serveAlbumArtworkFromPath(c *gin.Context, songPath string, targetSize int, wantResize bool) {
	dir := filepath.Dir(songPath)

	// Preferred cover filenames (case-insensitive)
	preferredNames := []string{"cover", "folder", "album", "front"}
	imageExts := []string{".jpg", ".jpeg", ".png", ".gif", ".webp"}

	// First, try preferred filenames
	for _, name := range preferredNames {
		for _, ext := range imageExts {
			coverPath := filepath.Join(dir, name+ext)
			if _, err := os.Stat(coverPath); err == nil {
				s.serveFileWithOptionalResize(c, coverPath, targetSize, wantResize)
				return
			}
			// Try uppercase extension
			coverPathUpper := filepath.Join(dir, name+strings.ToUpper(ext))
			if _, err := os.Stat(coverPathUpper); err == nil {
				s.serveFileWithOptionalResize(c, coverPathUpper, targetSize, wantResize)
				return
			}
		}
	}

	// If no preferred names found, use any image file in the directory
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				ext := strings.ToLower(filepath.Ext(entry.Name()))
				if slices.Contains(imageExts, ext) {
					s.serveFileWithOptionalResize(c, filepath.Join(dir, entry.Name()), targetSize, wantResize)
					return
				}
			}
		}
	}

	// No folder images found, try embedded artwork from any song
	f, err := os.Open(songPath)
	if err == nil {
		defer f.Close()
		m, err := tag.ReadFrom(f)
		if err == nil && m.Picture() != nil {
			picture := m.Picture()
			if wantResize {
				resized, err := s.artwork.GetOrCreateResizedData(picture.Data, songPath, targetSize)
				if err == nil {
					c.Data(http.StatusOK, "image/jpeg", resized)
					return
				}
			}
			c.Data(http.StatusOK, picture.MIMEType, picture.Data)
			return
		}
	}

	c.Status(http.StatusNotFound)
}

// serveFileWithOptionalResize serves an image file, resizing it if requested.
func (s *Server) serveFileWithOptionalResize(c *gin.Context, filePath string, targetSize int, wantResize bool) {
	if !wantResize {
		c.File(filePath)
		return
	}

	cachePath, err := s.artwork.GetOrCreateResizedFile(filePath, targetSize)
	if err != nil {
		// Fall back to the original file on resize error.
		c.File(filePath)
		return
	}

	c.Header("Content-Type", "image/jpeg")
	c.File(cachePath)
}

func (s *Server) triggerScan(c *gin.Context) {
	var req ScanRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	mode := scanner.ScanModeFull
	switch req.Mode {
	case "quick":
		mode = scanner.ScanModeQuick
	case "full", "":
		mode = scanner.ScanModeFull
	case "album":
		mode = scanner.ScanModeAlbum
		if req.AlbumID <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "album_id is required for album mode"})
			return
		}
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid mode. Use 'quick', 'full', or 'album'"})
		return
	}

	options := scanner.ScanOptions{Mode: mode, AlbumID: req.AlbumID}
	if mode != scanner.ScanModeAlbum {
		if req.Path == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "path is required"})
			return
		}
		path, err := s.paths.NormalizeScanRoot(req.Path)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		options.Path = path
	}

	job, err := s.jobs.StartScan(options)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, jobs.ErrStopping) {
			status = http.StatusServiceUnavailable
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	response := gin.H{"message": "Scan started", "mode": string(mode), "job_id": job.ID}
	if mode == scanner.ScanModeAlbum {
		response["album_id"] = req.AlbumID
	} else {
		response["path"] = options.Path
	}
	c.JSON(http.StatusOK, response)
}

func searchSongs(c *gin.Context) {
	query := c.Query("q")
	if query == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Query parameter 'q' is required"})
		return
	}

	songs, err := models.SearchSongs(query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

// Album handlers

func getAlbums(c *gin.Context) {
	artist := c.Query("artist")

	var albums []models.AlbumSummary
	var err error

	if artist != "" {
		// Get albums for specific artist
		albums, err = models.GetAlbumsByArtist(artist)
	} else {
		// Get all albums
		albums, err = models.GetAllAlbums()
	}

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, albums)
}

func getAlbum(c *gin.Context) {
	artist := c.Param("artist")
	albumName := c.Param("album")

	album, err := models.GetAlbumByArtistAndName(artist, albumName)
	if err != nil {
		if err.Error() == "album not found" {
			c.JSON(http.StatusNotFound, gin.H{"error": "Album not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, album)
}

func getAlbumByID(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid album ID"})
		return
	}

	album, err := models.GetAlbumByID(id)
	if err != nil {
		if err.Error() == "album not found" {
			c.JSON(http.StatusNotFound, gin.H{"error": "Album not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, album)
}

func searchAlbums(c *gin.Context) {
	query := c.Query("q")
	if query == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Query parameter 'q' is required"})
		return
	}

	albums, err := models.SearchAlbums(query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, albums)
}

// Artist handlers

func getArtists(c *gin.Context) {
	genre := c.Query("genre")

	var artists []models.ArtistSummary
	var err error

	if genre != "" {
		// Get artists by genre
		artists, err = models.GetArtistsByGenre(genre)
	} else {
		// Get all artists
		artists, err = models.GetAllArtists()
	}

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, artists)
}

func getArtist(c *gin.Context) {
	name := c.Param("name")

	artist, err := models.GetArtistByName(name)
	if err != nil {
		if err.Error() == "artist not found" {
			c.JSON(http.StatusNotFound, gin.H{"error": "Artist not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, artist)
}

func searchArtists(c *gin.Context) {
	query := c.Query("q")
	if query == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Query parameter 'q' is required"})
		return
	}

	artists, err := models.SearchArtists(query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, artists)
}

func getArtistFeaturedSongs(c *gin.Context) {
	name := c.Param("name")

	songs, err := models.GetFeaturedSongsByArtistName(name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func getArtistAsProducer(c *gin.Context) {
	name := c.Param("name")

	songs, err := models.GetSongsWhereArtistIsProducer(name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func getArtistAsEngineer(c *gin.Context) {
	name := c.Param("name")

	songs, err := models.GetSongsWhereArtistIsEngineer(name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func getArtistAsComposer(c *gin.Context) {
	name := c.Param("name")

	songs, err := models.GetSongsWhereArtistIsComposer(name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func getArtistAsLyricist(c *gin.Context) {
	name := c.Param("name")

	songs, err := models.GetSongsWhereArtistIsLyricist(name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func getArtistCredits(c *gin.Context) {
	name := c.Param("name")

	credits, err := models.GetArtistCredits(name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, credits)
}

// Label handlers

func getAlbumsByLabel(c *gin.Context) {
	name := c.Param("name")

	albums, err := models.GetAlbumsByLabelName(name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, albums)
}

// Language handlers

func getLanguages(c *gin.Context) {
	languages, err := models.GetAllLanguages()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, languages)
}

func getSongsByLanguage(c *gin.Context) {
	lang := c.Param("lang")

	songs, err := models.GetSongsByLanguage(lang)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

// --- BPM Analysis ---

func (s *Server) searchSongsByBPMRange(c *gin.Context) {
	minStr := c.Query("min")
	maxStr := c.Query("max")

	minBPM, err := strconv.ParseFloat(minStr, 64)
	if err != nil || minBPM <= 0 {
		minBPM = 1
	}
	maxBPM, err := strconv.ParseFloat(maxStr, 64)
	if err != nil || maxBPM <= 0 {
		maxBPM = 999
	}

	songs, err := analyzer.GetSongsByBPMRange(s.db, minBPM, maxBPM)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func (s *Server) triggerBPMAnalysis(c *gin.Context) {
	if !s.aubioAvailable() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":   "aubio is not installed",
			"install": "sudo pacman -S aubio (Arch) / sudo apt install aubio-tools (Debian/Ubuntu) / brew install aubio (macOS)",
		})
		return
	}

	if s.jobs.IsAnalysisRunning() {
		progress := s.jobs.AnalysisProgress()
		c.JSON(http.StatusConflict, gin.H{
			"error":    "BPM analysis already in progress",
			"analyzed": progress.Analyzed,
			"pending":  progress.Pending,
		})
		return
	}

	job, err := s.jobs.StartAnalysis()
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, jobs.ErrStopping) {
			status = http.StatusServiceUnavailable
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "BPM analysis started", "job_id": job.ID})
}

func (s *Server) getBPMStatus(c *gin.Context) {
	stats, err := analyzer.GetBPMStatus(s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	running := s.jobs.IsAnalysisRunning()
	progress := s.jobs.AnalysisProgress()
	result := gin.H{
		"total":           stats["total"],
		"analyzed":        stats["analyzed"],
		"pending":         stats["pending"],
		"from_tags":       stats["from_tags"],
		"from_aubio":      stats["from_aubio"],
		"manual":          stats["manual"],
		"analyzing":       running,
		"aubio_available": s.aubioAvailable(),
	}

	if running {
		result["progress_analyzed"] = progress.Analyzed
		result["progress_pending"] = progress.Pending
		result["progress_failed"] = progress.Failed
	}

	c.JSON(http.StatusOK, result)
}

func (s *Server) getBPMDistribution(c *gin.Context) {
	distribution, err := analyzer.GetBPMDistribution(s.db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, distribution)
}

func (s *Server) getJobStatus(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid job id"})
		return
	}
	snapshot, exists := s.jobs.Snapshot(id)
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "job not found"})
		return
	}
	c.JSON(http.StatusOK, snapshot)
}

// ─── Play History ────────────────────────────────────────────────────────────

type RecordPlayRequest struct {
	SongID int `json:"song_id"`
	// PlayedAt is the playback start time (unix seconds) reported by the client.
	PlayedAt int64 `json:"played_at"`
}

func recordPlay(c *gin.Context) {
	var req RecordPlayRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if req.SongID <= 0 || req.PlayedAt <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "song_id and played_at are required"})
		return
	}

	if err := models.RecordPlay(req.SongID, time.Unix(req.PlayedAt, 0).UTC()); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"status": "ok"})
}

func getRecentSongs(c *gin.Context) {
	limit := 5
	if l := c.Query("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
			limit = parsed
		}
	}

	entries, err := models.GetRecentSongs(limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, entries)
}

func getRecentAlbums(c *gin.Context) {
	limit := 5
	if l := c.Query("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
			limit = parsed
		}
	}

	albums, err := models.GetRecentAlbums(limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, albums)
}

func getPlayHistory(c *gin.Context) {
	limit := 100
	offset := 0

	if l := c.Query("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if o := c.Query("offset"); o != "" {
		if parsed, err := strconv.Atoi(o); err == nil && parsed >= 0 {
			offset = parsed
		}
	}

	entries, err := models.GetPlayHistory(limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, entries)
}
