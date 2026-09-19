package scanner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"web-music-player/internal/models"

	"github.com/dhowden/tag"
)

// Metadata-only FLAC generated in memory. The absent audio frames deliberately
// make duration unknown; all tag bytes are synthetic, not a recording.
func flacTestMetadata() []byte {
	comments := []string{
		"TITLE=Unknown FLAC", "ARTIST=Test Artist", "ALBUMARTIST=Test Artist", "ALBUM=Test Album",
		"ARTISTS=Test Artist; Guest Artist", "DATE=2024", "TRACKNUMBER=1", "DISCNUMBER=1", "DISCTOTAL=2",
		"PRODUCER=Producer A", "PRODUCER=Producer B", "ENGINEER=Test Engineer",
		"COMPOSER=Test Composer", "LYRICIST=Test Lyricist", "LABEL=Test Label",
		"RELEASETYPE=album", "ORIGINALDATE=2001-02-03", "LANGUAGE=eng", "LANGUAGE=deu", "RELEASECOUNTRY=GB",
	}
	commentBlock := binary.LittleEndian.AppendUint32(nil, 0) // empty vendor
	commentBlock = binary.LittleEndian.AppendUint32(commentBlock, uint32(len(comments)))
	for _, comment := range comments {
		commentBlock = binary.LittleEndian.AppendUint32(commentBlock, uint32(len(comment)))
		commentBlock = append(commentBlock, comment...)
	}
	data := append([]byte("fLaC\x00\x00\x00\x22"), make([]byte, 34)...)
	length := len(commentBlock)
	data = append(data, 0x84, byte(length>>16), byte(length>>8), byte(length))
	return append(data, commentBlock...)
}

func mp3TestMetadata() []byte {
	var frames []byte
	for _, frame := range []struct{ id, text string }{
		{"TIT2", "Unknown MP3"}, {"TPE1", "Test Artist"}, {"TALB", "Test Album"}, {"TYER", "2024"},
	} {
		frames = append(frames, frame.id...)
		frames = binary.BigEndian.AppendUint32(frames, uint32(len(frame.text)+1))
		frames = append(frames, 0, 0, 0) // flags and Latin-1 text encoding
		frames = append(frames, frame.text...)
	}
	size := len(frames)
	header := []byte{'I', 'D', '3', 3, 0, 0, byte(size >> 21), byte(size >> 14 & 0x7f), byte(size >> 7 & 0x7f), byte(size & 0x7f)}
	return append(header, frames...)
}

func TestMetadataForkCustomFields(t *testing.T) {
	metadata, err := tag.ReadFrom(bytes.NewReader(flacTestMetadata()))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct{ name, got, want string }{
		{"producer", metadata.Producer(), "Producer A; Producer B"},
		{"engineer", metadata.Engineer(), "Test Engineer"},
		{"composer", metadata.Composer(), "Test Composer"},
		{"lyricist", metadata.Lyricist(), "Test Lyricist"},
		{"label", metadata.Label(), "Test Label"},
		{"release type", metadata.ReleaseType(), "album"},
		{"original date", metadata.OriginalDate(), "2001-02-03"},
		{"languages", metadata.Language(), "eng; deu"},
		{"release country", metadata.ReleaseCountry(), "GB"},
		{"artists", metadata.Artists(), "Test Artist; Guest Artist"},
	} {
		if field.got != field.want {
			t.Errorf("%s = %q, want %q", field.name, field.got, field.want)
		}
	}
	if disc, total := metadata.Disc(); disc != 1 || total != 2 {
		t.Fatalf("disc = %d/%d, want 1/2", disc, total)
	}
}

func TestScannerRetainsUnknownDuration(t *testing.T) {
	t.Chdir(t.TempDir())
	previousDB := models.DB
	var err error
	models.DB, err = models.OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := models.DB.Close(); err != nil {
			t.Error(err)
		}
		models.DB = previousDB
	})
	if err := models.InitializeSchema(context.Background(), models.DB); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFPROBE_BIN", filepath.Join(t.TempDir(), "missing-ffprobe"))
	var logs bytes.Buffer
	previousLog := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousLog) })

	for _, file := range []struct {
		name string
		data []byte
	}{
		{"unknown.flac", flacTestMetadata()},
		{"unknown.mp3", mp3TestMetadata()},
	} {
		if err := os.WriteFile(file.name, file.data, 0o600); err != nil {
			t.Fatal(err)
		}
		processFile(file.name, true)
		var duration sql.NullInt64
		if err := models.DB.QueryRow("SELECT duration FROM songs WHERE path = ?", file.name).Scan(&duration); err != nil {
			t.Fatalf("unknown track %s was not retained: %v", file.name, err)
		}
		if duration.Valid {
			t.Fatalf("duration for %s = %v, want SQL NULL", file.name, duration)
		}
		if !strings.Contains(logs.String(), "Unknown duration for "+file.name) {
			t.Fatalf("duration failure not logged for %s: %s", file.name, logs.String())
		}
	}
	songs, err := models.GetAllSongs()
	if err != nil || len(songs) != 2 {
		t.Fatalf("retained songs = %d, %v; want 2", len(songs), err)
	}
	for _, song := range songs {
		if song.Duration != nil {
			t.Errorf("song %s has known duration", song.Title)
		}
		if song.Title == "Unknown FLAC" {
			if len(song.Producers) != 2 || len(song.Engineers) != 1 || len(song.Composers) != 1 || len(song.Lyricists) != 1 ||
				len(song.Languages) != 2 || song.ReleaseCountry != "GB" || song.OriginalDate != "2001-02-03" || song.RecordLabel != "Test Label" {
				t.Fatalf("custom fields were not retained: %+v", song)
			}
		}
	}
	// A full rescan that can no longer measure a formerly known track must not
	// leave a stale duration or turn the failed probe into zero.
	if _, err := models.DB.Exec("UPDATE songs SET duration = 120 WHERE path = 'unknown.flac'"); err != nil {
		t.Fatal(err)
	}
	processFile("unknown.flac", true)
	var duration sql.NullInt64
	if err := models.DB.QueryRow("SELECT duration FROM songs WHERE path = 'unknown.flac'").Scan(&duration); err != nil || duration.Valid {
		t.Fatalf("rescanned duration = %v, %v; want NULL", duration, err)
	}
}

func TestScannerRollsBackSongWhenRelationshipUpdateFails(t *testing.T) {
	t.Chdir(t.TempDir())
	previousDB := models.DB
	db, err := models.OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatal(err)
	}
	models.DB = db
	t.Cleanup(func() {
		models.DB = previousDB
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := models.InitializeSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE song_producers"); err != nil {
		t.Fatal(err)
	}
	path := "atomic.flac"
	if err := os.WriteFile(path, flacTestMetadata(), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFPROBE_BIN", filepath.Join(t.TempDir(), "missing-ffprobe"))
	if err := processFileContext(context.Background(), path, path, true); err == nil {
		t.Fatal("relationship failure was not reported")
	}
	var songCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM songs WHERE path = ?", path).Scan(&songCount); err != nil {
		t.Fatal(err)
	}
	if songCount != 0 {
		t.Fatalf("partially committed songs = %d", songCount)
	}
}
