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
	ID         int      `json:"id"`
	Name       string   `json:"name"`
	Artists    []Artist `json:"artists"`
	Year       int      `json:"year"`
	Genre      string   `json:"genre"`
	TrackCount int      `json:"track_count"`
	Duration   int      `json:"duration"` // Total duration in seconds
	Songs      []Song   `json:"songs,omitempty"`
}

// AlbumSummary represents album metadata without the full song list
type AlbumSummary struct {
	ID         int      `json:"id"`
	Name       string   `json:"name"`
	Artists    []Artist `json:"artists"`
	Year       int      `json:"year"`
	Genre      string   `json:"genre"`
	TrackCount int      `json:"track_count"`
	Duration   int      `json:"duration"`
}

// GetOrCreateAlbum finds an existing album or creates a new one
// Album uniqueness is determined by name + artist combination (order-independent)
func GetOrCreateAlbum(name string, artistIDs []int, year int, genre string) (int, error) {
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
			SET year = CASE WHEN (year IS NULL OR year = 0) AND ? > 0 THEN ? ELSE year END,
				genre = CASE WHEN (genre IS NULL OR genre = '') AND ? != '' THEN ? ELSE genre END
			WHERE id = ?
		`, year, year, genre, genre, existingAlbumID)
		return existingAlbumID, nil
	}

	// Create new album
	result, err := DB.Exec(
		"INSERT INTO albums (name, year, genre) VALUES (?, ?, ?)",
		name, year, genre,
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
		SELECT al.id, al.name, al.year, al.genre,
			   COUNT(DISTINCT s.id) as track_count,
			   COALESCE(SUM(s.duration), 0) as total_duration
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
		var genre sql.NullString

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}

		// Get artists for this album
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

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
	var genre sql.NullString

	err := DB.QueryRow(`
		SELECT id, name, year, genre
		FROM albums
		WHERE id = ?
	`, albumID).Scan(&album.ID, &album.Name, &album.Year, &genre)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("album not found")
		}
		return nil, fmt.Errorf("failed to query album: %w", err)
	}

	if genre.Valid {
		album.Genre = genre.String
	}

	// Get artists
	album.Artists, _ = GetArtistsByAlbumID(albumID)

	// Get songs
	songsQuery := `
		SELECT s.id, s.path, s.title, s.album_id, s.track_number, 
			   s.duration, s.created_at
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
		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.CreatedAt)
		if err != nil {
			continue
		}

		// Set album info
		song.Album = album.Name
		song.Year = album.Year
		song.Genre = album.Genre

		// Get artists for song
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		songs = append(songs, song)
	}

	album.Songs = songs
	album.TrackCount = len(songs)

	// Calculate total duration
	totalDuration := 0
	for _, song := range songs {
		totalDuration += song.Duration
	}
	album.Duration = totalDuration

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
		SELECT DISTINCT al.id, al.name, al.year, al.genre,
			   COUNT(DISTINCT s.id) as track_count,
			   COALESCE(SUM(s.duration), 0) as total_duration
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
		var genre sql.NullString

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}

		// Get artists
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

		albums = append(albums, album)
	}

	return albums, nil
}

// GetAlbumsByArtist retrieves all albums for a specific artist by name
func GetAlbumsByArtist(artistName string) ([]AlbumSummary, error) {
	query := `
		SELECT DISTINCT al.id, al.name, al.year, al.genre,
			   COUNT(DISTINCT s.id) as track_count,
			   COALESCE(SUM(s.duration), 0) as total_duration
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
		var genre sql.NullString

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}

		// Get artists
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

		albums = append(albums, album)
	}

	return albums, nil
}

// SearchAlbums searches for albums by name
func SearchAlbums(searchQuery string) ([]AlbumSummary, error) {
	query := `
		SELECT DISTINCT al.id, al.name, al.year, al.genre,
			   COUNT(DISTINCT s.id) as track_count,
			   COALESCE(SUM(s.duration), 0) as total_duration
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
		var genre sql.NullString

		err := rows.Scan(&album.ID, &album.Name, &album.Year, &genre,
			&album.TrackCount, &album.Duration)
		if err != nil {
			continue
		}

		if genre.Valid {
			album.Genre = genre.String
		}

		// Get artists
		album.Artists, _ = GetArtistsByAlbumID(album.ID)

		albums = append(albums, album)
	}

	return albums, nil
}
