package models

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// DbSong represents a song as stored in the database
type DbSong struct {
	ID             int    `json:"id"`
	Path           string `json:"path"`
	Title          string `json:"title"`
	AlbumID        int    `json:"album_id"`
	TrackNumber    int    `json:"track_number"`
	Duration       *int   `json:"duration"` // positive seconds, nil when unknown
	DiscNumber     int
	TotalDiscs     int
	OriginalDate   string
	RecordLabel    string
	ReleaseType    string
	ReleaseCountry string
	BPM            sql.NullFloat64
	BPMSource      sql.NullString
	CreatedAt      time.Time `json:"created_at"`
}

// Song represents a song for API responses with full details
type Song struct {
	ID              int       `json:"id"`
	Path            string    `json:"path"`
	Title           string    `json:"title"`
	AlbumID         int       `json:"album_id"`
	Album           string    `json:"album"`
	PrimaryArtists  []Artist  `json:"primary_artists"`
	FeaturedArtists []Artist  `json:"featured_artists"`
	Year            int       `json:"year"`
	Genre           string    `json:"genre"`
	TrackNumber     int       `json:"track_number"`
	Duration        *int      `json:"duration"` // positive seconds, nil when unknown
	DiscNumber      int       `json:"disc_number,omitempty"`
	TotalDiscs      int       `json:"total_discs,omitempty"`
	OriginalDate    string    `json:"original_date,omitempty"`
	RecordLabel     string    `json:"record_label,omitempty"`
	ReleaseType     string    `json:"release_type,omitempty"`
	Languages       []string  `json:"languages"`
	ReleaseCountry  string    `json:"release_country,omitempty"`
	BPM             *float64  `json:"bpm,omitempty"`
	BPMSource       string    `json:"bpm_source,omitempty"`
	PlayCount       int       `json:"play_count"`
	Producers       []Artist  `json:"producers,omitempty"`
	Engineers       []Artist  `json:"engineers,omitempty"`
	Composers       []Artist  `json:"composers,omitempty"`
	Lyricists       []Artist  `json:"lyricists,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// GetAllSongs retrieves all songs with artist and album information
func GetAllSongs() ([]Song, error) {
	query := `
		SELECT s.id, s.path, s.title, s.album_id, s.track_number, 
			   CASE WHEN s.duration > 0 THEN s.duration END, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.release_country,
			   s.bpm, s.bpm_source, s.play_count,
			   s.created_at,
			   al.name, al.year, al.genre
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		ORDER BY al.year, al.name, s.track_number
	`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString
		var releaseCountry sql.NullString
		var bpm sql.NullFloat64
		var bpmSource sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &releaseCountry,
			&bpm, &bpmSource, &song.PlayCount,
			&song.CreatedAt,
			&song.Album, &song.Year, &genre)
		if err != nil {
			continue
		}

		if genre.Valid {
			song.Genre = genre.String
		}
		if originalDate.Valid {
			song.OriginalDate = originalDate.String
		}
		if recordLabel.Valid {
			song.RecordLabel = recordLabel.String
		}
		if releaseType.Valid {
			song.ReleaseType = releaseType.String
		}
		if releaseCountry.Valid {
			song.ReleaseCountry = releaseCountry.String
		}
		if bpm.Valid {
			song.BPM = &bpm.Float64
		}
		if bpmSource.Valid {
			song.BPMSource = bpmSource.String
		}

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

		// Get languages
		song.Languages, _ = GetLanguagesBySongID(song.ID)

		songs = append(songs, song)
	}

	return songs, nil
}

// GetArtistsBySongID gets artists for a song filtered by is_primary
func GetArtistsBySongID(songID int, isPrimary bool) ([]Artist, error) {
	query := `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN song_artists sa ON a.id = sa.artist_id
		WHERE sa.song_id = ? AND sa.is_primary = ?
		ORDER BY sa.position
	`

	rows, err := DB.Query(query, songID, isPrimary)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artists []Artist
	for rows.Next() {
		var artist Artist
		err := rows.Scan(&artist.ID, &artist.Name, &artist.SortName)
		if err != nil {
			continue
		}
		artists = append(artists, artist)
	}

	return artists, nil
}

// scanSongRow scans a standard song+album row into a Song struct.
// Expected column order: s.id, s.path, s.title, s.album_id, s.track_number,
//
//	s.duration, s.disc_number, s.total_discs, s.original_date,
//	s.record_label, s.release_type, s.release_country,
//	s.bpm, s.bpm_source,
//	s.created_at, al.name, al.year, al.genre
func scanSongRow(scanner interface{ Scan(...any) error }) (Song, error) {
	var song Song
	var genre sql.NullString
	var originalDate sql.NullString
	var recordLabel sql.NullString
	var releaseType sql.NullString
	var releaseCountry sql.NullString
	var bpm sql.NullFloat64
	var bpmSource sql.NullString

	err := scanner.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
		&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
		&originalDate, &recordLabel, &releaseType, &releaseCountry,
		&bpm, &bpmSource, &song.PlayCount,
		&song.CreatedAt,
		&song.Album, &song.Year, &genre)
	if err != nil {
		return song, err
	}

	if genre.Valid {
		song.Genre = genre.String
	}
	if originalDate.Valid {
		song.OriginalDate = originalDate.String
	}
	if recordLabel.Valid {
		song.RecordLabel = recordLabel.String
	}
	if releaseType.Valid {
		song.ReleaseType = releaseType.String
	}
	if releaseCountry.Valid {
		song.ReleaseCountry = releaseCountry.String
	}
	if bpm.Valid {
		song.BPM = &bpm.Float64
	}
	if bpmSource.Valid {
		song.BPMSource = bpmSource.String
	}

	return song, nil
}

// GetSongByID retrieves a single song with all its relations.
// Returns nil without error when the song does not exist.
func GetSongByID(id int) (*Song, error) {
	return GetSongByIDContext(context.Background(), DB, id)
}

// populateSongRelations loads all junction-table relations for a song.
func populateSongRelations(song *Song) {
	song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
	song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)
	song.Producers, _ = GetProducersBySongID(song.ID)
	song.Engineers, _ = GetEngineersBySongID(song.ID)
	song.Composers, _ = GetComposersBySongID(song.ID)
	song.Lyricists, _ = GetLyricistsBySongID(song.ID)
	song.Languages, _ = GetLanguagesBySongID(song.ID)
}

// songSelectColumns is the standard set of columns selected for song queries.
const songSelectColumns = `s.id, s.path, s.title, s.album_id, s.track_number,
			   CASE WHEN s.duration > 0 THEN s.duration END, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.release_country,
			   s.bpm, s.bpm_source, s.play_count,
			   s.created_at,
			   al.name, al.year, al.genre`

// SearchSongs searches for songs by title, artist, or album
func SearchSongs(searchQuery string) ([]Song, error) {
	query := `
		SELECT DISTINCT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		LEFT JOIN song_artists sa ON s.id = sa.song_id
		LEFT JOIN artists a ON sa.artist_id = a.id
		WHERE s.title LIKE ? OR a.name LIKE ? OR al.name LIKE ?
		ORDER BY al.year, al.name, s.track_number
	`

	searchPattern := "%" + strings.ToLower(searchQuery) + "%"
	rows, err := DB.Query(query, searchPattern, searchPattern, searchPattern)
	if err != nil {
		return nil, fmt.Errorf("failed to search songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		song, err := scanSongRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&song)
		songs = append(songs, song)
	}

	return songs, nil
}

// GetFeaturedSongsByArtistName returns songs where the artist is featured (not primary)
func GetFeaturedSongsByArtistName(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		INNER JOIN song_artists sa ON s.id = sa.song_id
		INNER JOIN artists a ON sa.artist_id = a.id
		WHERE a.name = ? AND sa.is_primary = 0
		ORDER BY al.year, al.name, s.track_number
	`

	rows, err := DB.Query(query, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query featured songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		song, err := scanSongRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&song)
		songs = append(songs, song)
	}

	return songs, nil
}

