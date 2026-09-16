package models

import (
	"database/sql"
	"fmt"
	"strings"
)

// DbAlbum represents an album as stored in the database
type DbAlbum struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Year      int    `json:"year"`
	Genre     string `json:"genre"`
	CreatedAt string `json:"created_at"`
}

// Album represents an album with its metadata and songs
type Album struct {
	ID           int      `json:"id"`
	Name         string   `json:"name"`
	Artists      []Artist `json:"artists"`
	Labels       []Label  `json:"labels,omitempty"`
	Year         int      `json:"year"`
	Genre        string   `json:"genre"`
	TrackCount   int      `json:"track_count"`
	Duration     *int     `json:"duration"` // Total seconds, nil if a track is unknown
	Songs        []Song   `json:"songs,omitempty"`
	RecordLabel  string   `json:"record_label,omitempty"` // Kept for backward compatibility
	ReleaseType  string   `json:"release_type,omitempty"`
	OriginalDate string   `json:"original_date,omitempty"`
	TotalDiscs   int      `json:"total_discs,omitempty"`
}

// AlbumSummary represents album metadata without the full song list
type AlbumSummary struct {
	ID           int      `json:"id"`
	Name         string   `json:"name"`
	Artists      []Artist `json:"artists"`
	Labels       []Label  `json:"labels,omitempty"`
	Year         int      `json:"year"`
	Genre        string   `json:"genre"`
	TrackCount   int      `json:"track_count"`
	Duration     *int     `json:"duration"`
	RecordLabel  string   `json:"record_label,omitempty"` // Kept for backward compatibility
	ReleaseType  string   `json:"release_type,omitempty"`
	OriginalDate string   `json:"original_date,omitempty"`
	TotalDiscs   int      `json:"total_discs,omitempty"`
}

// GetOrCreateAlbum finds an existing album or creates a new one
// Album uniqueness is determined by name + artist combination (order-independent)
func GetOrCreateAlbum(name string, artistIDs []int, year int, genre, recordLabel, releaseType, originalDate string, totalDiscs int) (int, error) {
	if name == "" {
		return 0, fmt.Errorf("album name cannot be empty")
	}
	if len(artistIDs) == 0 {
		return 0, fmt.Errorf("album must have at least one artist")
	}

	// Try to find existing album with same name and artists
	existingAlbumID, err := findAlbumByNameAndArtists(name, artistIDs)
	if err == nil && existingAlbumID > 0 {
		// Update year and genre if provided and current values are empty
		_, _ = DB.Exec(`
			UPDATE albums 
			SET year = CASE WHEN (year IS NULL OR year <= 1) AND ? > 0 THEN ? ELSE year END,
				genre = CASE WHEN (genre IS NULL OR genre = '') AND ? != '' THEN ? ELSE genre END,
				record_label = CASE WHEN (record_label IS NULL OR record_label = '') AND ? != '' THEN ? ELSE record_label END,
				release_type = CASE WHEN (release_type IS NULL OR release_type = '') AND ? != '' THEN ? ELSE release_type END,
				original_date = CASE WHEN ? != '' AND (original_date IS NULL OR original_date = '' OR original_date != ?) THEN ? ELSE original_date END,
				total_discs = CASE WHEN (total_discs IS NULL OR total_discs = 0) AND ? > 0 THEN ? ELSE total_discs END
			WHERE id = ?
		`, year, year, genre, genre, recordLabel, recordLabel, releaseType, releaseType, originalDate, originalDate, originalDate, totalDiscs, totalDiscs, existingAlbumID)
		return existingAlbumID, nil
	}

	// Create new album
	result, err := DB.Exec(
		"INSERT INTO albums (name, year, genre, record_label, release_type, original_date, total_discs) VALUES (?, ?, ?, ?, ?, ?, ?)",
		name, year, genre, recordLabel, releaseType, originalDate, totalDiscs,
	)
	if err != nil {
		return 0, fmt.Errorf("failed to insert album: %w", err)
	}

	albumID, _ := result.LastInsertId()

	// Insert album-artist relationships
	for position, artistID := range artistIDs {
		_, err = DB.Exec(
			"INSERT INTO album_artists (album_id, artist_id, position) VALUES (?, ?, ?)",
			albumID, artistID, position,
		)
		if err != nil {
			return 0, fmt.Errorf("failed to insert album_artist: %w", err)
		}
	}

	return int(albumID), nil
}

