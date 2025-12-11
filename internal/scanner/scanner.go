package scanner

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"web-music-player/internal/models"

	"github.com/dhowden/tag"
	"github.com/hajimehoshi/go-mp3"
)

func ScanDirectory(dir string) error {
	return filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && isAudioFile(path) {
			processFile(path)
		}
		return nil
	})
}

func isAudioFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".mp3" || ext == ".flac" || ext == ".ogg" || ext == ".m4a"
}

func processFile(path string) {
	f, err := os.Open(path)
	if err != nil {
		log.Printf("Error opening file %s: %v", path, err)
		return
	}
	defer f.Close()

	m, err := tag.ReadFrom(f)
	if err != nil {
		log.Printf("Error reading tags from %s: %v", path, err)
		return
	}

	// Extract metadata
	title := m.Title()
	if title == "" {
		title = filepath.Base(path)
	}

	artist := m.Artist()
	albumArtist := m.AlbumArtist()
	if albumArtist == "" {
		albumArtist = artist
	}
	if albumArtist == "" {
		log.Printf("Skipping file %s: no artist information", path)
		return
	}

	albumName := m.Album()
	if albumName == "" {
		albumName = "Unknown Album"
	}

	genre := m.Genre()
	year := m.Year()

	// Extract featured artists from metadata
	var featuredArtists string
	if raw := m.Raw(); raw != nil {
		if val, ok := raw["ARTISTS"]; ok {
			featuredArtists = fmt.Sprint(val)
		} else if val, ok := raw["TPE1"]; ok { // ID3v2
			featuredArtists = fmt.Sprint(val)
		}
	}

	track, _ := m.Track()
	duration := getDuration(path)

	// Parse album artist string into individual artists
	albumArtistIDs, err := models.GetOrCreateArtistsFromString(albumArtist)
	if err != nil || len(albumArtistIDs) == 0 {
		log.Printf("Error parsing album artists '%s': %v", albumArtist, err)
		return
	}

	// Get or create album with multiple artists
	albumID, err := models.GetOrCreateAlbum(albumName, albumArtistIDs, year, genre)
	if err != nil {
		log.Printf("Error creating/getting album %s: %v", albumName, err)
		return
	}

	// Create song record (no artist_id, no featured_artists)
	song := models.DbSong{
		Path:        path,
		Title:       title,
		AlbumID:     albumID,
		TrackNumber: track,
		Duration:    duration,
		CreatedAt:   time.Now(),
	}

	result, err := models.DB.Exec(`
		INSERT INTO songs (path, title, album_id, track_number, duration, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			title=excluded.title,
			album_id=excluded.album_id,
			track_number=excluded.track_number,
			duration=excluded.duration
	`, song.Path, song.Title, song.AlbumID, song.TrackNumber, song.Duration, song.CreatedAt)

	if err != nil {
		log.Printf("Error inserting song: %v", err)
		return
	}

	songID, _ := result.LastInsertId()

	log.Printf("Scanned: %s by %s - Duration: %d seconds", title, albumArtist, duration)

	// Insert primary artists into song_artists
	insertSongArtists(int(songID), albumArtistIDs, true)

	// Parse and insert featured artists if present
	if featuredArtists != "" {
		featuredArtistIDs, err := models.GetOrCreateArtistsFromString(featuredArtists)
		if err == nil && len(featuredArtistIDs) > 0 {
			insertSongArtists(int(songID), featuredArtistIDs, false)
		}
	}
}

func insertSongArtists(songID int, artistIDs []int, isPrimary bool) error {
	// Delete existing relationships for this song + isPrimary combo
	// (to handle rescans where artists might change)
	_, err := models.DB.Exec(`
		DELETE FROM song_artists 
		WHERE song_id = ? AND is_primary = ?
	`, songID, isPrimary)
	if err != nil {
		return err
	}

	// Insert new relationships
	for position, artistID := range artistIDs {
		_, err := models.DB.Exec(`
			INSERT INTO song_artists (song_id, artist_id, is_primary, position)
			VALUES (?, ?, ?, ?)
		`, songID, artistID, isPrimary, position)
		if err != nil {
			log.Printf("Error inserting song_artist: %v", err)
		}
	}
	return nil
}

func getDuration(path string) int {
	ext := strings.ToLower(filepath.Ext(path))

	switch ext {
	case ".mp3":
		return getMP3Duration(path)
	case ".flac":
		return getFLACDuration(path)
	default:
		return 0
	}
}

func getMP3Duration(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()

	d, err := mp3.NewDecoder(f)
	if err != nil {
		return 0
	}

	// Calculate duration: total samples / sample rate
	length := d.Length()
	sampleRate := d.SampleRate()
	if sampleRate == 0 {
		return 0
	}

	// Length is in bytes, convert to samples (4 bytes per sample for stereo 16-bit)
	samples := length / 4
	duration := int(samples / int64(sampleRate))

	return duration
}

func getFLACDuration(path string) int {
	return getFFProbeDuration(path)
}

func getFFProbeDuration(path string) int {
	// Use ffprobe to get duration - works for all formats
	cmd := exec.Command("ffprobe", "-v", "error", "-show_entries",
		"format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path)

	output, err := cmd.Output()
	if err != nil {
		return 0
	}

	// Parse duration as float and convert to int
	durationStr := strings.TrimSpace(string(output))
	duration, err := strconv.ParseFloat(durationStr, 64)
	if err != nil {
		return 0
	}

	return int(duration)
}
