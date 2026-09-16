package api

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/artwork"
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

func RegisterRoutes(r *gin.Engine) {
	api := r.Group("/api")
	{
		// Optional user-installed media tools
		api.GET("/media/capabilities", getMediaCapabilities)

		// Song endpoints
		api.GET("/songs", getSongs)
		api.PATCH("/songs/:id/bpm", updateSongBPM)
		api.POST("/songs/:id/bpm/analyze", analyzeSongBPM)
		api.GET("/stream/:id", streamSong)
		api.GET("/search", searchSongs)

		// Album endpoints
		api.GET("/albums", getAlbums)
		api.GET("/albums/detail/:id", getAlbumByID)
		api.GET("/albums/:artist/:album", getAlbum)
		api.GET("/albums/search", searchAlbums)

		// Artist endpoints
		api.GET("/artists", getArtists)
		api.GET("/artists/:name", getArtist)
		api.GET("/artists/:name/featured-songs", getArtistFeaturedSongs)
		api.GET("/artists/:name/as-producer", getArtistAsProducer)
		api.GET("/artists/:name/as-engineer", getArtistAsEngineer)
		api.GET("/artists/:name/as-composer", getArtistAsComposer)
		api.GET("/artists/:name/as-lyricist", getArtistAsLyricist)
		api.GET("/artists/:name/credits", getArtistCredits)
		api.GET("/artists/search", searchArtists)

		// Label endpoints
		api.GET("/labels/:name/albums", getAlbumsByLabel)

		// Language endpoints
		api.GET("/languages", getLanguages)
		api.GET("/languages/:lang/songs", getSongsByLanguage)

		// Artwork endpoints
		api.GET("/artwork/:id", getArtwork)
		api.GET("/album-artwork", getAlbumArtwork)
		api.GET("/album-artwork/:id", getAlbumArtworkByID)

		// Playlist endpoints
		api.GET("/playlists", getPlaylists)
		api.GET("/playlists/search", searchPlaylists)
		api.GET("/playlists/:id", getPlaylistByID)
		api.GET("/playlists/:id/cover", getPlaylistCover)
		api.POST("/playlists", createPlaylist)
		api.PATCH("/playlists/:id", renamePlaylist)
		api.PUT("/playlists/:id/cover", uploadPlaylistCover)
		api.DELETE("/playlists/:id", deletePlaylist)
		api.POST("/playlists/:id/items", addPlaylistItems)
		api.DELETE("/playlists/:id/items/:song_id", removePlaylistItem)
		api.PATCH("/playlists/:id/reorder", reorderPlaylist)
		api.POST("/playlists/:id/undo", undoPlaylist)

		// Listening queue endpoints
		api.GET("/queues", getQueues)
		api.GET("/queues/active", getActiveQueue)
		api.POST("/queues", createQueue)
		api.POST("/queues/drafts", createDraftQueue)
		api.GET("/queues/:id", getQueueByID)
		api.POST("/queues/:id/activate", activateQueue)
		api.PATCH("/queues/:id", updateQueue)
		api.POST("/queues/:id/save", saveDraftQueue)
		api.DELETE("/queues/:id", deleteQueue)
		api.POST("/queues/:id/items", addQueueItems)
		api.DELETE("/queues/:id/items/:entry_id", removeQueueItem)
		api.PATCH("/queues/:id/reorder", reorderQueue)
		api.POST("/queues/:id/advance", advanceQueue)
		api.POST("/queues/:id/previous", previousQueue)
		api.PATCH("/queues/:id/playback-state", updateQueuePlaybackState)

		// Filesystem browsing
		api.GET("/browse", browseDirectories)

		// Settings endpoints
		api.GET("/settings", getSettings)
		api.PUT("/settings", putSettings)
		api.GET("/settings/:key", getSetting)
		api.PUT("/settings/:key", putSetting)
		api.DELETE("/settings/:key", deleteSetting)

		// Last.fm scrobbling endpoints
		api.GET("/lastfm/status", getLastfmStatus)
		api.GET("/lastfm/auth-url", getLastfmAuthURL)
		api.POST("/lastfm/auth", postLastfmAuth)
		api.DELETE("/lastfm/auth", deleteLastfmAuth)
		api.POST("/lastfm/now-playing", postLastfmNowPlaying)
		api.POST("/lastfm/scrobble", postLastfmScrobble)

		// Library management
		api.POST("/scan", triggerScan)

		// BPM analysis endpoints
		api.GET("/songs/bpm", searchSongsByBPMRange)
		api.POST("/bpm/analyze", triggerBPMAnalysis)
		api.GET("/bpm/status", getBPMStatus)
		api.GET("/bpm/distribution", getBPMDistribution)

		// Play history endpoints
		api.POST("/play-history", recordPlay)
		api.GET("/play-history", getPlayHistory)
		api.GET("/play-history/recent-songs", getRecentSongs)
		api.GET("/play-history/recent-albums", getRecentAlbums)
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

func analyzeSongBPM(c *gin.Context) {
	if !aubioAvailable() {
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

	var path string
	err = models.DB.QueryRow("SELECT path FROM songs WHERE id = ?", id).Scan(&path)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "song not found"})
		return
	}

	bpm, err := detectSongBPM(c.Request.Context(), path)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	_, err = models.DB.Exec("UPDATE songs SET bpm = ?, bpm_source = 'aubio' WHERE id = ?", bpm, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"id": id, "bpm": bpm, "bpm_source": "aubio"})
}

