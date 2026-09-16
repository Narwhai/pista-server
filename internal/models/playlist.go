package models

import (
	"database/sql"
	"fmt"
	"time"
)

type PlaylistSummary struct {
	ID             int       `json:"id"`
	Name           string    `json:"name"`
	ItemCount      int       `json:"item_count"`
	Duration       *int      `json:"duration"`
	CoverAlbumIDs  []int     `json:"cover_album_ids"`
	HasCustomCover bool      `json:"has_custom_cover"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type PlaylistItem struct {
	Position int  `json:"position"`
	Song     Song `json:"song"`
}

type Playlist struct {
	ID             int            `json:"id"`
	Name           string         `json:"name"`
	Items          []PlaylistItem `json:"items"`
	ItemCount      int            `json:"item_count"`
	Duration       *int           `json:"duration"`
	HasCustomCover bool           `json:"has_custom_cover"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

func GetPlaylists() ([]PlaylistSummary, error) {
	query := `
        SELECT p.id, p.name, p.created_at, p.updated_at,
               COUNT(pi.song_id) as item_count,
               ` + totalSongDurationSQL + ` as total_duration,
               pc.path
        FROM playlists p
        LEFT JOIN playlist_items pi ON p.id = pi.playlist_id
        LEFT JOIN songs s ON pi.song_id = s.id
        LEFT JOIN playlist_covers pc ON p.id = pc.playlist_id
        GROUP BY p.id
        ORDER BY p.updated_at DESC, p.name
    `

	rows, err := DB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query playlists: %w", err)
	}
	defer rows.Close()

	var playlists []PlaylistSummary
	for rows.Next() {
		var playlist PlaylistSummary
		var coverPath sql.NullString
		err := rows.Scan(&playlist.ID, &playlist.Name, &playlist.CreatedAt, &playlist.UpdatedAt, &playlist.ItemCount, &playlist.Duration, &coverPath)
		if err != nil {
			continue
		}
		playlist.HasCustomCover = coverPath.Valid && coverPath.String != ""
		playlist.CoverAlbumIDs, _ = getPlaylistCoverAlbumIDs(playlist.ID)
		playlists = append(playlists, playlist)
	}

	return playlists, nil
}

func SearchPlaylists(searchQuery string) ([]PlaylistSummary, error) {
	query := `
        SELECT DISTINCT p.id, p.name, p.created_at, p.updated_at,
               (SELECT COUNT(*) FROM playlist_items pi2 WHERE pi2.playlist_id = p.id) as item_count,
               (SELECT ` + totalSongDurationSQL + ` FROM playlist_items pi2 JOIN songs s ON pi2.song_id = s.id WHERE pi2.playlist_id = p.id) as total_duration,
               pc.path
        FROM playlists p
        LEFT JOIN playlist_items pi ON p.id = pi.playlist_id
        LEFT JOIN songs s ON pi.song_id = s.id
        LEFT JOIN song_artists sa ON s.id = sa.song_id
        LEFT JOIN artists a ON sa.artist_id = a.id
        LEFT JOIN albums al ON s.album_id = al.id
        LEFT JOIN playlist_covers pc ON p.id = pc.playlist_id
        WHERE p.name LIKE ? OR s.title LIKE ? OR a.name LIKE ? OR al.name LIKE ?
        ORDER BY p.updated_at DESC, p.name
    `

	searchPattern := "%" + searchQuery + "%"
	rows, err := DB.Query(query, searchPattern, searchPattern, searchPattern, searchPattern)
	if err != nil {
		return nil, fmt.Errorf("failed to search playlists: %w", err)
	}
	defer rows.Close()

	var playlists []PlaylistSummary
	for rows.Next() {
		var playlist PlaylistSummary
		var coverPath sql.NullString
		err := rows.Scan(&playlist.ID, &playlist.Name, &playlist.CreatedAt, &playlist.UpdatedAt, &playlist.ItemCount, &playlist.Duration, &coverPath)
		if err != nil {
			continue
		}
		playlist.HasCustomCover = coverPath.Valid && coverPath.String != ""
		playlist.CoverAlbumIDs, _ = getPlaylistCoverAlbumIDs(playlist.ID)
		playlists = append(playlists, playlist)
	}

	return playlists, nil
}

func GetPlaylistByID(id int) (*Playlist, error) {
	var playlist Playlist
	var coverPath sql.NullString
	err := DB.QueryRow(`
        SELECT p.id, p.name, p.created_at, p.updated_at,
               COUNT(pi.song_id) as item_count,
               `+totalSongDurationSQL+` as total_duration,
               pc.path
        FROM playlists p
        LEFT JOIN playlist_items pi ON p.id = pi.playlist_id
        LEFT JOIN songs s ON pi.song_id = s.id
        LEFT JOIN playlist_covers pc ON p.id = pc.playlist_id
        WHERE p.id = ?
        GROUP BY p.id
    `, id).Scan(&playlist.ID, &playlist.Name, &playlist.CreatedAt, &playlist.UpdatedAt, &playlist.ItemCount, &playlist.Duration, &coverPath)
	if err != nil {
		return nil, err
	}

	items, err := getPlaylistItems(id)
	if err != nil {
		return nil, err
	}
	playlist.HasCustomCover = coverPath.Valid && coverPath.String != ""
	playlist.Items = items
	return &playlist, nil
}

