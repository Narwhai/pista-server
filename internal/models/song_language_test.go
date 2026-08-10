package models

import (
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func setupTestDB(t *testing.T) func() {
	t.Helper()

	dbPath := "test_music_" + t.Name() + ".db"

	var err error
	DB, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("failed to open test DB: %v", err)
	}

	_, err = DB.Exec("PRAGMA foreign_keys = ON")
	if err != nil {
		t.Fatalf("failed to enable foreign keys: %v", err)
	}

	if err := createJunctionTableSchema(); err != nil {
		t.Fatalf("failed to create schema: %v", err)
	}

	// Mirror main.go: incremental migrations add columns (e.g. play_count)
	// that songSelectColumns depends on.
	if err := MigrateSchema(DB); err != nil {
		t.Fatalf("failed to migrate schema: %v", err)
	}

	return func() {
		DB.Close()
		os.Remove(dbPath)
	}
}

// insertTestSong inserts a song with proper created_at for test scanning
func insertTestSong(t *testing.T, path, title string, albumID, trackNum, duration int, releaseCountry string) int {
	t.Helper()
	now := time.Now()
	result, err := DB.Exec(`
		INSERT INTO songs (path, title, album_id, track_number, duration, disc_number, total_discs, release_country, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, path, title, albumID, trackNum, duration, 1, 1, releaseCountry, now)
	if err != nil {
		t.Fatalf("failed to insert song: %v", err)
	}
	id, _ := result.LastInsertId()
	return int(id)
}

// insertTestSongLanguages inserts languages for a song via the junction table
func insertTestSongLanguages(t *testing.T, songID int, languages []string) {
	t.Helper()
	for i, lang := range languages {
		_, err := DB.Exec("INSERT INTO song_languages (song_id, language, position) VALUES (?, ?, ?)", songID, lang, i)
		if err != nil {
			t.Fatalf("failed to insert song_language: %v", err)
		}
	}
}

func TestSongLanguagesJunctionTable(t *testing.T) {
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

	songID := insertTestSong(t, "/test/song1.mp3", "Test Song", albumID, 1, 180, "US")
	insertTestSongLanguages(t, songID, []string{"eng", "kor"})

	// Verify via GetLanguagesBySongID
	langs, err := GetLanguagesBySongID(songID)
	if err != nil {
		t.Fatalf("failed to get languages: %v", err)
	}

	if len(langs) != 2 {
		t.Fatalf("expected 2 languages, got %d", len(langs))
	}
	if langs[0] != "eng" {
		t.Errorf("expected first language 'eng', got %q", langs[0])
	}
	if langs[1] != "kor" {
		t.Errorf("expected second language 'kor', got %q", langs[1])
	}
}

func TestSongLanguagesInGetAllSongs(t *testing.T) {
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

	songID := insertTestSong(t, "/test/song1.mp3", "Test Song", albumID, 1, 180, "US")
	insertTestSongLanguages(t, songID, []string{"eng", "kor"})

	songs, err := GetAllSongs()
	if err != nil {
		t.Fatalf("failed to get all songs: %v", err)
	}

	if len(songs) != 1 {
		t.Fatalf("expected 1 song, got %d", len(songs))
	}

	if len(songs[0].Languages) != 2 {
		t.Fatalf("expected 2 languages, got %d", len(songs[0].Languages))
	}
	if songs[0].Languages[0] != "eng" || songs[0].Languages[1] != "kor" {
		t.Errorf("expected languages [eng, kor], got %v", songs[0].Languages)
	}
	if songs[0].ReleaseCountry != "US" {
		t.Errorf("expected release_country 'US', got %q", songs[0].ReleaseCountry)
	}
}

func TestSongNoLanguagesReturnsEmptySlice(t *testing.T) {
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

	insertTestSong(t, "/test/song1.mp3", "Test Song", albumID, 1, 180, "")

	songs, err := GetAllSongs()
	if err != nil {
		t.Fatalf("failed to get all songs: %v", err)
	}

	if len(songs) != 1 {
		t.Fatalf("expected 1 song, got %d", len(songs))
	}

	if songs[0].Languages == nil {
		t.Error("expected non-nil empty Languages slice, got nil")
	}
	if len(songs[0].Languages) != 0 {
		t.Errorf("expected 0 languages, got %d: %v", len(songs[0].Languages), songs[0].Languages)
	}
}

func TestSongLanguagesInAlbumDetail(t *testing.T) {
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

	songID1 := insertTestSong(t, "/test/song1.mp3", "Song 1", albumID, 1, 180, "US")
	insertTestSongLanguages(t, songID1, []string{"eng"})
	bpm1 := 120.5
	if err := SetSongManualBPM(songID1, &bpm1); err != nil {
		t.Fatalf("failed to set BPM for song 1: %v", err)
	}

	songID2 := insertTestSong(t, "/test/song2.mp3", "Song 2", albumID, 2, 200, "DE")
	insertTestSongLanguages(t, songID2, []string{"ger", "eng"})
	bpm2 := 98.0
	if err := SetSongManualBPM(songID2, &bpm2); err != nil {
		t.Fatalf("failed to set BPM for song 2: %v", err)
	}

	// Insert song_artists
	DB.Exec("INSERT INTO song_artists (song_id, artist_id, is_primary, position) VALUES (?, ?, 1, 0)", songID1, artistID)
	DB.Exec("INSERT INTO song_artists (song_id, artist_id, is_primary, position) VALUES (?, ?, 1, 0)", songID2, artistID)

	album, err := GetAlbumByID(albumID)
	if err != nil {
		t.Fatalf("failed to get album: %v", err)
	}

	if len(album.Songs) != 2 {
		t.Fatalf("expected 2 songs, got %d", len(album.Songs))
	}

	if len(album.Songs[0].Languages) != 1 || album.Songs[0].Languages[0] != "eng" {
		t.Errorf("song 1: expected languages [eng], got %v", album.Songs[0].Languages)
	}
	if len(album.Songs[1].Languages) != 2 || album.Songs[1].Languages[0] != "ger" || album.Songs[1].Languages[1] != "eng" {
		t.Errorf("song 2: expected languages [ger, eng], got %v", album.Songs[1].Languages)
	}
	if album.Songs[0].BPM == nil || *album.Songs[0].BPM != bpm1 || album.Songs[0].BPMSource != "manual" {
		t.Errorf("song 1: expected BPM %.1f/manual, got %#v/%q", bpm1, album.Songs[0].BPM, album.Songs[0].BPMSource)
	}
	if album.Songs[1].BPM == nil || *album.Songs[1].BPM != bpm2 || album.Songs[1].BPMSource != "manual" {
		t.Errorf("song 2: expected BPM %.1f/manual, got %#v/%q", bpm2, album.Songs[1].BPM, album.Songs[1].BPMSource)
	}
}

func TestInsertSongLanguages(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	artistID, _ := GetOrCreateArtist("Test Artist", "Artist, Test")
	albumID, _ := GetOrCreateAlbum("Test Album", []int{artistID}, 2024, "Rock", "", "", "", 0)
	songID := insertTestSong(t, "/test/song1.mp3", "Test Song", albumID, 1, 180, "")

	// Insert languages
	err := InsertSongLanguages(songID, []string{"eng", "jpn"})
	if err != nil {
		t.Fatalf("failed to insert languages: %v", err)
	}

	langs, _ := GetLanguagesBySongID(songID)
	if len(langs) != 2 || langs[0] != "eng" || langs[1] != "jpn" {
		t.Errorf("expected [eng, jpn], got %v", langs)
	}

	// Re-insert with different languages (should replace)
	err = InsertSongLanguages(songID, []string{"kor"})
	if err != nil {
		t.Fatalf("failed to re-insert languages: %v", err)
	}

	langs, _ = GetLanguagesBySongID(songID)
	if len(langs) != 1 || langs[0] != "kor" {
		t.Errorf("expected [kor] after re-insert, got %v", langs)
	}
}

func TestGetAllLanguages(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	artistID, _ := GetOrCreateArtist("Test Artist", "Artist, Test")
	albumID, _ := GetOrCreateAlbum("Test Album", []int{artistID}, 2024, "Rock", "", "", "", 0)

	songID1 := insertTestSong(t, "/test/song1.mp3", "Song 1", albumID, 1, 180, "")
	InsertSongLanguages(songID1, []string{"eng", "kor"})

	songID2 := insertTestSong(t, "/test/song2.mp3", "Song 2", albumID, 2, 200, "")
	InsertSongLanguages(songID2, []string{"jpn", "eng"}) // eng is shared

	languages, err := GetAllLanguages()
	if err != nil {
		t.Fatalf("failed to get all languages: %v", err)
	}

	if len(languages) != 3 {
		t.Fatalf("expected 3 distinct languages, got %d: %v", len(languages), languages)
	}
}

func TestGetSongsByLanguage(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	artistID, _ := GetOrCreateArtist("Test Artist", "Artist, Test")
	albumID, _ := GetOrCreateAlbum("Test Album", []int{artistID}, 2024, "Rock", "", "", "", 0)

	songID1 := insertTestSong(t, "/test/song1.mp3", "Song 1", albumID, 1, 180, "")
	InsertSongLanguages(songID1, []string{"eng", "kor"})

	songID2 := insertTestSong(t, "/test/song2.mp3", "Song 2", albumID, 2, 200, "")
	InsertSongLanguages(songID2, []string{"jpn"})

	songID3 := insertTestSong(t, "/test/song3.mp3", "Song 3", albumID, 3, 220, "")
	InsertSongLanguages(songID3, []string{"eng"})

	// Search for "eng" — should return song 1 and song 3
	songs, err := GetSongsByLanguage("eng")
	if err != nil {
		t.Fatalf("failed to get songs by language: %v", err)
	}
	if len(songs) != 2 {
		t.Fatalf("expected 2 songs for 'eng', got %d", len(songs))
	}

	// Search for "jpn" — should return song 2 only
	songs, err = GetSongsByLanguage("jpn")
	if err != nil {
		t.Fatalf("failed to get songs by language: %v", err)
	}
	if len(songs) != 1 {
		t.Fatalf("expected 1 song for 'jpn', got %d", len(songs))
	}
	if songs[0].Title != "Song 2" {
		t.Errorf("expected 'Song 2', got %q", songs[0].Title)
	}

	// Search for non-existent language
	songs, err = GetSongsByLanguage("fra")
	if err != nil {
		t.Fatalf("failed to get songs by language: %v", err)
	}
	if len(songs) != 0 {
		t.Errorf("expected 0 songs for 'fra', got %d", len(songs))
	}
}

func TestSongLanguagesInPlaylist(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	artistID, _ := GetOrCreateArtist("Test Artist", "Artist, Test")
	albumID, _ := GetOrCreateAlbum("Test Album", []int{artistID}, 2024, "Rock", "", "", "", 0)

	songID := insertTestSong(t, "/test/song1.mp3", "Test Song", albumID, 1, 180, "JP")
	InsertSongLanguages(songID, []string{"jpn"})
	bpm := 110.0
	if err := SetSongManualBPM(songID, &bpm); err != nil {
		t.Fatalf("failed to set BPM: %v", err)
	}

	playlist, err := CreatePlaylist("Test Playlist")
	if err != nil {
		t.Fatalf("failed to create playlist: %v", err)
	}

	err = AddSongsToPlaylist(playlist.ID, []int{songID})
	if err != nil {
		t.Fatalf("failed to add song to playlist: %v", err)
	}

	playlistDetail, err := GetPlaylistByID(playlist.ID)
	if err != nil {
		t.Fatalf("failed to get playlist: %v", err)
	}

	if len(playlistDetail.Items) != 1 {
		t.Fatalf("expected 1 playlist item, got %d", len(playlistDetail.Items))
	}

	item := playlistDetail.Items[0]
	if len(item.Song.Languages) != 1 || item.Song.Languages[0] != "jpn" {
		t.Errorf("expected languages [jpn], got %v", item.Song.Languages)
	}
	if item.Song.ReleaseCountry != "JP" {
		t.Errorf("expected release_country 'JP', got %q", item.Song.ReleaseCountry)
	}
	if item.Song.BPM == nil || *item.Song.BPM != bpm || item.Song.BPMSource != "manual" {
		t.Errorf("expected BPM %.1f/manual, got %#v/%q", bpm, item.Song.BPM, item.Song.BPMSource)
	}
}

func TestSongSearchIncludesLanguages(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	artistID, _ := GetOrCreateArtist("Test Artist", "Artist, Test")
	albumID, _ := GetOrCreateAlbum("Test Album", []int{artistID}, 2024, "Rock", "", "", "", 0)

	songID := insertTestSong(t, "/test/song1.mp3", "Searchable Song", albumID, 1, 180, "FR")
	InsertSongLanguages(songID, []string{"fra"})

	songs, err := SearchSongs("Searchable")
	if err != nil {
		t.Fatalf("failed to search songs: %v", err)
	}

	if len(songs) != 1 {
		t.Fatalf("expected 1 song, got %d", len(songs))
	}

	if len(songs[0].Languages) != 1 || songs[0].Languages[0] != "fra" {
		t.Errorf("expected languages [fra], got %v", songs[0].Languages)
	}
	if songs[0].ReleaseCountry != "FR" {
		t.Errorf("expected release_country 'FR', got %q", songs[0].ReleaseCountry)
	}
}
