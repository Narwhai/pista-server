package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"web-music-player/internal/models"
	"web-music-player/internal/scanner"

	"github.com/dhowden/tag"
	"github.com/gin-gonic/gin"
)

func RegisterRoutes(r *gin.Engine) {
	api := r.Group("/api")
	{
		api.GET("/songs", getSongs)
		api.GET("/stream/:id", streamSong)
		api.GET("/artwork/:id", getArtwork)
		api.GET("/album-artwork", getAlbumArtwork)
		api.POST("/scan", triggerScan)
		api.GET("/search", searchSongs)
	}
}

func getSongs(c *gin.Context) {
	rows, err := models.DB.Query("SELECT id, path, title, artist, album_artist, artist_sort, artists, album, genre, year, track_number, duration FROM songs ORDER BY artist, album, track_number")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()

	var songs []models.Song
	for rows.Next() {
		var s models.Song
		if err := rows.Scan(&s.ID, &s.Path, &s.Title, &s.Artist, &s.AlbumArtist, &s.ArtistSort, &s.Artists, &s.Album, &s.Genre, &s.Year, &s.TrackNumber, &s.Duration); err != nil {
			continue
		}
		songs = append(songs, s)
	}

	c.JSON(http.StatusOK, songs)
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
				c.File(coverPath)
				return
			}
			// Try uppercase extension
			// coverPathUpper := filepath.Join(dir, name+strings.ToUpper(ext))
			// if _, err := os.Stat(coverPathUpper); err == nil {
			// 	c.File(coverPathUpper)
			// 	return
			// }
		}
	}

	// If no preferred names found, use any image file in the directory
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				ext := strings.ToLower(filepath.Ext(entry.Name()))
				for _, imgExt := range imageExts {
					if ext == imgExt {
						c.File(filepath.Join(dir, entry.Name()))
						return
					}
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
	var path string
	query := "SELECT path FROM songs WHERE album_artist = ? AND album = ? LIMIT 1"
	err := models.DB.QueryRow(query, albumArtist, album).Scan(&path)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}

	dir := filepath.Dir(path)

	// Preferred cover filenames (case-insensitive)
	preferredNames := []string{"cover", "folder", "album", "front"}
	imageExts := []string{".jpg", ".jpeg", ".png", ".gif", ".webp"}

	// First, try preferred filenames
	for _, name := range preferredNames {
		for _, ext := range imageExts {
			coverPath := filepath.Join(dir, name+ext)
			if _, err := os.Stat(coverPath); err == nil {
				c.File(coverPath)
				return
			}
			// Try uppercase extension
			coverPathUpper := filepath.Join(dir, name+strings.ToUpper(ext))
			if _, err := os.Stat(coverPathUpper); err == nil {
				c.File(coverPathUpper)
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
				for _, imgExt := range imageExts {
					if ext == imgExt {
						c.File(filepath.Join(dir, entry.Name()))
						return
					}
				}
			}
		}
	}

	// No folder images found, try embedded artwork from any song in the album
	var songPath string
	err = models.DB.QueryRow(query, albumArtist, album).Scan(&songPath)
	if err == nil {
		f, err := os.Open(songPath)
		if err == nil {
			defer f.Close()
			m, err := tag.ReadFrom(f)
			if err == nil && m.Picture() != nil {
				picture := m.Picture()
				c.Data(http.StatusOK, picture.MIMEType, picture.Data)
				return
			}
		}
	}

	c.Status(http.StatusNotFound)
}

func triggerScan(c *gin.Context) {
	var req struct {
		Path string `json:"path"`
	}
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	go func() {
		scanner.ScanDirectory(req.Path)
	}()

	c.JSON(http.StatusOK, gin.H{"message": "Scan started"})
}

func searchSongs(c *gin.Context) {
	query := c.Query("q")
	sqlQuery := `
		SELECT id, path, title, artist, album_artist, artist_sort, artists, album, genre, year, track_number, duration 
		FROM songs 
		WHERE title LIKE ? OR artist LIKE ? OR album LIKE ?
		ORDER BY artist, album
	`
	wildcard := "%" + query + "%"
	rows, err := models.DB.Query(sqlQuery, wildcard, wildcard, wildcard)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()

	var songs []models.Song
	for rows.Next() {
		var s models.Song
		if err := rows.Scan(&s.ID, &s.Path, &s.Title, &s.Artist, &s.AlbumArtist, &s.ArtistSort, &s.Artists, &s.Album, &s.Genre, &s.Year, &s.TrackNumber, &s.Duration); err != nil {
			continue
		}
		songs = append(songs, s)
	}

	c.JSON(http.StatusOK, songs)
}
