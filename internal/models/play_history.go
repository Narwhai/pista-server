package models

import (
	"database/sql"
	"fmt"
	"time"
)

// PlayHistoryEntry represents a single play event with full song details.
// ScrobbleStatus is the Last.fm scrobble state for this play
// ("pending"/"scrobbled"/"failed"), or nil when no scrobble was queued.
type PlayHistoryEntry struct {
	ID             int       `json:"id"`
	PlayedAt       time.Time `json:"played_at"`
	PlayDuration   *int      `json:"play_duration,omitempty"`
	ScrobbleStatus *string   `json:"scrobble_status,omitempty"`
	Song           Song      `json:"song"`
}

// RecentAlbum pairs an AlbumSummary with the timestamp of its most recent play.
type RecentAlbum struct {
	LastPlayed time.Time    `json:"last_played"`
	Album      AlbumSummary `json:"album"`
}

// RecordPlay inserts a play history event and atomically increments the song's
// play_count counter. Both writes happen in a single transaction.
// playedAt is the playback start time reported by the client; it is stored
// verbatim so it can be joined against scrobble_queue entries.
func RecordPlay(songID int, playedAt time.Time) error {
	tx, err := DB.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err = tx.Exec(
		"INSERT INTO play_history (song_id, played_at) VALUES (?, ?)",
		songID, playedAt.UTC().Format("2006-01-02 15:04:05"),
	); err != nil {
		return fmt.Errorf("failed to insert play history: %w", err)
	}

	if _, err = tx.Exec(
		"UPDATE songs SET play_count = play_count + 1 WHERE id = ?", songID,
	); err != nil {
		return fmt.Errorf("failed to increment play_count: %w", err)
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit play record: %w", err)
	}
	return nil
}

// scanPlayHistoryRow scans a row that begins with the play history columns
// (ph.id, ph.played_at, ph.play_duration, scrobble status) followed by the
// standard songSelectColumns.
func scanPlayHistoryRow(rows interface{ Scan(...any) error }) (PlayHistoryEntry, error) {
	var entry PlayHistoryEntry
	var playedAt time.Time
	var playDuration sql.NullInt64
	var scrobbleStatus sql.NullString

	// Song fields
	var song Song
	var genre sql.NullString
	var originalDate sql.NullString
	var recordLabel sql.NullString
	var releaseType sql.NullString
	var releaseCountry sql.NullString
	var bpm sql.NullFloat64
	var bpmSource sql.NullString

	err := rows.Scan(
		&entry.ID, &playedAt, &playDuration, &scrobbleStatus,
		// songSelectColumns:
		&song.ID, &song.Path, &song.Title, &song.AlbumID,
		&song.TrackNumber, &song.Duration, &song.DiscNumber, &song.TotalDiscs,
		&originalDate, &recordLabel, &releaseType, &releaseCountry,
		&bpm, &bpmSource, &song.PlayCount,
		&song.CreatedAt,
		&song.Album, &song.Year, &genre,
	)
	if err != nil {
		return entry, err
	}

	entry.PlayedAt = playedAt
	if playDuration.Valid {
		v := int(playDuration.Int64)
		entry.PlayDuration = &v
	}
	if scrobbleStatus.Valid {
		entry.ScrobbleStatus = &scrobbleStatus.String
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

	entry.Song = song
	return entry, nil
}

// GetRecentSongs returns the most recently played songs (up to limit).
func GetRecentSongs(limit int) ([]PlayHistoryEntry, error) {
	query := `
		SELECT ph.id, ph.played_at, ph.play_duration, sq.status,
		       ` + songSelectColumns + `
		FROM play_history ph
		INNER JOIN songs s ON ph.song_id = s.id
		INNER JOIN albums al ON s.album_id = al.id
		LEFT JOIN scrobble_queue sq
		       ON sq.song_id = ph.song_id
		      AND sq.played_at = CAST(strftime('%s', ph.played_at) AS INTEGER)
		ORDER BY ph.played_at DESC
		LIMIT ?
	`

	rows, err := DB.Query(query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query recent songs: %w", err)
	}
	defer rows.Close()

	var entries []PlayHistoryEntry
	for rows.Next() {
		entry, err := scanPlayHistoryRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&entry.Song)
		entries = append(entries, entry)
	}

	if entries == nil {
		entries = []PlayHistoryEntry{}
	}
	return entries, nil
}

