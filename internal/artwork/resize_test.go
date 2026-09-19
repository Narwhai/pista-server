package artwork

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRoundUpToBucket(t *testing.T) {
	tests := []struct {
		input    int
		expected int
	}{
		{0, BucketSize},
		{-5, BucketSize},
		{1, BucketSize},
		{49, BucketSize},
		{50, BucketSize},
		{51, 100},
		{100, 100},
		{101, 150},
		{224, 250},
		{250, 250},
		{499, 500},
		{500, 500},
		{501, MaxSize},
		{1000, MaxSize},
	}

	for _, tt := range tests {
		got := RoundUpToBucket(tt.input)
		if got != tt.expected {
			t.Errorf("RoundUpToBucket(%d) = %d, want %d", tt.input, got, tt.expected)
		}
	}
}

func TestParseSizeParam(t *testing.T) {
	tests := []struct {
		input    string
		wantSize int
		wantOK   bool
	}{
		{"", 0, false},
		{"abc", 0, false},
		{"-1", 0, false},
		{"0", 0, false},
		{"48", BucketSize, true},
		{"50", BucketSize, true},
		{"100", 100, true},
		{"224", 250, true},
		{"500", 500, true},
		{"999", MaxSize, true},
	}

	for _, tt := range tests {
		size, ok := ParseSizeParam(tt.input)
		if ok != tt.wantOK || size != tt.wantSize {
			t.Errorf("ParseSizeParam(%q) = (%d, %v), want (%d, %v)",
				tt.input, size, ok, tt.wantSize, tt.wantOK)
		}
	}
}

func TestResizeImage(t *testing.T) {
	// Create a 400x200 test image.
	src := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := range 200 {
		for x := range 400 {
			src.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
		}
	}

	// Resize to 100px.
	resized := ResizeImage(src, 100)
	bounds := resized.Bounds()
	if bounds.Dx() != 100 {
		t.Errorf("expected width 100, got %d", bounds.Dx())
	}
	if bounds.Dy() != 50 {
		t.Errorf("expected height 50, got %d", bounds.Dy())
	}

	// No upscaling: 80x60 image resized to 100 → unchanged.
	small := image.NewRGBA(image.Rect(0, 0, 80, 60))
	unchanged := ResizeImage(small, 100)
	if unchanged.Bounds().Dx() != 80 || unchanged.Bounds().Dy() != 60 {
		t.Errorf("expected no upscale (80x60), got %dx%d",
			unchanged.Bounds().Dx(), unchanged.Bounds().Dy())
	}
}

func TestResizeImage_Portrait(t *testing.T) {
	// Portrait image: 200x400
	src := image.NewRGBA(image.Rect(0, 0, 200, 400))
	resized := ResizeImage(src, 100)
	bounds := resized.Bounds()
	if bounds.Dx() != 50 {
		t.Errorf("expected width 50, got %d", bounds.Dx())
	}
	if bounds.Dy() != 100 {
		t.Errorf("expected height 100, got %d", bounds.Dy())
	}
}

func TestResizeImage_Square(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 500, 500))
	resized := ResizeImage(src, 200)
	bounds := resized.Bounds()
	if bounds.Dx() != 200 || bounds.Dy() != 200 {
		t.Errorf("expected 200x200, got %dx%d", bounds.Dx(), bounds.Dy())
	}
}

