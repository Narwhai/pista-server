package models

import (
	"database/sql"
	"fmt"
	"strings"
)

// Label represents a record label
type Label struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at,omitempty"`
}

// LabelSummary represents a label with album count
type LabelSummary struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	AlbumCount int    `json:"album_count"`
}

// GetOrCreateLabel finds an existing label or creates a new one
func GetOrCreateLabel(name string) (int, error) {
	if name == "" {
		return 0, fmt.Errorf("label name cannot be empty")
	}

	name = strings.TrimSpace(name)

	// Try to find existing label
	var id int
	err := DB.QueryRow("SELECT id FROM labels WHERE name = ?", name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return 0, fmt.Errorf("failed to query label: %w", err)
	}

	// Create new label
	result, err := DB.Exec("INSERT INTO labels (name) VALUES (?)", name)
	if err != nil {
		return 0, fmt.Errorf("failed to insert label: %w", err)
	}

	lastID, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("failed to get label ID: %w", err)
	}

	return int(lastID), nil
}

// GetLabelsByAlbumID gets all labels for an album
func GetLabelsByAlbumID(albumID int) ([]Label, error) {
	query := `
		SELECT l.id, l.name
		FROM labels l
		INNER JOIN album_labels al ON l.id = al.label_id
		WHERE al.album_id = ?
		ORDER BY al.position
	`

	rows, err := DB.Query(query, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var labels []Label
	for rows.Next() {
		var label Label
		err := rows.Scan(&label.ID, &label.Name)
		if err != nil {
			continue
		}
		labels = append(labels, label)
	}

	return labels, nil
}

// InsertAlbumLabels inserts label relationships for an album
func InsertAlbumLabels(albumID int, labelIDs []int) error {
	// First, delete existing relationships for this album
	_, err := DB.Exec("DELETE FROM album_labels WHERE album_id = ?", albumID)
	if err != nil {
		return fmt.Errorf("failed to delete existing album labels: %w", err)
	}

	// Insert new relationships
	for i, labelID := range labelIDs {
		_, err := DB.Exec(
			"INSERT INTO album_labels (album_id, label_id, position) VALUES (?, ?, ?)",
			albumID, labelID, i,
		)
		if err != nil {
			return fmt.Errorf("failed to insert album_label: %w", err)
		}
	}

	return nil
}

// ParseLabelString parses a semicolon-delimited label string into individual label names
func ParseLabelString(labelString string) []string {
	if labelString == "" {
		return []string{}
	}

	parts := strings.Split(labelString, ";")
	var labels []string
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			labels = append(labels, trimmed)
		}
	}
	return labels
}

// GetOrCreateLabelsFromString parses a label string and creates/retrieves label IDs
func GetOrCreateLabelsFromString(labelString string) ([]int, error) {
	labelNames := ParseLabelString(labelString)
	var labelIDs []int

	for _, name := range labelNames {
		id, err := GetOrCreateLabel(name)
		if err != nil {
			return nil, err
		}
		labelIDs = append(labelIDs, id)
	}

	return labelIDs, nil
}

// GetAllLabels retrieves all labels with their album counts
func GetAllLabels() ([]LabelSummary, error) {
	query := `
		SELECT l.id, l.name, COUNT(DISTINCT al.album_id) as album_count
		FROM labels l
		LEFT JOIN album_labels al ON l.id = al.label_id
		GROUP BY l.id, l.name
		HAVING album_count > 0
		ORDER BY l.name
	`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to query labels: %w", err)
	}
	defer rows.Close()

	var labels []LabelSummary
	for rows.Next() {
		var label LabelSummary
		err := rows.Scan(&label.ID, &label.Name, &label.AlbumCount)
		if err != nil {
			continue
		}
		labels = append(labels, label)
	}

	return labels, nil
}

// GetAlbumsByLabelID retrieves all albums for a specific label by ID
func GetAlbumsByLabelID(labelID int) ([]AlbumSummary, error) {
	query := `
		SELECT DISTINCT al.id, al.name, al.year, al.genre, al.record_label, al.release_type, al.original_date, al.total_discs,
			   COUNT(DISTINCT s.id) as track_count,
			   COALESCE(SUM(s.duration), 0) as total_duration
		FROM albums al
		INNER JOIN album_labels abl ON al.id = abl.album_id
		LEFT JOIN songs s ON al.id = s.album_id
		WHERE abl.label_id = ?
		GROUP BY al.id
		ORDER BY al.year, al.name
	`

	rows, err := DB.Query(query, labelID)
	if err != nil {
		return nil, fmt.Errorf("failed to query albums by label: %w", err)
	}
	defer rows.Close()

	return scanAlbumSummaries(rows)
}

// GetAlbumsByLabelName retrieves all albums for a specific label by name
func GetAlbumsByLabelName(labelName string) ([]AlbumSummary, error) {
	query := `
		SELECT DISTINCT al.id, al.name, al.year, al.genre, al.record_label, al.release_type, al.original_date, al.total_discs,
			   COUNT(DISTINCT s.id) as track_count,
			   COALESCE(SUM(s.duration), 0) as total_duration
		FROM albums al
		INNER JOIN album_labels abl ON al.id = abl.album_id
		INNER JOIN labels l ON abl.label_id = l.id
		LEFT JOIN songs s ON al.id = s.album_id
		WHERE l.name = ?
		GROUP BY al.id
		ORDER BY al.year, al.name
	`

	rows, err := DB.Query(query, labelName)
	if err != nil {
		return nil, fmt.Errorf("failed to query albums by label name: %w", err)
	}
	defer rows.Close()

	return scanAlbumSummaries(rows)
}

// scanAlbumSummaries is a helper to scan album summary rows
func scanAlbumSummaries(rows *sql.Rows) ([]AlbumSummary, error) {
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
