package analyzer

import (
	"database/sql"
	"fmt"
)

// SongBPMInfo represents minimal BPM data for a song.
// For full song data, use the existing models.Song type which will gain
// BPM and BPMSource fields when the model is updated.
type SongBPMInfo struct {
	ID        int      `json:"id"`
	Title     string   `json:"title"`
	Path      string   `json:"path"`
	BPM       *float64 `json:"bpm,omitempty"`
	BPMSource *string  `json:"bpm_source,omitempty"`
}

// GetSongsByBPMRange returns songs with BPM in the given range [minBPM, maxBPM].
// This is a standalone query that doesn't depend on the Song model changes.
// Once models.Song gains BPM fields, this can be replaced with a filter
// on the standard GetAllSongs query.
func GetSongsByBPMRange(db *sql.DB, minBPM, maxBPM float64) ([]SongBPMInfo, error) {
	if minBPM <= 0 {
		minBPM = 1
	}
	if maxBPM <= 0 || maxBPM > 999 {
		maxBPM = 999
	}
	if minBPM > maxBPM {
		minBPM, maxBPM = maxBPM, minBPM
	}

	query := `
		SELECT s.id, s.title, s.path, s.bpm, s.bpm_source
		FROM songs s
		WHERE s.bpm BETWEEN ? AND ?
		ORDER BY s.bpm ASC, s.title ASC
	`

	rows, err := db.Query(query, minBPM, maxBPM)
	if err != nil {
		return nil, fmt.Errorf("BPM range query failed: %w", err)
	}
	defer rows.Close()

	var results []SongBPMInfo
	for rows.Next() {
		var s SongBPMInfo
		var bpm sql.NullFloat64
		var source sql.NullString
		if err := rows.Scan(&s.ID, &s.Title, &s.Path, &bpm, &source); err != nil {
			continue
		}
		if bpm.Valid {
			s.BPM = &bpm.Float64
		}
		if source.Valid {
			s.BPMSource = &source.String
		}
		results = append(results, s)
	}

	if results == nil {
		results = []SongBPMInfo{}
	}

	return results, nil
}

// GetBPMDistribution returns a map of BPM ranges to song counts.
// Useful for frontend histogram/overview.
// Buckets: 0-59, 60-79, 80-99, 100-119, 120-139, 140-159, 160-179, 180-199, 200+
func GetBPMDistribution(db *sql.DB) (map[string]int, error) {
	query := `
		SELECT
			CASE
				WHEN bpm < 60 THEN '0-59'
				WHEN bpm < 80 THEN '60-79'
				WHEN bpm < 100 THEN '80-99'
				WHEN bpm < 120 THEN '100-119'
				WHEN bpm < 140 THEN '120-139'
				WHEN bpm < 160 THEN '140-159'
				WHEN bpm < 180 THEN '160-179'
				WHEN bpm < 200 THEN '180-199'
				ELSE '200+'
			END as range_label,
			COUNT(*) as count
		FROM songs
		WHERE bpm IS NOT NULL
		GROUP BY range_label
		ORDER BY MIN(bpm)
	`

	rows, err := db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("BPM distribution query failed: %w", err)
	}
	defer rows.Close()

	dist := make(map[string]int)
	for rows.Next() {
		var label string
		var count int
		if err := rows.Scan(&label, &count); err != nil {
			continue
		}
		dist[label] = count
	}

	return dist, nil
}