// findAlbumByNameAndArtists finds an album by name with matching artist set
func findAlbumByNameAndArtists(name string, artistIDs []int) (int, error) {
	// Find albums with this name
	rows, err := DB.Query("SELECT id FROM albums WHERE name = ?", name)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	// For each album, check if artists match
	for rows.Next() {
		var albumID int
		rows.Scan(&albumID)

		// Get artists for this album
		existingArtistIDs, err := getArtistIDsByAlbumID(albumID)
		if err != nil {
			continue
		}

		// Check if artist sets match (order-independent)
		if artistSetsMatch(artistIDs, existingArtistIDs) {
			return albumID, nil
		}
	}

	return 0, sql.ErrNoRows
}

// getArtistIDsByAlbumID gets artist IDs for an album
func getArtistIDsByAlbumID(albumID int) ([]int, error) {
	rows, err := DB.Query(`
		SELECT artist_id 
		FROM album_artists 
		WHERE album_id = ? 
		ORDER BY position
	`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artistIDs []int
	for rows.Next() {
		var id int
		rows.Scan(&id)
		artistIDs = append(artistIDs, id)
	}
	return artistIDs, nil
}

// artistSetsMatch checks if two artist ID sets match (order-independent)
func artistSetsMatch(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	aMap := make(map[int]bool)
	for _, id := range a {
		aMap[id] = true
	}
	for _, id := range b {
		if !aMap[id] {
			return false
		}
	}
	return true
}

// GetAllAlbums retrieves all albums with summary information
func GetAllAlbums() ([]AlbumSummary, error) {
	query := `
		SELECT al.id, al.name, al.year, al.genre, al.record_label, al.release_type, al.original_date, al.total_discs,
			   COUNT(DISTINCT s.id) as track_count,
			   ` + totalSongDurationSQL + ` as total_duration
		FROM albums al
		LEFT JOIN songs s ON al.id = s.album_id
		GROUP BY al.id
		ORDER BY al.year, al.name
	`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query albums: %w", err)
	}
	defer rows.Close()

	var albums []AlbumSummary
	for rows.Next() {
		var album AlbumSummary
		var genre, recordLabel, releaseType, originalDate sql.NullString
		var totalDiscs sql.NullInt64

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre, &recordLabel, &releaseType, &originalDate, &totalDiscs,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}
		if recordLabel.Valid {
			album.RecordLabel = recordLabel.String
		}
		if releaseType.Valid {
			album.ReleaseType = releaseType.String
		}
		if originalDate.Valid {
			album.OriginalDate = originalDate.String
		}
		if totalDiscs.Valid {
			album.TotalDiscs = int(totalDiscs.Int64)
		}

		// Get artists for this album
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

		// Get labels for this album
		album.Labels, _ = GetLabelsByAlbumID(album.ID)

		albums = append(albums, album)
	}

	return albums, nil
}

// GetArtistsByAlbumID gets all artists for an album
func GetArtistsByAlbumID(albumID int) ([]Artist, error) {
	query := `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN album_artists aa ON a.id = aa.artist_id
		WHERE aa.album_id = ?
		ORDER BY aa.position
	`

	rows, err := DB.Query(query, albumID)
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

// GetAlbumByID retrieves a specific album with all its songs
func GetAlbumByID(albumID int) (*Album, error) {
	// Get album metadata
	var album Album
	var genre, recordLabel, releaseType, originalDate sql.NullString
	var totalDiscs sql.NullInt64

	err := DB.QueryRow(`
		SELECT id, name, year, genre, record_label, release_type, original_date, total_discs
		FROM albums
		WHERE id = ?
	`, albumID).Scan(&album.ID, &album.Name, &album.Year, &genre, &recordLabel, &releaseType, &originalDate, &totalDiscs)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("album not found")
		}
		return nil, fmt.Errorf("failed to query album: %w", err)
	}

	if genre.Valid {
		album.Genre = genre.String
	}
	if recordLabel.Valid {
		album.RecordLabel = recordLabel.String
	}
	if releaseType.Valid {
		album.ReleaseType = releaseType.String
	}
	if originalDate.Valid {
		album.OriginalDate = originalDate.String
	}
	if totalDiscs.Valid {
		album.TotalDiscs = int(totalDiscs.Int64)
	}

	// Get artists
	album.Artists, _ = GetArtistsByAlbumID(albumID)

	// Get labels
	album.Labels, _ = GetLabelsByAlbumID(albumID)

	// Get songs
	songsQuery := `
		SELECT s.id, s.path, s.title, s.album_id, s.track_number, 
			   CASE WHEN s.duration > 0 THEN s.duration END, s.release_country, s.bpm, s.bpm_source, s.play_count, s.created_at
		FROM songs s
		WHERE s.album_id = ?
		ORDER BY s.track_number, s.title
	`

	rows, err := DB.Query(songsQuery, albumID)
	if err != nil {
		return nil, fmt.Errorf("failed to query songs: %w", err)
	}
	defer rows.Close()

	var songs []Song
	for rows.Next() {
		var song Song
		var releaseCountry sql.NullString
		var bpm sql.NullFloat64
		var bpmSource sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &releaseCountry, &bpm, &bpmSource, &song.PlayCount, &song.CreatedAt)
		if err != nil {
			continue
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

		// Set album info
		song.Album = album.Name
		song.Year = album.Year
		song.Genre = album.Genre

		// Get artists for song
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists for song
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)
		song.Languages, _ = GetLanguagesBySongID(song.ID)

		songs = append(songs, song)
	}

	album.Songs = songs
	album.TrackCount = len(songs)

	// Calculate total duration
	totalDuration := 0
	album.Duration = &totalDuration
	for _, song := range songs {
		if song.Duration == nil {
			album.Duration = nil
			break
		}
		totalDuration += *song.Duration
	}

	return &album, nil
}

