package models

import (
	"context"
	"database/sql"
	"fmt"
)

// DbArtist represents an artist as stored in the database
type DbArtist struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	SortName  string `json:"sort_name"`
	CreatedAt string `json:"created_at"`
}

// Artist represents a music artist with metadata for API responses
type Artist struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	SortName   string `json:"sort_name,omitempty"`
	AlbumCount int    `json:"album_count,omitempty"`
	SongCount  int    `json:"song_count,omitempty"`
	Duration   *int   `json:"duration"` // Total seconds, nil when unknown or not loaded
}

// ArtistSummary represents artist metadata without detailed information
type ArtistSummary struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	SortName   string `json:"sort_name,omitempty"`
	AlbumCount int    `json:"album_count"`
	SongCount  int    `json:"song_count"`
}

// ArtistWithAlbums represents an artist with their albums
type ArtistWithAlbums struct {
	ID                int            `json:"id"`
	Name              string         `json:"name"`
	SortName          string         `json:"sort_name,omitempty"`
	AlbumCount        int            `json:"album_count"`
	PrimarySongCount  int            `json:"primary_song_count"`
	FeaturedSongCount int            `json:"featured_song_count,omitempty"`
	ProducerSongCount int            `json:"producer_song_count,omitempty"`
	EngineerSongCount int            `json:"engineer_song_count,omitempty"`
	Duration          *int           `json:"duration"`
	Albums            []AlbumSummary `json:"albums"`
}

// GetOrCreateArtist finds an existing artist or creates a new one
func GetOrCreateArtist(name, sortName string) (int, error) {
	return GetOrCreateArtistContext(context.Background(), name, sortName)
}

func GetOrCreateArtistContext(ctx context.Context, name, sortName string) (int, error) {
	if name == "" {
		return 0, fmt.Errorf("artist name cannot be empty")
	}

	// Try to find existing artist
	var id int
	err := DB.QueryRowContext(ctx, "SELECT id FROM artists WHERE name = ?", name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return 0, fmt.Errorf("failed to query artist: %w", err)
	}

	// Create new artist
	if sortName == "" {
		sortName = name
	}

	result, err := DB.ExecContext(ctx,
		"INSERT INTO artists (name, sort_name) VALUES (?, ?)",
		name, sortName,
	)
	if err != nil {
		return 0, fmt.Errorf("failed to insert artist: %w", err)
	}

	lastID, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("failed to get artist ID: %w", err)
	}

	return int(lastID), nil
}

// GetAllArtists retrieves all unique artists from the database
func GetAllArtists() ([]ArtistSummary, error) {
	query := `
		SELECT 
			a.id,
			a.name,
			a.sort_name,
			COUNT(DISTINCT aa.album_id) as album_count,
			COUNT(DISTINCT COALESCE(sa.song_id, sp.song_id, se.song_id)) as song_count
		FROM artists a
		LEFT JOIN album_artists aa ON a.id = aa.artist_id
		LEFT JOIN song_artists sa ON a.id = sa.artist_id
		LEFT JOIN song_producers sp ON a.id = sp.artist_id
		LEFT JOIN song_engineers se ON a.id = se.artist_id
		GROUP BY a.id, a.name, a.sort_name
		ORDER BY a.sort_name
	`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query artists: %w", err)
	}
	defer rows.Close()

	var artists []ArtistSummary
	for rows.Next() {
		var artist ArtistSummary
		var sortName sql.NullString

		err := rows.Scan(
			&artist.ID,
			&artist.Name,
			&sortName,
			&artist.AlbumCount,
			&artist.SongCount,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan artist row: %w", err)
		}

		if sortName.Valid {
			artist.SortName = sortName.String
		}

		artists = append(artists, artist)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating artist rows: %w", err)
	}

	return artists, nil
}

// GetArtistByID retrieves a specific artist with their albums by ID
func GetArtistByID(artistID int) (*ArtistWithAlbums, error) {
	query := `
		SELECT 
			a.id,
			a.name,
			a.sort_name,
			COUNT(DISTINCT aa.album_id) as album_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_artists 
			 WHERE artist_id = a.id AND is_primary = 1) as primary_song_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_artists 
			 WHERE artist_id = a.id AND is_primary = 0) as featured_song_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_producers 
			 WHERE artist_id = a.id) as producer_song_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_engineers 
			 WHERE artist_id = a.id) as engineer_song_count,
			(SELECT ` + totalSongDurationSQL + ` FROM songs s
			 WHERE EXISTS (SELECT 1 FROM song_artists sa WHERE sa.song_id = s.id AND sa.artist_id = a.id)) as total_duration
		FROM artists a
		LEFT JOIN album_artists aa ON a.id = aa.artist_id
		WHERE a.id = ?
		GROUP BY a.id, a.name, a.sort_name
	`

	var artist ArtistWithAlbums
	var sortName sql.NullString

	err := DB.QueryRow(query, artistID).Scan(
		&artist.ID,
		&artist.Name,
		&sortName,
		&artist.AlbumCount,
		&artist.PrimarySongCount,
		&artist.FeaturedSongCount,
		&artist.ProducerSongCount,
		&artist.EngineerSongCount,
		&artist.Duration,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("artist not found")
		}
		return nil, fmt.Errorf("failed to query artist: %w", err)
	}

	if sortName.Valid {
		artist.SortName = sortName.String
	}

	// Get artist's albums
	albums, err := GetAlbumsByArtistID(artistID)
	if err != nil {
		return nil, fmt.Errorf("failed to get artist albums: %w", err)
	}

	artist.Albums = albums

	return &artist, nil
}

