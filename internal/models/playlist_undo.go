package models

import "sync"

var playlistUndoStore = struct {
	mu    sync.Mutex
	state map[int][]int
}{
	state: map[int][]int{},
}

func storePlaylistUndoSnapshot(playlistID int, songIDs []int) {
	playlistUndoStore.mu.Lock()
	defer playlistUndoStore.mu.Unlock()

	copyIDs := make([]int, len(songIDs))
	copy(copyIDs, songIDs)
	playlistUndoStore.state[playlistID] = copyIDs
}

func popPlaylistUndoSnapshot(playlistID int) ([]int, bool) {
	playlistUndoStore.mu.Lock()
	defer playlistUndoStore.mu.Unlock()

	ids, ok := playlistUndoStore.state[playlistID]
	if !ok {
		return nil, false
	}
	delete(playlistUndoStore.state, playlistID)
	return ids, true
}

func resetPlaylistUndoStore() {
	playlistUndoStore.mu.Lock()
	defer playlistUndoStore.mu.Unlock()
	playlistUndoStore.state = map[int][]int{}
}