// GetAlbumByArtistAndName retrieves a specific album by artist name and album name
func GetAlbumByArtistAndName(artistName, albumName string) (*Album, error) {
	// Find album by artist name + album name
	query := `
		SELECT DISTINCT al.id
		FROM albums al
		INNER JOIN album_artists aa ON al.id = aa.album_id
		INNER JOIN artists a ON aa.artist_id = a.id
		WHERE a.name = ? AND al.name = ?
		LIMIT 1
	`

	var albumID int
	err := DB.QueryRow(query, artistName, albumName).Scan(&albumID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("album not found")
		}
		return nil, fmt.Errorf("failed to query album: %w", err)
	}

	return GetAlbumByID(albumID)
}

// GetAlbumsByArtistID retrieves all albums for a specific artist
func GetAlbumsByArtistID(artistID int) ([]AlbumSummary, error) {
	query := `
		SELECT DISTINCT al.id, al.name, al.year, al.genre, al.record_label, al.release_type, al.original_date, al.total_discs,
			   COUNT(DISTINCT s.id) as track_count,
			   ` + totalSongDurationSQL + ` as total_duration
		FROM albums al
		INNER JOIN album_artists aa ON al.id = aa.album_id
		LEFT JOIN songs s ON al.id = s.album_id
		WHERE aa.artist_id = ?
		GROUP BY al.id
		ORDER BY al.year, al.name
	`

	rows, err := DB.Query(query, artistID)
	if err != nil {
		return nil, fmt.Errorf("failed to query albums: %w", err)
	}
	defer rows.Close()

	var albums []AlbumSummary
	for rows.Next() {
		var album AlbumSummary
		var genre, recordLabel, releaseType, originalDate sql.NullString
		var totalDiscs sql.NullInt64

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre, &recordLabel, &releaseType, &originalDate, &totalDiscs,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}
		if recordLabel.Valid {
			album.RecordLabel = recordLabel.String
		}
		if releaseType.Valid {
			album.ReleaseType = releaseType.String
		}
		if originalDate.Valid {
			album.OriginalDate = originalDate.String
		}
		if totalDiscs.Valid {
			album.TotalDiscs = int(totalDiscs.Int64)
		}

		// Get artists
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

		// Get labels
		album.Labels, _ = GetLabelsByAlbumID(album.ID)

		albums = append(albums, album)
	}

	return albums, nil
}

// GetAlbumsByArtist retrieves all albums for a specific artist by name
func GetAlbumsByArtist(artistName string) ([]AlbumSummary, error) {
	query := `
		SELECT DISTINCT al.id, al.name, al.year, al.genre, al.record_label, al.release_type, al.original_date, al.total_discs,
			   COUNT(DISTINCT s.id) as track_count,
			   ` + totalSongDurationSQL + ` as total_duration
		FROM albums al
		INNER JOIN album_artists aa ON al.id = aa.album_id
		INNER JOIN artists a ON aa.artist_id = a.id
		LEFT JOIN songs s ON al.id = s.album_id
		WHERE a.name = ?
		GROUP BY al.id
		ORDER BY al.year, al.name
	`

	rows, err := DB.Query(query, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query albums: %w", err)
	}
	defer rows.Close()

	var albums []AlbumSummary
	for rows.Next() {
		var album AlbumSummary
		var genre, recordLabel, releaseType, originalDate sql.NullString
		var totalDiscs sql.NullInt64

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre, &recordLabel, &releaseType, &originalDate, &totalDiscs,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}
		if recordLabel.Valid {
			album.RecordLabel = recordLabel.String
		}
		if releaseType.Valid {
			album.ReleaseType = releaseType.String
		}
		if originalDate.Valid {
			album.OriginalDate = originalDate.String
		}
		if totalDiscs.Valid {
			album.TotalDiscs = int(totalDiscs.Int64)
		}

		// Get artists
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

		// Get labels
		album.Labels, _ = GetLabelsByAlbumID(album.ID)

		albums = append(albums, album)
	}

	return albums, nil
}

