package scanner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/library"
	"web-music-player/internal/media"
	"web-music-player/internal/models"

	"github.com/dhowden/tag"
)

// ScanMode determines how the scanner processes files
type ScanMode string

const (
	ScanModeQuick ScanMode = "quick" // Only add new files, skip existing
	ScanModeFull  ScanMode = "full"  // Re-process all files, update all metadata
	ScanModeAlbum ScanMode = "album" // Rescan a single album
)

// ScanOptions configures the scan behavior
type ScanOptions struct {
	Path    string
	Mode    ScanMode
	AlbumID int // Only used for ScanModeAlbum
}

// ScanProgress reports completed files and per-file failures.
type ScanProgress struct {
	Path      string `json:"path"`
	Processed int64  `json:"processed"`
	Failed    int64  `json:"failed"`
}

type ProgressReporter func(ScanProgress)

// ScanDirectory scans a directory in full mode. Runtime-owned callers should
// use ScanWithOptionsContext with their configured resolver.
func ScanDirectory(dir string) error {
	return ScanWithOptions(ScanOptions{Path: dir, Mode: ScanModeFull})
}

// ScanWithOptions requires an absolute directory and is retained for direct
// package callers. Production API work uses ScanWithOptionsContext.
func ScanWithOptions(opts ScanOptions) error {
	if opts.Mode == ScanModeAlbum {
		return errors.New("album scans require a configured library resolver")
	}
	if !filepath.IsAbs(opts.Path) {
		return fmt.Errorf("scan path must be absolute: %q", opts.Path)
	}
	resolver, err := library.NewResolver([]string{opts.Path}, "")
	if err != nil {
		return err
	}
	return ScanWithOptionsContext(context.Background(), resolver, opts, nil)
}

// ScanWithOptionsContext performs a cancellable scan against configured paths.
func ScanWithOptionsContext(ctx context.Context, resolver *library.Resolver, opts ScanOptions, report ProgressReporter) error {
	if ctx == nil {
		return errors.New("scan context is required")
	}
	if resolver == nil {
		return errors.New("library path resolver is required")
	}
	if opts.Mode == "" {
		opts.Mode = ScanModeFull
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	switch opts.Mode {
	case ScanModeAlbum:
		if opts.AlbumID <= 0 {
			return errors.New("album id must be positive")
		}
		return scanAlbumByID(ctx, resolver, opts.AlbumID, report)
	case ScanModeQuick:
		return scanDirectory(ctx, resolver, opts.Path, false, report)
	case ScanModeFull:
		return scanDirectory(ctx, resolver, opts.Path, true, report)
	default:
		return fmt.Errorf("unsupported scan mode %q", opts.Mode)
	}
}

func scanDirectory(ctx context.Context, resolver *library.Resolver, requestedRoot string, updateExisting bool, report ProgressReporter) error {
	root, err := resolver.NormalizeScanRoot(requestedRoot)
	if err != nil {
		return err
	}
	storedPaths, err := loadStoredPathIndex(ctx, resolver)
	if err != nil {
		return err
	}
	var progress ScanProgress
	var scanErrors []error
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			scanErrors = append(scanErrors, fmt.Errorf("walk %s: %w", path, walkErr))
			progress.Failed++
			progress.Path = path
			if report != nil {
				report(progress)
			}
			return nil
		}
		if entry.IsDir() {
			if path != root && shouldSkipDirectory(path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !isAudioFile(path) {
			return nil
		}
		canonical, scanErr := resolver.NormalizeMediaFile(path)
		storedPath := canonical
		if existing, exists := storedPaths[canonical]; exists {
			storedPath = existing
		}
		if scanErr == nil {
			scanErr = processFileContext(ctx, canonical, storedPath, updateExisting)
			if scanErr == nil {
				storedPaths[canonical] = storedPath
			}
		}
		progress.Path = canonical
		progress.Processed++
		if scanErr != nil {
			progress.Failed++
			scanErrors = append(scanErrors, fmt.Errorf("scan %s: %w", path, scanErr))
		}
		if report != nil {
			report(progress)
		}
		return nil
	})
	if walkErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		scanErrors = append(scanErrors, walkErr)
	}
	return errors.Join(scanErrors...)
}