func SavePlaylistCover(playlistID int, path string) error {
	_, err := DB.Exec(`
		INSERT INTO playlist_covers (playlist_id, path)
		VALUES (?, ?)
		ON CONFLICT(playlist_id) DO UPDATE SET path = excluded.path
	`, playlistID, path)
	return err
}

func GetPlaylistCoverPath(playlistID int) (string, error) {
	var path string
	err := DB.QueryRow(`
		SELECT path
		FROM playlist_covers
		WHERE playlist_id = ?
	`, playlistID).Scan(&path)
	return path, err
}

func CreatePlaylist(name string) (*Playlist, error) {
	result, err := DB.Exec("INSERT INTO playlists (name) VALUES (?)", name)
	if err != nil {
		return nil, fmt.Errorf("failed to create playlist: %w", err)
	}
	playlistID, _ := result.LastInsertId()
	return GetPlaylistByID(int(playlistID))
}

func RenamePlaylist(id int, name string) (*Playlist, error) {
	_, err := DB.Exec("UPDATE playlists SET name = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?", name, id)
	if err != nil {
		return nil, fmt.Errorf("failed to rename playlist: %w", err)
	}
	return GetPlaylistByID(id)
}

func DeletePlaylist(id int) error {
	_, err := DB.Exec("DELETE FROM playlists WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("failed to delete playlist: %w", err)
	}
	return nil
}

