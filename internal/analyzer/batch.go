package analyzer

import (
	"database/sql"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// AnalysisProgress tracks the state of a batch BPM analysis.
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

// Snapshot returns a copy of the current progress (safe for JSON serialization).
func (p *AnalysisProgress) Snapshot() AnalysisProgress {
	return AnalysisProgress{
		Total:     p.Total,
		Analyzed:  atomic.LoadInt64(&p.Analyzed),
		Pending:   atomic.LoadInt64(&p.Pending),
		FromTags:  atomic.LoadInt64(&p.FromTags),
		FromAubio: atomic.LoadInt64(&p.FromAubio),
		Failed:    atomic.LoadInt64(&p.Failed),
		Analyzing: p.Analyzing,
	}
}

// songForAnalysis is a minimal struct for batch BPM analysis.
type songForAnalysis struct {
	ID   int
	Path string
}

// DefaultWorkers returns a sensible default worker count based on CPU cores.
// Uses max(1, NumCPU-1) to leave one core free for the web server.
func DefaultWorkers() int {
	n := runtime.NumCPU() - 1
	if n < 1 {
		n = 1
	}
	return n
}

// AnalyzeBatch runs BPM analysis on all songs where bpm IS NULL.
// It uses a pool of `workers` goroutines for parallel aubio invocations.
// The progress parameter is updated atomically and can be read from another
// goroutine (e.g., the /api/bpm/status handler).
//
// This function is designed to be called in a background goroutine:
//
//	go analyzer.AnalyzeBatch(db, workers, progress)
func AnalyzeBatch(db *sql.DB, workers int, progress *AnalysisProgress) {
	if workers <= 0 {
		workers = DefaultWorkers()
	}

	progress.mu.Lock()
	progress.Analyzing = true
	progress.mu.Unlock()

	defer func() {
		progress.mu.Lock()
		progress.Analyzing = false
		progress.mu.Unlock()
	}()

	start := time.Now()

	// Get all songs without BPM
	rows, err := db.Query("SELECT id, path FROM songs WHERE bpm IS NULL")
	if err != nil {
		log.Printf("BPM analysis: failed to query songs: %v", err)
		return
	}

	var songs []songForAnalysis
	for rows.Next() {
		var s songForAnalysis
		if err := rows.Scan(&s.ID, &s.Path); err != nil {
			continue
		}
		songs = append(songs, s)
	}
	rows.Close()

	progress.Total = len(songs)
	atomic.StoreInt64(&progress.Pending, int64(len(songs)))

	if len(songs) == 0 {
		log.Printf("BPM analysis: no songs need analysis")
		return
	}

	log.Printf("BPM analysis: starting %d songs with %d workers", len(songs), workers)

	// Semaphore for worker pool
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup

	for _, song := range songs {
		wg.Add(1)
		sem <- struct{}{} // acquire worker slot

		go func(s songForAnalysis) {
			defer wg.Done()
			defer func() { <-sem }() // release worker slot

			bpm, err := DetectBPMWithAubio(s.Path)
			if err != nil {
				log.Printf("BPM analysis: failed for %s: %v", s.Path, err)
				atomic.AddInt64(&progress.Failed, 1)
			} else {
				_, dbErr := db.Exec(
					"UPDATE songs SET bpm = ?, bpm_source = 'aubio' WHERE id = ?",
					bpm, s.ID,
				)
				if dbErr != nil {
					log.Printf("BPM analysis: DB update failed for song %d: %v", s.ID, dbErr)
					atomic.AddInt64(&progress.Failed, 1)
				} else {
					atomic.AddInt64(&progress.FromAubio, 1)
					atomic.AddInt64(&progress.Analyzed, 1)
				}
			}
			atomic.AddInt64(&progress.Pending, -1)
		}(song)
	}

	wg.Wait()

	elapsed := time.Since(start)
	analyzed := atomic.LoadInt64(&progress.Analyzed)
	failed := atomic.LoadInt64(&progress.Failed)
	log.Printf("BPM analysis: completed in %v — %d analyzed, %d failed, %d total",
		elapsed, analyzed, failed, len(songs))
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