func streamSong(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var path string
	err = models.DB.QueryRow("SELECT path FROM songs WHERE id = ?", id).Scan(&path)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Song not found"})
		return
	}

	// Debug logging
	cwd, _ := os.Getwd()
	absPath, _ := filepath.Abs(path)
	fmt.Printf("Streaming song ID: %d\nDB Path: %s\nCWD: %s\nAbs Path: %s\n", id, path, cwd, absPath)

	if _, err := os.Stat(path); os.IsNotExist(err) {
		fmt.Printf("File does not exist at path: %s\n", path)
	} else {
		fmt.Printf("File exists at path: %s\n", path)
	}

	// ServeFile handles Range requests automatically
	c.File(path)
}

func getArtwork(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}

	var path string
	err = models.DB.QueryRow("SELECT path FROM songs WHERE id = ?", id).Scan(&path)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Song not found"})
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
			resized, err := artwork.GetOrCreateResizedData(picture.Data, path, targetSize)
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
				serveFileWithOptionalResize(c, coverPath, targetSize, wantResize)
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
					serveFileWithOptionalResize(c, filepath.Join(dir, entry.Name()), targetSize, wantResize)
					return
				}
			}
		}
	}

	c.Status(http.StatusNotFound)
}

func getAlbumArtwork(c *gin.Context) {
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
	err := models.DB.QueryRow(query, album, albumArtist).Scan(&path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	targetSize, wantResize := artwork.ParseSizeParam(c.Query("size"))
	serveAlbumArtworkFromPath(c, path, targetSize, wantResize)
}

func getAlbumArtworkByID(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid album ID"})
		return
	}

	// Find any song from this album to get the directory path
	var path string
	err = models.DB.QueryRow("SELECT path FROM songs WHERE album_id = ? LIMIT 1", id).Scan(&path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	targetSize, wantResize := artwork.ParseSizeParam(c.Query("size"))
	serveAlbumArtworkFromPath(c, path, targetSize, wantResize)
}

func serveAlbumArtworkFromPath(c *gin.Context, songPath string, targetSize int, wantResize bool) {
	dir := filepath.Dir(songPath)

	// Preferred cover filenames (case-insensitive)
	preferredNames := []string{"cover", "folder", "album", "front"}
	imageExts := []string{".jpg", ".jpeg", ".png", ".gif", ".webp"}

	// First, try preferred filenames
	for _, name := range preferredNames {
		for _, ext := range imageExts {
			coverPath := filepath.Join(dir, name+ext)
			if _, err := os.Stat(coverPath); err == nil {
				serveFileWithOptionalResize(c, coverPath, targetSize, wantResize)
				return
			}
			// Try uppercase extension
			coverPathUpper := filepath.Join(dir, name+strings.ToUpper(ext))
			if _, err := os.Stat(coverPathUpper); err == nil {
				serveFileWithOptionalResize(c, coverPathUpper, targetSize, wantResize)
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
					serveFileWithOptionalResize(c, filepath.Join(dir, entry.Name()), targetSize, wantResize)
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
				resized, err := artwork.GetOrCreateResizedData(picture.Data, songPath, targetSize)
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
func serveFileWithOptionalResize(c *gin.Context, filePath string, targetSize int, wantResize bool) {
	if !wantResize {
		c.File(filePath)
		return
	}

	cachePath, err := artwork.GetOrCreateResizedFile(filePath, targetSize)
	if err != nil {
		// Fall back to the original file on resize error.
		c.File(filePath)
		return
	}

	c.Header("Content-Type", "image/jpeg")
	c.File(cachePath)
}

func triggerScan(c *gin.Context) {
	var req ScanRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	// Validate mode
	mode := scanner.ScanModeFull // default to full
	switch req.Mode {
	case "quick":
		mode = scanner.ScanModeQuick
	case "full":
		mode = scanner.ScanModeFull
	case "album":
		mode = scanner.ScanModeAlbum
		if req.AlbumID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "album_id is required for album mode"})
			return
		}
	case "":
		// default to full
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid mode. Use 'quick', 'full', or 'album'"})
		return
	}

	// For album mode, we don't need a path
	if mode == scanner.ScanModeAlbum {
		go func() {
			opts := scanner.ScanOptions{
				Mode:    mode,
				AlbumID: req.AlbumID,
			}
			if err := scanner.ScanWithOptions(opts); err != nil {
				log.Printf("Scan error: %v", err)
			}
			// Automatically run BPM analysis on songs missing BPM after scan
			runPostScanBPMAnalysis()
		}()
		c.JSON(http.StatusOK, gin.H{"message": "Album rescan started", "album_id": req.AlbumID})
		return
	}

	// For other modes, path is required
	if req.Path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "path is required"})
		return
	}

	go func() {
		opts := scanner.ScanOptions{
			Path: req.Path,
			Mode: mode,
		}
		if err := scanner.ScanWithOptions(opts); err != nil {
			log.Printf("Scan error: %v", err)
		}
		// Automatically run BPM analysis on songs missing BPM after scan
		runPostScanBPMAnalysis()
	}()

	c.JSON(http.StatusOK, gin.H{"message": "Scan started", "mode": string(mode), "path": req.Path})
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

