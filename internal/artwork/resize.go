// Package artwork provides image resizing and caching for album/playlist artwork.
// All artwork endpoints share a single disk cache under data/artwork_cache/.
// Resized images use 50px size buckets (50, 100, …, 500) and are served as JPEG.
// Cache entries are keyed on source file identity (path + size + mtime) so they
// are automatically invalidated when the source artwork changes on disk.
package artwork

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/gif"
	_ "image/png"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	_ "golang.org/x/image/webp"
	"golang.org/x/image/draw"
)

const (
	// CacheDir is the directory where resized artwork is cached.
	CacheDir = "data/artwork_cache"
	// MaxSize is the maximum allowed resize dimension.
	MaxSize = 500
	// BucketSize is the increment for size bucketing.
	BucketSize = 50
	// JPEGQuality is the quality used for cached JPEG output.
	JPEGQuality = 85
)

// mu protects concurrent cache writes for the same key.
var mu sync.Mutex

// RoundUpToBucket rounds a pixel size up to the nearest bucket increment.
// Results are clamped to [BucketSize, MaxSize].
func RoundUpToBucket(size int) int {
	if size <= 0 {
		return BucketSize
	}
	rounded := ((size + BucketSize - 1) / BucketSize) * BucketSize
	if rounded > MaxSize {
		return MaxSize
	}
	return rounded
}

// ParseSizeParam parses the "size" query string value.
// Returns the bucketed size and true, or 0 and false when the param is empty/invalid.
func ParseSizeParam(sizeStr string) (int, bool) {
	if sizeStr == "" {
		return 0, false
	}
	size, err := strconv.Atoi(sizeStr)
	if err != nil || size <= 0 {
		return 0, false
	}
	return RoundUpToBucket(size), true
}

// cacheKeyForFile builds a deterministic cache filename from source file metadata.
func cacheKeyForFile(sourcePath string, sourceSize int64, sourceMtime int64, targetSize int) string {
	h := sha256.New()
	fmt.Fprintf(h, "file|%s|%d|%d", sourcePath, sourceSize, sourceMtime)
	hash := fmt.Sprintf("%x", h.Sum(nil))[:16]
	return fmt.Sprintf("%s_%d.jpg", hash, targetSize)
}

// cacheKeyForData builds a deterministic cache filename from the audio file that
// contains the embedded artwork.  We key on the audio file metadata so that a
// re-scan with updated artwork invalidates the cache automatically.
func cacheKeyForData(audioPath string, audioSize int64, audioMtime int64, targetSize int) string {
	h := sha256.New()
	fmt.Fprintf(h, "embedded|%s|%d|%d", audioPath, audioSize, audioMtime)
	hash := fmt.Sprintf("%x", h.Sum(nil))[:16]
	return fmt.Sprintf("%s_%d.jpg", hash, targetSize)
}

// GetOrCreateResizedFile returns the path to a resized version of the source
// image file.  The result is cached on disk.
func GetOrCreateResizedFile(sourcePath string, targetSize int) (string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", err
	}

	key := cacheKeyForFile(sourcePath, info.Size(), info.ModTime().UnixNano(), targetSize)
	cachePath := filepath.Join(CacheDir, key)

	// Fast path: already cached.
	if _, err := os.Stat(cachePath); err == nil {
		return cachePath, nil
	}

	mu.Lock()
	defer mu.Unlock()

	// Double-check after acquiring lock.
	if _, err := os.Stat(cachePath); err == nil {
		return cachePath, nil
	}

	if err := os.MkdirAll(CacheDir, 0o755); err != nil {
		return "", fmt.Errorf("create cache dir: %w", err)
	}

	f, err := os.Open(sourcePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return "", fmt.Errorf("decode image %s: %w", sourcePath, err)
	}

	resized := ResizeImage(src, targetSize)

	out, err := os.Create(cachePath)
	if err != nil {
		return "", err
	}
	defer out.Close()

	if err := jpeg.Encode(out, resized, &jpeg.Options{Quality: JPEGQuality}); err != nil {
		os.Remove(cachePath)
		return "", err
	}

	return cachePath, nil
}

// GetOrCreateResizedData returns JPEG bytes for a resized version of in-memory
// image data (typically embedded artwork).  audioPath is used for cache keying.
func GetOrCreateResizedData(data []byte, audioPath string, targetSize int) ([]byte, error) {
	info, err := os.Stat(audioPath)
	if err != nil {
		// Can't stat the audio file – fall back to hashing the data directly.
		h := sha256.New()
		h.Write(data)
		hash := fmt.Sprintf("%x", h.Sum(nil))[:16]
		key := fmt.Sprintf("%s_%d.jpg", hash, targetSize)
		return getOrCreateCached(key, data, targetSize)
	}

	key := cacheKeyForData(audioPath, info.Size(), info.ModTime().UnixNano(), targetSize)
	return getOrCreateCached(key, data, targetSize)
}

func getOrCreateCached(key string, data []byte, targetSize int) ([]byte, error) {
	cachePath := filepath.Join(CacheDir, key)

	// Fast path: already cached.
	if cached, err := os.ReadFile(cachePath); err == nil {
		return cached, nil
	}

	mu.Lock()
	defer mu.Unlock()

	// Double-check after lock.
	if cached, err := os.ReadFile(cachePath); err == nil {
		return cached, nil
	}

	if err := os.MkdirAll(CacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create cache dir: %w", err)
	}

	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode embedded artwork: %w", err)
	}

	resized := ResizeImage(src, targetSize)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: JPEGQuality}); err != nil {
		return nil, err
	}

	result := buf.Bytes()
	// Best-effort cache write.
	_ = os.WriteFile(cachePath, result, 0o644)
	return result, nil
}

// ResizeImage scales src so that its longest side is at most targetSize pixels.
// If src is already smaller than targetSize in both dimensions, it is returned
// unchanged (no upscaling).  Uses Catmull-Rom interpolation for quality.
func ResizeImage(src image.Image, targetSize int) image.Image {
	bounds := src.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()

	// Don't upscale.
	if w <= targetSize && h <= targetSize {
		return src
	}

	var newW, newH int
	if w >= h {
		newW = targetSize
		newH = int(float64(h) * float64(targetSize) / float64(w))
	} else {
		newH = targetSize
		newW = int(float64(w) * float64(targetSize) / float64(h))
	}

	if newW < 1 {
		newW = 1
	}
	if newH < 1 {
		newH = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	return dst
}
