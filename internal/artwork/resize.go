// Package artwork provides image resizing and explicitly located disk caching.
package artwork

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// MaxSize is the maximum allowed resize dimension.
	MaxSize = 500
	// BucketSize is the increment for size bucketing.
	BucketSize = 50
	// JPEGQuality is the quality used for cached JPEG output.
	JPEGQuality = 85
)

// Cache owns one runtime's resized-artwork cache.
type Cache struct {
	dir string
	mu  sync.Mutex
}

// NewCache creates a cache rooted at an explicit absolute directory.
func NewCache(dir string) (*Cache, error) {
	if dir == "" {
		return nil, errors.New("artwork cache directory is required")
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("artwork cache directory must be absolute: %q", dir)
	}
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create artwork cache directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("inspect artwork cache directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("artwork cache path is not a directory: %q", dir)
	}
	probe, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return nil, fmt.Errorf("verify artwork cache is writable: %w", err)
	}
	probePath := probe.Name()
	if err := probe.Close(); err != nil {
		closeErr := fmt.Errorf("close artwork cache write probe: %w", err)
		if removeErr := os.Remove(probePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return nil, errors.Join(closeErr, fmt.Errorf("remove failed artwork cache write probe: %w", removeErr))
		}
		return nil, closeErr
	}
	if err := os.Remove(probePath); err != nil {
		return nil, fmt.Errorf("remove artwork cache write probe: %w", err)
	}
	return &Cache{dir: dir}, nil
}

// Dir returns the cache's configured directory.
func (c *Cache) Dir() string { return c.dir }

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

func cacheKeyForFile(sourcePath string, sourceSize int64, sourceMtime int64, targetSize int) string {
	h := sha256.New()
	fmt.Fprintf(h, "file|%s|%d|%d", sourcePath, sourceSize, sourceMtime)
	hash := fmt.Sprintf("%x", h.Sum(nil))[:16]
	return fmt.Sprintf("%s_%d.jpg", hash, targetSize)
}

func cacheKeyForData(audioPath string, audioSize int64, audioMtime int64, targetSize int) string {
	h := sha256.New()
	fmt.Fprintf(h, "embedded|%s|%d|%d", audioPath, audioSize, audioMtime)
	hash := fmt.Sprintf("%x", h.Sum(nil))[:16]
	return fmt.Sprintf("%s_%d.jpg", hash, targetSize)
}

// GetOrCreateResizedFile returns the path to a cached resized image.
func (c *Cache) GetOrCreateResizedFile(sourcePath string, targetSize int) (string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", err
	}
	key := cacheKeyForFile(sourcePath, info.Size(), info.ModTime().UnixNano(), targetSize)
	cachePath := filepath.Join(c.dir, key)
	if _, err := os.Stat(cachePath); err == nil {
		return cachePath, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := os.Stat(cachePath); err == nil {
		return cachePath, nil
	}

	file, err := os.Open(sourcePath)
	if err != nil {
		return "", err
	}
	source, _, decodeErr := image.Decode(file)
	closeErr := file.Close()
	if decodeErr != nil {
		return "", fmt.Errorf("decode image %s: %w", sourcePath, decodeErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close image %s: %w", sourcePath, closeErr)
	}

	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, ResizeImage(source, targetSize), &jpeg.Options{Quality: JPEGQuality}); err != nil {
		return "", err
	}
	if err := writeAtomically(cachePath, encoded.Bytes()); err != nil {
		return "", err
	}
	return cachePath, nil
}

// GetOrCreateResizedData returns cached JPEG bytes for embedded artwork.
func (c *Cache) GetOrCreateResizedData(data []byte, audioPath string, targetSize int) ([]byte, error) {
	var key string
	info, err := os.Stat(audioPath)
	if err == nil {
		key = cacheKeyForData(audioPath, info.Size(), info.ModTime().UnixNano(), targetSize)
	} else {
		h := sha256.Sum256(data)
		key = fmt.Sprintf("%x_%d.jpg", h[:8], targetSize)
	}
	return c.getOrCreateCached(key, data, targetSize)
}

func (c *Cache) getOrCreateCached(key string, data []byte, targetSize int) ([]byte, error) {
	cachePath := filepath.Join(c.dir, key)
	if cached, err := os.ReadFile(cachePath); err == nil {
		return cached, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if cached, err := os.ReadFile(cachePath); err == nil {
		return cached, nil
	}

	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode embedded artwork: %w", err)
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, ResizeImage(source, targetSize), &jpeg.Options{Quality: JPEGQuality}); err != nil {
		return nil, err
	}
	result := encoded.Bytes()
	if err := writeAtomically(cachePath, result); err != nil {
		return nil, err
	}
	return result, nil
}

func writeAtomically(destination string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".artwork-*")
	if err != nil {
		return fmt.Errorf("create temporary artwork cache file: %w", err)
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()

	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write temporary artwork cache file: %w", err)
	}
	if err := temporary.Chmod(0o644); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set artwork cache permissions: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary artwork cache file: %w", err)
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return fmt.Errorf("publish artwork cache file: %w", err)
	}
	removeTemporary = false
	return nil
}

// ResizeImage scales src so that its longest side is at most targetSize pixels.
func ResizeImage(src image.Image, targetSize int) image.Image {
	bounds := src.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	if width <= targetSize && height <= targetSize {
		return src
	}

	var newWidth, newHeight int
	if width >= height {
		newWidth = targetSize
		newHeight = int(float64(height) * float64(targetSize) / float64(width))
	} else {
		newHeight = targetSize
		newWidth = int(float64(width) * float64(targetSize) / float64(height))
	}
	if newWidth < 1 {
		newWidth = 1
	}
	if newHeight < 1 {
		newHeight = 1
	}

	destination := image.NewRGBA(image.Rect(0, 0, newWidth, newHeight))
	draw.CatmullRom.Scale(destination, destination.Bounds(), src, src.Bounds(), draw.Over, nil)
	return destination
}