// GetSongsWhereArtistIsProducer returns songs where the artist is a producer
func GetSongsWhereArtistIsProducer(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		INNER JOIN song_producers sp ON s.id = sp.song_id
		INNER JOIN artists a ON sp.artist_id = a.id
		WHERE a.name = ?
		ORDER BY al.year, al.name, s.track_number
	`

	rows, err := DB.Query(query, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query producer songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		song, err := scanSongRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&song)
		songs = append(songs, song)
	}

	return songs, nil
}

// GetSongsWhereArtistIsEngineer returns songs where the artist is an engineer
func GetSongsWhereArtistIsEngineer(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		INNER JOIN song_engineers se ON s.id = se.song_id
		INNER JOIN artists a ON se.artist_id = a.id
		WHERE a.name = ?
		ORDER BY al.year, al.name, s.track_number
	`

	rows, err := DB.Query(query, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query engineer songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		song, err := scanSongRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&song)
		songs = append(songs, song)
	}

	return songs, nil
}

// GetProducersBySongID gets producers for a song from the song_producers junction table
func GetProducersBySongID(songID int) ([]Artist, error) {
	query := `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN song_producers sp ON a.id = sp.artist_id
		WHERE sp.song_id = ?
		ORDER BY sp.position
	`

	rows, err := DB.Query(query, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artists []Artist
	for rows.Next() {
		var artist Artist
		err := rows.Scan(&artist.ID, &artist.Name, &artist.SortName)
		if err != nil {
			continue
		}
		artists = append(artists, artist)
	}

	return artists, nil
}

// GetEngineersBySongID gets engineers for a song from the song_engineers junction table
func GetEngineersBySongID(songID int) ([]Artist, error) {
	query := `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN song_engineers se ON a.id = se.artist_id
		WHERE se.song_id = ?
		ORDER BY se.position
	`

	rows, err := DB.Query(query, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artists []Artist
	for rows.Next() {
		var artist Artist
		err := rows.Scan(&artist.ID, &artist.Name, &artist.SortName)
		if err != nil {
			continue
		}
		artists = append(artists, artist)
	}

	return artists, nil
}

// InsertSongProducers inserts producer relationships into the song_producers junction table
func InsertSongProducers(songID int, producerIDs []int) error {
	return InsertSongProducersContext(context.Background(), songID, producerIDs)
}

func InsertSongProducersContext(ctx context.Context, songID int, producerIDs []int) error {
	return replaceSongArtistCredits(ctx, "song_producers", "producer", songID, producerIDs)
}

func InsertSongProducersTxContext(ctx context.Context, tx *sql.Tx, songID int, producerIDs []int) error {
	return replaceSongArtistCreditsTx(ctx, tx, "song_producers", "producer", songID, producerIDs)
}

// InsertSongEngineers inserts engineer relationships into the song_engineers junction table
func InsertSongEngineers(songID int, engineerIDs []int) error {
	return InsertSongEngineersContext(context.Background(), songID, engineerIDs)
}

func InsertSongEngineersContext(ctx context.Context, songID int, engineerIDs []int) error {
	return replaceSongArtistCredits(ctx, "song_engineers", "engineer", songID, engineerIDs)
}

func InsertSongEngineersTxContext(ctx context.Context, tx *sql.Tx, songID int, engineerIDs []int) error {
	return replaceSongArtistCreditsTx(ctx, tx, "song_engineers", "engineer", songID, engineerIDs)
}

// GetComposersBySongID gets composers for a song from the song_composers junction table
func GetComposersBySongID(songID int) ([]Artist, error) {
	query := `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN song_composers sc ON a.id = sc.artist_id
		WHERE sc.song_id = ?
		ORDER BY sc.position
	`

	rows, err := DB.Query(query, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artists []Artist
	for rows.Next() {
		var artist Artist
		err := rows.Scan(&artist.ID, &artist.Name, &artist.SortName)
		if err != nil {
			continue
		}
		artists = append(artists, artist)
	}

	return artists, nil
}

// InsertSongComposers inserts composer relationships into the song_composers junction table
func InsertSongComposers(songID int, composerIDs []int) error {
	return InsertSongComposersContext(context.Background(), songID, composerIDs)
}

func InsertSongComposersContext(ctx context.Context, songID int, composerIDs []int) error {
	return replaceSongArtistCredits(ctx, "song_composers", "composer", songID, composerIDs)
}

func InsertSongComposersTxContext(ctx context.Context, tx *sql.Tx, songID int, composerIDs []int) error {
	return replaceSongArtistCreditsTx(ctx, tx, "song_composers", "composer", songID, composerIDs)
}

// GetSongsWhereArtistIsComposer returns songs where the artist is a composer
func GetSongsWhereArtistIsComposer(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		INNER JOIN song_composers sc ON s.id = sc.song_id
		INNER JOIN artists a ON sc.artist_id = a.id
		WHERE a.name = ?
		ORDER BY al.year, al.name, s.track_number
	`

	rows, err := DB.Query(query, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query composer songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		song, err := scanSongRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&song)
		songs = append(songs, song)
	}

	return songs, nil
}

// GetLyricistsBySongID gets lyricists for a song from the song_lyricists junction table
func GetLyricistsBySongID(songID int) ([]Artist, error) {
	query := `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN song_lyricists sl ON a.id = sl.artist_id
		WHERE sl.song_id = ?
		ORDER BY sl.position
	`

	rows, err := DB.Query(query, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artists []Artist
	for rows.Next() {
		var artist Artist
		err := rows.Scan(&artist.ID, &artist.Name, &artist.SortName)
		if err != nil {
			continue
		}
		artists = append(artists, artist)
	}

	return artists, nil
}

// CreditEntry represents a song with the roles an artist has on it
type CreditEntry struct {
	Song  Song     `json:"song"`
	Roles []string `json:"roles"`
}

// GetArtistCredits returns all songs where the artist has a non-primary role
// (featured, producer, engineer, composer, lyricist), with the roles aggregated
// Excludes songs where the artist is the primary artist
func GetArtistCredits(artistName string) ([]CreditEntry, error) {
	// First, get all song IDs where this artist is the primary artist
	// These will be excluded from results
	primarySongQuery := `
		SELECT DISTINCT sa.song_id
		FROM song_artists sa
		INNER JOIN artists a ON sa.artist_id = a.id
		WHERE a.name = ? AND sa.is_primary = 1
	`
	primaryRows, err := DB.Query(primarySongQuery, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query primary songs: %w", err)
	}
	defer primaryRows.Close()

	primarySongIDs := make(map[int]bool)
	for primaryRows.Next() {
		var songID int
		if err := primaryRows.Scan(&songID); err != nil {
			continue
		}
		primarySongIDs[songID] = true
	}

	// Query to get all songs with their roles from all junction tables
	query := `
		SELECT DISTINCT
			` + songSelectColumns + `,
			CASE WHEN EXISTS (
				SELECT 1 FROM song_artists sa2 
				INNER JOIN artists a2 ON sa2.artist_id = a2.id 
				WHERE sa2.song_id = s.id AND a2.name = ? AND sa2.is_primary = 0
			) THEN 'featured' END as role_featured,
			CASE WHEN EXISTS (
				SELECT 1 FROM song_producers sp2 
				INNER JOIN artists a2 ON sp2.artist_id = a2.id 
				WHERE sp2.song_id = s.id AND a2.name = ?
			) THEN 'producer' END as role_producer,
			CASE WHEN EXISTS (
				SELECT 1 FROM song_engineers se2 
				INNER JOIN artists a2 ON se2.artist_id = a2.id 
				WHERE se2.song_id = s.id AND a2.name = ?
			) THEN 'engineer' END as role_engineer,
			CASE WHEN EXISTS (
				SELECT 1 FROM song_composers sc2 
				INNER JOIN artists a2 ON sc2.artist_id = a2.id 
				WHERE sc2.song_id = s.id AND a2.name = ?
			) THEN 'composer' END as role_composer,
			CASE WHEN EXISTS (
				SELECT 1 FROM song_lyricists sl2 
				INNER JOIN artists a2 ON sl2.artist_id = a2.id 
				WHERE sl2.song_id = s.id AND a2.name = ?
			) THEN 'lyricist' END as role_lyricist
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		WHERE (
			EXISTS (
				SELECT 1 FROM song_artists sa 
				INNER JOIN artists a ON sa.artist_id = a.id 
				WHERE sa.song_id = s.id AND a.name = ? AND sa.is_primary = 0
			) OR EXISTS (
				SELECT 1 FROM song_producers sp 
				INNER JOIN artists a ON sp.artist_id = a.id 
				WHERE sp.song_id = s.id AND a.name = ?
			) OR EXISTS (
				SELECT 1 FROM song_engineers se 
				INNER JOIN artists a ON se.artist_id = a.id 
				WHERE se.song_id = s.id AND a.name = ?
			) OR EXISTS (
				SELECT 1 FROM song_composers sc 
				INNER JOIN artists a ON sc.artist_id = a.id 
				WHERE sc.song_id = s.id AND a.name = ?
			) OR EXISTS (
				SELECT 1 FROM song_lyricists sl 
				INNER JOIN artists a ON sl.artist_id = a.id 
				WHERE sl.song_id = s.id AND a.name = ?
			)
		)
		ORDER BY al.year DESC, al.name, s.track_number
	`

	rows, err := DB.Query(query, artistName, artistName, artistName, artistName, artistName, artistName, artistName, artistName, artistName, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query artist credits: %w", err)
	}
	defer rows.Close()

	var entries []CreditEntry = make([]CreditEntry, 0)
	songMap := make(map[int]*CreditEntry)

	for rows.Next() {
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString
		var releaseCountry sql.NullString
		var bpm sql.NullFloat64
		var bpmSource sql.NullString
		var roleFeatured, roleProducer, roleEngineer, roleComposer, roleLyricist sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &releaseCountry,
			&bpm, &bpmSource, &song.PlayCount,
			&song.CreatedAt,
			&song.Album, &song.Year, &genre,
			&roleFeatured, &roleProducer, &roleEngineer, &roleComposer, &roleLyricist)
		if err != nil {
			continue
		}

		// Skip if this is a primary artist song
		if primarySongIDs[song.ID] {
			continue
		}

		if genre.Valid {
			song.Genre = genre.String
		}
		if originalDate.Valid {
			song.OriginalDate = originalDate.String
		}
		if recordLabel.Valid {
			song.RecordLabel = recordLabel.String
		}
		if releaseType.Valid {
			song.ReleaseType = releaseType.String
		}
		if releaseCountry.Valid {
			song.ReleaseCountry = releaseCountry.String
		}
		if bpm.Valid {
			song.BPM = &bpm.Float64
		}
		if bpmSource.Valid {
			song.BPMSource = bpmSource.String
		}

		// Collect roles
		var roles []string
		if roleFeatured.Valid {
			roles = append(roles, "featured")
		}
		if roleProducer.Valid {
			roles = append(roles, "producer")
		}
		if roleEngineer.Valid {
			roles = append(roles, "engineer")
		}
		if roleComposer.Valid {
			roles = append(roles, "composer")
		}
		if roleLyricist.Valid {
			roles = append(roles, "lyricist")
		}

		// Check if we already have this song
		if existing, ok := songMap[song.ID]; ok {
			// Merge roles (shouldn't happen with this query structure, but for safety)
			existing.Roles = mergeRoles(existing.Roles, roles)
		} else {
			entry := &CreditEntry{
				Song:  song,
				Roles: roles,
			}
			songMap[song.ID] = entry
			entries = append(entries, *entry)
		}
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating credit rows: %w", err)
	}

	// Now fetch all related artists for each song
	for i := range entries {
		entries[i].Song.PrimaryArtists, _ = GetArtistsBySongID(entries[i].Song.ID, true)
		entries[i].Song.FeaturedArtists, _ = GetArtistsBySongID(entries[i].Song.ID, false)
		entries[i].Song.Producers, _ = GetProducersBySongID(entries[i].Song.ID)
		entries[i].Song.Engineers, _ = GetEngineersBySongID(entries[i].Song.ID)
		entries[i].Song.Composers, _ = GetComposersBySongID(entries[i].Song.ID)
		entries[i].Song.Lyricists, _ = GetLyricistsBySongID(entries[i].Song.ID)
		entries[i].Song.Languages, _ = GetLanguagesBySongID(entries[i].Song.ID)
	}

	return entries, nil
}

// mergeRoles merges two role slices, removing duplicates
func mergeRoles(existing, new []string) []string {
	roleMap := make(map[string]bool)
	for _, r := range existing {
		roleMap[r] = true
	}
	for _, r := range new {
		roleMap[r] = true
	}
	var merged []string
	for r := range roleMap {
		merged = append(merged, r)
	}
	return merged
}

// GetSongsWhereArtistIsLyricist returns songs where the artist is a lyricist
func GetSongsWhereArtistIsLyricist(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		INNER JOIN song_lyricists sl ON s.id = sl.song_id
		INNER JOIN artists a ON sl.artist_id = a.id
		WHERE a.name = ?
		ORDER BY al.year, al.name, s.track_number
	`

	rows, err := DB.Query(query, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query lyricist songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		song, err := scanSongRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&song)
		songs = append(songs, song)
	}

	return songs, nil
}

// InsertSongLyricists inserts lyricist relationships into the song_lyricists junction table
func InsertSongLyricists(songID int, lyricistIDs []int) error {
	return InsertSongLyricistsContext(context.Background(), songID, lyricistIDs)
}

func InsertSongLyricistsContext(ctx context.Context, songID int, lyricistIDs []int) error {
	return replaceSongArtistCredits(ctx, "song_lyricists", "lyricist", songID, lyricistIDs)
}

func InsertSongLyricistsTxContext(ctx context.Context, tx *sql.Tx, songID int, lyricistIDs []int) error {
	return replaceSongArtistCreditsTx(ctx, tx, "song_lyricists", "lyricist", songID, lyricistIDs)
}

func replaceSongArtistCredits(ctx context.Context, table string, role string, songID int, artistIDs []int) error {
	tx, err := DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %s update: %w", role, err)
	}
	defer tx.Rollback()
	if err := replaceSongArtistCreditsTx(ctx, tx, table, role, songID, artistIDs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s update: %w", role, err)
	}
	return nil
}

func replaceSongArtistCreditsTx(ctx context.Context, tx *sql.Tx, table string, role string, songID int, artistIDs []int) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE song_id = ?", songID); err != nil {
		return fmt.Errorf("delete existing %ss: %w", role, err)
	}
	for position, artistID := range artistIDs {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO "+table+" (song_id, artist_id, position) VALUES (?, ?, ?)",
			songID, artistID, position,
		); err != nil {
			return fmt.Errorf("insert %s %d: %w", role, artistID, err)
		}
	}
	return nil
}