// GetArtistByName retrieves a specific artist with their albums by name
func GetArtistByName(artistName string) (*ArtistWithAlbums, error) {
	query := `
		SELECT 
			a.id,
			a.name,
			a.sort_name,
			COUNT(DISTINCT aa.album_id) as album_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_artists 
			 WHERE artist_id = a.id AND is_primary = 1) as primary_song_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_artists 
			 WHERE artist_id = a.id AND is_primary = 0) as featured_song_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_producers 
			 WHERE artist_id = a.id) as producer_song_count,
			(SELECT COUNT(DISTINCT song_id) FROM song_engineers 
			 WHERE artist_id = a.id) as engineer_song_count,
			(SELECT ` + totalSongDurationSQL + ` FROM songs s
			 WHERE EXISTS (SELECT 1 FROM song_artists sa WHERE sa.song_id = s.id AND sa.artist_id = a.id)) as total_duration
		FROM artists a
		LEFT JOIN album_artists aa ON a.id = aa.artist_id
		WHERE a.name = ?
		GROUP BY a.id, a.name, a.sort_name
	`

	var artist ArtistWithAlbums
	var sortName sql.NullString

	err := DB.QueryRow(query, artistName).Scan(
		&artist.ID,
		&artist.Name,
		&sortName,
		&artist.AlbumCount,
		&artist.PrimarySongCount,
		&artist.FeaturedSongCount,
		&artist.ProducerSongCount,
		&artist.EngineerSongCount,
		&artist.Duration,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("artist not found")
		}
		return nil, fmt.Errorf("failed to query artist: %w", err)
	}

	if sortName.Valid {
		artist.SortName = sortName.String
	}

	// Get artist's albums
	albums, err := GetAlbumsByArtistID(artist.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get artist albums: %w", err)
	}

	artist.Albums = albums

	return &artist, nil
}

// SearchArtists searches for artists by name
func SearchArtists(searchQuery string) ([]ArtistSummary, error) {
	query := `
		SELECT 
			a.id,
			a.name,
			a.sort_name,
			COUNT(DISTINCT aa.album_id) as album_count,
			COUNT(DISTINCT COALESCE(sa.song_id, sp.song_id, se.song_id)) as song_count
		FROM artists a
		LEFT JOIN album_artists aa ON a.id = aa.artist_id
		LEFT JOIN song_artists sa ON a.id = sa.artist_id
		LEFT JOIN song_producers sp ON a.id = sp.artist_id
		LEFT JOIN song_engineers se ON a.id = se.artist_id
		WHERE a.name LIKE ?
		GROUP BY a.id, a.name, a.sort_name
		ORDER BY a.sort_name
	`

	searchPattern := "%" + searchQuery + "%"
	rows, err := DB.Query(query, searchPattern)
	if err != nil {
		return nil, fmt.Errorf("failed to search artists: %w", err)
	}
	defer rows.Close()

	var artists []ArtistSummary
	for rows.Next() {
		var artist ArtistSummary
		var sortName sql.NullString

		err := rows.Scan(
			&artist.ID,
			&artist.Name,
			&sortName,
			&artist.AlbumCount,
			&artist.SongCount,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan artist row: %w", err)
		}

		if sortName.Valid {
			artist.SortName = sortName.String
		}

		artists = append(artists, artist)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating artist rows: %w", err)
	}

	return artists, nil
}

// GetArtistsByGenre retrieves all artists for a specific genre
func GetArtistsByGenre(genre string) ([]ArtistSummary, error) {
	query := `
		SELECT 
			a.id,
			a.name,
			a.sort_name,
			COUNT(DISTINCT aa.album_id) as album_count,
			COUNT(DISTINCT COALESCE(sa.song_id, sp.song_id, se.song_id)) as song_count
		FROM artists a
		INNER JOIN album_artists aa ON a.id = aa.artist_id
		INNER JOIN albums al ON aa.album_id = al.id
		LEFT JOIN song_artists sa ON a.id = sa.artist_id
		LEFT JOIN song_producers sp ON a.id = sp.artist_id
		LEFT JOIN song_engineers se ON a.id = se.artist_id
		WHERE al.genre = ?
		GROUP BY a.id, a.name, a.sort_name
		ORDER BY a.sort_name
	`

	rows, err := DB.Query(query, genre)
	if err != nil {
		return nil, fmt.Errorf("failed to query artists by genre: %w", err)
	}
	defer rows.Close()

	var artists []ArtistSummary
	for rows.Next() {
		var artist ArtistSummary
		var sortName sql.NullString

		err := rows.Scan(
			&artist.ID,
			&artist.Name,
			&sortName,
			&artist.AlbumCount,
			&artist.SongCount,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan artist row: %w", err)
		}

		if sortName.Valid {
			artist.SortName = sortName.String
		}

		artists = append(artists, artist)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating artist rows: %w", err)
	}

	return artists, nil
}
