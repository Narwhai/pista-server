package models

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

func setupDurationTestDB(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0o700); err != nil {
		t.Fatal(err)
	}
	previousDB := DB
	if err := InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := DB.Close(); err != nil {
			t.Error(err)
		}
		DB = previousDB
	})
	if err := MigrateSchema(DB); err != nil {
		t.Fatal(err)
	}
}

func insertDurationSong(t *testing.T, albumID, index int, duration *int) int {
	t.Helper()
	result, err := DB.Exec(`
		INSERT INTO songs (path, title, album_id, track_number, duration, disc_number, total_discs)
		VALUES (?, ?, ?, ?, ?, 1, 1)
	`, fmt.Sprintf("/test/%d-%d.flac", albumID, index), fmt.Sprintf("Duration song %d", index), albumID, index+1, duration)
	if err != nil {
		t.Fatal(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return int(id)
}

func assertDuration(t *testing.T, got, want *int) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("duration = %d, want unknown", *got)
		}
		return
	}
	if got == nil {
		t.Fatalf("duration = nil, want %d", *want)
	}
	if *got != *want {
		t.Fatalf("duration = %d, want %d", *got, *want)
	}
}

func assertDurationSongs(t *testing.T, songs []Song, expected map[int]*int) {
	t.Helper()
	if len(songs) != len(expected) {
		t.Fatalf("song count = %d, want %d", len(songs), len(expected))
	}
	seen := make(map[int]bool)
	for _, song := range songs {
		want, ok := expected[song.ID]
		if !ok || seen[song.ID] {
			t.Fatalf("unexpected or duplicated song %d", song.ID)
		}
		seen[song.ID] = true
		assertDuration(t, song.Duration, want)
		encoded, err := json.Marshal(song)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if want == nil && string(fields["duration"]) != "null" {
			t.Fatalf("unknown JSON duration = %s, want explicit null", fields["duration"])
		}
	}
}