// GetLanguagesBySongID gets languages for a song from the song_languages junction table
func GetLanguagesBySongID(songID int) ([]string, error) {
	query := `
		SELECT language
		FROM song_languages
		WHERE song_id = ?
		ORDER BY position
	`

	rows, err := DB.Query(query, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var languages []string
	for rows.Next() {
		var lang string
		if err := rows.Scan(&lang); err != nil {
			continue
		}
		languages = append(languages, lang)
	}

	if languages == nil {
		languages = []string{}
	}

	return languages, nil
}

// InsertSongLanguages inserts language entries into the song_languages junction table
func InsertSongLanguages(songID int, languages []string) error {
	return InsertSongLanguagesContext(context.Background(), songID, languages)
}

func InsertSongLanguagesContext(ctx context.Context, songID int, languages []string) error {
	tx, err := DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin language update: %w", err)
	}
	defer tx.Rollback()
	if err := InsertSongLanguagesTxContext(ctx, tx, songID, languages); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit language update: %w", err)
	}
	return nil
}

// InsertSongLanguagesTx inserts language entries within an existing transaction
func InsertSongLanguagesTx(tx *sql.Tx, songID int, languages []string) error {
	return InsertSongLanguagesTxContext(context.Background(), tx, songID, languages)
}

func InsertSongLanguagesTxContext(ctx context.Context, tx *sql.Tx, songID int, languages []string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM song_languages WHERE song_id = ?", songID)
	if err != nil {
		return fmt.Errorf("failed to delete existing languages: %w", err)
	}

	for position, language := range languages {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO song_languages (song_id, language, position) VALUES (?, ?, ?)",
			songID, language, position,
		)
		if err != nil {
			return fmt.Errorf("failed to insert language %q: %w", language, err)
		}
	}

	return nil
}