// GetRecentAlbums returns the most recently played albums (deduplicated, up to limit).
// Albums are derived from the play history by grouping on the song's album.
func GetRecentAlbums(limit int) ([]RecentAlbum, error) {
	query := `
		SELECT al.id, al.name, al.year,
		       al.genre, al.record_label, al.release_type, al.original_date, al.total_discs,
		       COUNT(DISTINCT s.id)        AS track_count,
		       ` + totalSongDurationSQL + ` AS total_duration,
		       recent.last_played
		FROM albums al
		INNER JOIN (
			SELECT ps.album_id, MAX(ph.played_at) AS last_played
			FROM play_history ph
			INNER JOIN songs ps ON ph.song_id = ps.id
			GROUP BY ps.album_id
		) recent ON recent.album_id = al.id
		LEFT  JOIN songs   s  ON al.id        = s.album_id
		GROUP BY al.id
		ORDER BY last_played DESC
		LIMIT ?
	`

	rows, err := DB.Query(query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query recent albums: %w", err)
	}
	defer rows.Close()

	var results []RecentAlbum
	for rows.Next() {
		var album AlbumSummary
		var lastPlayedStr string
		var genre, recordLabel, releaseType, originalDate sql.NullString
		var totalDiscs sql.NullInt64

		err := rows.Scan(
			&album.ID, &album.Name, &album.Year,
			&genre, &recordLabel, &releaseType, &originalDate, &totalDiscs,
			&album.TrackCount, &album.Duration,
			&lastPlayedStr,
		)
		if err != nil {
			continue
		}

		// MAX() returns a plain TEXT value — the go-sqlite3 driver only
		// auto-converts direct DATETIME column reads, not aggregate results.
		// Try the two formats SQLite uses: "YYYY-MM-DD HH:MM:SS" (CURRENT_TIMESTAMP)
		// and RFC3339 (explicit inserts with a timestamp string).
		var lastPlayed time.Time
		for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} {
			if t, err := time.Parse(layout, lastPlayedStr); err == nil {
				lastPlayed = t.UTC()
				break
			}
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

		album.Artists, _ = GetArtistsByAlbumID(album.ID)
		album.Labels, _ = GetLabelsByAlbumID(album.ID)

		results = append(results, RecentAlbum{
			LastPlayed: lastPlayed,
			Album:      album,
		})
	}

	if results == nil {
		results = []RecentAlbum{}
	}
	return results, nil
}

// GetPlayHistory returns a paginated list of all play history entries, newest first.
func GetPlayHistory(limit, offset int) ([]PlayHistoryEntry, error) {
	query := `
		SELECT ph.id, ph.played_at, ph.play_duration, sq.status,
		       ` + songSelectColumns + `
		FROM play_history ph
		INNER JOIN songs s ON ph.song_id = s.id
		INNER JOIN albums al ON s.album_id = al.id
		LEFT JOIN scrobble_queue sq
		       ON sq.song_id = ph.song_id
		      AND sq.played_at = CAST(strftime('%s', ph.played_at) AS INTEGER)
		ORDER BY ph.played_at DESC
		LIMIT ? OFFSET ?
	`

	rows, err := DB.Query(query, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to query play history: %w", err)
	}
	defer rows.Close()

	var entries []PlayHistoryEntry
	for rows.Next() {
		entry, err := scanPlayHistoryRow(rows)
		if err != nil {
			continue
		}
		populateSongRelations(&entry.Song)
		entries = append(entries, entry)
	}

	if entries == nil {
		entries = []PlayHistoryEntry{}
	}
	return entries, nil
}
