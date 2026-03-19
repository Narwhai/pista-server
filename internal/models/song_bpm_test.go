package models

import "testing"

func TestSetSongManualBPM(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	artistID, err := GetOrCreateArtist("Test Artist", "Artist, Test")
	if err != nil {
		t.Fatalf("failed to create artist: %v", err)
	}

	albumID, err := GetOrCreateAlbum("Test Album", []int{artistID}, 2024, "Rock", "", "", "", 0)
	if err != nil {
		t.Fatalf("failed to create album: %v", err)
	}

	songID := insertTestSong(t, "/test/song-bpm.mp3", "Tempo Test", albumID, 1, 180, "US")
	if _, err := DB.Exec(
		"INSERT INTO song_artists (song_id, artist_id, is_primary, position) VALUES (?, ?, ?, ?)",
		songID, artistID, true, 0,
	); err != nil {
		t.Fatalf("failed to insert song artist: %v", err)
	}

	bpm := 128.5
	if err := SetSongManualBPM(songID, &bpm); err != nil {
		t.Fatalf("SetSongManualBPM set failed: %v", err)
	}

	songs, err := GetAllSongs()
	if err != nil {
		t.Fatalf("GetAllSongs failed: %v", err)
	}
	if len(songs) != 1 {
		t.Fatalf("expected 1 song, got %d", len(songs))
	}
	if songs[0].BPM == nil || *songs[0].BPM != bpm {
		t.Fatalf("expected BPM %.1f, got %#v", bpm, songs[0].BPM)
	}
	if songs[0].BPMSource != "manual" {
		t.Fatalf("expected bpm_source manual, got %q", songs[0].BPMSource)
	}

	if err := SetSongManualBPM(songID, nil); err != nil {
		t.Fatalf("SetSongManualBPM clear failed: %v", err)
	}

	songs, err = GetAllSongs()
	if err != nil {
		t.Fatalf("GetAllSongs after clear failed: %v", err)
	}
	if songs[0].BPM != nil {
		t.Fatalf("expected BPM to be cleared, got %#v", songs[0].BPM)
	}
	if songs[0].BPMSource != "" {
		t.Fatalf("expected bpm_source to be cleared, got %q", songs[0].BPMSource)
	}
}