// createTestImage creates a temporary JPEG image file and returns its path.
func createTestImage(t *testing.T, dir string, name string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	p := filepath.Join(dir, name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGetOrCreateResizedFile(t *testing.T) {
	tmpDir := t.TempDir()

	// Override CacheDir for this test scope isn't possible with a const,
	// so we create the source in a temp dir and patch CacheDir via environment.
	// Instead, we'll create a test that uses the actual CacheDir.
	// For a unit test, let's test with a real file and clean up.
	srcPath := createTestImage(t, tmpDir, "cover.jpg", 800, 600)

	// Use a subdir as our cache.
	// Since CacheDir is a const, we'll test the internal pieces instead.
	info, err := os.Stat(srcPath)
	if err != nil {
		t.Fatal(err)
	}

	key := cacheKeyForFile(srcPath, info.Size(), info.ModTime().UnixNano(), 200)
	if key == "" {
		t.Fatal("expected non-empty cache key")
	}

	// Verify key changes with different target size.
	key2 := cacheKeyForFile(srcPath, info.Size(), info.ModTime().UnixNano(), 300)
	if key == key2 {
		t.Error("expected different keys for different target sizes")
	}

	// Verify key changes when file is modified.
	key3 := cacheKeyForFile(srcPath, info.Size(), info.ModTime().UnixNano()+1, 200)
	if key == key3 {
		t.Error("expected different key after mtime change")
	}

}

func TestNewCacheCreatesExplicitDirectoryAndRejectsSymlink(t *testing.T) {
	base := t.TempDir()
	directory := filepath.Join(base, "nested", "artwork")
	cache, err := NewCache(directory)
	if err != nil {
		t.Fatal(err)
	}
	if cache.Dir() != directory {
		t.Fatalf("cache directory = %q", cache.Dir())
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		t.Fatalf("created cache directory: info=%v err=%v", info, err)
	}
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "linked-cache")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCache(link); err == nil {
		t.Fatal("symlink cache directory was accepted")
	}
}

func TestGetOrCreateResizedData(t *testing.T) {
	tmpDir := t.TempDir()
	cacheDir := filepath.Join(tmpDir, "cache")
	if err := os.Mkdir(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cache, err := NewCache(cacheDir)
	if err != nil {
		t.Fatal(err)
	}

	// Create a source "audio" file for cache keying.
	audioPath := filepath.Join(tmpDir, "song.mp3")
	if err := os.WriteFile(audioPath, []byte("fake audio data"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create PNG image data in memory.
	img := image.NewRGBA(image.Rect(0, 0, 600, 600))
	for y := range 600 {
		for x := range 600 {
			img.Set(x, y, color.RGBA{R: 100, G: 150, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	imgData := buf.Bytes()

	// First call should create the resized version.
	result, err := cache.GetOrCreateResizedData(imgData, audioPath, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) == 0 {
		t.Fatal("expected non-empty resized data")
	}
	if len(result) >= len(imgData) {
		t.Errorf("resized data (%d bytes) should be smaller than original (%d bytes)",
			len(result), len(imgData))
	}

	// Decode the result and verify dimensions.
	decoded, _, err := image.Decode(bytes.NewReader(result))
	if err != nil {
		t.Fatal("failed to decode resized image:", err)
	}
	if decoded.Bounds().Dx() != 100 || decoded.Bounds().Dy() != 100 {
		t.Errorf("expected 100x100, got %dx%d", decoded.Bounds().Dx(), decoded.Bounds().Dy())
	}

	// Second call should return cached data.
	result2, err := cache.GetOrCreateResizedData(imgData, audioPath, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result2, result) {
		t.Error("second call should return identical cached bytes")
	}
}

func TestCacheInvalidation(t *testing.T) {
	tmpDir := t.TempDir()

	audioPath := filepath.Join(tmpDir, "track.mp3")
	if err := os.WriteFile(audioPath, []byte("audio v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	info1, _ := os.Stat(audioPath)
	key1 := cacheKeyForData(audioPath, info1.Size(), info1.ModTime().UnixNano(), 100)

	// Modify the file (change size + mtime).
	time.Sleep(10 * time.Millisecond) // ensure mtime differs
	if err := os.WriteFile(audioPath, []byte("audio v2 longer"), 0o644); err != nil {
		t.Fatal(err)
	}

	info2, _ := os.Stat(audioPath)
	key2 := cacheKeyForData(audioPath, info2.Size(), info2.ModTime().UnixNano(), 100)

	if key1 == key2 {
		t.Error("cache key should change when source file is modified")
	}
}