func TestSongQueriesPreserveUnknownDuration(t *testing.T) {
	setupDurationTestDB(t)
	artistID, err := GetOrCreateArtist("Duration Artist", "Duration Artist")
	if err != nil {
		t.Fatal(err)
	}
	albumID, err := GetOrCreateAlbum("Duration Album", []int{artistID}, 2026, "", "", "", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	expected := make(map[int]*int)
	stored := make(map[int]*int)
	var songIDs []int
	for index, duration := range []*int{intPointer(180), nil, intPointer(0), intPointer(-9)} {
		songID := insertDurationSong(t, albumID, index, duration)
		songIDs = append(songIDs, songID)
		stored[songID] = duration
		if duration != nil && *duration > 0 {
			expected[songID] = duration
		} else {
			expected[songID] = nil
		}
		if _, err := DB.Exec("INSERT INTO song_artists (song_id, artist_id, is_primary) VALUES (?, ?, 0)", songID, artistID); err != nil {
			t.Fatal(err)
		}
		for _, insert := range []func(int, []int) error{InsertSongProducers, InsertSongEngineers, InsertSongComposers, InsertSongLyricists} {
			if err := insert(songID, []int{artistID}); err != nil {
				t.Fatal(err)
			}
		}
		if err := InsertSongLanguages(songID, []string{"eng"}); err != nil {
			t.Fatal(err)
		}
		if err := RecordPlay(songID, time.Now().Add(time.Duration(index)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	for name, query := range map[string]func() ([]Song, error){
		"all":      GetAllSongs,
		"search":   func() ([]Song, error) { return SearchSongs("Duration") },
		"featured": func() ([]Song, error) { return GetFeaturedSongsByArtistName("Duration Artist") },
		"producer": func() ([]Song, error) { return GetSongsWhereArtistIsProducer("Duration Artist") },
		"engineer": func() ([]Song, error) { return GetSongsWhereArtistIsEngineer("Duration Artist") },
		"composer": func() ([]Song, error) { return GetSongsWhereArtistIsComposer("Duration Artist") },
		"lyricist": func() ([]Song, error) { return GetSongsWhereArtistIsLyricist("Duration Artist") },
		"language": func() ([]Song, error) { return GetSongsByLanguage("eng") },
	} {
		t.Run(name, func(t *testing.T) {
			songs, err := query()
			if err != nil {
				t.Fatal(err)
			}
			assertDurationSongs(t, songs, expected)
		})
	}
	for _, id := range songIDs {
		song, err := GetSongByID(id)
		if err != nil || song == nil {
			t.Fatalf("GetSongByID(%d) = %v, %v", id, song, err)
		}
		assertDuration(t, song.Duration, expected[id])
	}
	album, err := GetAlbumByID(albumID)
	if err != nil {
		t.Fatal(err)
	}
	assertDurationSongs(t, album.Songs, expected)
	credits, err := GetArtistCredits("Duration Artist")
	if err != nil {
		t.Fatal(err)
	}
	var creditSongs []Song
	for _, credit := range credits {
		creditSongs = append(creditSongs, credit.Song)
	}
	assertDurationSongs(t, creditSongs, expected)
	for _, query := range []func() ([]PlayHistoryEntry, error){
		func() ([]PlayHistoryEntry, error) { return GetRecentSongs(20) },
		func() ([]PlayHistoryEntry, error) { return GetPlayHistory(20, 0) },
	} {
		history, err := query()
		if err != nil {
			t.Fatal(err)
		}
		var songs []Song
		for _, entry := range history {
			songs = append(songs, entry.Song)
		}
		assertDurationSongs(t, songs, expected)
	}
	playlist, err := CreatePlaylist("Duration playlist")
	if err != nil {
		t.Fatal(err)
	}
	if err := AddSongsToPlaylist(playlist.ID, songIDs); err != nil {
		t.Fatal(err)
	}
	playlist, err = GetPlaylistByID(playlist.ID)
	if err != nil {
		t.Fatal(err)
	}
	var playlistSongs []Song
	for _, item := range playlist.Items {
		playlistSongs = append(playlistSongs, item.Song)
	}
	assertDurationSongs(t, playlistSongs, expected)
	queue, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: songIDs})
	if err != nil {
		t.Fatal(err)
	}
	var queueSongs []Song
	for _, entry := range queue.Entries {
		queueSongs = append(queueSongs, entry.Song)
	}
	assertDurationSongs(t, queueSongs, expected)
	// Reads must not migrate or normalize stored legacy durations.
	for id, want := range stored {
		var got sql.NullInt64
		if err := DB.QueryRow("SELECT duration FROM songs WHERE id = ?", id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want == nil {
			if got.Valid {
				t.Fatalf("NULL duration for song %d was mutated: %v", id, got)
			}
		} else if !got.Valid || got.Int64 != int64(*want) {
			t.Fatalf("stored duration for song %d was mutated: %v", id, got)
		}
	}
}

func TestDurationAggregates(t *testing.T) {
	for _, test := range []struct {
		name      string
		durations []*int
		want      *int
	}{
		{"empty", nil, intPointer(0)},
		{"known equal-length tracks", []*int{intPointer(180), intPointer(180)}, intPointer(360)},
		{"unknown only", []*int{nil}, nil},
		{"mixed null", []*int{intPointer(180), nil}, nil},
		{"mixed legacy zero", []*int{intPointer(180), intPointer(0)}, nil},
		{"mixed legacy negative", []*int{intPointer(180), intPointer(-9)}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			setupDurationTestDB(t)
			artistID, err := GetOrCreateArtist("Aggregate Artist", "Aggregate Artist")
			if err != nil {
				t.Fatal(err)
			}
			albumID, err := GetOrCreateAlbum("Aggregate Album", []int{artistID}, 2026, "", "", "", "", 1)
			if err != nil {
				t.Fatal(err)
			}
			labels, err := GetOrCreateLabelsFromString("Aggregate Label")
			if err != nil || len(labels) != 1 {
				t.Fatalf("labels = %v, %v", labels, err)
			}
			if err := InsertAlbumLabels(albumID, labels); err != nil {
				t.Fatal(err)
			}
			var songIDs []int
			for index, duration := range test.durations {
				id := insertDurationSong(t, albumID, index, duration)
				songIDs = append(songIDs, id)
				if _, err := DB.Exec("INSERT INTO song_artists (song_id, artist_id) VALUES (?, ?)", id, artistID); err != nil {
					t.Fatal(err)
				}
				// Repeated plays must not multiply the album's duration.
				for play := 0; play < 2; play++ {
					if err := RecordPlay(id, time.Now().Add(time.Duration(play)*time.Minute)); err != nil {
						t.Fatal(err)
					}
				}
			}
			for name, query := range map[string]func() ([]AlbumSummary, error){
				"all albums":         GetAllAlbums,
				"search albums":      func() ([]AlbumSummary, error) { return SearchAlbums("Aggregate") },
				"artist id albums":   func() ([]AlbumSummary, error) { return GetAlbumsByArtistID(artistID) },
				"artist name albums": func() ([]AlbumSummary, error) { return GetAlbumsByArtist("Aggregate Artist") },
				"label id albums":    func() ([]AlbumSummary, error) { return GetAlbumsByLabelID(labels[0]) },
				"label name albums":  func() ([]AlbumSummary, error) { return GetAlbumsByLabelName("Aggregate Label") },
			} {
				t.Run(name, func(t *testing.T) {
					albums, err := query()
					if err != nil || len(albums) != 1 {
						t.Fatalf("albums = %v, %v", albums, err)
					}
					assertDuration(t, albums[0].Duration, test.want)
					if albums[0].TrackCount != len(songIDs) {
						t.Fatalf("track count = %d, want %d", albums[0].TrackCount, len(songIDs))
					}
				})
			}
			album, err := GetAlbumByID(albumID)
			if err != nil {
				t.Fatal(err)
			}
			assertDuration(t, album.Duration, test.want)
			for _, query := range []func() (*ArtistWithAlbums, error){
				func() (*ArtistWithAlbums, error) { return GetArtistByID(artistID) },
				func() (*ArtistWithAlbums, error) { return GetArtistByName("Aggregate Artist") },
			} {
				artist, err := query()
				if err != nil {
					t.Fatal(err)
				}
				assertDuration(t, artist.Duration, test.want)
			}
			if len(songIDs) > 0 {
				recent, err := GetRecentAlbums(20)
				if err != nil || len(recent) != 1 {
					t.Fatalf("recent albums = %v, %v", recent, err)
				}
				assertDuration(t, recent[0].Album.Duration, test.want)
			}
			playlist, err := CreatePlaylist("Aggregate Playlist")
			if err != nil {
				t.Fatal(err)
			}
			if err := AddSongsToPlaylist(playlist.ID, songIDs); err != nil {
				t.Fatal(err)
			}
			playlist, err = GetPlaylistByID(playlist.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertDuration(t, playlist.Duration, test.want)
			for _, query := range []func() ([]PlaylistSummary, error){
				GetPlaylists,
				func() ([]PlaylistSummary, error) { return SearchPlaylists("Aggregate") },
			} {
				playlists, err := query()
				if err != nil || len(playlists) != 1 {
					t.Fatalf("playlists = %v, %v", playlists, err)
				}
				assertDuration(t, playlists[0].Duration, test.want)
			}
			queue, err := CreateSavedQueue("Aggregate Queue")
			if err != nil {
				t.Fatal(err)
			}
			if len(songIDs) > 0 {
				queue, err = AddQueueItems(AddQueueItemsInput{QueueID: queue.ID, SongIDs: songIDs, Placement: QueueItemPlacementEnd, Revision: queue.ContentRevision})
				if err != nil {
					t.Fatal(err)
				}
			}
			assertDuration(t, queue.Duration, test.want)
			queues, err := GetQueues(false)
			if err != nil || len(queues) != 1 {
				t.Fatalf("queues = %v, %v", queues, err)
			}
			assertDuration(t, queues[0].Duration, test.want)
		})
	}
}

func TestQueueDurationCountsDuplicatesButNotUnknownHistory(t *testing.T) {
	setupDurationTestDB(t)
	albumID := insertTestAlbumForHistory(t, "Queue durations")
	unknown := insertDurationSong(t, albumID, 0, nil)
	known := insertDurationSong(t, albumID, 1, intPointer(180))
	queue, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: []int{unknown, known, known}})
	if err != nil {
		t.Fatal(err)
	}
	assertDuration(t, queue.Duration, nil)
	for _, want := range []int{360, 180, 0} {
		queue, err = AdvanceQueue(AdvanceQueueInput{QueueID: queue.ID, ExpectedEntryID: queue.Entries[0].EntryID, Revision: queue.ContentRevision})
		if err != nil {
			t.Fatal(err)
		}
		assertDuration(t, queue.Duration, &want)
		queues, err := GetQueues(true)
		if err != nil || len(queues) != 1 {
			t.Fatalf("queues = %v, %v", queues, err)
		}
		assertDuration(t, queues[0].Duration, &want)
	}
}

func TestQueueUnknownDurationResumeRetainsValidation(t *testing.T) {
	for _, test := range []struct {
		name     string
		duration *int
	}{
		{"null", nil}, {"legacy zero", intPointer(0)}, {"legacy negative", intPointer(-1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			setupDurationTestDB(t)
			albumID := insertTestAlbumForHistory(t, "Unknown resume")
			id := insertDurationSong(t, albumID, 0, test.duration)
			queue, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: []int{id}})
			if err != nil {
				t.Fatal(err)
			}
			input := PlaybackStateInput{QueueID: queue.ID, ExpectedEntryID: queue.Entries[0].EntryID, Revision: queue.ContentRevision, ResumePositionMS: 987654321}
			resumed, err := UpdateQueuePlaybackState(input)
			if err != nil || resumed == nil {
				t.Fatalf("unknown resume = %v, %v", resumed, err)
			}
			if resumed.ResumePositionMS != input.ResumePositionMS || resumed.ContentRevision != input.Revision {
				t.Fatalf("resume position/revision not preserved: %+v", resumed)
			}
			for _, invalid := range []struct {
				input PlaybackStateInput
				code  QueueErrorCode
			}{
				{PlaybackStateInput{QueueID: input.QueueID, ExpectedEntryID: input.ExpectedEntryID, Revision: input.Revision, ResumePositionMS: -1}, QueueErrorInvalid},
				{PlaybackStateInput{QueueID: input.QueueID, ExpectedEntryID: input.ExpectedEntryID + 1, Revision: input.Revision}, QueueErrorConflict},
				{PlaybackStateInput{QueueID: input.QueueID, ExpectedEntryID: input.ExpectedEntryID, Revision: input.Revision + 1}, QueueErrorConflict},
				{PlaybackStateInput{QueueID: input.QueueID, Revision: input.Revision}, QueueErrorInvalid},
			} {
				if _, err := UpdateQueuePlaybackState(invalid.input); err == nil || queueErrorCodeForTest(t, err) != invalid.code {
					t.Fatalf("invalid playback state error = %v, want %s", err, invalid.code)
				}
			}
		})
	}
}

func TestQueueKnownDurationResumeBounds(t *testing.T) {
	setupDurationTestDB(t)
	albumID := insertTestAlbumForHistory(t, "Known resume")
	id := insertDurationSong(t, albumID, 0, intPointer(2))
	queue, err := CreateDraftQueue(CreateDraftQueueInput{SongIDs: []int{id}})
	if err != nil {
		t.Fatal(err)
	}
	input := PlaybackStateInput{QueueID: queue.ID, ExpectedEntryID: queue.Entries[0].EntryID, Revision: queue.ContentRevision, ResumePositionMS: 2000}
	if _, err := UpdateQueuePlaybackState(input); err != nil {
		t.Fatalf("exact end should be allowed: %v", err)
	}
	input.ResumePositionMS++
	if _, err := UpdateQueuePlaybackState(input); err == nil || queueErrorCodeForTest(t, err) != QueueErrorInvalid {
		t.Fatalf("past-end error = %v, want invalid", err)
	}
}
