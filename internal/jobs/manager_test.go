package jobs

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/scanner"
)

func testManager(t *testing.T, scan ScanFunc, analyze AnalysisFunc) *Manager {
	t.Helper()
	manager, err := New(context.Background(), Config{
		Scan:            scan,
		Analyze:         analyze,
		TaskConcurrency: 1,
		Logger:          log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestManagerCancelsAndJoinsScan(t *testing.T) {
	started := make(chan struct{})
	manager := testManager(t,
		func(ctx context.Context, _ scanner.ScanOptions, _ scanner.ProgressReporter) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
		func(context.Context, *analyzer.AnalysisProgress) error { return nil },
	)
	job, err := manager.StartScan(scanner.ScanOptions{Mode: scanner.ScanModeFull, Path: "/synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := manager.StartAnalysis(); !errors.Is(err, ErrScanRunning) {
		t.Fatalf("analysis during scan error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, exists := manager.Snapshot(job.ID)
	if !exists || snapshot.State != StateCancelled {
		t.Fatalf("scan snapshot = %+v, exists=%t", snapshot, exists)
	}
	if _, err := manager.StartScan(scanner.ScanOptions{}); !errors.Is(err, ErrStopping) {
		t.Fatalf("scan after shutdown error = %v", err)
	}
	if err := manager.Shutdown(context.Background()); err != nil {
		t.Fatalf("repeated shutdown: %v", err)
	}
}

func TestManagerShutdownTimeoutDoesNotAbandonTask(t *testing.T) {
	release := make(chan struct{})
	manager := testManager(t,
		func(context.Context, scanner.ScanOptions, scanner.ProgressReporter) error { return nil },
		func(context.Context, *analyzer.AnalysisProgress) error { return nil },
	)
	job, err := manager.SubmitTask(KindNowPlaying, func(context.Context) error {
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := manager.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first shutdown error = %v", err)
	}
	close(release)
	if err := manager.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapshot, exists := manager.Snapshot(job.ID)
	if !exists || snapshot.State != StateSucceeded {
		t.Fatalf("task snapshot = %+v, exists=%t", snapshot, exists)
	}
}

func TestRunExclusiveAnalysisIsSingleFlightAndShutdownOwned(t *testing.T) {
	manager := testManager(t,
		func(context.Context, scanner.ScanOptions, scanner.ProgressReporter) error { return nil },
		func(context.Context, *analyzer.AnalysisProgress) error { return nil },
	)
	started := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- manager.RunExclusiveAnalysis(context.Background(), func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	<-started
	if err := manager.RunExclusiveAnalysis(context.Background(), func(context.Context) error { return nil }); !errors.Is(err, ErrAnalysisActive) {
		t.Fatalf("concurrent analysis error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatalf("exclusive analysis result = %v", err)
	}
}

func TestScanSnapshotLinksAutomaticAnalysisJob(t *testing.T) {
	analysisStarted := make(chan struct{})
	manager := testManager(t,
		func(context.Context, scanner.ScanOptions, scanner.ProgressReporter) error { return nil },
		func(ctx context.Context, _ *analyzer.AnalysisProgress) error {
			close(analysisStarted)
			<-ctx.Done()
			return ctx.Err()
		},
	)
	scanJob, err := manager.StartScan(scanner.ScanOptions{Mode: scanner.ScanModeFull, Path: "/synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	<-analysisStarted
	var snapshot Snapshot
	var exists bool
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		snapshot, exists = manager.Snapshot(scanJob.ID)
		if exists && snapshot.FollowUpJobID != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !exists || snapshot.FollowUpJobID == nil {
		t.Fatalf("scan snapshot = %+v, exists=%t", snapshot, exists)
	}
	followUp, exists := manager.Snapshot(*snapshot.FollowUpJobID)
	if !exists || followUp.Kind != KindAnalysis {
		t.Fatalf("follow-up snapshot = %+v, exists=%t", followUp, exists)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := manager.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestManagerBoundsCompletedJobHistory(t *testing.T) {
	manager := testManager(t,
		func(context.Context, scanner.ScanOptions, scanner.ProgressReporter) error { return nil },
		func(context.Context, *analyzer.AnalysisProgress) error { return nil },
	)
	manager.mu.Lock()
	for range maxRetainedJobs + 10 {
		snapshot := manager.newJobLocked(KindNowPlaying)
		manager.finishJobLocked(snapshot.ID, nil)
	}
	jobCount := len(manager.jobs)
	manager.mu.Unlock()
	if jobCount != maxRetainedJobs {
		t.Fatalf("retained jobs = %d, want %d", jobCount, maxRetainedJobs)
	}
	if _, exists := manager.Snapshot(1); exists {
		t.Fatal("oldest completed job was not pruned")
	}
	if _, exists := manager.Snapshot(maxRetainedJobs + 10); !exists {
		t.Fatal("newest completed job was pruned")
	}
	if err := manager.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
