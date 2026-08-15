package models

import (
	"testing"
	"time"
)

func insertQueueTestSongs(t *testing.T, count int) []int {
	t.Helper()
	albumID := insertTestAlbumForHistory(t, "Queue test album")
	songIDs := make([]int, 0, count)
	for index := 0; index < count; index++ {
		songIDs = append(songIDs, insertTestSong(
			t,
			"/music/queue-test-"+string(rune('a'+index))+".mp3",
			"Queue test song "+string(rune('A'+index)),
			albumID,
			index+1,
			180+index,
			"",
		))
	}
	return songIDs
}

func queueErrorCodeForTest(t *testing.T, err error) QueueErrorCode {
	t.Helper()
	queueError, ok := err.(*QueueError)
	if !ok {
		t.Fatalf("error = %v, want QueueError", err)
	}
	return queueError.Code
}

func intPointer(value int) *int {
	return &value
}

func boolPointer(value bool) *bool {
	return &value
}

func stringPointer(value string) *string {
	return &value
}

func TestDraftQueueStartsAtSelectedSourceOccurrenceAndPreservesDuplicates(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 2)
	startIndex := 1
	queue, err := CreateDraftQueue(CreateDraftQueueInput{
		SourceKind:    "album",
		SourceID:      intPointer(42),
		SourceDisplay: "Queue test album",
		SongIDs:       []int{songIDs[0], songIDs[1], songIDs[0]},
		StartIndex:    &startIndex,
	})
	if err != nil {
		t.Fatalf("CreateDraftQueue failed: %v", err)
	}
	if queue.Kind != QueueKindDraft || !queue.IsActive {
		t.Fatalf("queue kind/active = %q/%t, want draft/true", queue.Kind, queue.IsActive)
	}
	if len(queue.Entries) != 2 {
		t.Fatalf("remaining entry count = %d, want 2", len(queue.Entries))
	}
	if queue.Entries[0].Song.ID != songIDs[1] || queue.Entries[1].Song.ID != songIDs[0] {
		t.Fatalf("source suffix = [%d, %d], want [%d, %d]", queue.Entries[0].Song.ID, queue.Entries[1].Song.ID, songIDs[1], songIDs[0])
	}
	if queue.Entries[0].EntryID == queue.Entries[1].EntryID {
		t.Fatal("duplicate song occurrences must receive distinct entry ids")
	}

	active, err := GetActiveQueue()
	if err != nil {
		t.Fatalf("GetActiveQueue failed: %v", err)
	}
	if active == nil || active.ID != queue.ID {
		t.Fatalf("active queue = %#v, want draft %d", active, queue.ID)
	}
}

func TestSavedQueueNameAndMainConstraints(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	if _, err := CreateSavedQueue("   "); err == nil || queueErrorCodeForTest(t, err) != QueueErrorInvalid {
		t.Fatalf("blank saved queue name error = %v, want invalid QueueError", err)
	}

	first, err := CreateSavedQueue("First")
	if err != nil {
		t.Fatalf("CreateSavedQueue First failed: %v", err)
	}
	second, err := CreateSavedQueue("Second")
	if err != nil {
		t.Fatalf("CreateSavedQueue Second failed: %v", err)
	}

	first, err = UpdateQueue(first.ID, QueueUpdateInput{IsMain: boolPointer(true), Revision: first.ContentRevision})
	if err != nil {
		t.Fatalf("set first Main failed: %v", err)
	}
	second, err = UpdateQueue(second.ID, QueueUpdateInput{IsMain: boolPointer(true), Revision: second.ContentRevision})
	if err != nil {
		t.Fatalf("set second Main failed: %v", err)
	}

	queues, err := GetQueues(false)
	if err != nil {
		t.Fatalf("GetQueues failed: %v", err)
	}
	mainCount := 0
	for _, queue := range queues {
		if queue.IsMain {
			mainCount++
			if queue.ID != second.ID {
				t.Fatalf("Main queue id = %d, want %d", queue.ID, second.ID)
			}
		}
	}
	if mainCount != 1 {
		t.Fatalf("Main queue count = %d, want 1", mainCount)
	}
	if first.ContentRevision == 0 || second.ContentRevision == 0 {
		t.Fatalf("metadata mutations must advance revisions: first=%d second=%d", first.ContentRevision, second.ContentRevision)
	}
}

