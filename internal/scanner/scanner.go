package scanner

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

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

	// TODO Check for artists field
	song := models.Song{
		Path:        path,
		Title:       m.Title(),
		Artist:      m.Artist(),
		AlbumArtist: m.AlbumArtist(),
		Album:       m.Album(),
		Genre:       m.Genre(),
		Year:        m.Year(),
		TrackNumber: 0,
	}

	track, _ := m.Track()
	song.TrackNumber = track

	// Extract custom fields from raw metadata
	if raw := m.Raw(); raw != nil {
		// Try to get artist sort order (different tag names for different formats)
		if artistSort, ok := raw["ARTISTSORT"]; ok {
			song.ArtistSort = fmt.Sprint(artistSort)
		} else if artistSort, ok := raw["TSOP"]; ok { // ID3v2
			song.ArtistSort = fmt.Sprint(artistSort)
		} else if artistSort, ok := raw["soar"]; ok { // MP4
			song.ArtistSort = fmt.Sprint(artistSort)
		}

		// Try to get artists list (semicolon-separated)
		if artists, ok := raw["ARTISTS"]; ok {
			song.Artists = fmt.Sprint(artists)
		} else if artists, ok := raw["TPE1"]; ok { // ID3v2 - sometimes contains multiple artists
			song.Artists = fmt.Sprint(artists)
		}
	}

	// Fallback: if no artist_sort, use album_artist or artist
	if song.ArtistSort == "" {
		if song.AlbumArtist != "" {
			song.ArtistSort = song.AlbumArtist
		} else {
			song.ArtistSort = song.Artist
		}
	}

	// Get duration based on file format
	song.Duration = getDuration(path)
	log.Printf("Scanned: %s - Duration: %d seconds", song.Title, song.Duration)

	insertSong(song)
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

func insertSong(s models.Song) {
	query := `
	INSERT INTO songs (path, title, artist, album_artist, artist_sort, artists, album, genre, year, track_number, duration)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(path) DO UPDATE SET
		title=excluded.title,
		artist=excluded.artist,
		album_artist=excluded.album_artist,
		artist_sort=excluded.artist_sort,
		artists=excluded.artists,
		album=excluded.album,
		genre=excluded.genre,
		year=excluded.year,
		track_number=excluded.track_number,
		duration=excluded.duration;
	`
	_, err := models.DB.Exec(query, s.Path, s.Title, s.Artist, s.AlbumArtist, s.ArtistSort, s.Artists, s.Album, s.Genre, s.Year, s.TrackNumber, s.Duration)
	if err != nil {
		log.Printf("Error inserting song %s: %v", s.Path, err)
	}
}
