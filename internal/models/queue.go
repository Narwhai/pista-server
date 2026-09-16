package models

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// QueueKind distinguishes durable named queues from expiring source sessions.
type QueueKind string

const (
	QueueKindDraft QueueKind = "draft"
	QueueKindSaved QueueKind = "saved"
)

// QueueErrorCode lets the API map domain failures to a stable HTTP status.
type QueueErrorCode string

const (
	QueueErrorNotFound QueueErrorCode = "not_found"
	QueueErrorConflict QueueErrorCode = "conflict"
	QueueErrorInvalid  QueueErrorCode = "invalid"
	QueueErrorExpired  QueueErrorCode = "expired"
)

// QueueError is a typed, safe-to-return domain error.
type QueueError struct {
	Code    QueueErrorCode
	Message string
}

func (e *QueueError) Error() string {
	return e.Message
}

func newQueueError(code QueueErrorCode, message string) error {
	return &QueueError{Code: code, Message: message}
}

// QueueSummary intentionally omits entries so queue lists remain cheap to load.
type QueueSummary struct {
	ID              int        `json:"id"`
	Kind            QueueKind  `json:"kind"`
	Name            *string    `json:"name"`
	IsMain          bool       `json:"is_main"`
	SourceKind      *string    `json:"source_kind"`
	SourceID        *int       `json:"source_id"`
	SourceDisplay   *string    `json:"source_display"`
	ItemCount       int        `json:"item_count"`
	Duration        *int       `json:"duration"`
	HistoryCount    int        `json:"history_count"`
	ContentRevision int64      `json:"content_revision"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	LastActivityAt  time.Time  `json:"last_activity_at"`
	SavedAt         *time.Time `json:"saved_at"`
	IsActive        bool       `json:"is_active"`
}

// QueueEntry is an occurrence, not just a song. entry_id must be used as the UI key.
type QueueEntry struct {
	EntryID  int  `json:"entry_id"`
	Position int  `json:"position"`
	Song     Song `json:"song"`
}

// Queue is a summary plus its remaining entries and resume position.
type Queue struct {
	QueueSummary
	Entries          []QueueEntry `json:"entries"`
	ResumePositionMS int          `json:"resume_position_ms"`
}

// CreateDraftQueueInput describes an ordered source session. SongIDs may include
// duplicates; StartIndex identifies the selected source occurrence precisely.
type CreateDraftQueueInput struct {
	SourceKind    string
	SourceID      *int
	SourceDisplay string
	SongIDs       []int
	StartIndex    *int
	StartSongID   *int
}

// QueueUpdateInput changes saved-queue metadata explicitly.
type QueueUpdateInput struct {
	Name     *string
	IsMain   *bool
	Revision int64
}

// QueueItemPlacement controls where new occurrences are inserted.
type QueueItemPlacement string

const (
	QueueItemPlacementEnd    QueueItemPlacement = "end"
	QueueItemPlacementNext   QueueItemPlacement = "next"
	QueueItemPlacementAfter  QueueItemPlacement = "after"
	QueueItemPlacementAnchor QueueItemPlacement = "anchor"
)

// AddQueueItemsInput adds song occurrences to one queue.
type AddQueueItemsInput struct {
	QueueID       int
	SongIDs       []int
	Placement     QueueItemPlacement
	AnchorEntryID *int
	Revision      int64
}

// ReorderQueueInput only accepts the upcoming portion of a queue.
type ReorderQueueInput struct {
	QueueID  int
	EntryIDs []int
	Revision int64
}

// AdvanceQueueInput atomically consumes one known current entry.
type AdvanceQueueInput struct {
	QueueID         int
	ExpectedEntryID int
	Revision        int64
}

// PreviousQueueInput restores the newest history entry when one exists.
type PreviousQueueInput struct {
	QueueID         int
	ExpectedEntryID *int
	Revision        int64
}

// PlaybackStateInput persists the resume position of a known queue head.
type PlaybackStateInput struct {
	QueueID          int
	ExpectedEntryID  int
	Revision         int64
	ResumePositionMS int
}

// PreviousQueueResult reports whether a history occurrence was restored.
type PreviousQueueResult struct {
	Queue    *Queue `json:"queue"`
	Restored bool   `json:"restored"`
}

type queueMeta struct {
	Kind     QueueKind
	Revision int64
}

type queuedEntryPosition struct {
	ID       int
	Position int
}

// GetQueues returns saved queues and, when requested, retained draft sessions.
func GetQueues(includeDrafts bool) ([]QueueSummary, error) {
	query := `
		SELECT q.id, q.kind, q.name, q.is_main, q.source_kind, q.source_id,
			q.source_display, q.content_revision, q.created_at, q.updated_at,
			q.last_activity_at, q.saved_at,
			COALESCE(SUM(CASE WHEN qe.state = 'queued' THEN 1 ELSE 0 END), 0),
			` + queuedDurationSQL + `,
			COALESCE(SUM(CASE WHEN qe.state = 'history' THEN 1 ELSE 0 END), 0),
			CASE WHEN app.active_queue_id = q.id THEN 1 ELSE 0 END
		FROM queues q
		LEFT JOIN queue_entries qe ON qe.queue_id = q.id
		LEFT JOIN songs s ON s.id = qe.song_id
		LEFT JOIN queue_app_state app ON app.id = 1
		WHERE q.kind = 'saved' OR ?
		GROUP BY q.id
		ORDER BY
			CASE WHEN q.kind = 'saved' THEN 0 ELSE 1 END,
			q.is_main DESC,
			q.last_activity_at DESC,
			q.name COLLATE NOCASE
	`

	rows, err := DB.Query(query, includeDrafts)
	if err != nil {
		return nil, fmt.Errorf("query queues: %w", err)
	}
	defer rows.Close()

	queues := make([]QueueSummary, 0)
	for rows.Next() {
		summary, err := scanQueueSummary(rows)
		if err != nil {
			return nil, fmt.Errorf("scan queue summary: %w", err)
		}
		queues = append(queues, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate queues: %w", err)
	}
	return queues, nil
}

// GetQueueByID returns only remaining queue entries in their current order.
func GetQueueByID(queueID int) (*Queue, error) {
	if queueID <= 0 {
		return nil, newQueueError(QueueErrorNotFound, "queue not found")
	}

	summary, err := getQueueSummaryByID(queueID)
	if err != nil {
		return nil, err
	}

	var resumePositionMS int
	err = DB.QueryRow(`
		SELECT COALESCE(resume_position_ms, 0)
		FROM queues q
		LEFT JOIN queue_playback_state qps ON qps.queue_id = q.id
		WHERE q.id = ?
	`, queueID).Scan(&resumePositionMS)
	if err == sql.ErrNoRows {
		return nil, newQueueError(QueueErrorNotFound, "queue not found")
	}
	if err != nil {
		return nil, fmt.Errorf("load queue playback state: %w", err)
	}

	entries, err := getQueuedEntries(queueID)
	if err != nil {
		return nil, err
	}

	return &Queue{
		QueueSummary:     summary,
		Entries:          entries,
		ResumePositionMS: resumePositionMS,
	}, nil
}

// GetActiveQueue returns nil when no queue is selected. An active draft that was
// removed by retention cleanup returns QueueErrorExpired so the UI can recover.
func GetActiveQueue() (*Queue, error) {
	var activeQueueID sql.NullInt64
	var expiredQueueID sql.NullInt64
	err := DB.QueryRow(`
		SELECT active_queue_id, last_expired_queue_id
		FROM queue_app_state
		WHERE id = 1
	`).Scan(&activeQueueID, &expiredQueueID)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load active queue state: %w", err)
	}
	if !activeQueueID.Valid {
		if expiredQueueID.Valid {
			return nil, newQueueError(QueueErrorExpired, "the active temporary session expired")
		}
		return nil, nil
	}

	queue, err := GetQueueByID(int(activeQueueID.Int64))
	if err == nil {
		return queue, nil
	}
	if queueErrorCode(err) == QueueErrorNotFound {
		return nil, newQueueError(QueueErrorExpired, "the active temporary session is no longer available")
	}
	return nil, err
}

// CreateSavedQueue creates an explicitly named, durable empty queue.
func CreateSavedQueue(name string) (*Queue, error) {
	name, err := requiredQueueName(name)
	if err != nil {
		return nil, err
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin create saved queue: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.Exec(`
		INSERT INTO queues (kind, name, is_main, saved_at)
		VALUES ('saved', ?, 0, CURRENT_TIMESTAMP)
	`, name)
	if err != nil {
		return nil, fmt.Errorf("create saved queue: %w", err)
	}
	queueID, err := result.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("read saved queue id: %w", err)
	}
	if _, err := tx.Exec(`
		INSERT INTO queue_playback_state (queue_id, resume_position_ms)
		VALUES (?, 0)
	`, queueID); err != nil {
		return nil, fmt.Errorf("create saved queue playback state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit create saved queue: %w", err)
	}
	return GetQueueByID(int(queueID))
}

// CreateDraftQueue creates and activates a persisted source session. The source
// is trimmed from the selected occurrence through the final source occurrence.
func CreateDraftQueue(input CreateDraftQueueInput) (*Queue, error) {
	songIDs, err := draftSongIDsFromStart(input)
	if err != nil {
		return nil, err
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin create draft queue: %w", err)
	}
	defer tx.Rollback()

	if err := validateSongIDsTx(tx, songIDs); err != nil {
		return nil, err
	}

	var sourceKind interface{}
	if trimmed := strings.TrimSpace(input.SourceKind); trimmed != "" {
		sourceKind = trimmed
	}
	var sourceDisplay interface{}
	if trimmed := strings.TrimSpace(input.SourceDisplay); trimmed != "" {
		sourceDisplay = trimmed
	}
	var sourceID interface{}
	if input.SourceID != nil {
		if *input.SourceID <= 0 {
			return nil, newQueueError(QueueErrorInvalid, "source id must be positive")
		}
		sourceID = *input.SourceID
	}

	result, err := tx.Exec(`
		INSERT INTO queues (kind, name, is_main, source_kind, source_id, source_display)
		VALUES ('draft', NULL, 0, ?, ?, ?)
	`, sourceKind, sourceID, sourceDisplay)
	if err != nil {
		return nil, fmt.Errorf("create draft queue: %w", err)
	}
	queueID, err := result.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("read draft queue id: %w", err)
	}

	for position, songID := range songIDs {
		if _, err := tx.Exec(`
			INSERT INTO queue_entries (queue_id, song_id, state, queue_position)
			VALUES (?, ?, 'queued', ?)
		`, queueID, songID, position); err != nil {
			return nil, fmt.Errorf("insert draft queue entry: %w", err)
		}
	}
	if _, err := tx.Exec(`
		INSERT INTO queue_playback_state (queue_id, resume_position_ms)
		VALUES (?, 0)
	`, queueID); err != nil {
		return nil, fmt.Errorf("create draft playback state: %w", err)
	}
	if _, err := tx.Exec(`
		INSERT INTO queue_app_state (id, active_queue_id, last_expired_queue_id, last_expired_at)
		VALUES (1, ?, NULL, NULL)
		ON CONFLICT(id) DO UPDATE SET
			active_queue_id = excluded.active_queue_id,
			last_expired_queue_id = NULL,
			last_expired_at = NULL
	`, queueID); err != nil {
		return nil, fmt.Errorf("activate draft queue: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit create draft queue: %w", err)
	}
	return GetQueueByID(int(queueID))
}

// ActivateQueue selects an existing queue without starting playback.
func ActivateQueue(queueID int, revision int64) (*Queue, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin activate queue: %w", err)
	}
	defer tx.Rollback()

	if _, err := queueMetaForRevisionTx(tx, queueID, revision); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`
		INSERT INTO queue_app_state (id, active_queue_id, last_expired_queue_id, last_expired_at)
		VALUES (1, ?, NULL, NULL)
		ON CONFLICT(id) DO UPDATE SET
			active_queue_id = excluded.active_queue_id,
			last_expired_queue_id = NULL,
			last_expired_at = NULL
	`, queueID); err != nil {
		return nil, fmt.Errorf("select active queue: %w", err)
	}
	if err := touchQueueActivityTx(tx, queueID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit activate queue: %w", err)
	}
	return GetQueueByID(queueID)
}

// UpdateQueue updates a saved queue's name and/or explicit Main designation.
func UpdateQueue(queueID int, input QueueUpdateInput) (*Queue, error) {
	if input.Name == nil && input.IsMain == nil {
		return nil, newQueueError(QueueErrorInvalid, "at least one queue update is required")
	}
	if input.Name != nil {
		if _, err := requiredQueueName(*input.Name); err != nil {
			return nil, err
		}
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin update queue: %w", err)
	}
	defer tx.Rollback()

	meta, err := queueMetaForRevisionTx(tx, queueID, input.Revision)
	if err != nil {
		return nil, err
	}
	if meta.Kind != QueueKindSaved {
		return nil, newQueueError(QueueErrorInvalid, "draft queues must be saved before they can be renamed or designated Main")
	}

	if input.IsMain != nil && *input.IsMain {
		if _, err := tx.Exec(`
			UPDATE queues
			SET is_main = 0
			WHERE kind = 'saved' AND is_main = 1 AND id != ?
		`, queueID); err != nil {
			return nil, fmt.Errorf("clear previous Main queue: %w", err)
		}
	}

	if input.Name != nil && input.IsMain != nil {
		name, _ := requiredQueueName(*input.Name)
		if _, err := tx.Exec(`
			UPDATE queues
			SET name = ?, is_main = ?, content_revision = content_revision + 1,
				updated_at = CURRENT_TIMESTAMP, last_activity_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, name, boolToInt(*input.IsMain), queueID); err != nil {
			return nil, fmt.Errorf("update queue: %w", err)
		}
	} else if input.Name != nil {
		name, _ := requiredQueueName(*input.Name)
		if _, err := tx.Exec(`
			UPDATE queues
			SET name = ?, content_revision = content_revision + 1,
				updated_at = CURRENT_TIMESTAMP, last_activity_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, name, queueID); err != nil {
			return nil, fmt.Errorf("rename queue: %w", err)
		}
	} else if input.IsMain != nil {
		if _, err := tx.Exec(`
			UPDATE queues
			SET is_main = ?, content_revision = content_revision + 1,
				updated_at = CURRENT_TIMESTAMP, last_activity_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, boolToInt(*input.IsMain), queueID); err != nil {
			return nil, fmt.Errorf("set Main queue: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit update queue: %w", err)
	}
	return GetQueueByID(queueID)
}

