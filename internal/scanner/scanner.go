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

	// Note: We intentionally do NOT use AlbumArtistSort from metadata
	// because it often contains "LastName, FirstName" patterns we don't want.
	// Instead, we always derive sort names using our own logic in DeriveArtistSortName.

	albumName := m.Album()
	if albumName == "" {
		albumName = "Unknown Album"
	}

	genre := m.Genre()
	year := m.Year()

	// Extract new metadata fields
	producerStr := m.Producer()
	engineerStr := m.Engineer()
	label := m.Label()
	releaseType := m.ReleaseType()
	originalDate := m.OriginalDate()
	discNum, totalDiscs := m.Disc()

	// Parse producers and engineers
	var producerIDs, engineerIDs []int

	if producerStr != "" {
		producerNames := models.SplitProducerEngineerString(producerStr)
		for _, name := range producerNames {
			id, err := models.GetOrCreateArtist(name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating producer '%s': %v", name, err)
				continue
			}
			producerIDs = append(producerIDs, id)
		}
	}

	if engineerStr != "" {
		engineerNames := models.SplitProducerEngineerString(engineerStr)
		for _, name := range engineerNames {
			id, err := models.GetOrCreateArtist(name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating engineer '%s': %v", name, err)
				continue
			}
			engineerIDs = append(engineerIDs, id)
		}
	}

	// Extract all artists from metadata (ARTISTS field contains ALL artists, not just featured)
	var allArtistsString string
	if raw := m.Raw(); raw != nil {
		// Try both uppercase and lowercase variants of ARTISTS field
		if val, ok := raw["ARTISTS"]; ok {
			allArtistsString = fmt.Sprint(val)
		} else if val, ok := raw["artists"]; ok { // lowercase variant
			allArtistsString = fmt.Sprint(val)
		} else if val, ok := raw["TPE1"]; ok { // ID3v2
			allArtistsString = fmt.Sprint(val)
		}
	}

	track, _ := m.Track()
	duration := getDuration(path)

	// Parse album artist string into individual artists
	// Pass empty sort name to always derive using our logic (no "LastName, FirstName" transformation)
	albumArtistIDs, err := models.GetOrCreateArtistsFromStringWithSort(albumArtist, "")
	if err != nil || len(albumArtistIDs) == 0 {
		log.Printf("Error parsing album artists '%s': %v", albumArtist, err)
		return
	}

	// Get or create album with multiple artists and new metadata fields
	albumID, err := models.GetOrCreateAlbum(albumName, albumArtistIDs, year, genre, label, releaseType, originalDate, totalDiscs)
	if err != nil {
		log.Printf("Error creating/getting album %s: %v", albumName, err)
		return
	}

	// Create song record with new metadata fields
	song := models.DbSong{
		Path:         path,
		Title:        title,
		AlbumID:      albumID,
		TrackNumber:  track,
		Duration:     duration,
		DiscNumber:   discNum,
		TotalDiscs:   totalDiscs,
		OriginalDate: originalDate,
		RecordLabel:  label,
		ReleaseType:  releaseType,
		CreatedAt:    time.Now(),
	}

	result, err := models.DB.Exec(`
		INSERT INTO songs (path, title, album_id, track_number, duration, disc_number, total_discs, original_date, record_label, release_type, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			title=excluded.title,
			album_id=excluded.album_id,
			track_number=excluded.track_number,
			duration=excluded.duration,
			disc_number=excluded.disc_number,
			total_discs=excluded.total_discs,
			original_date=excluded.original_date,
			record_label=excluded.record_label,
			release_type=excluded.release_type
	`, song.Path, song.Title, song.AlbumID, song.TrackNumber, song.Duration, song.DiscNumber, song.TotalDiscs, song.OriginalDate, song.RecordLabel, song.ReleaseType, song.CreatedAt)

	if err != nil {
		log.Printf("Error inserting song: %v", err)
		return
	}

	songID, _ := result.LastInsertId()

	// If LastInsertId() returns 0, it means an UPDATE happened (not INSERT)
	// In that case, we need to query for the existing song ID
	if songID == 0 {
		err := models.DB.QueryRow("SELECT id FROM songs WHERE path = ?", path).Scan(&songID)
		if err != nil {
			log.Printf("Error getting song ID for path %s: %v", path, err)
			return
		}
	}

	// Insert producers and engineers
	if len(producerIDs) > 0 {
		if err := models.InsertSongProducers(int(songID), producerIDs); err != nil {
			log.Printf("Error inserting producers for song %s: %v", title, err)
		}
	} else {
		// If no producers in metadata, clear existing producer relationships
		_, _ = models.DB.Exec("DELETE FROM song_producers WHERE song_id = ?", songID)
	}
	if len(engineerIDs) > 0 {
		if err := models.InsertSongEngineers(int(songID), engineerIDs); err != nil {
			log.Printf("Error inserting engineers for song %s: %v", title, err)
		}
	} else {
		// If no engineers in metadata, clear existing engineer relationships
		_, _ = models.DB.Exec("DELETE FROM song_engineers WHERE song_id = ?", songID)
	}

	// Determine primary vs featured artists
	var primaryArtistIDs []int
	var featuredArtistIDs []int

	if allArtistsString != "" {
		// Parse all artists from ARTISTS field (semicolon-separated)
		allArtistNames := strings.Split(allArtistsString, ";")

		// Create a map of album artist names for quick lookup (case-insensitive)
		albumArtistNameMap := make(map[string]bool)
		for _, id := range albumArtistIDs {
			// Get artist name by ID
			var artistName string
			err := models.DB.QueryRow("SELECT name FROM artists WHERE id = ?", id).Scan(&artistName)
			if err == nil {
				// Store in lowercase for case-insensitive comparison
				albumArtistNameMap[strings.ToLower(strings.TrimSpace(artistName))] = true
			}
		}

		// Classify each artist as primary or featured
		for _, artistName := range allArtistNames {
			artistName = strings.TrimSpace(artistName)
			if artistName == "" {
				continue
			}

			// Create/get artist
			artistID, err := models.GetOrCreateArtist(artistName, models.DeriveArtistSortName(artistName))
			if err != nil {
				log.Printf("Error creating artist '%s': %v", artistName, err)
				continue
			}

			// Check if this artist is in the album artists (primary) or not (featured)
			// Use lowercase for case-insensitive comparison
			if albumArtistNameMap[strings.ToLower(artistName)] {
				primaryArtistIDs = append(primaryArtistIDs, artistID)
			} else {
				featuredArtistIDs = append(featuredArtistIDs, artistID)
			}
		}
	}

	// If no artists found in ARTISTS field, use album artists as primary
	if len(primaryArtistIDs) == 0 {
		primaryArtistIDs = albumArtistIDs
	}

	log.Printf("Scanned: %s by %s - Duration: %d seconds (Primary: %d, Featured: %d)",
		title, albumArtist, duration, len(primaryArtistIDs), len(featuredArtistIDs))

	// Insert primary artists into song_artists
	if len(primaryArtistIDs) > 0 {
		insertSongArtists(int(songID), primaryArtistIDs, true)
	}

	// Insert featured artists if present
	if len(featuredArtistIDs) > 0 {
		insertSongArtists(int(songID), featuredArtistIDs, false)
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
