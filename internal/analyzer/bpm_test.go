package analyzer

import (
	"math"
	"os"
	"testing"
)

func TestExtractBPMFromRaw(t *testing.T) {
	tests := []struct {
		name     string
		raw      map[string]any
		expected float64
	}{
		// ID3v2.3/2.4 — TBPM frame (string value)
		{"ID3v2 TBPM integer string", map[string]any{"TBPM": "120"}, 120.0},
		{"ID3v2 TBPM fractional", map[string]any{"TBPM": "128.5"}, 128.5},
		{"ID3v2 TBPM with whitespace", map[string]any{"TBPM": " 140 "}, 140.0},

		// ID3v2.2 — TBP frame (string value)
		{"ID3v2.2 TBP", map[string]any{"TBP": "140"}, 140.0},

		// MP4/M4A — tmpo atom (int value from uint8 class)
		{"MP4 tmpo int", map[string]any{"tmpo": 120}, 120.0},
		{"MP4 tmpo int64", map[string]any{"tmpo": int64(130)}, 130.0},

		// Vorbis (FLAC/OGG) — "bpm" key (lowercased by dhowden/tag)
		{"Vorbis bpm lowercased", map[string]any{"bpm": "95"}, 95.0},

		// Edge cases — no BPM / invalid values
		{"No BPM tags present", map[string]any{"TALB": "Album", "TIT2": "Title"}, 0},
		{"BPM of zero ignored", map[string]any{"TBPM": "0"}, 0},
		{"Negative BPM ignored", map[string]any{"TBPM": "-10"}, 0},
		{"Empty raw map", map[string]any{}, 0},
		{"Nil raw map", nil, 0},
		{"Non-numeric TBPM", map[string]any{"TBPM": "fast"}, 0},
		{"Empty string TBPM", map[string]any{"TBPM": ""}, 0},

		// Priority ordering: TBPM checked before bpm
		{"TBPM takes priority over bpm", map[string]any{"TBPM": "120", "bpm": "130"}, 120.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractBPMFromRaw(tt.raw)
			if result != tt.expected {
				t.Errorf("extractBPMFromRaw(%v) = %v, want %v", tt.raw, result, tt.expected)
			}
		})
	}
}