// SaveDraftQueue promotes one draft atomically and retains only its newest three
// history occurrences, as required for saved queues.
func SaveDraftQueue(queueID int, name string, revision int64) (*Queue, error) {
	name, err := requiredQueueName(name)
	if err != nil {
		return nil, err
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin save draft queue: %w", err)
	}
	defer tx.Rollback()

	meta, err := queueMetaForRevisionTx(tx, queueID, revision)
	if err != nil {
		return nil, err
	}
	if meta.Kind != QueueKindDraft {
		return nil, newQueueError(QueueErrorInvalid, "only draft queues can be saved")
	}
	if err := trimQueueHistoryTx(tx, queueID, 3); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`
		UPDATE queues
		SET kind = 'saved', name = ?, saved_at = CURRENT_TIMESTAMP,
			content_revision = content_revision + 1,
			updated_at = CURRENT_TIMESTAMP, last_activity_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, name, queueID); err != nil {
		return nil, fmt.Errorf("save draft queue: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit save draft queue: %w", err)
	}
	return GetQueueByID(queueID)
}

// DeleteQueue explicitly discards a draft or deletes a saved queue.
func DeleteQueue(queueID int, revision int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return fmt.Errorf("begin delete queue: %w", err)
	}
	defer tx.Rollback()

	if _, err := queueMetaForRevisionTx(tx, queueID, revision); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE queue_app_state
		SET active_queue_id = NULL, last_expired_queue_id = NULL, last_expired_at = NULL
		WHERE id = 1 AND active_queue_id = ?
	`, queueID); err != nil {
		return fmt.Errorf("clear deleted active queue: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM queues WHERE id = ?", queueID); err != nil {
		return fmt.Errorf("delete queue: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete queue: %w", err)
	}
	return nil
}

