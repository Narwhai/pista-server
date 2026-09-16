// Package analyzer provides audio analysis utilities such as BPM/tempo detection.
//
// BPM detection uses a two-tier approach:
//  1. Read BPM from embedded metadata tags (TBPM, tmpo, bpm) — instant, zero cost.
//  2. Shell out to the `aubio tempo` CLI for audio signal analysis — requires aubio installed.
//
// See docs/bpm-detection-research.md for full design rationale.
package analyzer

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"web-music-player/internal/media"

	"github.com/dhowden/tag"
)

// BPMResult holds a detected BPM value and its source.
type BPMResult struct {
	BPM    float64 // The detected tempo in beats per minute (0 = unknown)
	Source string  // "tag", "aubio", or "manual"
}

// BPM tag keys checked in priority order.
// ID3v2.3/2.4: "TBPM", ID3v2.2: "TBP", MP4: "tmpo", Vorbis(FLAC/OGG): "bpm"
var bpmTagKeys = []string{"TBPM", "TBP", "tmpo", "bpm"}

const aubioBinEnv = "AUBIO_BIN"

var lookPath = exec.LookPath

// ExtractBPMFromTags reads the BPM value from embedded audio metadata tags.
// Returns 0 if no BPM tag is present or the value is invalid.
//
// Supported tag formats:
//   - ID3v2.3/2.4 (MP3): "TBPM" frame → string
//   - ID3v2.2 (MP3): "TBP" frame → string
//   - MP4/M4A: "tmpo" atom → int
//   - Vorbis (FLAC/OGG): "bpm" comment → string (lowercased by dhowden/tag)
func ExtractBPMFromTags(m tag.Metadata) float64 {
	return extractBPMFromRaw(m.Raw())
}

// extractBPMFromRaw is the testable core of ExtractBPMFromTags.
// Exported only for testing via the _test file.
func extractBPMFromRaw(raw map[string]any) float64 {
	if raw == nil {
		return 0
	}
	for _, key := range bpmTagKeys {
		if v, ok := raw[key]; ok {
			if bpm := parseBPMValue(v); bpm > 0 {
				return bpm
			}
		}
	}
	return 0
}

// parseBPMValue extracts a positive float64 BPM from a tag value.
// Handles string (ID3v2, Vorbis), int (MP4 tmpo), and int64 variants.
func parseBPMValue(v any) float64 {
	switch val := v.(type) {
	case string:
		bpm, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err == nil && bpm > 0 {
			return bpm
		}
	case int:
		if val > 0 {
			return float64(val)
		}
	case int64:
		if val > 0 {
			return float64(val)
		}
	}
	return 0
}

// -------------------------------------------------------------------
// aubio-based BPM detection (Phase 2)
// -------------------------------------------------------------------

// resolveAubioCommand locates a usable aubio tempo binary.
//
// Resolution order:
//  1. AUBIO_BIN environment variable (useful for local extracted binaries)
//  2. `aubio` wrapper binary (invoked as `aubio tempo -i <file>`)
//  3. `aubiotrack` standalone binary (invoked as `aubiotrack -i <file>`)
func resolveAubioCommand() (binary string, prefixArgs []string, err error) {
	if configured := os.Getenv(aubioBinEnv); configured != "" {
		envBin := strings.TrimSpace(configured)
		bin, err := lookPath(envBin)
		if err != nil {
			return "", nil, fmt.Errorf("%s %q is unavailable: %w", aubioBinEnv, envBin, err)
		}
		base := filepath.Base(bin)
		if strings.EqualFold(base, "aubio") || strings.EqualFold(base, "aubio.exe") {
			return bin, []string{"tempo"}, nil
		}
		return bin, nil, nil
	}

	if bin, err := lookPath("aubio"); err == nil {
		return bin, []string{"tempo"}, nil
	}

	if bin, err := lookPath("aubiotrack"); err == nil {
		return bin, nil, nil
	}

	return "", nil, fmt.Errorf("neither 'aubio' nor 'aubiotrack' found on PATH (or via %s)", aubioBinEnv)
}

