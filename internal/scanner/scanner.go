package scanner

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/models"

	"github.com/dhowden/tag"
	"github.com/hajimehoshi/go-mp3"
)

// ScanMode determines how the scanner processes files
type ScanMode string

const (
	ScanModeQuick  ScanMode = "quick"  // Only add new files, skip existing
	ScanModeFull   ScanMode = "full"   // Re-process all files, update all metadata
	ScanModeAlbum  ScanMode = "album"  // Rescan a single album
)

// ScanOptions configures the scan behavior
type ScanOptions struct {
	Path    string
	Mode    ScanMode
	AlbumID int // Only used for ScanModeAlbum
}

// ScanDirectory scans a directory for audio files with the specified mode
func ScanDirectory(dir string) error {
	return ScanWithOptions(ScanOptions{Path: dir, Mode: ScanModeFull})
}

// ScanWithOptions scans with full control over options
func ScanWithOptions(opts ScanOptions) error {
	if opts.Mode == "" {
		opts.Mode = ScanModeFull
	}

	log.Printf("Starting %s scan of: %s", opts.Mode, opts.Path)

	switch opts.Mode {
	case ScanModeAlbum:
		return scanAlbumByID(opts.AlbumID)
	case ScanModeQuick:
		return filepath.Walk(opts.Path, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() && shouldSkipDirectory(path) {
				return filepath.SkipDir
			}
			if !info.IsDir() && isAudioFile(path) {
				processFile(path, false) // quick mode - skip existing
			}
			return nil
		})
	default: // ScanModeFull
		return filepath.Walk(opts.Path, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() && shouldSkipDirectory(path) {
				return filepath.SkipDir
			}
			if !info.IsDir() && isAudioFile(path) {
				processFile(path, true) // full mode - update existing
			}
			return nil
		})
	}
}

// scanAlbumByID rescans all songs in a specific album
func scanAlbumByID(albumID int) error {
	// Get all song paths for this album
	rows, err := models.DB.Query("SELECT path FROM songs WHERE album_id = ?", albumID)
	if err != nil {
		return fmt.Errorf("failed to get album songs: %w", err)
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			continue
		}
		paths = append(paths, path)
	}

	log.Printf("Rescanning album ID %d (%d songs)", albumID, len(paths))

	for _, path := range paths {
		processFile(path, true) // full update for album rescan
	}

	return nil
}

func shouldSkipDirectory(path string) bool {
	base := filepath.Base(path)
	return base == "__MACOSX"
}

func isAudioFile(path string) bool {
	base := filepath.Base(path)
	if strings.HasPrefix(base, "._") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".mp3" || ext == ".flac" || ext == ".ogg" || ext == ".m4a"
}