func TestParseBPMFromAubioOutput(t *testing.T) {
	tests := []struct {
		name      string
		output    string
		wantBPM   float64
		wantError bool
	}{
		{
			name: "120 BPM (0.5s intervals)",
			output: `0.000
0.500
1.000
1.500
2.000
2.500
3.000`,
			wantBPM: 120.0,
		},
		{
			name: "90 BPM (0.667s intervals)",
			output: `0.000
0.667
1.333
2.000
2.667
3.333
4.000`,
			wantBPM: 89.9, // 60/0.667 ≈ 89.955, rounded to 1 decimal
		},
		{
			name: "140 BPM (0.4286s intervals)",
			output: `0.000
0.4286
0.8571
1.2857
1.7143
2.1429
2.5714
3.0000`,
			wantBPM: 140.0,
		},
		{
			name:      "empty output",
			output:    "",
			wantError: true,
		},
		{
			name:      "single timestamp (not enough beats)",
			output:    "0.500\n",
			wantError: true,
		},
		{
			name: "with trailing whitespace and empty lines",
			output: `
0.000
0.500

1.000
1.500

`,
			wantBPM: 120.0,
		},
		{
			name: "very slow tempo (30 BPM raw → doubled to 60)",
			output: `0.000
2.000
4.000
6.000
8.000`,
			wantBPM: 60.0, // 30 BPM raw, doubled to 60
		},
		{
			name: "very fast tempo (240 BPM raw → halved to 120)",
			output: `0.000
0.250
0.500
0.750
1.000
1.250`,
			wantBPM: 120.0, // 240 BPM raw, halved to 120
		},
		// --- aubio tempo direct BPM summary format (≥0.4.7) ---
		{
			name:    "direct BPM summary line",
			output:  "123.67 bpm\n",
			wantBPM: 123.7,
		},
		{
			name:    "direct BPM summary with verbose prefix",
			output:  "read 233.31s (10288868 samples in 20096 blocks of 512) from /path/to/file.flac at 44100Hz\n123.67 bpm\n",
			wantBPM: 123.7,
		},
		{
			name:    "direct BPM summary uppercase",
			output:  "95.0 BPM\n",
			wantBPM: 95.0,
		},
		{
			name:    "direct BPM summary high value gets normalized",
			output:  "240.0 bpm\n",
			wantBPM: 120.0, // halved from 240
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bpm, err := parseBPMFromAubioOutput(tt.output)
			if tt.wantError {
				if err == nil {
					t.Errorf("expected error, got bpm=%v", bpm)
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			if math.Abs(bpm-tt.wantBPM) > 0.15 {
				t.Errorf("parseBPMFromAubioOutput() = %v, want ~%v (diff=%v)", bpm, tt.wantBPM, math.Abs(bpm-tt.wantBPM))
			}
		})
	}
}

func TestNormalizeBPMRange(t *testing.T) {
	tests := []struct {
		input    float64
		expected float64
	}{
		{120, 120}, // already in range
		{90, 90},   // already in range
		{60, 60},   // boundary
		{200, 200}, // boundary
		{30, 60},   // doubled: 30→60 (now in range)
		{45, 90},   // doubled: 45→90
		{50, 100},  // doubled: 50→100
		{240, 120}, // halved: 240→120
		{300, 150}, // halved: 300→150
		{400, 200}, // halved: 400→200 (now in range)
		{0, 0},     // zero stays zero
	}

	for _, tt := range tests {
		t.Run("", func(t *testing.T) {
			result := normalizeBPMRange(tt.input)
			if result != tt.expected {
				t.Errorf("normalizeBPMRange(%v) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestIsAubioAvailable(t *testing.T) {
	// This is an integration test — it checks the current system.
	// We don't assert the result, just ensure it doesn't panic.
	_ = IsAubioAvailable()
}

func TestResolveAubioCommandPrefersEnvOverride(t *testing.T) {
	t.Setenv(aubioBinEnv, "/tmp/custom-aubiotrack")
	original := lookPath
	lookPath = func(file string) (string, error) {
		if file == "/tmp/custom-aubiotrack" {
			return file, nil
		}
		return "", os.ErrNotExist
	}
	defer func() { lookPath = original }()

	binary, prefixArgs, err := resolveAubioCommand()
	if err != nil {
		t.Fatalf("resolveAubioCommand() error: %v", err)
	}
	if binary != "/tmp/custom-aubiotrack" {
		t.Fatalf("binary = %q, want %q", binary, "/tmp/custom-aubiotrack")
	}
	if len(prefixArgs) != 0 {
		t.Fatalf("expected no prefix args for aubiotrack-style binary, got %v", prefixArgs)
	}
}

func TestResolveAubioCommandUsesAubioWrapper(t *testing.T) {
	t.Setenv(aubioBinEnv, "")
	original := lookPath
	lookPath = func(file string) (string, error) {
		if file == "aubio" {
			return "/usr/bin/aubio", nil
		}
		return "", os.ErrNotExist
	}
	defer func() { lookPath = original }()

	binary, prefixArgs, err := resolveAubioCommand()
	if err != nil {
		t.Fatalf("resolveAubioCommand() error: %v", err)
	}
	if binary != "/usr/bin/aubio" {
		t.Fatalf("binary = %q, want %q", binary, "/usr/bin/aubio")
	}
	if len(prefixArgs) != 1 || prefixArgs[0] != "tempo" {
		t.Fatalf("expected prefix args [tempo], got %v", prefixArgs)
	}
}

func TestResolveAubioCommandFallsBackToAubiotrack(t *testing.T) {
	t.Setenv(aubioBinEnv, "")
	original := lookPath
	lookPath = func(file string) (string, error) {
		if file == "aubiotrack" {
			return "/usr/bin/aubiotrack", nil
		}
		return "", os.ErrNotExist
	}
	defer func() { lookPath = original }()

	binary, prefixArgs, err := resolveAubioCommand()
	if err != nil {
		t.Fatalf("resolveAubioCommand() error: %v", err)
	}
	if binary != "/usr/bin/aubiotrack" {
		t.Fatalf("binary = %q, want %q", binary, "/usr/bin/aubiotrack")
	}
	if len(prefixArgs) != 0 {
		t.Fatalf("expected no prefix args, got %v", prefixArgs)
	}
}

func TestResolveAubioCommandErrorsWhenUnavailable(t *testing.T) {
	t.Setenv(aubioBinEnv, "")
	original := lookPath
	lookPath = func(file string) (string, error) {
		return "", os.ErrNotExist
	}
	defer func() { lookPath = original }()

	_, _, err := resolveAubioCommand()
	if err == nil {
		t.Fatal("expected error when no aubio binary is available")
	}
}
