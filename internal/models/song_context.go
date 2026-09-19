package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// GetSongByIDContext retrieves one song and all of its relations through the
// supplied store. It returns nil without error when the song does not exist.
func GetSongByIDContext(ctx context.Context, db *sql.DB, id int) (*Song, error) {
	if ctx == nil {
		return nil, errors.New("song query context is required")
	}
	if db == nil {
		return nil, errors.New("song query database is required")
	}
	query := `
		SELECT ` + songSelectColumns + `
		FROM songs s
		INNER JOIN albums al ON s.album_id = al.id
		WHERE s.id = ?
	`
	song, err := scanSongRow(db.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if song.PrimaryArtists, err = getSongArtistsContext(ctx, db, song.ID, true); err != nil {
		return nil, fmt.Errorf("load primary artists for song %d: %w", song.ID, err)
	}
	if song.FeaturedArtists, err = getSongArtistsContext(ctx, db, song.ID, false); err != nil {
		return nil, fmt.Errorf("load featured artists for song %d: %w", song.ID, err)
	}
	for _, relation := range []struct {
		table       string
		destination *[]Artist
		label       string
	}{
		{table: "song_producers", destination: &song.Producers, label: "producers"},
		{table: "song_engineers", destination: &song.Engineers, label: "engineers"},
		{table: "song_composers", destination: &song.Composers, label: "composers"},
		{table: "song_lyricists", destination: &song.Lyricists, label: "lyricists"},
	} {
		artists, relationErr := getSongCreditArtistsContext(ctx, db, song.ID, relation.table)
		if relationErr != nil {
			return nil, fmt.Errorf("load %s for song %d: %w", relation.label, song.ID, relationErr)
		}
		*relation.destination = artists
	}
	if song.Languages, err = getSongLanguagesContext(ctx, db, song.ID); err != nil {
		return nil, fmt.Errorf("load languages for song %d: %w", song.ID, err)
	}
	return &song, nil
}

// GetArtistsByAlbumIDContext returns album artists in stored position order.
func GetArtistsByAlbumIDContext(ctx context.Context, db *sql.DB, albumID int) ([]Artist, error) {
	if ctx == nil {
		return nil, errors.New("album artist context is required")
	}
	if db == nil {
		return nil, errors.New("album artist database is required")
	}
	rows, err := db.QueryContext(ctx, `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN album_artists aa ON a.id = aa.artist_id
		WHERE aa.album_id = ?
		ORDER BY aa.position
	`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanArtists(rows)
}

func getSongArtistsContext(ctx context.Context, db *sql.DB, songID int, primary bool) ([]Artist, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT a.id, a.name, a.sort_name
		FROM artists a
		INNER JOIN song_artists sa ON a.id = sa.artist_id
		WHERE sa.song_id = ? AND sa.is_primary = ?
		ORDER BY sa.position
	`, songID, primary)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanArtists(rows)
}

func getSongCreditArtistsContext(ctx context.Context, db *sql.DB, songID int, relationTable string) ([]Artist, error) {
	var query string
	switch relationTable {
	case "song_producers":
		query = `SELECT a.id, a.name, a.sort_name FROM artists a INNER JOIN song_producers r ON a.id = r.artist_id WHERE r.song_id = ? ORDER BY r.position`
	case "song_engineers":
		query = `SELECT a.id, a.name, a.sort_name FROM artists a INNER JOIN song_engineers r ON a.id = r.artist_id WHERE r.song_id = ? ORDER BY r.position`
	case "song_composers":
		query = `SELECT a.id, a.name, a.sort_name FROM artists a INNER JOIN song_composers r ON a.id = r.artist_id WHERE r.song_id = ? ORDER BY r.position`
	case "song_lyricists":
		query = `SELECT a.id, a.name, a.sort_name FROM artists a INNER JOIN song_lyricists r ON a.id = r.artist_id WHERE r.song_id = ? ORDER BY r.position`
	default:
		return nil, fmt.Errorf("unsupported song credit relation %q", relationTable)
	}
	rows, err := db.QueryContext(ctx, query, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanArtists(rows)
}

func scanArtists(rows *sql.Rows) ([]Artist, error) {
	artists := make([]Artist, 0)
	for rows.Next() {
		var artist Artist
		if err := rows.Scan(&artist.ID, &artist.Name, &artist.SortName); err != nil {
			return nil, err
		}
		artists = append(artists, artist)
	}
	return artists, rows.Err()
}

func getSongLanguagesContext(ctx context.Context, db *sql.DB, songID int) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT language
		FROM song_languages
		WHERE song_id = ?
		ORDER BY position
	`, songID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	languages := make([]string, 0)
	for rows.Next() {
		var language string
		if err := rows.Scan(&language); err != nil {
			return nil, err
		}
		languages = append(languages, language)
	}
	return languages, rows.Err()
}