func AddSongsToPlaylist(playlistID int, songIDs []int) error {
	if len(songIDs) == 0 {
		return nil
	}

	if err := savePlaylistUndoSnapshot(playlistID); err != nil {
		return err
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var maxPosition int
	_ = tx.QueryRow("SELECT COALESCE(MAX(position), 0) FROM playlist_items WHERE playlist_id = ?", playlistID).Scan(&maxPosition)

	position := maxPosition + 1
	for _, songID := range songIDs {
		result, err := tx.Exec(`
            INSERT OR IGNORE INTO playlist_items (playlist_id, song_id, position)
            VALUES (?, ?, ?)
        `, playlistID, songID, position)
		if err != nil {
			return fmt.Errorf("failed to add song to playlist: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected > 0 {
			position++
		}
	}

	if err := normalizePlaylistPositionsTx(tx, playlistID); err != nil {
		return err
	}

	if err := updatePlaylistTimestampTx(tx, playlistID); err != nil {
		return err
	}

	return tx.Commit()
}

func RemoveSongFromPlaylist(playlistID int, songID int) error {
	if err := savePlaylistUndoSnapshot(playlistID); err != nil {
		return err
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.Exec("DELETE FROM playlist_items WHERE playlist_id = ? AND song_id = ?", playlistID, songID)
	if err != nil {
		return fmt.Errorf("failed to remove song from playlist: %w", err)
	}

	if err := normalizePlaylistPositionsTx(tx, playlistID); err != nil {
		return err
	}

	if err := updatePlaylistTimestampTx(tx, playlistID); err != nil {
		return err
	}

	return tx.Commit()
}

func ReorderPlaylist(playlistID int, songIDs []int) error {
	if err := savePlaylistUndoSnapshot(playlistID); err != nil {
		return err
	}

	if len(songIDs) == 0 {
		return nil
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var count int
	_ = tx.QueryRow("SELECT COUNT(*) FROM playlist_items WHERE playlist_id = ?", playlistID).Scan(&count)
	if count != len(songIDs) {
		return fmt.Errorf("song list does not match playlist item count")
	}

	_, err = tx.Exec(`
		UPDATE playlist_items
		SET position = position + 100000
		WHERE playlist_id = ?
	`, playlistID)
	if err != nil {
		return fmt.Errorf("failed to stage playlist reorder: %w", err)
	}

	for index, songID := range songIDs {
		result, err := tx.Exec(`
            UPDATE playlist_items
            SET position = ?
            WHERE playlist_id = ? AND song_id = ?
        `, index+1, playlistID, songID)
		if err != nil {
			return fmt.Errorf("failed to reorder playlist: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return fmt.Errorf("song id %d not found in playlist", songID)
		}
	}

	if err := updatePlaylistTimestampTx(tx, playlistID); err != nil {
		return err
	}

	return tx.Commit()
}

func UndoPlaylist(playlistID int) error {
	songIDs, ok := popPlaylistUndoSnapshot(playlistID)
	if !ok {
		return fmt.Errorf("no undo history for playlist")
	}

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.Exec("DELETE FROM playlist_items WHERE playlist_id = ?", playlistID)
	if err != nil {
		return fmt.Errorf("failed to reset playlist: %w", err)
	}

	for index, songID := range songIDs {
		_, err = tx.Exec(`
            INSERT INTO playlist_items (playlist_id, song_id, position)
            VALUES (?, ?, ?)
        `, playlistID, songID, index+1)
		if err != nil {
			return fmt.Errorf("failed to restore playlist: %w", err)
		}
	}

	if err := updatePlaylistTimestampTx(tx, playlistID); err != nil {
		return err
	}

	return tx.Commit()
}

func getPlaylistItems(playlistID int) ([]PlaylistItem, error) {
	query := `
        SELECT s.id, s.path, s.title, s.album_id, s.track_number,
               CASE WHEN s.duration > 0 THEN s.duration END, s.disc_number, s.total_discs, s.original_date,
               s.record_label, s.release_type, s.release_country,
               s.bpm, s.bpm_source,
               s.created_at,
               al.name, al.year, al.genre,
               pi.position
        FROM playlist_items pi
        INNER JOIN songs s ON pi.song_id = s.id
        INNER JOIN albums al ON s.album_id = al.id
        WHERE pi.playlist_id = ?
        ORDER BY pi.position
    `

	rows, err := DB.Query(query, playlistID)
	if err != nil {
		return nil, fmt.Errorf("failed to query playlist items: %w", err)
	}
	defer rows.Close()

	var items []PlaylistItem
	for rows.Next() {
		var song Song
		var genre sql.NullString
		var originalDate sql.NullString
		var recordLabel sql.NullString
		var releaseType sql.NullString
		var releaseCountry sql.NullString
		var bpm sql.NullFloat64
		var bpmSource sql.NullString
		var position int

		err := rows.Scan(&song.ID, &song.Path, &song.Title, &song.AlbumID,
			&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
			&originalDate, &recordLabel, &releaseType, &releaseCountry,
			&bpm, &bpmSource,
			&song.CreatedAt,
			&song.Album, &song.Year, &genre, &position)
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

		song.PrimaryArtists, _ = GetArtistsBySongID(song.ID, true)
		song.FeaturedArtists, _ = GetArtistsBySongID(song.ID, false)
		song.Producers, _ = GetProducersBySongID(song.ID)
		song.Engineers, _ = GetEngineersBySongID(song.ID)
		song.Composers, _ = GetComposersBySongID(song.ID)
		song.Lyricists, _ = GetLyricistsBySongID(song.ID)
		song.Languages, _ = GetLanguagesBySongID(song.ID)

		items = append(items, PlaylistItem{
			Position: position,
			Song:     song,
		})
	}

	return items, nil
}

func getPlaylistCoverAlbumIDs(playlistID int) ([]int, error) {
	rows, err := DB.Query(`
		SELECT s.album_id
		FROM playlist_items pi
		INNER JOIN songs s ON pi.song_id = s.id
		WHERE pi.playlist_id = ?
		ORDER BY pi.position
		LIMIT 4
	`, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var albumIDs []int
	for rows.Next() {
		var albumID int
		if err := rows.Scan(&albumID); err != nil {
			continue
		}
		albumIDs = append(albumIDs, albumID)
	}

	return albumIDs, nil
}

func getPlaylistSongIDs(playlistID int) ([]int, error) {
	rows, err := DB.Query(`
        SELECT song_id
        FROM playlist_items
        WHERE playlist_id = ?
        ORDER BY position
    `, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var songIDs []int
	for rows.Next() {
		var songID int
		if err := rows.Scan(&songID); err != nil {
			continue
		}
		songIDs = append(songIDs, songID)
	}

	return songIDs, nil
}

func savePlaylistUndoSnapshot(playlistID int) error {
	songIDs, err := getPlaylistSongIDs(playlistID)
	if err != nil {
		return err
	}

	storePlaylistUndoSnapshot(playlistID, songIDs)
	return nil
}

func updatePlaylistTimestampTx(tx *sql.Tx, playlistID int) error {
	_, err := tx.Exec("UPDATE playlists SET updated_at = CURRENT_TIMESTAMP WHERE id = ?", playlistID)
	return err
}

func normalizePlaylistPositionsTx(tx *sql.Tx, playlistID int) error {
	rows, err := tx.Query(`
        SELECT song_id
        FROM playlist_items
        WHERE playlist_id = ?
        ORDER BY position
    `, playlistID)
	if err != nil {
		return err
	}
	defer rows.Close()

	var songIDs []int
	for rows.Next() {
		var songID int
		if err := rows.Scan(&songID); err != nil {
			continue
		}
		songIDs = append(songIDs, songID)
	}

	for index, songID := range songIDs {
		_, err := tx.Exec(`
            UPDATE playlist_items
            SET position = ?
            WHERE playlist_id = ? AND song_id = ?
        `, index+1, playlistID, songID)
		if err != nil {
			return err
		}
	}

	return nil
}
