package lastfm

import (
	"context"
	"log"
	"time"
)

const (
	// pollInterval is how often the worker looks for due scrobbles.
	pollInterval = 30 * time.Second
	// batchSize matches Last.fm's maximum of 50 scrobbles per request.
	batchSize = 50
	// maxAttempts caps retries for transient submission failures.
	maxAttempts = 8
	// maxBackoff caps the exponential retry backoff.
	maxBackoff = 64 * time.Minute
	// maxScrobbleAge: Last.fm rejects timestamps older than ~14 days; entries
	// are failed one day earlier to stay clear of that window.
	maxScrobbleAge = 13 * 24 * time.Hour
)

// Worker drains the scrobble queue in the background.
type Worker struct {
	// scrobblerFor builds the Scrobbler for a config; replaceable in tests.
	scrobblerFor func(Config) (Scrobbler, error)
	// now is replaceable in tests.
	now func() time.Time
}

func NewWorker() *Worker {
	return &Worker{scrobblerFor: NewScrobbler, now: time.Now}
}

// Start launches the drain loop; it stops when ctx is cancelled.
func (w *Worker) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := w.Drain(); err != nil {
					log.Printf("lastfm worker: %v", err)
				}
			}
		}
	}()
}

// Drain submits one batch of due scrobbles. Entries Last.fm ignores and
// entries that are too old or out of retries are marked failed; transient
// failures are rescheduled with exponential backoff.
func (w *Worker) Drain() error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	if !cfg.Active() {
		return nil
	}

	entries, err := dueEntries(w.now(), batchSize)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	// Fail aged-out entries without hitting the API.
	submittable := entries[:0]
	for _, e := range entries {
		if w.now().Sub(e.PlayedAt) > maxScrobbleAge {
			if err := markFailed(e.ID, "scrobble timestamp too old for last.fm"); err != nil {
				return err
			}
			continue
		}
		submittable = append(submittable, e)
	}
	if len(submittable) == 0 {
		return nil
	}

	scrobbler, err := w.scrobblerFor(cfg)
	if err != nil {
		return err
	}

	payloads := make([]TrackPayload, len(submittable))
	for i, e := range submittable {
		payloads[i] = e.Payload
	}

	outcomes, err := scrobbler.ScrobbleBatch(payloads)
	if err != nil {
		// Whole-batch (transient) failure: reschedule every entry.
		for _, e := range submittable {
			if rerr := w.rescheduleEntry(e, err); rerr != nil {
				return rerr
			}
		}
		return nil
	}

	for i, outcome := range outcomes {
		entry := submittable[i]
		if outcome.Ignored {
			err = markFailed(entry.ID, "ignored by last.fm: "+outcome.Reason)
		} else {
			err = markScrobbled(entry.ID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) rescheduleEntry(e QueueEntry, cause error) error {
	attempts := e.Attempts + 1
	if attempts >= maxAttempts {
		return markFailed(e.ID, "gave up after retries: "+cause.Error())
	}
	backoff := time.Duration(1<<min(attempts, 6)) * time.Minute
	if backoff > maxBackoff {
		backoff = maxBackoff
	}
	return reschedule(e.ID, attempts, w.now().Add(backoff), cause.Error())
}
