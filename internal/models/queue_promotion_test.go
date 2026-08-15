package models

import "testing"

func TestSavingDraftTrimsHistoryAndStopsExpiry(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 5)
	queue, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: songIDs})
	if err != nil {
		t.Fatalf("CreateDraftQueue failed: %v", err)
	}
	for index := 0; index < 4; index++ {
		queue, err = AdvanceQueue(AdvanceQueueInput{
			QueueID:         queue.ID,
			ExpectedEntryID: queue.Entries[0].EntryID,
			Revision:        queue.ContentRevision,
		})
		if err != nil {
			t.Fatalf("AdvanceQueue %d failed: %v", index, err)
		}
	}
	if queue.HistoryCount != 4 {
		t.Fatalf("draft history count = %d, want 4", queue.HistoryCount)
	}

	saved, err := SaveDraftQueue(queue.ID, "Saved session", queue.ContentRevision)
	if err != nil {
		t.Fatalf("SaveDraftQueue failed: %v", err)
	}
	if saved.Kind != QueueKindSaved || saved.Name == nil || *saved.Name != "Saved session" {
		t.Fatalf("saved queue = %#v, want named saved queue", saved.QueueSummary)
	}
	if saved.HistoryCount != 3 {
		t.Fatalf("saved history count = %d, want 3", saved.HistoryCount)
	}
	if saved.SavedAt == nil {
		t.Fatal("saved queue must have saved_at")
	}
}

func TestQueuePlaybackStateRejectsWrongHeadAndInvalidPosition(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	songIDs := insertQueueTestSongs(t, 1)
	queue, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: songIDs})
	if err != nil {
		t.Fatalf("CreateDraftQueue failed: %v", err)
	}

	_, err = UpdateQueuePlaybackState(PlaybackStateInput{
		QueueID:          queue.ID,
		ExpectedEntryID:  queue.Entries[0].EntryID + 1,
		Revision:         queue.ContentRevision,
		ResumePositionMS: 0,
	})
	if err == nil || queueErrorCodeForTest(t, err) != QueueErrorConflict {
		t.Fatalf("wrong expected head error = %v, want conflict QueueError", err)
	}

	_, err = UpdateQueuePlaybackState(PlaybackStateInput{
		QueueID:          queue.ID,
		ExpectedEntryID:  queue.Entries[0].EntryID,
		Revision:         queue.ContentRevision,
		ResumePositionMS: 180001,
	})
	if err == nil || queueErrorCodeForTest(t, err) != QueueErrorInvalid {
		t.Fatalf("invalid resume position error = %v, want invalid QueueError", err)
	}
}
