package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolverUsesExplicitLegacyRoot(t *testing.T) {
	legacyRoot := t.TempDir()
	libraryRoot := filepath.Join(legacyRoot, "music")
	if err := os.Mkdir(libraryRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	mediaPath := filepath.Join(libraryRoot, "song.mp3")
	if err := os.WriteFile(mediaPath, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver([]string{libraryRoot}, legacyRoot)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := resolver.ResolveStored(filepath.Join("music", "song.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	if resolved != mediaPath {
		t.Fatalf("resolved path = %q, want %q", resolved, mediaPath)
	}
}

func TestResolverRejectsRelativeAndEscapingPaths(t *testing.T) {
	libraryRoot := t.TempDir()
	resolver, err := NewResolver([]string{libraryRoot}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.ResolveStored("song.mp3"); err == nil || !strings.Contains(err.Error(), "legacy path root") {
		t.Fatalf("relative path error = %v", err)
	}
	if _, err := resolver.ResolveStored(filepath.Join(filepath.Dir(libraryRoot), "outside.mp3")); err == nil {
		t.Fatal("outside absolute path unexpectedly resolved")
	}
	if _, err := resolver.NormalizeScanRoot("relative"); err == nil {
		t.Fatal("relative scan root unexpectedly resolved")
	}
}

func TestResolverRejectsOverlappingRoots(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewResolver([]string{root, nested}, ""); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("overlapping roots error = %v", err)
	}
}