// GetAllLanguages returns all distinct languages in the library
func GetAllLanguages() ([]string, error) {
	query := `
		SELECT DISTINCT language
		FROM song_languages
		ORDER BY language
	`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query languages: %w", err)
	}
	defer rows.Close()

	var languages []string
	for rows.Next() {
		var lang string
		if err := rows.Scan(&lang); err != nil {
			continue
		}
		languages = append(languages, lang)
	}

	return languages, nil
}

// GetSongsByLanguage returns all songs that have the given language
func GetSongsByLanguage(language string) ([]Song, error) {
	query := `
		SELECT DISTINCT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		INNER JOIN song_languages sl ON s.id = sl.song_id
		WHERE sl.language = ?
		ORDER BY al.year, al.name, s.track_number
	`

	rows, err := DB.Query(query, language)
	if err != nil {
		return nil, fmt.Errorf("failed to query songs by language: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		song, err := scanSongRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&song)
		songs = append(songs, song)
	}

	return songs, nil
}

// SetSongManualBPM sets or clears a song's manually assigned BPM.
// When bpm is nil, both bpm and bpm_source are cleared.
// When bpm is non-nil, bpm_source is set to 'manual'.
func SetSongManualBPM(songID int, bpm *float64) error {
	if bpm == nil {
		_, err := DB.Exec(`
			UPDATE songs
			SET bpm = NULL,
			    bpm_source = NULL
			WHERE id = ?
		`, songID)
		if err != nil {
			return fmt.Errorf("failed to clear song BPM: %w", err)
		}
		return nil
	}

	_, err := DB.Exec(`
		UPDATE songs
		SET bpm = ?,
		    bpm_source = 'manual'
		WHERE id = ?
	`, *bpm, songID)
	if err != nil {
		return fmt.Errorf("failed to update song BPM: %w", err)
	}

	return nil
}
