package analyzer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"sync"

	"web-music-player/internal/library"
)

// AnalysisProgress tracks one batch BPM analysis.
type AnalysisProgress struct {
	Total     int   `json:"total"`
	Analyzed  int64 `json:"analyzed"`
	Pending   int64 `json:"pending"`
	FromTags  int64 `json:"from_tags"`
	FromAubio int64 `json:"from_aubio"`
	Failed    int64 `json:"failed"`
	Analyzing bool  `json:"analyzing"`

	mu sync.Mutex
}

// Snapshot returns a race-free copy of the current progress.
func (p *AnalysisProgress) Snapshot() AnalysisProgress {
	p.mu.Lock()
	defer p.mu.Unlock()
	return AnalysisProgress{
		Total:     p.Total,
		Analyzed:  p.Analyzed,
		Pending:   p.Pending,
		FromTags:  p.FromTags,
		FromAubio: p.FromAubio,
		Failed:    p.Failed,
		Analyzing: p.Analyzing,
	}
}

func (p *AnalysisProgress) reset(total int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Total = total
	p.Analyzed = 0
	p.Pending = int64(total)
	p.FromTags = 0
	p.FromAubio = 0
	p.Failed = 0
	p.Analyzing = true
}

func (p *AnalysisProgress) finish() {
	p.mu.Lock()
	p.Analyzing = false
	p.mu.Unlock()
}

func (p *AnalysisProgress) record(success bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Pending--
	if success {
		p.Analyzed++
		p.FromAubio++
	} else {
		p.Failed++
	}
}

func (p *AnalysisProgress) recordSkipped() {
	p.mu.Lock()
	p.Pending--
	p.mu.Unlock()
}

type songForAnalysis struct {
	ID   int
	Path string
}

// DefaultWorkers returns max(1, NumCPU-1).
func DefaultWorkers() int {
	workers := runtime.NumCPU() - 1
	if workers < 1 {
		workers = 1
	}
	return workers
}

// AnalyzeBatch is retained for direct callers. Runtime jobs use
// AnalyzeBatchContext so subprocesses and workers have an owned lifetime.
func AnalyzeBatch(db *sql.DB, workers int, progress *AnalysisProgress) {
	_ = AnalyzeBatchContext(context.Background(), db, nil, workers, progress)
}

// AnalyzeBatchContext analyzes every song lacking BPM using a bounded worker
// pool. Stored paths are resolved through resolver before aubio is invoked.
func AnalyzeBatchContext(ctx context.Context, db *sql.DB, resolver *library.Resolver, workers int, progress *AnalysisProgress) error {
	if ctx == nil {
		return errors.New("analysis context is required")
	}
	if db == nil {
		return errors.New("analysis database is required")
	}
	if progress == nil {
		return errors.New("analysis progress is required")
	}
	if workers <= 0 {
		return fmt.Errorf("analysis worker count must be positive: %d", workers)
	}

	rows, err := db.QueryContext(ctx, "SELECT id, path FROM songs WHERE bpm IS NULL")
	if err != nil {
		return fmt.Errorf("query songs for BPM analysis: %w", err)
	}
	var songs []songForAnalysis
	for rows.Next() {
		var song songForAnalysis
		if err := rows.Scan(&song.ID, &song.Path); err != nil {
			rows.Close()
			return fmt.Errorf("scan song for BPM analysis: %w", err)
		}
		songs = append(songs, song)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate songs for BPM analysis: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close BPM analysis query: %w", err)
	}

	progress.reset(len(songs))
	defer progress.finish()
	if len(songs) == 0 {
		return nil
	}

	jobs := make(chan songForAnalysis)
	var workersGroup sync.WaitGroup
	var errorsMu sync.Mutex
	analysisErrors := make([]error, 0)
	recordError := func(err error) {
		errorsMu.Lock()
		analysisErrors = append(analysisErrors, err)
		errorsMu.Unlock()
	}

	workersGroup.Add(workers)
	for range workers {
		go func() {
			defer workersGroup.Done()
			for song := range jobs {
				if ctx.Err() != nil {
					progress.record(false)
					continue
				}
				path := song.Path
				var err error
				if resolver != nil {
					path, err = resolver.ResolveStored(song.Path)
				}
				var bpm float64
				if err == nil {
					bpm, err = DetectBPMWithAubioContext(ctx, path)
				}
				updated := false
				if err == nil {
					var result sql.Result
					result, err = db.ExecContext(ctx,
						"UPDATE songs SET bpm = ?, bpm_source = 'aubio' WHERE id = ? AND bpm IS NULL",
						bpm,
						song.ID,
					)
					if err == nil {
						var affected int64
						affected, err = result.RowsAffected()
						updated = affected == 1
					}
				}
				if err != nil {
					recordError(fmt.Errorf("analyze BPM for %s: %w", song.Path, err))
					progress.record(false)
					continue
				}
				if updated {
					progress.record(true)
				} else {
					progress.recordSkipped()
				}
			}
		}()
	}

sendLoop:
	for _, song := range songs {
		select {
		case <-ctx.Done():
			break sendLoop
		case jobs <- song:
		}
	}
	close(jobs)
	workersGroup.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(analysisErrors...)
}

// GetBPMStatus queries the database for current BPM analysis statistics.
func GetBPMStatus(db *sql.DB) (map[string]int64, error) {
	stats := map[string]int64{}

	var total int64
	if err := db.QueryRow("SELECT COUNT(*) FROM songs").Scan(&total); err != nil {
		return nil, err
	}
	stats["total"] = total

	var analyzed int64
	if err := db.QueryRow("SELECT COUNT(*) FROM songs WHERE bpm IS NOT NULL").Scan(&analyzed); err != nil {
		return nil, err
	}
	stats["analyzed"] = analyzed
	stats["pending"] = total - analyzed

	var fromTags int64
	if err := db.QueryRow("SELECT COUNT(*) FROM songs WHERE bpm_source = 'tag'").Scan(&fromTags); err != nil {
		return nil, err
	}
	stats["from_tags"] = fromTags

	var fromAubio int64
	if err := db.QueryRow("SELECT COUNT(*) FROM songs WHERE bpm_source = 'aubio'").Scan(&fromAubio); err != nil {
		return nil, err
	}
	stats["from_aubio"] = fromAubio

	var manual int64
	if err := db.QueryRow("SELECT COUNT(*) FROM songs WHERE bpm_source = 'manual'").Scan(&manual); err != nil {
		return nil, err
	}
	stats["manual"] = manual

	return stats, nil
}