// AddQueueItems inserts one row for every song occurrence, preserving duplicates.
func AddQueueItems(input AddQueueItemsInput) (*Queue, error) {
	if len(input.SongIDs) == 0 {
		return nil, newQueueError(QueueErrorInvalid, "at least one song is required")
	}
	if input.Placement == "" {
		input.Placement = QueueItemPlacementEnd
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin add queue items: %w", err)
	}
	defer tx.Rollback()

	if _, err := queueMetaForRevisionTx(tx, input.QueueID, input.Revision); err != nil {
		return nil, err
	}
	if err := validateSongIDsTx(tx, input.SongIDs); err != nil {
		return nil, err
	}

	existing, err := queuedEntryPositionsTx(tx, input.QueueID)
	if err != nil {
		return nil, err
	}
	insertAt, err := resolveQueueInsertionIndex(input.Placement, input.AnchorEntryID, existing)
	if err != nil {
		return nil, err
	}

	newEntryIDs := make([]int, 0, len(input.SongIDs))
	for offset, songID := range input.SongIDs {
		result, err := tx.Exec(`
			INSERT INTO queue_entries (queue_id, song_id, state, queue_position)
			VALUES (?, ?, 'queued', ?)
		`, input.QueueID, songID, len(existing)+offset)
		if err != nil {
			return nil, fmt.Errorf("insert queue item: %w", err)
		}
		entryID, err := result.LastInsertId()
		if err != nil {
			return nil, fmt.Errorf("read queue entry id: %w", err)
		}
		newEntryIDs = append(newEntryIDs, int(entryID))
	}

	orderedEntryIDs := make([]int, 0, len(existing)+len(newEntryIDs))
	for _, entry := range existing[:insertAt] {
		orderedEntryIDs = append(orderedEntryIDs, entry.ID)
	}
	orderedEntryIDs = append(orderedEntryIDs, newEntryIDs...)
	for _, entry := range existing[insertAt:] {
		orderedEntryIDs = append(orderedEntryIDs, entry.ID)
	}
	if err := setQueuedOrderTx(tx, input.QueueID, orderedEntryIDs); err != nil {
		return nil, err
	}
	if err := bumpQueueContentTx(tx, input.QueueID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit add queue items: %w", err)
	}
	return GetQueueByID(input.QueueID)
}

