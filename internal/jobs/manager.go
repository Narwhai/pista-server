// Package jobs owns cancellable background work started by the HTTP API.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/scanner"
)

var (
	ErrStopping       = errors.New("background job manager is stopping")
	ErrScanRunning    = errors.New("a library scan is already running")
	ErrAnalysisActive = errors.New("BPM analysis is already running")
	ErrTaskCapacity   = errors.New("background task capacity is exhausted")
)

type Kind string

type State string

const (
	KindScan       Kind = "scan"
	KindAnalysis   Kind = "analysis"
	KindNowPlaying Kind = "lastfm_now_playing"

	StateRunning   State = "running"
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
	StateCancelled State = "cancelled"
)

// Snapshot is the externally visible state of an owned job.
type Snapshot struct {
	ID            uint64                     `json:"id"`
	Kind          Kind                       `json:"kind"`
	State         State                      `json:"state"`
	Started       time.Time                  `json:"started_at"`
	Finished      *time.Time                 `json:"finished_at,omitempty"`
	Error         string                     `json:"error,omitempty"`
	Scan          *scanner.ScanProgress      `json:"scan,omitempty"`
	Analysis      *analyzer.AnalysisProgress `json:"analysis,omitempty"`
	FollowUpJobID *uint64                    `json:"follow_up_job_id,omitempty"`
}

const maxRetainedJobs = 256

type ScanFunc func(context.Context, scanner.ScanOptions, scanner.ProgressReporter) error
type AnalysisFunc func(context.Context, *analyzer.AnalysisProgress) error

type Config struct {
	Scan            ScanFunc
	Analyze         AnalysisFunc
	TaskConcurrency int
	Logger          *log.Logger
}

// Manager accepts work until Shutdown begins, then cancels and joins every job.
type Manager struct {
	ctx    context.Context
	cancel context.CancelFunc
	config Config

	mu              sync.Mutex
	accepting       bool
	nextID          uint64
	jobs            map[uint64]Snapshot
	scanRunning     bool
	analysisRunning bool
	analysis        *analyzer.AnalysisProgress

	taskSlots chan struct{}
	wg        sync.WaitGroup
	stopOnce  sync.Once
	done      chan struct{}
}

func New(parent context.Context, config Config) (*Manager, error) {
	if parent == nil {
		return nil, errors.New("job manager parent context is required")
	}
	if config.Scan == nil {
		return nil, errors.New("scan function is required")
	}
	if config.Analyze == nil {
		return nil, errors.New("analysis function is required")
	}
	if config.TaskConcurrency <= 0 {
		return nil, errors.New("background task concurrency must be positive")
	}
	if config.Logger == nil {
		return nil, errors.New("job manager logger is required")
	}
	ctx, cancel := context.WithCancel(parent)
	return &Manager{
		ctx:       ctx,
		cancel:    cancel,
		config:    config,
		accepting: true,
		jobs:      make(map[uint64]Snapshot),
		taskSlots: make(chan struct{}, config.TaskConcurrency),
		done:      make(chan struct{}),
	}, nil
}

func (m *Manager) StartScan(options scanner.ScanOptions) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.accepting {
		return Snapshot{}, ErrStopping
	}
	if m.scanRunning {
		return Snapshot{}, ErrScanRunning
	}
	if m.analysisRunning {
		return Snapshot{}, ErrAnalysisActive
	}
	m.scanRunning = true
	snapshot := m.newJobLocked(KindScan)
	m.wg.Add(1)
	go m.runScan(snapshot.ID, options)
	return snapshot, nil
}

func (m *Manager) runScan(id uint64, options scanner.ScanOptions) {
	defer m.wg.Done()
	report := func(progress scanner.ScanProgress) {
		m.mu.Lock()
		snapshot := m.jobs[id]
		copy := progress
		snapshot.Scan = &copy
		m.jobs[id] = snapshot
		m.mu.Unlock()
	}
	err := m.config.Scan(m.ctx, options, report)

	m.mu.Lock()
	m.finishJobLocked(id, err)
	m.scanRunning = false
	if err == nil && m.accepting && !m.analysisRunning {
		analysisJob := m.startAnalysisLocked()
		if snapshot, exists := m.jobs[id]; exists {
			followUpID := analysisJob.ID
			snapshot.FollowUpJobID = &followUpID
			m.jobs[id] = snapshot
		}
	}
	m.mu.Unlock()
}

func (m *Manager) StartAnalysis() (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.accepting {
		return Snapshot{}, ErrStopping
	}
	if m.analysisRunning {
		return Snapshot{}, ErrAnalysisActive
	}
	if m.scanRunning {
		return Snapshot{}, ErrScanRunning
	}
	return m.startAnalysisLocked(), nil
}

func (m *Manager) startAnalysisLocked() Snapshot {
	m.analysisRunning = true
	m.analysis = &analyzer.AnalysisProgress{}
	snapshot := m.newJobLocked(KindAnalysis)
	m.wg.Add(1)
	go m.runAnalysis(snapshot.ID, m.analysis)
	return snapshot
}

func (m *Manager) runAnalysis(id uint64, progress *analyzer.AnalysisProgress) {
	defer m.wg.Done()
	err := m.config.Analyze(m.ctx, progress)
	m.mu.Lock()
	snapshot := m.jobs[id]
	progressSnapshot := progress.Snapshot()
	snapshot.Analysis = &progressSnapshot
	m.jobs[id] = snapshot
	m.finishJobLocked(id, err)
	m.analysisRunning = false
	m.mu.Unlock()
}