// runPostScanBPMAnalysis starts batch BPM analysis after a scan completes.
// It is a no-op if aubio is not available or analysis is already running.
func runPostScanBPMAnalysis() {
	if !aubioAvailable() {
		log.Printf("Post-scan BPM analysis: skipped (aubio not available)")
		return
	}
	if bpmProgress.Analyzing {
		log.Printf("Post-scan BPM analysis: skipped (already in progress)")
		return
	}
	log.Printf("Post-scan BPM analysis: starting automatic analysis")
	analyzer.AnalyzeBatch(models.DB, analyzer.DefaultWorkers(), bpmProgress)
}

// bpmProgress is the global progress tracker for background BPM analysis.
var bpmProgress = &analyzer.AnalysisProgress{}
var aubioAvailable = analyzer.IsAubioAvailable
var detectSongBPM = analyzer.DetectBPMWithAubioContext

func searchSongsByBPMRange(c *gin.Context) {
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

	songs, err := analyzer.GetSongsByBPMRange(models.DB, minBPM, maxBPM)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, songs)
}

func triggerBPMAnalysis(c *gin.Context) {
	if !aubioAvailable() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":   "aubio is not installed",
			"install": "sudo pacman -S aubio (Arch) / sudo apt install aubio-tools (Debian/Ubuntu) / brew install aubio (macOS)",
		})
		return
	}

	if bpmProgress.Analyzing {
		snap := bpmProgress.Snapshot()
		c.JSON(http.StatusConflict, gin.H{
			"error":    "BPM analysis already in progress",
			"analyzed": snap.Analyzed,
			"pending":  snap.Pending,
		})
		return
	}

	go analyzer.AnalyzeBatch(models.DB, analyzer.DefaultWorkers(), bpmProgress)
	c.JSON(http.StatusOK, gin.H{"message": "BPM analysis started"})
}

func getBPMStatus(c *gin.Context) {
	stats, err := analyzer.GetBPMStatus(models.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	result := gin.H{
		"total":           stats["total"],
		"analyzed":        stats["analyzed"],
		"pending":         stats["pending"],
		"from_tags":       stats["from_tags"],
		"from_aubio":      stats["from_aubio"],
		"manual":          stats["manual"],
		"analyzing":       bpmProgress.Analyzing,
		"aubio_available": aubioAvailable(),
	}

	// Include live progress if analysis is running
	if bpmProgress.Analyzing {
		snap := bpmProgress.Snapshot()
		result["progress_analyzed"] = snap.Analyzed
		result["progress_pending"] = snap.Pending
		result["progress_failed"] = snap.Failed
	}

	c.JSON(http.StatusOK, result)
}

func getBPMDistribution(c *gin.Context) {
	distribution, err := analyzer.GetBPMDistribution(models.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, distribution)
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