// AubioCapability reports availability using the same resolver as BPM analysis.
func AubioCapability() media.ToolCapability {
	_, _, err := resolveAubioCommand()
	if err != nil {
		return media.ToolCapability{Reason: err.Error()}
	}
	return media.ToolCapability{Available: true}
}

// IsAubioAvailable checks PATH or the explicit AUBIO_BIN override.
func IsAubioAvailable() bool {
	return AubioCapability().Available
}

// DetectBPMWithAubio analyzes an audio file using the `aubio tempo` CLI tool
// and returns the dominant BPM. Requires aubio to be installed.
//
// aubio outputs one beat timestamp per line (in seconds). We compute BPM from
// the median inter-beat interval, which is robust against occasional missed or
// extra beats.
func DetectBPMWithAubio(path string) (float64, error) {
	return DetectBPMWithAubioContext(context.Background(), path)
}

// DetectBPMWithAubioContext supports cancellation and limits analysis to two minutes.
func DetectBPMWithAubioContext(ctx context.Context, path string) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	binary, prefixArgs, err := resolveAubioCommand()
	if err != nil {
		return 0, err
	}

	args := append(prefixArgs, "-i", path)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return 0, fmt.Errorf("aubio command failed for %s: %w", path, ctx.Err())
	}
	if err != nil {
		return 0, fmt.Errorf("aubio command failed for %s: %w", path, err)
	}
	return parseBPMFromAubioOutput(string(output))
}

// bpmSummaryRe matches aubio tempo's direct BPM summary output, e.g. "123.67 bpm".
// Newer aubio versions (≥0.4.7) output a single summary line instead of beat timestamps.
var bpmSummaryRe = regexp.MustCompile(`(?i)^\s*([\d.]+)\s*bpm\s*$`)

// parseBPMFromAubioOutput extracts BPM from aubio tempo's stdout.
// Handles two output formats:
//  1. Direct BPM summary: a single line like "123.67 bpm" (aubio tempo ≥0.4.7)
//  2. Beat timestamps: one float per line in seconds (aubiotrack / older aubio)
//
// Exported for testing.
func parseBPMFromAubioOutput(output string) (float64, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")

	// --- Strategy 1: look for a direct "NNN.NN bpm" summary line ---
	for _, line := range lines {
		if m := bpmSummaryRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			bpm, err := strconv.ParseFloat(m[1], 64)
			if err == nil && bpm > 0 {
				bpm = normalizeBPMRange(bpm)
				return math.Round(bpm*10) / 10, nil
			}
		}
	}

	// --- Strategy 2: parse individual beat timestamps (aubiotrack output) ---
	var timestamps []float64
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		t, err := strconv.ParseFloat(line, 64)
		if err != nil {
			continue // skip non-numeric lines
		}
		timestamps = append(timestamps, t)
	}

	if len(timestamps) < 2 {
		return 0, fmt.Errorf("not enough beats detected (%d timestamps)", len(timestamps))
	}

	// Compute inter-beat intervals, filtering outliers outside 20–400 BPM range
	var intervals []float64
	for i := 1; i < len(timestamps); i++ {
		interval := timestamps[i] - timestamps[i-1]
		if interval > 0.15 && interval < 3.0 { // 3.0s = 20 BPM, 0.15s = 400 BPM
			intervals = append(intervals, interval)
		}
	}

	if len(intervals) == 0 {
		return 0, fmt.Errorf("no valid beat intervals found")
	}

	// Median interval for robustness
	sort.Float64s(intervals)
	medianInterval := intervals[len(intervals)/2]
	bpm := 60.0 / medianInterval

	// Normalize to common BPM range: prefer 60–200 BPM
	bpm = normalizeBPMRange(bpm)

	return math.Round(bpm*10) / 10, nil // Round to 1 decimal
}

// normalizeBPMRange adjusts detected BPM to the most common musical range.
// Doubles values below 60 BPM, halves values above 200 BPM.
// This addresses the half-time / double-time ambiguity inherent in
// autocorrelation-based beat detection.
func normalizeBPMRange(bpm float64) float64 {
	for bpm < 60 && bpm > 0 {
		bpm *= 2
	}
	for bpm > 200 {
		bpm /= 2
	}
	return bpm
}