// SubmitTask starts a bounded, tracked auxiliary task such as Last.fm
// now-playing. It returns ErrTaskCapacity instead of creating an unbounded
// goroutine.
func (m *Manager) SubmitTask(kind Kind, task func(context.Context) error) (Snapshot, error) {
	if task == nil {
		return Snapshot{}, errors.New("background task is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.accepting {
		return Snapshot{}, ErrStopping
	}
	select {
	case m.taskSlots <- struct{}{}:
	default:
		return Snapshot{}, ErrTaskCapacity
	}
	snapshot := m.newJobLocked(kind)
	m.wg.Add(1)
	go func(id uint64) {
		defer m.wg.Done()
		defer func() { <-m.taskSlots }()
		err := task(m.ctx)
		m.mu.Lock()
		m.finishJobLocked(id, err)
		m.mu.Unlock()
	}(snapshot.ID)
	return snapshot, nil
}

func (m *Manager) Snapshot(id uint64) (Snapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot, exists := m.jobs[id]
	if !exists {
		return Snapshot{}, false
	}
	if snapshot.Kind == KindAnalysis && snapshot.State == StateRunning && m.analysis != nil {
		analysisSnapshot := m.analysis.Snapshot()
		snapshot.Analysis = &analysisSnapshot
	}
	return cloneSnapshot(snapshot), true
}

func cloneSnapshot(snapshot Snapshot) Snapshot {
	clone := snapshot
	if snapshot.Finished != nil {
		finished := *snapshot.Finished
		clone.Finished = &finished
	}
	if snapshot.FollowUpJobID != nil {
		followUpID := *snapshot.FollowUpJobID
		clone.FollowUpJobID = &followUpID
	}
	if snapshot.Scan != nil {
		scanProgress := *snapshot.Scan
		clone.Scan = &scanProgress
	}
	if snapshot.Analysis != nil {
		analysisProgress := snapshot.Analysis.Snapshot()
		clone.Analysis = &analysisProgress
	}
	return clone
}

func (m *Manager) AnalysisProgress() analyzer.AnalysisProgress {
	m.mu.Lock()
	progress := m.analysis
	m.mu.Unlock()
	if progress == nil {
		return analyzer.AnalysisProgress{}
	}
	return progress.Snapshot()
}

func (m *Manager) IsAnalysisRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.analysisRunning
}

// RunExclusiveAnalysis executes request-scoped analysis under the same
// single-flight and shutdown ownership as batch analysis.
func (m *Manager) RunExclusiveAnalysis(ctx context.Context, task func(context.Context) error) error {
	if ctx == nil {
		return errors.New("analysis request context is required")
	}
	if task == nil {
		return errors.New("analysis task is required")
	}
	m.mu.Lock()
	if !m.accepting {
		m.mu.Unlock()
		return ErrStopping
	}
	if m.scanRunning {
		m.mu.Unlock()
		return ErrScanRunning
	}
	if m.analysisRunning {
		m.mu.Unlock()
		return ErrAnalysisActive
	}
	progress := &analyzer.AnalysisProgress{Analyzing: true}
	m.analysisRunning = true
	m.analysis = progress
	m.wg.Add(1)
	m.mu.Unlock()

	taskContext, cancel := context.WithCancel(ctx)
	stopCancellation := context.AfterFunc(m.ctx, cancel)
	defer func() {
		stopCancellation()
		cancel()
		m.mu.Lock()
		m.analysisRunning = false
		if m.analysis == progress {
			m.analysis = nil
		}
		m.mu.Unlock()
		m.wg.Done()
	}()
	return task(taskContext)
}

func (m *Manager) StopAccepting() {
	m.mu.Lock()
	m.accepting = false
	m.mu.Unlock()
}

// Shutdown is idempotent. A caller timeout does not abandon cleanup; later
// calls can continue waiting on the same completion channel.
func (m *Manager) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return errors.New("job shutdown context is required")
	}
	m.stopOnce.Do(func() {
		m.StopAccepting()
		m.cancel()
		go func() {
			m.wg.Wait()
			close(m.done)
		}()
	})
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) newJobLocked(kind Kind) Snapshot {
	m.pruneJobsLocked(maxRetainedJobs - 1)
	m.nextID++
	snapshot := Snapshot{
		ID:      m.nextID,
		Kind:    kind,
		State:   StateRunning,
		Started: time.Now().UTC(),
	}
	m.jobs[snapshot.ID] = snapshot
	return snapshot
}

func (m *Manager) pruneJobsLocked(limit int) {
	for len(m.jobs) > limit {
		var oldestID uint64
		for id, snapshot := range m.jobs {
			if snapshot.State == StateRunning || (oldestID != 0 && id >= oldestID) {
				continue
			}
			oldestID = id
		}
		if oldestID == 0 {
			return
		}
		delete(m.jobs, oldestID)
	}
}

func (m *Manager) finishJobLocked(id uint64, err error) {
	snapshot, exists := m.jobs[id]
	if !exists {
		m.config.Logger.Printf("background job %d disappeared before completion", id)
		return
	}
	finished := time.Now().UTC()
	snapshot.Finished = &finished
	switch {
	case err == nil:
		snapshot.State = StateSucceeded
	case errors.Is(err, context.Canceled):
		snapshot.State = StateCancelled
	default:
		snapshot.State = StateFailed
		snapshot.Error = err.Error()
		m.config.Logger.Printf("%s job %d failed: %v", snapshot.Kind, id, err)
	}
	m.jobs[id] = snapshot
	m.pruneJobsLocked(maxRetainedJobs)
}

func (m *Manager) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fmt.Sprintf("jobs(accepting=%t, scan=%t, analysis=%t)", m.accepting, m.scanRunning, m.analysisRunning)
}
