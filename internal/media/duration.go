// Package media reads media properties without accessing the library database.
package media

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hajimehoshi/go-mp3"
)

const durationTimeout = 30 * time.Second

// ToolCapability describes an optional, user-installed executable. Reason is
// empty when available, and explains the failed lookup otherwise.
type ToolCapability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
}

func resolveFFprobe() (string, error) {
	if configured := os.Getenv("FFPROBE_BIN"); configured != "" {
		name := strings.TrimSpace(configured)
		binary, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("FFPROBE_BIN %q is unavailable: %w", name, err)
		}
		return binary, nil
	}
	binary, err := exec.LookPath("ffprobe")
	if err != nil {
		return "", fmt.Errorf("ffprobe is not available on PATH: %w", err)
	}
	return binary, nil
}

// FFprobeCapability uses the same lookup as ReadDuration, including FFPROBE_BIN.
// An invalid explicit override never falls back to PATH.
func FFprobeCapability() ToolCapability {
	_, err := resolveFFprobe()
	if err != nil {
		return ToolCapability{Reason: err.Error()}
	}
	return ToolCapability{Available: true}
}

// ReadDuration returns positive whole seconds, truncating fractional seconds.
// Missing tools, invalid media, and durations not representable as positive
// whole seconds return errors; callers must not store the error result as zero.
// MP3 uses the native decoder; FLAC, Ogg and M4A require user-installed ffprobe.
// Reads are cancellable and bounded to 30 seconds.
func ReadDuration(ctx context.Context, path string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, durationTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp3":
		return readMP3Duration(ctx, path)
	case ".flac", ".ogg", ".m4a":
		return readFFprobeDuration(ctx, path)
	default:
		return 0, fmt.Errorf("unsupported duration format %q", filepath.Ext(path))
	}
}

type contextReadSeeker struct {
	ctx context.Context
	io.ReadSeeker
}

func (r contextReadSeeker) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReadSeeker.Read(p)
}

func (r contextReadSeeker) Seek(offset int64, whence int) (int64, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReadSeeker.Seek(offset, whence)
}

func readMP3Duration(ctx context.Context, path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("open MP3 %q: %w", path, err)
	}
	defer f.Close()
	decoder, err := mp3.NewDecoder(contextReadSeeker{ctx: ctx, ReadSeeker: f})
	if err != nil {
		return 0, fmt.Errorf("decode MP3 %q: %w", path, err)
	}
	if decoder.SampleRate() <= 0 || decoder.Length() <= 0 {
		return 0, fmt.Errorf("MP3 %q has no valid sample rate or decoded length", path)
	}
	// go-mp3 exposes decoded stereo, 16-bit PCM bytes (four bytes per sample).
	return wholeSeconds(float64(decoder.Length()) / 4 / float64(decoder.SampleRate()))
}

func readFFprobeDuration(ctx context.Context, path string) (int, error) {
	binary, err := resolveFFprobe()
	if err != nil {
		return 0, err
	}
	// An absolute input path cannot be interpreted as a command-line option.
	input, err := filepath.Abs(path)
	if err != nil {
		return 0, fmt.Errorf("resolve media path: %w", err)
	}
	cmd := exec.CommandContext(ctx, binary, "-v", "error", "-show_entries",
		"format=duration", "-of", "default=noprint_wrappers=1:nokey=1", input)
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return 0, fmt.Errorf("ffprobe %q: %w", path, ctx.Err())
	}
	if err != nil {
		return 0, fmt.Errorf("ffprobe %q: %w", path, err)
	}
	duration, err := parseDuration(string(output))
	if err != nil {
		return 0, fmt.Errorf("ffprobe %q: %w", path, err)
	}
	return duration, nil
}

func parseDuration(output string) (int, error) {
	seconds, err := strconv.ParseFloat(strings.TrimSpace(output), 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: %w", strings.TrimSpace(output), err)
	}
	return wholeSeconds(seconds)
}

func wholeSeconds(seconds float64) (int, error) {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 1 || seconds >= math.Exp2(strconv.IntSize-1) {
		return 0, fmt.Errorf("duration %v cannot be represented as positive whole seconds", seconds)
	}
	return int(seconds), nil
}