// RemoveQueueEntry removes one exact occurrence. Removing the current head is
// destructive; the delete trigger promotes the next queued occurrence without
// adding the removed one to history.
func RemoveQueueEntry(queueID int, entryID int, revision int64) (*Queue, error) {
	if entryID <= 0 {
		return nil, newQueueError(QueueErrorNotFound, "queue entry not found")
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin remove queue item: %w", err)
	}
	defer tx.Rollback()

	if _, err := queueMetaForRevisionTx(tx, queueID, revision); err != nil {
		return nil, err
	}
	var state string
	err = tx.QueryRow(`
		SELECT state
		FROM queue_entries
		WHERE id = ? AND queue_id = ?
	`, entryID, queueID).Scan(&state)
	if err == sql.ErrNoRows {
		return nil, newQueueError(QueueErrorNotFound, "queue entry not found")
	}
	if err != nil {
		return nil, fmt.Errorf("load queue entry: %w", err)
	}
	if state != "queued" {
		return nil, newQueueError(QueueErrorInvalid, "history entries cannot be removed from the remaining queue")
	}
	if _, err := tx.Exec("DELETE FROM queue_entries WHERE id = ?", entryID); err != nil {
		return nil, fmt.Errorf("remove queue entry: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit remove queue item: %w", err)
	}
	return GetQueueByID(queueID)
}

// ReorderQueueEntries reorders only all upcoming occurrences. The queued head,
// when present, is validated and pinned at position zero.
func ReorderQueueEntries(input ReorderQueueInput) (*Queue, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin reorder queue: %w", err)
	}
	defer tx.Rollback()

	if _, err := queueMetaForRevisionTx(tx, input.QueueID, input.Revision); err != nil {
		return nil, err
	}
	existing, err := queuedEntryPositionsTx(tx, input.QueueID)
	if err != nil {
		return nil, err
	}

	start := 0
	orderedEntryIDs := make([]int, 0, len(existing))
	if len(existing) > 0 && existing[0].Position == 0 {
		for _, id := range input.EntryIDs {
			if id == existing[0].ID {
				return nil, newQueueError(QueueErrorInvalid, "the current queue entry is pinned and cannot be reordered")
			}
		}
		orderedEntryIDs = append(orderedEntryIDs, existing[0].ID)
		start = 1
	}
	if len(input.EntryIDs) != len(existing)-start {
		return nil, newQueueError(QueueErrorInvalid, "entry ids must contain every upcoming queue entry exactly once")
	}

	expected := make(map[int]bool, len(existing)-start)
	for _, entry := range existing[start:] {
		expected[entry.ID] = true
	}
	seen := make(map[int]bool, len(input.EntryIDs))
	for _, entryID := range input.EntryIDs {
		if !expected[entryID] || seen[entryID] {
			return nil, newQueueError(QueueErrorInvalid, "entry ids must contain every upcoming queue entry exactly once")
		}
		seen[entryID] = true
		orderedEntryIDs = append(orderedEntryIDs, entryID)
	}
	if err := setQueuedOrderTx(tx, input.QueueID, orderedEntryIDs); err != nil {
		return nil, err
	}
	if err := bumpQueueContentTx(tx, input.QueueID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit reorder queue: %w", err)
	}
	return GetQueueByID(input.QueueID)
}