// GetAlbumsWhereArtistIsProducer returns albums where the artist is a producer but NOT the album artist
func GetAlbumsWhereArtistIsProducer(artistName string) ([]Album, error) {
	query := `
		SELECT DISTINCT al.id FROM albums al
		INNER JOIN songs s ON al.id = s.album_id
		INNER JOIN song_producers sp ON s.id = sp.song_id
		INNER JOIN artists a ON sp.artist_id = a.id
		WHERE a.name = ?
		AND al.id NOT IN (
			SELECT aa.album_id FROM album_artists aa
			INNER JOIN artists a2 ON aa.artist_id = a2.id
			WHERE a2.name = ?
		)
	`

	rows, err := DB.Query(query, artistName, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query albums where artist is producer: %w", err)
	}
	defer rows.Close()

	var albums []Album
	for rows.Next() {
		var albumID int
		if err := rows.Scan(&albumID); err != nil {
			continue
		}

		album, err := GetAlbumByID(albumID)
		if err != nil {
			continue
		}
		albums = append(albums, *album)
	}

	return albums, nil
}

// GetAlbumsWhereArtistIsEngineer returns albums where the artist is an engineer but NOT the album artist
func GetAlbumsWhereArtistIsEngineer(artistName string) ([]Album, error) {
	query := `
		SELECT DISTINCT al.id FROM albums al
		INNER JOIN songs s ON al.id = s.album_id
		INNER JOIN song_engineers se ON s.id = se.song_id
		INNER JOIN artists a ON se.artist_id = a.id
		WHERE a.name = ?
		AND al.id NOT IN (
			SELECT aa.album_id FROM album_artists aa
			INNER JOIN artists a2 ON aa.artist_id = a2.id
			WHERE a2.name = ?
		)
	`

	rows, err := DB.Query(query, artistName, artistName)
	if err != nil {
		return nil, fmt.Errorf("failed to query albums where artist is engineer: %w", err)
	}
	defer rows.Close()

	var albums []Album
	for rows.Next() {
		var albumID int
		if err := rows.Scan(&albumID); err != nil {
			continue
		}

		album, err := GetAlbumByID(albumID)
		if err != nil {
			continue
		}
		albums = append(albums, *album)
	}

	return albums, nil
}

// SearchAlbums searches for albums by name
func SearchAlbums(searchQuery string) ([]AlbumSummary, error) {
	query := `
		SELECT DISTINCT al.id, al.name, al.year, al.genre, al.record_label, al.release_type, al.original_date, al.total_discs,
			   COUNT(DISTINCT s.id) as track_count,
			   ` + totalSongDurationSQL + ` as total_duration
		FROM albums al
		LEFT JOIN songs s ON al.id = s.album_id
		WHERE al.name LIKE ?
		GROUP BY al.id
		ORDER BY al.year, al.name
	`

	searchPattern := "%" + strings.ToLower(searchQuery) + "%"
	rows, err := DB.Query(query, searchPattern)
	if err != nil {
		return nil, fmt.Errorf("failed to search albums: %w", err)
	}
	defer rows.Close()

	var albums []AlbumSummary
	for rows.Next() {
		var album AlbumSummary
		var genre, recordLabel, releaseType, originalDate sql.NullString
		var totalDiscs sql.NullInt64

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre, &recordLabel, &releaseType, &originalDate, &totalDiscs,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}
		if recordLabel.Valid {
			album.RecordLabel = recordLabel.String
		}
		if releaseType.Valid {
			album.ReleaseType = releaseType.String
		}
		if originalDate.Valid {
			album.OriginalDate = originalDate.String
		}
		if totalDiscs.Valid {
			album.TotalDiscs = int(totalDiscs.Int64)
		}

		// Get artists
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

		// Get labels
		album.Labels, _ = GetLabelsByAlbumID(album.ID)

		albums = append(albums, album)
	}

	return albums, nil
}
