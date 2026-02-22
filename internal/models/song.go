package models

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// DbSong represents a song as stored in the database
type DbSong struct {
	ID           int    `json:"id"`
	Path         string `json:"path"`
	Title        string `json:"title"`
	AlbumID      int    `json:"album_id"`
	TrackNumber  int    `json:"track_number"`
	Duration     int    `json:"duration"` // in seconds
	DiscNumber   int
	TotalDiscs   int
	OriginalDate string
	RecordLabel  string
	ReleaseType  string
	CreatedAt    time.Time `json:"created_at"`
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
	Duration        int       `json:"duration"` // in seconds
	DiscNumber      int       `json:"disc_number,omitempty"`
	TotalDiscs      int       `json:"total_discs,omitempty"`
	OriginalDate    string    `json:"original_date,omitempty"`
	RecordLabel     string    `json:"record_label,omitempty"`
	ReleaseType     string    `json:"release_type,omitempty"`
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
			   s.duration, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.created_at,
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

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &song.CreatedAt,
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

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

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

// SearchSongs searches for songs by title, artist, or album
func SearchSongs(searchQuery string) ([]Song, error) {
	query := `
		SELECT DISTINCT s.id, s.path, s.title, s.album_id, s.track_number,
			   s.duration, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.created_at,
			   al.name, al.year, al.genre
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
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &song.CreatedAt,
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

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

		songs = append(songs, song)
	}

	return songs, nil
}

// GetFeaturedSongsByArtistName returns songs where the artist is featured (not primary)
func GetFeaturedSongsByArtistName(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT s.id, s.path, s.title, s.album_id, s.track_number,
			   s.duration, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.created_at,
			   al.name, al.year, al.genre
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
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &song.CreatedAt,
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

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

		songs = append(songs, song)
	}

	return songs, nil
}

// GetSongsWhereArtistIsProducer returns songs where the artist is a producer
func GetSongsWhereArtistIsProducer(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT s.id, s.path, s.title, s.album_id, s.track_number,
			   s.duration, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.created_at,
			   al.name, al.year, al.genre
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
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &song.CreatedAt,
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

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

		songs = append(songs, song)
	}

	return songs, nil
}

// GetSongsWhereArtistIsEngineer returns songs where the artist is an engineer
func GetSongsWhereArtistIsEngineer(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT s.id, s.path, s.title, s.album_id, s.track_number,
			   s.duration, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.created_at,
			   al.name, al.year, al.genre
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
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &song.CreatedAt,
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

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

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
	// First, delete existing relationships for this song
	_, err := DB.Exec("DELETE FROM song_producers WHERE song_id = ?", songID)
	if err != nil {
		return fmt.Errorf("failed to delete existing producers: %w", err)
	}

	// Insert new relationships
	for i, producerID := range producerIDs {
		_, err := DB.Exec(
			"INSERT INTO song_producers (song_id, artist_id, position) VALUES (?, ?, ?)",
			songID, producerID, i,
		)
		if err != nil {
			return fmt.Errorf("failed to insert producer %d: %w", producerID, err)
		}
	}

	return nil
}

// InsertSongEngineers inserts engineer relationships into the song_engineers junction table
func InsertSongEngineers(songID int, engineerIDs []int) error {
	// First, delete existing relationships for this song
	_, err := DB.Exec("DELETE FROM song_engineers WHERE song_id = ?", songID)
	if err != nil {
		return fmt.Errorf("failed to delete existing engineers: %w", err)
	}

	// Insert new relationships
	for i, engineerID := range engineerIDs {
		_, err := DB.Exec(
			"INSERT INTO song_engineers (song_id, artist_id, position) VALUES (?, ?, ?)",
			songID, engineerID, i,
		)
		if err != nil {
			return fmt.Errorf("failed to insert engineer %d: %w", engineerID, err)
		}
	}

	return nil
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
	// First, delete existing relationships for this song
	_, err := DB.Exec("DELETE FROM song_composers WHERE song_id = ?", songID)
	if err != nil {
		return fmt.Errorf("failed to delete existing composers: %w", err)
	}

	// Insert new relationships
	for i, composerID := range composerIDs {
		_, err := DB.Exec(
			"INSERT INTO song_composers (song_id, artist_id, position) VALUES (?, ?, ?)",
			songID, composerID, i,
		)
		if err != nil {
			return fmt.Errorf("failed to insert composer %d: %w", composerID, err)
		}
	}

	return nil
}

// GetSongsWhereArtistIsComposer returns songs where the artist is a composer
func GetSongsWhereArtistIsComposer(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT s.id, s.path, s.title, s.album_id, s.track_number,
			   s.duration, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.created_at,
			   al.name, al.year, al.genre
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
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &song.CreatedAt,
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

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, and composers for song
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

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

// InsertSongLyricists inserts lyricist relationships into the song_lyricists junction table
func InsertSongLyricists(songID int, lyricistIDs []int) error {
	// First, delete existing relationships for this song
	_, err := DB.Exec("DELETE FROM song_lyricists WHERE song_id = ?", songID)
	if err != nil {
		return fmt.Errorf("failed to delete existing lyricists: %w", err)
	}

	// Insert new relationships
	for i, lyricistID := range lyricistIDs {
		_, err := DB.Exec(
			"INSERT INTO song_lyricists (song_id, artist_id, position) VALUES (?, ?, ?)",
			songID, lyricistID, i,
		)
		if err != nil {
			return fmt.Errorf("failed to insert lyricist %d: %w", lyricistID, err)
		}
	}

	return nil
}

// GetSongsWhereArtistIsLyricist returns songs where the artist is a lyricist
func GetSongsWhereArtistIsLyricist(artistName string) ([]Song, error) {
	query := `
		SELECT DISTINCT s.id, s.path, s.title, s.album_id, s.track_number,
			   s.duration, s.disc_number, s.total_discs, s.original_date,
			   s.record_label, s.release_type, s.created_at,
			   al.name, al.year, al.genre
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
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &song.CreatedAt,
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

		// Get primary and featured artists
		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)

		// Get producers, engineers, composers, and lyricists for song
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)

		songs = append(songs, song)
	}

	return songs, nil
}