func loadStoredPathIndex(ctx context.Context, resolver *library.Resolver) (map[string]string, error) {
	rows, err := models.DB.QueryContext(ctx, "SELECT path FROM songs")
	if err != nil {
		return nil, fmt.Errorf("query catalog paths before scan: %w", err)
	}
	defer rows.Close()
	index := make(map[string]string)
	for rows.Next() {
		var storedPath string
		if err := rows.Scan(&storedPath); err != nil {
			return nil, fmt.Errorf("scan catalog path before scan: %w", err)
		}
		canonical, err := resolver.ResolveStored(storedPath)
		if err != nil {
			return nil, fmt.Errorf("resolve catalog path %q before scan: %w", storedPath, err)
		}
		if existing, exists := index[canonical]; exists && existing != storedPath {
			return nil, fmt.Errorf("catalog paths %q and %q resolve to the same file %q", existing, storedPath, canonical)
		}
		index[canonical] = storedPath
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog paths before scan: %w", err)
	}
	return index, nil
}

func scanAlbumByID(ctx context.Context, resolver *library.Resolver, albumID int, report ProgressReporter) error {
	rows, err := models.DB.QueryContext(ctx, "SELECT path FROM songs WHERE album_id = ?", albumID)
	if err != nil {
		return fmt.Errorf("failed to get album songs: %w", err)
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return fmt.Errorf("scan album song path: %w", err)
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate album song paths: %w", err)
	}

	var progress ScanProgress
	var scanErrors []error
	for _, storedPath := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		actualPath, scanErr := resolver.ResolveStored(storedPath)
		if scanErr == nil {
			scanErr = processFileContext(ctx, actualPath, storedPath, true)
		}
		progress.Path = actualPath
		progress.Processed++
		if scanErr != nil {
			progress.Failed++
			scanErrors = append(scanErrors, fmt.Errorf("rescan %s: %w", storedPath, scanErr))
		}
		if report != nil {
			report(progress)
		}
	}
	return errors.Join(scanErrors...)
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

// processFile is a compatibility helper for focused scanner tests.
func processFile(path string, updateExisting bool) {
	if err := processFileContext(context.Background(), path, path, updateExisting); err != nil {
		log.Printf("Error processing file %s: %v", path, err)
	}
}

type contextReadSeeker struct {
	ctx    context.Context
	source io.ReadSeeker
}

func (reader *contextReadSeeker) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	count, err := reader.source.Read(buffer)
	if contextErr := reader.ctx.Err(); contextErr != nil {
		return count, contextErr
	}
	return count, err
}

func (reader *contextReadSeeker) Seek(offset int64, whence int) (int64, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	position, err := reader.source.Seek(offset, whence)
	if contextErr := reader.ctx.Err(); contextErr != nil {
		return position, contextErr
	}
	return position, err
}

func readMetadataContext(ctx context.Context, source io.ReadSeekCloser) (tag.Metadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stopClose := context.AfterFunc(ctx, func() {
		_ = source.Close()
	})
	defer stopClose()
	metadata, err := tag.ReadFrom(&contextReadSeeker{ctx: ctx, source: source})
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	return metadata, err
}

