package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"web-music-player/internal/library"
	"web-music-player/internal/models"
)

func TestStoredPathIndexCanonicalizesAliasesAndRejectsCollisions(t *testing.T) {
	root := t.TempDir()
	canonical := filepath.Join(root, "song.mp3")
	if err := os.WriteFile(canonical, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias.mp3")
	if err := os.Symlink(canonical, alias); err != nil {
		t.Fatal(err)
	}
	resolver, err := library.NewResolver([]string{root}, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := models.OpenDatabase(context.Background(), filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatal(err)
	}
	release, err := models.AcquireRuntimeDatabase(db)
	if err != nil {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close scanner path test database: %v", closeErr)
		}
		t.Fatal(err)
	}
	defer func() {
		release()
		if err := db.Close(); err != nil {
			t.Errorf("close scanner path test database: %v", err)
		}
	}()
	if err := models.InitializeSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	result, err := db.Exec("INSERT INTO albums(name) VALUES ('Album')")
	if err != nil {
		t.Fatal(err)
	}
	albumID, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO songs(path, title, album_id) VALUES (?, 'Alias', ?)", alias, albumID); err != nil {
		t.Fatal(err)
	}
	index, err := loadStoredPathIndex(context.Background(), resolver)
	if err != nil {
		t.Fatal(err)
	}
	if index[canonical] != alias {
		t.Fatalf("canonical index entry = %q", index[canonical])
	}
	if _, err := db.Exec("INSERT INTO songs(path, title, album_id) VALUES (?, 'Canonical', ?)", canonical, albumID); err != nil {
		t.Fatal(err)
	}
	if _, err := loadStoredPathIndex(context.Background(), resolver); err == nil || !strings.Contains(err.Error(), "resolve to the same file") {
		t.Fatalf("collision error = %v", err)
	}
}
