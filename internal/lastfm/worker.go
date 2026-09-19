package lastfm

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"
)

const (
	pollInterval   = 30 * time.Second
	batchSize      = 50
	maxAttempts    = 8
	maxBackoff     = 64 * time.Minute
	maxScrobbleAge = 13 * 24 * time.Hour
)

// Worker drains one runtime's scrobble queue. It never consults the
// process-wide model database.
type Worker struct {
	db              *sql.DB
	scrobblerFor    func(Config) (Scrobbler, error)
	now             func() time.Time
	pollingInterval time.Duration
}

func NewWorker(db *sql.DB) (*Worker, error) {
	if db == nil {
		return nil, errors.New("Last.fm worker database is required")
	}
	return &Worker{
		db:              db,
		scrobblerFor:    NewScrobbler,
		now:             time.Now,
		pollingInterval: pollInterval,
	}, nil
}

func (w *Worker) Run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("Last.fm worker context is required")
	}
	if w == nil || w.db == nil {
		return errors.New("Last.fm worker database is required")
	}
	if w.pollingInterval <= 0 {
		return errors.New("Last.fm worker polling interval must be positive")
	}
	ticker := time.NewTicker(w.pollingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := w.DrainContext(ctx); err != nil && ctx.Err() == nil {
				log.Printf("lastfm worker: %v", err)
			}
		}
	}
}

func (w *Worker) Drain() error {
	return w.DrainContext(context.Background())
}

func (w *Worker) DrainContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("Last.fm drain context is required")
	}
	if w == nil || w.db == nil {
		return errors.New("Last.fm worker database is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	config, err := LoadConfigContext(ctx, w.db)
	if err != nil {
		return err
	}
	if !config.Active() {
		return nil
	}

	entries, err := dueEntriesContext(ctx, w.db, w.now(), batchSize)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	submittable := entries[:0]
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.now().Sub(entry.PlayedAt) > maxScrobbleAge {
			if err := markFailedContext(ctx, w.db, entry.ID, "scrobble timestamp too old for last.fm"); err != nil {
				return err
			}
			continue
		}
		submittable = append(submittable, entry)
	}
	if len(submittable) == 0 {
		return nil
	}

	scrobbler, err := w.scrobblerFor(config)
	if err != nil {
		return err
	}
	payloads := make([]TrackPayload, len(submittable))
	for index, entry := range submittable {
		payloads[index] = entry.Payload
	}
	outcomes, err := scrobbler.ScrobbleBatch(ctx, payloads)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, entry := range submittable {
			if err := ctx.Err(); err != nil {
				return err
			}
			if rescheduleErr := w.rescheduleEntry(ctx, entry, err); rescheduleErr != nil {
				return rescheduleErr
			}
		}
		return nil
	}
	if len(outcomes) != len(submittable) {
		return errors.New("Last.fm scrobbler returned an outcome count different from the submitted batch")
	}

	for index, outcome := range outcomes {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry := submittable[index]
		if outcome.Ignored {
			err = markFailedContext(ctx, w.db, entry.ID, "ignored by last.fm: "+outcome.Reason)
		} else {
			err = markScrobbledContext(ctx, w.db, entry.ID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) rescheduleEntry(ctx context.Context, entry QueueEntry, cause error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	attempts := entry.Attempts + 1
	if attempts >= maxAttempts {
		return markFailedContext(ctx, w.db, entry.ID, "gave up after retries: "+cause.Error())
	}
	backoff := time.Duration(1<<min(attempts, 6)) * time.Minute
	if backoff > maxBackoff {
		backoff = maxBackoff
	}
	return rescheduleContext(ctx, w.db, entry.ID, attempts, w.now().Add(backoff), cause.Error())
}