// processFileContext processes one file. path is the resolved filesystem path;
// storedPath preserves an existing legacy database key during album rescans.
func processFileContext(ctx context.Context, path string, storedPath string, updateExisting bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	processingErrors := make([]error, 0)
	recordError := func(err error) {
		if err != nil {
			processingErrors = append(processingErrors, err)
		}
	}
	resultError := func(err error) error {
		recordError(err)
		return errors.Join(processingErrors...)
	}
	var existingSongID int
	err := models.DB.QueryRowContext(ctx, "SELECT id FROM songs WHERE path = ?", storedPath).Scan(&existingSongID)
	songExists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("look up existing song %q: %w", storedPath, err)
	}

	// In quick mode, skip existing files
	if songExists && !updateExisting {
		log.Printf("Skipping existing file: %s", path)
		return nil
	}

	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open media file: %w", err)
	}
	defer f.Close()

	m, err := readMetadataContext(ctx, f)
	if err != nil {
		return fmt.Errorf("read media tags: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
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
		return errors.New("media file has no artist information")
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
			if err := ctx.Err(); err != nil {
				return resultError(err)
			}
			id, err := models.GetOrCreateArtistContext(ctx, name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating producer '%s': %v", name, err)
				recordError(fmt.Errorf("create producer %q: %w", name, err))
				continue
			}
			producerIDs = append(producerIDs, id)
		}
	}

	if engineerStr != "" {
		engineerNames := models.SplitProducerEngineerString(engineerStr)
		for _, name := range engineerNames {
			if err := ctx.Err(); err != nil {
				return resultError(err)
			}
			id, err := models.GetOrCreateArtistContext(ctx, name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating engineer '%s': %v", name, err)
				recordError(fmt.Errorf("create engineer %q: %w", name, err))
				continue
			}
			engineerIDs = append(engineerIDs, id)
		}
	}

	if composerStr != "" {
		composerNames := models.SplitProducerEngineerString(composerStr)
		for _, name := range composerNames {
			if err := ctx.Err(); err != nil {
				return resultError(err)
			}
			id, err := models.GetOrCreateArtistContext(ctx, name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating composer '%s': %v", name, err)
				recordError(fmt.Errorf("create composer %q: %w", name, err))
				continue
			}
			composerIDs = append(composerIDs, id)
		}
	}

	if lyricistStr != "" {
		lyricistNames := models.SplitProducerEngineerString(lyricistStr)
		for _, name := range lyricistNames {
			if err := ctx.Err(); err != nil {
				return resultError(err)
			}
			id, err := models.GetOrCreateArtistContext(ctx, name, models.DeriveArtistSortName(name))
			if err != nil {
				log.Printf("Error creating lyricist '%s': %v", name, err)
				recordError(fmt.Errorf("create lyricist %q: %w", name, err))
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
	var duration *int
	seconds, durationErr := media.ReadDuration(ctx, path)
	if durationErr != nil {
		if ctx.Err() != nil {
			return resultError(ctx.Err())
		}
		log.Printf("Unknown duration for %s (retaining track): %v", path, durationErr)
	} else {
		duration = &seconds
	}
	bpmFromTag := analyzer.ExtractBPMFromTags(m)

	// Normalize language: split on ";", trim whitespace, ignore empty, deduplicate
	languages := parseLanguages(languageRaw)
	// Normalize release country: single raw string, empty if whitespace-only
	releaseCountry := releaseCountryRaw

	// Parse album artist string into individual artists
	if err := ctx.Err(); err != nil {
		return resultError(err)
	}
	albumArtistIDs, err := models.GetOrCreateArtistsFromStringWithSortContext(ctx, albumArtist, "")
	if err != nil {
		return resultError(fmt.Errorf("parse album artists %q: %w", albumArtist, err))
	}
	if len(albumArtistIDs) == 0 {
		return resultError(fmt.Errorf("parse album artists %q: no artists found", albumArtist))
	}

	// Get or create album
	if err := ctx.Err(); err != nil {
		return resultError(err)
	}
	albumID, err := models.GetOrCreateAlbumContext(ctx, albumName, albumArtistIDs, year, genre, label, releaseType, originalDate, totalDiscs)
	if err != nil {
		return resultError(fmt.Errorf("create or load album %q: %w", albumName, err))
	}

	// Parse and insert labels
	labelIDs, err := models.GetOrCreateLabelsFromStringContext(ctx, label)
	if err != nil {
		log.Printf("Error parsing labels '%s': %v", label, err)
		recordError(fmt.Errorf("parse labels %q: %w", label, err))
	} else {
		if err := ctx.Err(); err != nil {
			return resultError(err)
		}
		if err := models.InsertAlbumLabelsContext(ctx, albumID, labelIDs); err != nil {
			log.Printf("Error inserting album labels for album %d: %v", albumID, err)
			recordError(fmt.Errorf("insert labels for album %d: %w", albumID, err))
		}
	}

	if err := errors.Join(processingErrors...); err != nil {
		return err
	}
	primaryArtistIDs, featuredArtistIDs, err := resolveSongArtists(ctx, allArtistsString, albumArtistIDs)
	if err != nil {
		return resultError(err)
	}

	// Song metadata and every song-specific relationship publish atomically.
	if err := ctx.Err(); err != nil {
		return resultError(err)
	}
	tx, err := models.DB.BeginTx(ctx, nil)
	if err != nil {
		return resultError(fmt.Errorf("begin song transaction: %w", err))
	}
	defer tx.Rollback()
	songID, err := processSongInTransaction(ctx, tx, storedPath, title, albumID, track, duration, discNum, totalDiscs, originalDate, label, releaseType, releaseCountry, songExists)
	if err != nil {
		return resultError(fmt.Errorf("process song %q: %w", title, err))
	}
	if bpmFromTag > 0 {
		if _, err := tx.ExecContext(ctx,
			"UPDATE songs SET bpm = ?, bpm_source = 'tag' WHERE id = ? AND (bpm_source IS NULL OR bpm_source != 'manual')",
			bpmFromTag, songID,
		); err != nil {
			return resultError(fmt.Errorf("update BPM for song %q: %w", title, err))
		}
	}
	if err := models.InsertSongProducersTxContext(ctx, tx, songID, producerIDs); err != nil {
		return resultError(fmt.Errorf("update producers for song %q: %w", title, err))
	}
	if err := models.InsertSongEngineersTxContext(ctx, tx, songID, engineerIDs); err != nil {
		return resultError(fmt.Errorf("update engineers for song %q: %w", title, err))
	}
	if err := models.InsertSongComposersTxContext(ctx, tx, songID, composerIDs); err != nil {
		return resultError(fmt.Errorf("update composers for song %q: %w", title, err))
	}
	if err := models.InsertSongLyricistsTxContext(ctx, tx, songID, lyricistIDs); err != nil {
		return resultError(fmt.Errorf("update lyricists for song %q: %w", title, err))
	}
	if len(languages) > 0 {
		if err := models.InsertSongLanguagesTxContext(ctx, tx, songID, languages); err != nil {
			return resultError(fmt.Errorf("update languages for song %q: %w", title, err))
		}
	}
	if err := insertSongArtistsTx(ctx, tx, songID, primaryArtistIDs, true); err != nil {
		return resultError(fmt.Errorf("update primary artists for song %q: %w", title, err))
	}
	if err := insertSongArtistsTx(ctx, tx, songID, featuredArtistIDs, false); err != nil {
		return resultError(fmt.Errorf("update featured artists for song %q: %w", title, err))
	}
	if err := ctx.Err(); err != nil {
		return resultError(err)
	}
	if err := tx.Commit(); err != nil {
		return resultError(fmt.Errorf("commit song transaction: %w", err))
	}

	if songExists {
		log.Printf("Updated existing song: %s (ID: %d)", title, songID)
	} else {
		log.Printf("Added new song: %s (ID: %d)", title, songID)
	}
	if bpmFromTag > 0 {
		log.Printf("  -> BPM from tag: %.1f for song: %s", bpmFromTag, title)
	}
	if len(producerIDs) > 0 {
		log.Printf("  -> Updated %d producer(s) for song: %s", len(producerIDs), title)
	}
	if len(engineerIDs) > 0 {
		log.Printf("  -> Updated %d engineer(s) for song: %s", len(engineerIDs), title)
	}
	if len(composerIDs) > 0 {
		log.Printf("  -> Updated %d composer(s) for song: %s", len(composerIDs), title)
	}
	if len(lyricistIDs) > 0 {
		log.Printf("  -> Updated %d lyricist(s) for song: %s", len(lyricistIDs), title)
	}
	if len(languages) > 0 {
		log.Printf("  -> Updated %d language(s) for song: %s", len(languages), title)
	}
	log.Printf("Scanned: %s by %s (Primary: %d, Featured: %d)",
		title, albumArtist, len(primaryArtistIDs), len(featuredArtistIDs))
	return nil
}

// processSongInTransaction handles song INSERT/UPDATE within a transaction
// Returns the song ID (either existing or newly created)
func processSongInTransaction(ctx context.Context, tx *sql.Tx, path, title string, albumID, track int, duration *int, discNum, totalDiscs int, originalDate, label, releaseType, releaseCountry string, songExists bool) (int, error) {
	now := time.Now()
	var err error

	if songExists {
		// Update existing song
		// Only overwrite release_country when a non-empty value is present
		_, err = tx.ExecContext(ctx, `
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
		err = tx.QueryRowContext(ctx, "SELECT id FROM songs WHERE path = ?", path).Scan(&songID)
		if err != nil {
			return 0, fmt.Errorf("failed to get song ID after update: %w", err)
		}
		return songID, nil
	}

	// Insert new song
	_, err = tx.ExecContext(ctx, `
		INSERT INTO songs (path, title, album_id, track_number, duration, disc_number, total_discs, original_date, record_label, release_type, release_country, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, path, title, albumID, track, duration, discNum, totalDiscs, originalDate, label, releaseType, releaseCountry, now)
	if err != nil {
		return 0, fmt.Errorf("failed to insert song: %w", err)
	}

	// Get the new song ID using last_insert_rowid() within the same transaction
	var songID int
	err = tx.QueryRowContext(ctx, "SELECT last_insert_rowid()").Scan(&songID)
	if err != nil {
		return 0, fmt.Errorf("failed to get new song ID: %w", err)
	}

	// Verify the insert by querying the path (sanity check)
	var verifyPath string
	err = tx.QueryRowContext(ctx, "SELECT path FROM songs WHERE id = ?", songID).Scan(&verifyPath)
	if err != nil || verifyPath != path {
		return 0, fmt.Errorf("song insert verification failed: expected path %s, got %s, err: %v", path, verifyPath, err)
	}

	return songID, nil
}

func resolveSongArtists(ctx context.Context, allArtists string, albumArtistIDs []int) ([]int, []int, error) {
	if allArtists == "" {
		return albumArtistIDs, nil, nil
	}
	albumArtistNames := make(map[string]bool)
	for _, artistID := range albumArtistIDs {
		var artistName string
		if err := models.DB.QueryRowContext(ctx, "SELECT name FROM artists WHERE id = ?", artistID).Scan(&artistName); err != nil {
			return nil, nil, fmt.Errorf("load album artist %d: %w", artistID, err)
		}
		albumArtistNames[strings.ToLower(strings.TrimSpace(artistName))] = true
	}

	var primaryArtistIDs []int
	var featuredArtistIDs []int
	for _, artistName := range strings.Split(allArtists, ";") {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		artistName = strings.TrimSpace(artistName)
		if artistName == "" {
			continue
		}
		artistID, err := models.GetOrCreateArtistContext(ctx, artistName, models.DeriveArtistSortName(artistName))
		if err != nil {
			return nil, nil, fmt.Errorf("create song artist %q: %w", artistName, err)
		}
		if albumArtistNames[strings.ToLower(artistName)] {
			primaryArtistIDs = append(primaryArtistIDs, artistID)
		} else {
			featuredArtistIDs = append(featuredArtistIDs, artistID)
		}
	}
	if len(primaryArtistIDs) == 0 {
		primaryArtistIDs = albumArtistIDs
	}
	return primaryArtistIDs, featuredArtistIDs, nil
}

func insertSongArtistsTx(ctx context.Context, tx *sql.Tx, songID int, artistIDs []int, isPrimary bool) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM song_artists
		WHERE song_id = ? AND is_primary = ?
	`, songID, isPrimary); err != nil {
		return fmt.Errorf("delete old song artists: %w", err)
	}
	for position, artistID := range artistIDs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO song_artists (song_id, artist_id, is_primary, position)
			VALUES (?, ?, ?, ?)
		`, songID, artistID, isPrimary, position); err != nil {
			return fmt.Errorf("insert song artist %d: %w", artistID, err)
		}
	}
	return nil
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