func TestQueueAdvancePreviousUsesStableDuplicateIdentity(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 2)
	queue, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: []int{songIDs[0], songIDs[0], songIDs[1]}})
	if err != nil {
		t.Fatalf("CreateDraftQueue failed: %v", err)
	}
	firstID := queue.Entries[0].EntryID
	secondID := queue.Entries[1].EntryID
	thirdID := queue.Entries[2].EntryID

	queue, err = AdvanceQueue(AdvanceQueueInput{
		QueueID: queue.ID, ExpectedEntryID: firstID, Revision: queue.ContentRevision,
	})
	if err != nil {
		t.Fatalf("first AdvanceQueue failed: %v", err)
	}
	queue, err = AdvanceQueue(AdvanceQueueInput{
		QueueID: queue.ID, ExpectedEntryID: secondID, Revision: queue.ContentRevision,
	})
	if err != nil {
		t.Fatalf("second AdvanceQueue failed: %v", err)
	}
	if len(queue.Entries) != 1 || queue.Entries[0].EntryID != thirdID {
		t.Fatalf("queue after advances = %#v, want only third occurrence", queue.Entries)
	}

	previous, err := PreviousQueue(PreviousQueueInput{
		QueueID: queue.ID, ExpectedEntryID: intPointer(thirdID), Revision: queue.ContentRevision,
	})
	if err != nil {
		t.Fatalf("PreviousQueue failed: %v", err)
	}
	if !previous.Restored {
		t.Fatal("PreviousQueue should restore the newest history occurrence")
	}
	if len(previous.Queue.Entries) != 2 || previous.Queue.Entries[0].EntryID != secondID || previous.Queue.Entries[1].EntryID != thirdID {
		t.Fatalf("queue after previous = %#v, want second duplicate then third", previous.Queue.Entries)
	}
}

func TestSavedQueueRetainsOnlyThreeHistoryEntries(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 5)
	queue, err := CreateSavedQueue("Saved history")
	if err != nil {
		t.Fatalf("CreateSavedQueue failed: %v", err)
	}
	queue, err = AddQueueItems(AddQueueItemsInput{
		QueueID: queue.ID, SongIDs: songIDs, Placement: QueueItemPlacementEnd, Revision: queue.ContentRevision,
	})
	if err != nil {
		t.Fatalf("AddQueueItems failed: %v", err)
	}
	for index := 0; index < 4; index++ {
		queue, err = AdvanceQueue(AdvanceQueueInput{
			QueueID: queue.ID, ExpectedEntryID: queue.Entries[0].EntryID, Revision: queue.ContentRevision,
		})
		if err != nil {
			t.Fatalf("AdvanceQueue %d failed: %v", index, err)
		}
	}
	if queue.HistoryCount != 3 {
		t.Fatalf("saved history count = %d, want 3", queue.HistoryCount)
	}
}

func TestQueueItemPlacementAndHeadRemoval(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 3)
	queue, err := CreateSavedQueue("Placement")
	if err != nil {
		t.Fatalf("CreateSavedQueue failed: %v", err)
	}
	queue, err = AddQueueItems(AddQueueItemsInput{
		QueueID: queue.ID, SongIDs: []int{songIDs[0], songIDs[2]}, Placement: QueueItemPlacementEnd, Revision: queue.ContentRevision,
	})
	if err != nil {
		t.Fatalf("add end failed: %v", err)
	}
	queue, err = AddQueueItems(AddQueueItemsInput{
		QueueID: queue.ID, SongIDs: []int{songIDs[1]}, Placement: QueueItemPlacementNext, Revision: queue.ContentRevision,
	})
	if err != nil {
		t.Fatalf("Play Next failed: %v", err)
	}
	if got := []int{queue.Entries[0].Song.ID, queue.Entries[1].Song.ID, queue.Entries[2].Song.ID}; got[0] != songIDs[0] || got[1] != songIDs[1] || got[2] != songIDs[2] {
		t.Fatalf("queue order after Play Next = %v", got)
	}

	headID := queue.Entries[0].EntryID
	queue, err = RemoveQueueEntry(queue.ID, headID, queue.ContentRevision)
	if err != nil {
		t.Fatalf("RemoveQueueEntry head failed: %v", err)
	}
	if queue.HistoryCount != 0 {
		t.Fatalf("head removal history count = %d, want 0", queue.HistoryCount)
	}
	if len(queue.Entries) != 2 || queue.Entries[0].Song.ID != songIDs[1] || queue.Entries[0].Position != 0 {
		t.Fatalf("queue after head removal = %#v, want second song as head", queue.Entries)
	}
}