// processFile processes a single audio file
// updateExisting: if true, update existing entries; if false, skip existing
func processFile(path string, updateExisting bool) {
	// Check if song already exists
	var existingSongID int
	err := models.DB.QueryRow("SELECT id FROM songs WHERE path = ?", path).Scan(&existingSongID)
	songExists := err == nil

	// In quick mode, skip existing files
	if songExists && !updateExisting {
		log.Printf("Skipping existing file: %s", path)
		return
	}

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

	// Extract metadata fields
	producerStr := m.Producer()
	engineerStr := m.Engineer()
	composerStr := m.Composer()
	lyricistStr := m.Lyricist()
	label := m.Label()
	releaseType := m.ReleaseType()
	originalDate := normalizeOriginalDate(m.OriginalDate())
	languageRaw := strings.TrimSpace(m.Language())
	releaseCountryRaw := strings.TrimSpace(m.ReleaseCountry())
	if year <= 1 {
		year = deriveYearFromOriginalDate(originalDate)
	}
	if originalDate == "" && year > 0 {
		originalDate = strconv.Itoa(year)
	}
	discNum, totalDiscs := m.Disc()

	// Parse producers, engineers, composers, and lyricists
	var producerIDs, engineerIDs, composerIDs, lyricistIDs []int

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

	if composerStr != "" {
		composerNames := models.SplitProducerEngineerString(composerStr)
		for _, name := range composerNames {
			id, err := models.GetOrCreateArtist(name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating composer '%s': %v", name, err)
				continue
			}
			composerIDs = append(composerIDs, id)
		}
	}

	if lyricistStr != "" {
		lyricistNames := models.SplitProducerEngineerString(lyricistStr)
		for _, name := range lyricistNames {
			id, err := models.GetOrCreateArtist(name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating lyricist '%s': %v", name, err)
				continue
			}
			lyricistIDs = append(lyricistIDs, id)
		}
	}

	// Extract all artists from metadata
	var allArtistsString string
	if raw := m.Raw(); raw != nil {
		if val, ok := raw["ARTISTS"]; ok {
			allArtistsString = fmt.Sprint(val)
		} else if val, ok := raw["artists"]; ok {
			allArtistsString = fmt.Sprint(val)
		} else if val, ok := raw["TPE1"]; ok {
			allArtistsString = fmt.Sprint(val)
		}
	}

	track, _ := m.Track()
	duration := getDuration(path)
	bpmFromTag := analyzer.ExtractBPMFromTags(m)

	// Normalize language: split on ";", trim whitespace, ignore empty, deduplicate
	languages := parseLanguages(languageRaw)
	// Normalize release country: single raw string, empty if whitespace-only
	releaseCountry := releaseCountryRaw

	// Parse album artist string into individual artists
	albumArtistIDs, err := models.GetOrCreateArtistsFromStringWithSort(albumArtist, "")
	if err != nil || len(albumArtistIDs) == 0 {
		log.Printf("Error parsing album artists '%s': %v", albumArtist, err)
		return
	}

	// Get or create album
	albumID, err := models.GetOrCreateAlbum(albumName, albumArtistIDs, year, genre, label, releaseType, originalDate, totalDiscs)
	if err != nil {
		log.Printf("Error creating/getting album %s: %v", albumName, err)
		return
	}

	// Parse and insert labels
	labelIDs, err := models.GetOrCreateLabelsFromString(label)
	if err != nil {
		log.Printf("Error parsing labels '%s': %v", label, err)
	}
	if err := models.InsertAlbumLabels(albumID, labelIDs); err != nil {
		log.Printf("Error inserting album labels for album %d: %v", albumID, err)
	}

	// Start a transaction for song processing
	tx, err := models.DB.Begin()
	if err != nil {
		log.Printf("Error starting transaction: %v", err)
		return
	}

	// Use helper function to handle transaction rollback/commit
	songID, err := processSongInTransaction(tx, path, title, albumID, track, duration, discNum, totalDiscs, originalDate, label, releaseType, releaseCountry, songExists)
	if err != nil {
		tx.Rollback()
		log.Printf("Error processing song '%s': %v", title, err)
		return
	}

	// Commit song insert/update
	if err := tx.Commit(); err != nil {
		log.Printf("Error committing transaction: %v", err)
		return
	}

	if songExists {
		log.Printf("Updated existing song: %s (ID: %d)", title, songID)
	} else {
		log.Printf("Added new song: %s (ID: %d)", title, songID)
	}

	// Store BPM from embedded tag (if present and no manual override exists)
	if bpmFromTag > 0 {
		// Only overwrite if not manually set
		_, err := models.DB.Exec(
			"UPDATE songs SET bpm = ?, bpm_source = 'tag' WHERE id = ? AND (bpm_source IS NULL OR bpm_source != 'manual')",
			bpmFromTag, songID)
		if err != nil {
			log.Printf("Error updating BPM for song '%s': %v", title, err)
		} else {
			log.Printf("  -> BPM from tag: %.1f for song: %s", bpmFromTag, title)
		}
	}

	// Insert producers
	if err := models.InsertSongProducers(songID, producerIDs); err != nil {
		log.Printf("Error updating producers for song '%s': %v", title, err)
	} else if len(producerIDs) > 0 {
		log.Printf("  -> Updated %d producer(s) for song: %s", len(producerIDs), title)
	}

	// Insert engineers
	if err := models.InsertSongEngineers(songID, engineerIDs); err != nil {
		log.Printf("Error updating engineers for song '%s': %v", title, err)
	} else if len(engineerIDs) > 0 {
		log.Printf("  -> Updated %d engineer(s) for song: %s", len(engineerIDs), title)
	}

	// Insert composers
	if err := models.InsertSongComposers(songID, composerIDs); err != nil {
		log.Printf("Error updating composers for song '%s': %v", title, err)
	} else if len(composerIDs) > 0 {
		log.Printf("  -> Updated %d composer(s) for song: %s", len(composerIDs), title)
	}

	// Insert lyricists
	if err := models.InsertSongLyricists(songID, lyricistIDs); err != nil {
		log.Printf("Error updating lyricists for song '%s': %v", title, err)
	} else if len(lyricistIDs) > 0 {
		log.Printf("  -> Updated %d lyricist(s) for song: %s", len(lyricistIDs), title)
	}

	// Insert languages (parsed from the tag's language field)
	if len(languages) > 0 {
		if err := models.InsertSongLanguages(songID, languages); err != nil {
			log.Printf("Error updating languages for song '%s': %v", title, err)
		} else {
			log.Printf("  -> Updated %d language(s) for song: %s", len(languages), title)
		}
	}

	// Determine primary vs featured artists
	var primaryArtistIDs []int
	var featuredArtistIDs []int

	if allArtistsString != "" {
		allArtistNames := strings.Split(allArtistsString, ";")

		// Create a map of album artist names for quick lookup
		albumArtistNameMap := make(map[string]bool)
		for _, id := range albumArtistIDs {
			var artistName string
			err := models.DB.QueryRow("SELECT name FROM artists WHERE id = ?", id).Scan(&artistName)
			if err == nil {
				albumArtistNameMap[strings.ToLower(strings.TrimSpace(artistName))] = true
			}
		}

		// Classify each artist as primary or featured
		for _, artistName := range allArtistNames {
			artistName = strings.TrimSpace(artistName)
			if artistName == "" {
				continue
			}

			artistID, err := models.GetOrCreateArtist(artistName, models.DeriveArtistSortName(artistName))
			if err != nil {
				log.Printf("Error creating artist '%s': %v", artistName, err)
				continue
			}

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

	// Insert primary artists
	if err := insertSongArtists(songID, primaryArtistIDs, true); err != nil {
		log.Printf("Error updating primary artists for song '%s': %v", title, err)
	}

	// Insert featured artists
	if err := insertSongArtists(songID, featuredArtistIDs, false); err != nil {
		log.Printf("Error updating featured artists for song '%s': %v", title, err)
	}
}

// processSongInTransaction handles song INSERT/UPDATE within a transaction
// Returns the song ID (either existing or newly created)
func processSongInTransaction(tx *sql.Tx, path, title string, albumID, track, duration, discNum, totalDiscs int, originalDate, label, releaseType, releaseCountry string, songExists bool) (int, error) {
	now := time.Now()
	var err error

	if songExists {
		// Update existing song
		// Only overwrite release_country when a non-empty value is present
		_, err = tx.Exec(`
			UPDATE songs SET
				title = ?,
				album_id = ?,
				track_number = ?,
				duration = ?,
				disc_number = ?,
				total_discs = ?,
				original_date = ?,
				record_label = ?,
				release_type = ?,
				release_country = CASE WHEN ? != '' THEN ? ELSE release_country END
			WHERE path = ?
		`, title, albumID, track, duration, discNum, totalDiscs, originalDate, label, releaseType, releaseCountry, releaseCountry, path)
		if err != nil {
			return 0, fmt.Errorf("failed to update song: %w", err)
		}

		// Get the existing song ID
		var songID int
		err = tx.QueryRow("SELECT id FROM songs WHERE path = ?", path).Scan(&songID)
		if err != nil {
			return 0, fmt.Errorf("failed to get song ID after update: %w", err)
		}
		return songID, nil
	}

	// Insert new song
	_, err = tx.Exec(`
		INSERT INTO songs (path, title, album_id, track_number, duration, disc_number, total_discs, original_date, record_label, release_type, release_country, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, path, title, albumID, track, duration, discNum, totalDiscs, originalDate, label, releaseType, releaseCountry, now)
	if err != nil {
		return 0, fmt.Errorf("failed to insert song: %w", err)
	}

	// Get the new song ID using last_insert_rowid() within the same transaction
	var songID int
	err = tx.QueryRow("SELECT last_insert_rowid()").Scan(&songID)
	if err != nil {
		return 0, fmt.Errorf("failed to get new song ID: %w", err)
	}

	// Verify the insert by querying the path (sanity check)
	var verifyPath string
	err = tx.QueryRow("SELECT path FROM songs WHERE id = ?", songID).Scan(&verifyPath)
	if err != nil || verifyPath != path {
		return 0, fmt.Errorf("song insert verification failed: expected path %s, got %s, err: %v", path, verifyPath, err)
	}

	return songID, nil
}

func insertSongArtists(songID int, artistIDs []int, isPrimary bool) error {
	// Delete existing relationships for this song + isPrimary combo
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
			log.Printf("Error inserting song_artist (song=%d, artist=%d): %v", songID, artistID, err)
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

// parseLanguages splits on ";", trims whitespace, removes empty entries,
// and deduplicates (case-insensitive), returning a slice of unique languages.
func parseLanguages(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	parts := strings.Split(raw, ";")
	seen := make(map[string]bool)
	var result []string

	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if !seen[lower] {
			seen[lower] = true
			result = append(result, trimmed)
		}
	}

	return result
}

// normalizeLanguage is a convenience wrapper that returns a joined string.
// Used by tests; the scanner itself uses parseLanguages.
func normalizeLanguage(raw string) string {
	return strings.Join(parseLanguages(raw), "; ")
}

func normalizeOriginalDate(originalDate string) string {
	originalDate = strings.TrimSpace(originalDate)
	if originalDate == "" {
		return ""
	}

	dateRegex := regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	if match := dateRegex.FindStringSubmatch(originalDate); match != nil {
		return match[0]
	}

	compactRegex := regexp.MustCompile(`\b(\d{4})(\d{2})(\d{2})\b`)
	if match := compactRegex.FindStringSubmatch(originalDate); match != nil {
		return fmt.Sprintf("%s-%s-%s", match[1], match[2], match[3])
	}

	yearRegex := regexp.MustCompile(`\b(\d{4})\b`)
	if match := yearRegex.FindStringSubmatch(originalDate); match != nil {
		return match[1]
	}

	return originalDate
}

func deriveYearFromOriginalDate(originalDate string) int {
	if originalDate == "" {
		return 0
	}

	yearRegex := regexp.MustCompile(`\b(\d{4})\b`)
	if match := yearRegex.FindStringSubmatch(originalDate); match != nil {
		year, err := strconv.Atoi(match[1])
		if err == nil {
			return year
		}
	}

	return 0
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

	length := d.Length()
	sampleRate := d.SampleRate()
	if sampleRate == 0 {
		return 0
	}

	samples := length / 4
	duration := int(samples / int64(sampleRate))

	return duration
}

func getFLACDuration(path string) int {
	return getFFProbeDuration(path)
}

func getFFProbeDuration(path string) int {
	cmd := exec.Command("ffprobe", "-v", "error", "-show_entries",
		"format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path)

	output, err := cmd.Output()
	if err != nil {
		return 0
	}

	durationStr := strings.TrimSpace(string(output))
	duration, err := strconv.ParseFloat(durationStr, 64)
	if err != nil {
		return 0
	}

	return int(duration)
}