// AdvanceQueue consumes the expected head into history and resets the resume
// position for the new head.
func AdvanceQueue(input AdvanceQueueInput) (*Queue, error) {
	if input.ExpectedEntryID <= 0 {
		return nil, newQueueError(QueueErrorInvalid, "expected current entry is required")
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin advance queue: %w", err)
	}
	defer tx.Rollback()

	meta, err := queueMetaForRevisionTx(tx, input.QueueID, input.Revision)
	if err != nil {
		return nil, err
	}
	head, err := queueHeadTx(tx, input.QueueID)
	if err != nil {
		return nil, err
	}
	if head == nil {
		return nil, newQueueError(QueueErrorInvalid, "queue has no current entry")
	}
	if head.ID != input.ExpectedEntryID {
		return nil, newQueueError(QueueErrorConflict, "the expected queue head is no longer current")
	}

	var nextHistorySequence int
	if err := tx.QueryRow(`
		SELECT COALESCE(MAX(history_sequence), -1) + 1
		FROM queue_entries
		WHERE queue_id = ? AND state = 'history'
	`, input.QueueID).Scan(&nextHistorySequence); err != nil {
		return nil, fmt.Errorf("load queue history sequence: %w", err)
	}
	if _, err := tx.Exec(`
		UPDATE queue_entries
		SET state = 'history', queue_position = NULL, history_sequence = ?,
			moved_to_history_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, nextHistorySequence, head.ID); err != nil {
		return nil, fmt.Errorf("move queue head to history: %w", err)
	}
	if err := normalizeQueuedPositionsTx(tx, input.QueueID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`
		UPDATE queue_playback_state
		SET resume_position_ms = 0, updated_at = CURRENT_TIMESTAMP
		WHERE queue_id = ?
	`, input.QueueID); err != nil {
		return nil, fmt.Errorf("reset advanced queue playback state: %w", err)
	}
	if meta.Kind == QueueKindSaved {
		if err := trimQueueHistoryTx(tx, input.QueueID, 3); err != nil {
			return nil, err
		}
	}
	if err := bumpQueueContentTx(tx, input.QueueID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit advance queue: %w", err)
	}
	return GetQueueByID(input.QueueID)
}

// PreviousQueue restores the newest history occurrence before the current head.
func PreviousQueue(input PreviousQueueInput) (*PreviousQueueResult, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin previous queue: %w", err)
	}
	defer tx.Rollback()

	if _, err := queueMetaForRevisionTx(tx, input.QueueID, input.Revision); err != nil {
		return nil, err
	}
	existing, err := queuedEntryPositionsTx(tx, input.QueueID)
	if err != nil {
		return nil, err
	}
	if input.ExpectedEntryID != nil {
		if len(existing) == 0 || existing[0].ID != *input.ExpectedEntryID {
			return nil, newQueueError(QueueErrorConflict, "the expected queue head is no longer current")
		}
	}

	var historyEntryID int
	err = tx.QueryRow(`
		SELECT id
		FROM queue_entries
		WHERE queue_id = ? AND state = 'history'
		ORDER BY history_sequence DESC
		LIMIT 1
	`, input.QueueID).Scan(&historyEntryID)
	if err == sql.ErrNoRows {
		if err := touchQueueActivityTx(tx, input.QueueID); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit previous queue without history: %w", err)
		}
		queue, err := GetQueueByID(input.QueueID)
		if err != nil {
			return nil, err
		}
		return &PreviousQueueResult{Queue: queue, Restored: false}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load newest queue history entry: %w", err)
	}

	if _, err := tx.Exec(`
		UPDATE queue_entries
		SET queue_position = queue_position + 1000000
		WHERE queue_id = ? AND state = 'queued'
	`, input.QueueID); err != nil {
		return nil, fmt.Errorf("stage queue previous transition: %w", err)
	}
	if _, err := tx.Exec(`
		UPDATE queue_entries
		SET state = 'queued', queue_position = 0, history_sequence = NULL,
			moved_to_history_at = NULL
		WHERE id = ?
	`, historyEntryID); err != nil {
		return nil, fmt.Errorf("restore queue history entry: %w", err)
	}
	for _, entry := range existing {
		if _, err := tx.Exec(`
			UPDATE queue_entries
			SET queue_position = ?
			WHERE id = ?
		`, entry.Position+1, entry.ID); err != nil {
			return nil, fmt.Errorf("place previous queue entry: %w", err)
		}
	}
	if _, err := tx.Exec(`
		UPDATE queue_playback_state
		SET resume_position_ms = 0, updated_at = CURRENT_TIMESTAMP
		WHERE queue_id = ?
	`, input.QueueID); err != nil {
		return nil, fmt.Errorf("reset previous queue playback state: %w", err)
	}
	if err := bumpQueueContentTx(tx, input.QueueID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit previous queue: %w", err)
	}
	queue, err := GetQueueByID(input.QueueID)
	if err != nil {
		return nil, err
	}
	return &PreviousQueueResult{Queue: queue, Restored: true}, nil
}

// UpdateQueuePlaybackState persists a non-negative resume point for the known
// current head. It intentionally does not alter content_revision.
func UpdateQueuePlaybackState(input PlaybackStateInput) (*Queue, error) {
	if input.ExpectedEntryID <= 0 {
		return nil, newQueueError(QueueErrorInvalid, "expected current entry is required")
	}
	if input.ResumePositionMS < 0 {
		return nil, newQueueError(QueueErrorInvalid, "resume position must be non-negative")
	}

	tx, err := DB.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin update queue playback state: %w", err)
	}
	defer tx.Rollback()

	if _, err := queueMetaForRevisionTx(tx, input.QueueID, input.Revision); err != nil {
		return nil, err
	}
	var currentEntryID int
	var durationSeconds *int
	err = tx.QueryRow(`
		SELECT qe.id, CASE WHEN s.duration > 0 THEN s.duration END
		FROM queue_entries qe
		INNER JOIN songs s ON s.id = qe.song_id
		WHERE qe.queue_id = ? AND qe.state = 'queued' AND qe.queue_position = 0
	`, input.QueueID).Scan(&currentEntryID, &durationSeconds)
	if err == sql.ErrNoRows {
		return nil, newQueueError(QueueErrorInvalid, "queue has no current entry")
	}
	if err != nil {
		return nil, fmt.Errorf("load queue playback head: %w", err)
	}
	if currentEntryID != input.ExpectedEntryID {
		return nil, newQueueError(QueueErrorConflict, "the expected queue head is no longer current")
	}
	// Compare whole seconds and the remainder to avoid overflowing duration*1000.
	if durationSeconds != nil && (input.ResumePositionMS/1000 > *durationSeconds ||
		(input.ResumePositionMS/1000 == *durationSeconds && input.ResumePositionMS%1000 != 0)) {
		return nil, newQueueError(QueueErrorInvalid, "resume position exceeds the current track duration")
	}
	if _, err := tx.Exec(`
		INSERT INTO queue_playback_state (queue_id, resume_position_ms, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(queue_id) DO UPDATE SET
			resume_position_ms = excluded.resume_position_ms,
			updated_at = excluded.updated_at
	`, input.QueueID, input.ResumePositionMS); err != nil {
		return nil, fmt.Errorf("persist queue playback state: %w", err)
	}
	if err := touchQueueActivityTx(tx, input.QueueID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit queue playback state: %w", err)
	}
	return GetQueueByID(input.QueueID)
}

func getQueueSummaryByID(queueID int) (QueueSummary, error) {
	var summary QueueSummary
	summaryScanner := newQueueSummaryScanner(&summary)
	err := DB.QueryRow(`
		SELECT q.id, q.kind, q.name, q.is_main, q.source_kind, q.source_id,
			q.source_display, q.content_revision, q.created_at, q.updated_at,
			q.last_activity_at, q.saved_at,
			COALESCE(SUM(CASE WHEN qe.state = 'queued' THEN 1 ELSE 0 END), 0),
			`+queuedDurationSQL+`,
			COALESCE(SUM(CASE WHEN qe.state = 'history' THEN 1 ELSE 0 END), 0),
			CASE WHEN app.active_queue_id = q.id THEN 1 ELSE 0 END
		FROM queues q
		LEFT JOIN queue_entries qe ON qe.queue_id = q.id
		LEFT JOIN songs s ON s.id = qe.song_id
		LEFT JOIN queue_app_state app ON app.id = 1
		WHERE q.id = ?
		GROUP BY q.id
	`, queueID).Scan(summaryScanner.destinations()...)
	if err == sql.ErrNoRows {
		return summary, newQueueError(QueueErrorNotFound, "queue not found")
	}
	if err != nil {
		return summary, fmt.Errorf("load queue summary: %w", err)
	}
	summaryScanner.apply()
	return summary, nil
}

// scanQueueSummary scans the shared list/detail summary columns.
func scanQueueSummary(scanner interface{ Scan(...interface{}) error }) (QueueSummary, error) {
	var summary QueueSummary
	summaryScanner := newQueueSummaryScanner(&summary)
	if err := scanner.Scan(summaryScanner.destinations()...); err != nil {
		return summary, err
	}
	summaryScanner.apply()
	return summary, nil
}

type queueSummaryScanner struct {
	summary       *QueueSummary
	name          sql.NullString
	sourceKind    sql.NullString
	sourceID      sql.NullInt64
	sourceDisplay sql.NullString
	savedAt       sql.NullTime
	isMain        int
	isActive      int
}

func newQueueSummaryScanner(summary *QueueSummary) *queueSummaryScanner {
	return &queueSummaryScanner{summary: summary}
}

func (scanner *queueSummaryScanner) destinations() []interface{} {
	return []interface{}{
		&scanner.summary.ID,
		&scanner.summary.Kind,
		&scanner.name,
		&scanner.isMain,
		&scanner.sourceKind,
		&scanner.sourceID,
		&scanner.sourceDisplay,
		&scanner.summary.ContentRevision,
		&scanner.summary.CreatedAt,
		&scanner.summary.UpdatedAt,
		&scanner.summary.LastActivityAt,
		&scanner.savedAt,
		&scanner.summary.ItemCount,
		&scanner.summary.Duration,
		&scanner.summary.HistoryCount,
		&scanner.isActive,
	}
}

func (scanner *queueSummaryScanner) apply() {
	scanner.summary.Name = nullableString(scanner.name)
	scanner.summary.SourceKind = nullableString(scanner.sourceKind)
	scanner.summary.SourceID = nullableInt(scanner.sourceID)
	scanner.summary.SourceDisplay = nullableString(scanner.sourceDisplay)
	scanner.summary.SavedAt = nullableTime(scanner.savedAt)
	scanner.summary.IsMain = scanner.isMain != 0
	scanner.summary.IsActive = scanner.isActive != 0
}

func nullableString(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	result := value.String
	return &result
}

func nullableInt(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	result := int(value.Int64)
	return &result
}

func nullableTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	result := value.Time
	return &result
}

// getQueuedEntries fetches all base songs in one ordered query, then batches all
// relations by song id before copying each hydrated song to its queue occurrence.
func getQueuedEntries(queueID int) ([]QueueEntry, error) {
	rows, err := DB.Query(`
		SELECT qe.id, qe.queue_position,
			s.id, s.path, s.title, s.album_id, s.track_number,
			CASE WHEN s.duration > 0 THEN s.duration END, s.disc_number, s.total_discs, s.original_date,
			s.record_label, s.release_type, s.release_country,
			s.bpm, s.bpm_source, s.play_count,
			s.created_at, al.name, al.year, al.genre
		FROM queue_entries qe
		INNER JOIN songs s ON s.id = qe.song_id
		INNER JOIN albums al ON al.id = s.album_id
		WHERE qe.queue_id = ? AND qe.state = 'queued'
		ORDER BY qe.queue_position
	`, queueID)
	if err != nil {
		return nil, fmt.Errorf("query queue entries: %w", err)
	}
	defer rows.Close()

	type queuedSong struct {
		entryID  int
		position int
		songID   int
	}
	queuedSongs := make([]queuedSong, 0)
	songsByID := make(map[int]*Song)
	for rows.Next() {
		entryID, position, song, err := scanQueueEntrySongRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan queue entry: %w", err)
		}
		if _, exists := songsByID[song.ID]; !exists {
			songCopy := song
			songsByID[song.ID] = &songCopy
		}
		queuedSongs = append(queuedSongs, queuedSong{entryID: entryID, position: position, songID: song.ID})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate queue entries: %w", err)
	}
	if len(queuedSongs) == 0 {
		return []QueueEntry{}, nil
	}

	songIDs := make([]int, 0, len(songsByID))
	for songID := range songsByID {
		songIDs = append(songIDs, songID)
	}
	if err := hydrateQueueSongs(songIDs, songsByID); err != nil {
		return nil, err
	}

	entries := make([]QueueEntry, 0, len(queuedSongs))
	for _, queued := range queuedSongs {
		song := songsByID[queued.songID]
		if song == nil {
			return nil, fmt.Errorf("queue entry %d references an unavailable song", queued.entryID)
		}
		entries = append(entries, QueueEntry{
			EntryID:  queued.entryID,
			Position: queued.position,
			Song:     *song,
		})
	}
	return entries, nil
}

func scanQueueEntrySongRow(scanner interface{ Scan(...interface{}) error }) (int, int, Song, error) {
	var entryID int
	var position int
	var song Song
	var genre sql.NullString
	var originalDate sql.NullString
	var recordLabel sql.NullString
	var releaseType sql.NullString
	var releaseCountry sql.NullString
	var bpm sql.NullFloat64
	var bpmSource sql.NullString

	err := scanner.Scan(
		&entryID, &position,
		&song.ID, &song.Path, &song.Title, &song.AlbumID, &song.TrackNumber,
		&song.Duration, &song.DiscNumber, &song.TotalDiscs,
		&originalDate, &recordLabel, &releaseType, &releaseCountry,
		&bpm, &bpmSource, &song.PlayCount,
		&song.CreatedAt, &song.Album, &song.Year, &genre,
	)
	if err != nil {
		return 0, 0, song, err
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
	return entryID, position, song, nil
}

func hydrateQueueSongs(songIDs []int, songsByID map[int]*Song) error {
	for _, song := range songsByID {
		song.PrimaryArtists = []Artist{}
		song.FeaturedArtists = []Artist{}
		song.Producers = []Artist{}
		song.Engineers = []Artist{}
		song.Composers = []Artist{}
		song.Lyricists = []Artist{}
		song.Languages = []string{}
	}

	placeholders := sqlPlaceholders(len(songIDs))
	args := integerQueryArguments(songIDs)
	if err := hydrateQueueSongArtists(placeholders, args, songsByID); err != nil {
		return err
	}
	if err := hydrateQueueSongCredits(placeholders, args, songsByID); err != nil {
		return err
	}
	if err := hydrateQueueSongLanguages(placeholders, args, songsByID); err != nil {
		return err
	}
	return nil
}

func hydrateQueueSongArtists(placeholders string, args []interface{}, songsByID map[int]*Song) error {
	rows, err := DB.Query(`
		SELECT sa.song_id, a.id, a.name, a.sort_name, sa.is_primary
		FROM song_artists sa
		INNER JOIN artists a ON a.id = sa.artist_id
		WHERE sa.song_id IN (`+placeholders+`)
		ORDER BY sa.song_id, sa.is_primary DESC, sa.position
	`, args...)
	if err != nil {
		return fmt.Errorf("batch queue song artists: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var songID int
		var artist Artist
		var isPrimary bool
		if err := rows.Scan(&songID, &artist.ID, &artist.Name, &artist.SortName, &isPrimary); err != nil {
			return fmt.Errorf("scan queue song artist: %w", err)
		}
		song := songsByID[songID]
		if song == nil {
			continue
		}
		if isPrimary {
			song.PrimaryArtists = append(song.PrimaryArtists, artist)
		} else {
			song.FeaturedArtists = append(song.FeaturedArtists, artist)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate queue song artists: %w", err)
	}
	return nil
}

func hydrateQueueSongCredits(placeholders string, args []interface{}, songsByID map[int]*Song) error {
	creditQueries := []struct {
		query string
		apply func(*Song, Artist)
	}{
		{
			query: `SELECT sp.song_id, a.id, a.name, a.sort_name
				FROM song_producers sp INNER JOIN artists a ON a.id = sp.artist_id
				WHERE sp.song_id IN (` + placeholders + `) ORDER BY sp.song_id, sp.position`,
			apply: func(song *Song, artist Artist) { song.Producers = append(song.Producers, artist) },
		},
		{
			query: `SELECT se.song_id, a.id, a.name, a.sort_name
				FROM song_engineers se INNER JOIN artists a ON a.id = se.artist_id
				WHERE se.song_id IN (` + placeholders + `) ORDER BY se.song_id, se.position`,
			apply: func(song *Song, artist Artist) { song.Engineers = append(song.Engineers, artist) },
		},
		{
			query: `SELECT sc.song_id, a.id, a.name, a.sort_name
				FROM song_composers sc INNER JOIN artists a ON a.id = sc.artist_id
				WHERE sc.song_id IN (` + placeholders + `) ORDER BY sc.song_id, sc.position`,
			apply: func(song *Song, artist Artist) { song.Composers = append(song.Composers, artist) },
		},
		{
			query: `SELECT sl.song_id, a.id, a.name, a.sort_name
				FROM song_lyricists sl INNER JOIN artists a ON a.id = sl.artist_id
				WHERE sl.song_id IN (` + placeholders + `) ORDER BY sl.song_id, sl.position`,
			apply: func(song *Song, artist Artist) { song.Lyricists = append(song.Lyricists, artist) },
		},
	}

	for _, credit := range creditQueries {
		rows, err := DB.Query(credit.query, args...)
		if err != nil {
			return fmt.Errorf("batch queue song credits: %w", err)
		}
		for rows.Next() {
			var songID int
			var artist Artist
			if err := rows.Scan(&songID, &artist.ID, &artist.Name, &artist.SortName); err != nil {
				rows.Close()
				return fmt.Errorf("scan queue song credit: %w", err)
			}
			if song := songsByID[songID]; song != nil {
				credit.apply(song, artist)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("iterate queue song credits: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close queue song credits: %w", err)
		}
	}
	return nil
}

func hydrateQueueSongLanguages(placeholders string, args []interface{}, songsByID map[int]*Song) error {
	rows, err := DB.Query(`
		SELECT song_id, language
		FROM song_languages
		WHERE song_id IN (`+placeholders+`)
		ORDER BY song_id, position
	`, args...)
	if err != nil {
		return fmt.Errorf("batch queue song languages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var songID int
		var language string
		if err := rows.Scan(&songID, &language); err != nil {
			return fmt.Errorf("scan queue song language: %w", err)
		}
		if song := songsByID[songID]; song != nil {
			song.Languages = append(song.Languages, language)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate queue song languages: %w", err)
	}
	return nil
}

func queueMetaForRevisionTx(tx *sql.Tx, queueID int, revision int64) (queueMeta, error) {
	if queueID <= 0 {
		return queueMeta{}, newQueueError(QueueErrorNotFound, "queue not found")
	}
	if revision < 0 {
		return queueMeta{}, newQueueError(QueueErrorInvalid, "queue revision must be non-negative")
	}

	var meta queueMeta
	err := tx.QueryRow(`
		SELECT kind, content_revision
		FROM queues
		WHERE id = ?
	`, queueID).Scan(&meta.Kind, &meta.Revision)
	if err == sql.ErrNoRows {
		return queueMeta{}, newQueueError(QueueErrorNotFound, "queue not found")
	}
	if err != nil {
		return queueMeta{}, fmt.Errorf("load queue for mutation: %w", err)
	}
	if meta.Revision != revision {
		return queueMeta{}, newQueueError(QueueErrorConflict, "queue contents changed; refresh and try again")
	}
	return meta, nil
}

func queuedEntryPositionsTx(tx *sql.Tx, queueID int) ([]queuedEntryPosition, error) {
	rows, err := tx.Query(`
		SELECT id, queue_position
		FROM queue_entries
		WHERE queue_id = ? AND state = 'queued'
		ORDER BY queue_position
	`, queueID)
	if err != nil {
		return nil, fmt.Errorf("query queued entries: %w", err)
	}
	defer rows.Close()

	entries := make([]queuedEntryPosition, 0)
	for rows.Next() {
		var entry queuedEntryPosition
		if err := rows.Scan(&entry.ID, &entry.Position); err != nil {
			return nil, fmt.Errorf("scan queued entry: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate queued entries: %w", err)
	}
	return entries, nil
}

func queueHeadTx(tx *sql.Tx, queueID int) (*queuedEntryPosition, error) {
	var entry queuedEntryPosition
	err := tx.QueryRow(`
		SELECT id, queue_position
		FROM queue_entries
		WHERE queue_id = ? AND state = 'queued' AND queue_position = 0
	`, queueID).Scan(&entry.ID, &entry.Position)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load queue head: %w", err)
	}
	return &entry, nil
}

func resolveQueueInsertionIndex(
	placement QueueItemPlacement,
	anchorEntryID *int,
	existing []queuedEntryPosition,
) (int, error) {
	switch placement {
	case QueueItemPlacementEnd:
		if anchorEntryID != nil {
			return 0, newQueueError(QueueErrorInvalid, "end placement cannot include an entry anchor")
		}
		return len(existing), nil
	case QueueItemPlacementNext:
		if anchorEntryID != nil {
			return 0, newQueueError(QueueErrorInvalid, "next placement cannot include an entry anchor")
		}
		if len(existing) == 0 {
			return 0, newQueueError(QueueErrorInvalid, "Play Next requires a queue with a current entry")
		}
		return 1, nil
	case QueueItemPlacementAfter, QueueItemPlacementAnchor:
		if anchorEntryID == nil || *anchorEntryID <= 0 {
			return 0, newQueueError(QueueErrorInvalid, "an entry anchor is required for anchored placement")
		}
		for index, entry := range existing {
			if entry.ID == *anchorEntryID {
				return index + 1, nil
			}
		}
		return 0, newQueueError(QueueErrorInvalid, "entry anchor is not in the target queue")
	default:
		return 0, newQueueError(QueueErrorInvalid, "invalid queue item placement")
	}
}

func setQueuedOrderTx(tx *sql.Tx, queueID int, orderedEntryIDs []int) error {
	if _, err := tx.Exec(`
		UPDATE queue_entries
		SET queue_position = queue_position + 1000000
		WHERE queue_id = ? AND state = 'queued'
	`, queueID); err != nil {
		return fmt.Errorf("stage queue order: %w", err)
	}
	for position, entryID := range orderedEntryIDs {
		result, err := tx.Exec(`
			UPDATE queue_entries
			SET queue_position = ?
			WHERE id = ? AND queue_id = ? AND state = 'queued'
		`, position, entryID, queueID)
		if err != nil {
			return fmt.Errorf("set queue entry position: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("read queue order update count: %w", err)
		}
		if affected != 1 {
			return newQueueError(QueueErrorInvalid, "entry ids do not belong to the target queue")
		}
	}
	return nil
}

func normalizeQueuedPositionsTx(tx *sql.Tx, queueID int) error {
	entries, err := queuedEntryPositionsTx(tx, queueID)
	if err != nil {
		return err
	}
	orderedEntryIDs := make([]int, 0, len(entries))
	for _, entry := range entries {
		orderedEntryIDs = append(orderedEntryIDs, entry.ID)
	}
	return setQueuedOrderTx(tx, queueID, orderedEntryIDs)
}

func trimQueueHistoryTx(tx *sql.Tx, queueID int, maxEntries int) error {
	rows, err := tx.Query(`
		SELECT id
		FROM queue_entries
		WHERE queue_id = ? AND state = 'history'
		ORDER BY history_sequence DESC
	`, queueID)
	if err != nil {
		return fmt.Errorf("query queue history for trimming: %w", err)
	}
	defer rows.Close()

	entryIDs := make([]int, 0)
	for rows.Next() {
		var entryID int
		if err := rows.Scan(&entryID); err != nil {
			return fmt.Errorf("scan queue history for trimming: %w", err)
		}
		entryIDs = append(entryIDs, entryID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate queue history for trimming: %w", err)
	}
	if len(entryIDs) <= maxEntries {
		return nil
	}
	for _, entryID := range entryIDs[maxEntries:] {
		if _, err := tx.Exec("DELETE FROM queue_entries WHERE id = ?", entryID); err != nil {
			return fmt.Errorf("trim queue history: %w", err)
		}
	}
	return nil
}

func bumpQueueContentTx(tx *sql.Tx, queueID int) error {
	if _, err := tx.Exec(`
		UPDATE queues
		SET content_revision = content_revision + 1,
			updated_at = CURRENT_TIMESTAMP,
			last_activity_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, queueID); err != nil {
		return fmt.Errorf("update queue revision: %w", err)
	}
	return nil
}

func touchQueueActivityTx(tx *sql.Tx, queueID int) error {
	if _, err := tx.Exec(`
		UPDATE queues
		SET last_activity_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, queueID); err != nil {
		return fmt.Errorf("update queue activity: %w", err)
	}
	return nil
}

func validateSongIDsTx(tx *sql.Tx, songIDs []int) error {
	if len(songIDs) == 0 {
		return newQueueError(QueueErrorInvalid, "at least one song is required")
	}
	uniqueSongIDs := make([]int, 0, len(songIDs))
	seen := make(map[int]bool, len(songIDs))
	for _, songID := range songIDs {
		if songID <= 0 {
			return newQueueError(QueueErrorNotFound, "song not found")
		}
		if !seen[songID] {
			seen[songID] = true
			uniqueSongIDs = append(uniqueSongIDs, songID)
		}
	}
	placeholders := sqlPlaceholders(len(uniqueSongIDs))
	args := integerQueryArguments(uniqueSongIDs)
	var count int
	if err := tx.QueryRow("SELECT COUNT(*) FROM songs WHERE id IN ("+placeholders+")", args...).Scan(&count); err != nil {
		return fmt.Errorf("validate queue songs: %w", err)
	}
	if count != len(uniqueSongIDs) {
		return newQueueError(QueueErrorNotFound, "song not found")
	}
	return nil
}

func draftSongIDsFromStart(input CreateDraftQueueInput) ([]int, error) {
	if len(input.SongIDs) == 0 {
		return nil, newQueueError(QueueErrorInvalid, "a draft source must contain at least one song")
	}
	if input.StartIndex != nil && input.StartSongID != nil {
		return nil, newQueueError(QueueErrorInvalid, "provide either a start index or a start song id, not both")
	}
	startIndex := 0
	if input.StartIndex != nil {
		startIndex = *input.StartIndex
		if startIndex < 0 || startIndex >= len(input.SongIDs) {
			return nil, newQueueError(QueueErrorInvalid, "start index is outside the ordered source")
		}
	}
	if input.StartSongID != nil {
		if *input.StartSongID <= 0 {
			return nil, newQueueError(QueueErrorNotFound, "song not found")
		}
		matches := 0
		for index, songID := range input.SongIDs {
			if songID == *input.StartSongID {
				startIndex = index
				matches++
			}
		}
		if matches == 0 {
			return nil, newQueueError(QueueErrorInvalid, "selected song is outside the ordered source")
		}
		if matches > 1 {
			return nil, newQueueError(QueueErrorInvalid, "duplicate source songs require an explicit start index")
		}
	}
	return append([]int(nil), input.SongIDs[startIndex:]...), nil
}

func requiredQueueName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", newQueueError(QueueErrorInvalid, "queue name is required")
	}
	return trimmed, nil
}

func sqlPlaceholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

func integerQueryArguments(values []int) []interface{} {
	arguments := make([]interface{}, 0, len(values))
	for _, value := range values {
		arguments = append(arguments, value)
	}
	return arguments
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func queueErrorCode(err error) QueueErrorCode {
	queueError, ok := err.(*QueueError)
	if !ok {
		return ""
	}
	return queueError.Code
}