func TestDraftCleanupClearsActiveQueueAndCascades(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 1)
	draft, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: songIDs})
	if err != nil {
		t.Fatalf("CreateDraftQueue failed: %v", err)
	}
	saved, err := CreateSavedQueue("Keep")
	if err != nil {
		t.Fatalf("CreateSavedQueue failed: %v", err)
	}
	now := time.Date(2026, 8, 10, 20, 0, 0, 0, time.UTC)
	if _, err := DB.Exec("UPDATE queues SET last_activity_at = ? WHERE id = ?", now.Add(-DraftQueueRetention), draft.ID); err != nil {
		t.Fatalf("set draft activity time failed: %v", err)
	}
	if _, err := DB.Exec("UPDATE queues SET last_activity_at = ? WHERE id = ?", now.Add(-DraftQueueRetention+time.Hour), saved.ID); err != nil {
		t.Fatalf("set saved activity time failed: %v", err)
	}

	expired, err := CleanupExpiredDraftQueuesAt(now)
	if err != nil {
		t.Fatalf("CleanupExpiredDraftQueuesAt failed: %v", err)
	}
	if len(expired) != 1 || expired[0] != draft.ID {
		t.Fatalf("expired queue ids = %v, want [%d]", expired, draft.ID)
	}
	if _, err := GetQueueByID(draft.ID); err == nil || queueErrorCodeForTest(t, err) != QueueErrorNotFound {
		t.Fatalf("expired GetQueueByID error = %v, want not found QueueError", err)
	}
	var entryCount int
	if err := DB.QueryRow("SELECT COUNT(*) FROM queue_entries WHERE queue_id = ?", draft.ID).Scan(&entryCount); err != nil {
		t.Fatalf("count queue entries after cleanup: %v", err)
	}
	if entryCount != 0 {
		t.Fatalf("queue entry count after cleanup = %d, want 0", entryCount)
	}
	var playbackStateCount int
	if err := DB.QueryRow("SELECT COUNT(*) FROM queue_playback_state WHERE queue_id = ?", draft.ID).Scan(&playbackStateCount); err != nil {
		t.Fatalf("count queue playback state after cleanup: %v", err)
	}
	if playbackStateCount != 0 {
		t.Fatalf("queue playback state count after cleanup = %d, want 0", playbackStateCount)
	}
	if _, err := GetActiveQueue(); err == nil || queueErrorCodeForTest(t, err) != QueueErrorExpired {
		t.Fatalf("active queue after cleanup error = %v, want expired QueueError", err)
	}
	if _, err := GetQueueByID(saved.ID); err != nil {
		t.Fatalf("saved queue should survive cleanup: %v", err)
	}
}

func TestSongCascadeRepairsQueuedPositionsAndResumeState(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 2)
	queue, err := CreateSavedQueue("Repair")
	if err != nil {
		t.Fatalf("CreateSavedQueue failed: %v", err)
	}
	queue, err = AddQueueItems(AddQueueItemsInput{
		QueueID: queue.ID, SongIDs: []int{songIDs[0], songIDs[1], songIDs[0]}, Placement: QueueItemPlacementEnd, Revision: queue.ContentRevision,
	})
	if err != nil {
		t.Fatalf("AddQueueItems failed: %v", err)
	}
	originalRevision := queue.ContentRevision
	if _, err := DB.Exec("UPDATE queue_playback_state SET resume_position_ms = 3000 WHERE queue_id = ?", queue.ID); err != nil {
		t.Fatalf("set queue resume state failed: %v", err)
	}
	if _, err := DB.Exec("DELETE FROM songs WHERE id = ?", songIDs[0]); err != nil {
		t.Fatalf("delete song failed: %v", err)
	}

	queue, err = GetQueueByID(queue.ID)
	if err != nil {
		t.Fatalf("GetQueueByID failed: %v", err)
	}
	if len(queue.Entries) != 1 || queue.Entries[0].Song.ID != songIDs[1] || queue.Entries[0].Position != 0 {
		t.Fatalf("repaired entries = %#v, want remaining song at position zero", queue.Entries)
	}
	if queue.ResumePositionMS != 0 {
		t.Fatalf("repaired resume position = %d, want 0", queue.ResumePositionMS)
	}
	if queue.ContentRevision <= originalRevision {
		t.Fatalf("revision after song cascade = %d, want > %d", queue.ContentRevision, originalRevision)
	}
}

func TestQueueUpdateRejectsBlankRename(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	queue, err := CreateSavedQueue("Rename")
	if err != nil {
		t.Fatalf("CreateSavedQueue failed: %v", err)
	}
	_, err = UpdateQueue(queue.ID, QueueUpdateInput{Name: stringPointer(" "), Revision: queue.ContentRevision})
	if err == nil || queueErrorCodeForTest(t, err) != QueueErrorInvalid {
		t.Fatalf("blank rename error = %v, want invalid QueueError", err)
	}
}
