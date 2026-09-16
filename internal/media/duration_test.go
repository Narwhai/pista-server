package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test executable doubles as a portable ffprobe stand-in. No installed
// tools, shell, recordings, or library database are needed by these tests.
func TestMain(m *testing.M) {
	if mode := os.Getenv("WMP_DURATION_TEST_HELPER"); mode != "" {
		if len(os.Args) != 8 || os.Args[1] != "-v" || os.Args[2] != "error" ||
			os.Args[3] != "-show_entries" || os.Args[4] != "format=duration" ||
			os.Args[5] != "-of" || os.Args[6] != "default=noprint_wrappers=1:nokey=1" ||
			os.Args[7] != os.Getenv("WMP_DURATION_TEST_INPUT") {
			os.Exit(20)
		}
		switch mode {
		case "output":
			fmt.Print(os.Getenv("WMP_DURATION_TEST_OUTPUT"))
		case "fail":
			os.Exit(3)
		case "wait":
			time.Sleep(10 * time.Second)
		default:
			os.Exit(21)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestParseDuration(t *testing.T) {
	for _, test := range []struct {
		input string
		want  int
	}{
		{" 123.987\n", 123}, {"1", 1}, {"3600.5", 3600},
	} {
		t.Run(test.input, func(t *testing.T) {
			got, err := parseDuration(test.input)
			if err != nil || got != test.want {
				t.Fatalf("parseDuration(%q) = %d, %v; want %d", test.input, got, err, test.want)
			}
		})
	}
	for _, input := range []string{"", "N/A", "invalid", "0", "-1", "0.5", "NaN", "+Inf", "-Inf", "12\n13", "1e100", strconv.FormatFloat(math.Exp2(strconv.IntSize-1), 'f', 0, 64)} {
		t.Run("invalid/"+input, func(t *testing.T) {
			if _, err := parseDuration(input); err == nil {
				t.Fatalf("accepted invalid duration %q", input)
			}
		})
	}
}

func configureProbeHelper(t *testing.T, input, mode, output string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFPROBE_BIN", binary)
	t.Setenv("WMP_DURATION_TEST_HELPER", mode)
	t.Setenv("WMP_DURATION_TEST_INPUT", input)
	t.Setenv("WMP_DURATION_TEST_OUTPUT", output)
}

func TestReadDurationProbesAllNonMP3Formats(t *testing.T) {
	for _, ext := range []string{".flac", ".ogg", ".m4a", ".FLAC", ".OGG", ".M4A"} {
		t.Run(ext, func(t *testing.T) {
			input := filepath.Join(t.TempDir(), "-track with spaces"+ext)
			configureProbeHelper(t, input, "output", "123.75\n")
			got, err := ReadDuration(context.Background(), input)
			if err != nil || got != 123 {
				t.Fatalf("ReadDuration = %d, %v; want 123", got, err)
			}
		})
	}
}

func TestReadDurationProbeFailures(t *testing.T) {
	for _, test := range []struct{ mode, output string }{
		{"fail", "123"}, {"output", "N/A"}, {"output", "0"}, {"output", "NaN"},
	} {
		t.Run(test.mode+test.output, func(t *testing.T) {
			input := filepath.Join(t.TempDir(), "test.flac")
			configureProbeHelper(t, input, test.mode, test.output)
			if _, err := ReadDuration(context.Background(), input); err == nil {
				t.Fatal("expected duration error")
			}
		})
	}
}

func TestReadDurationCancellation(t *testing.T) {
	input := filepath.Join(t.TempDir(), "test.ogg")
	configureProbeHelper(t, input, "wait", "")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ReadDuration(ctx, input); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("duration error = %v, want deadline exceeded", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("cancelled probe did not exit promptly")
	}
	ctx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	for _, ext := range []string{".mp3", ".flac"} {
		if _, err := ReadDuration(ctx, "cancelled"+ext); !errors.Is(err, context.Canceled) {
			t.Fatalf("duration error = %v, want cancelled", err)
		}
	}
}

func TestReadDurationNativeMP3(t *testing.T) {
	t.Setenv("FFPROBE_BIN", filepath.Join(t.TempDir(), "missing-ffprobe"))
	// Generate 80 MPEG-1 Layer III silence frames: 128kbps, 44.1kHz,
	// no padding, 1152 samples/frame. No copyrighted audio is used.
	frame := make([]byte, 417)
	copy(frame, []byte{0xff, 0xfb, 0x90, 0x00})
	path := filepath.Join(t.TempDir(), "silence.MP3")
	if err := os.WriteFile(path, bytes.Repeat(frame, 80), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDuration(context.Background(), path)
	if err != nil || got != 2 {
		t.Fatalf("native MP3 duration = %d, %v; want 2 seconds without ffprobe", got, err)
	}
	if err := os.WriteFile(path, []byte("invalid MP3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDuration(context.Background(), path); err == nil {
		t.Fatal("invalid MP3 must return an error")
	}
	if _, err := ReadDuration(context.Background(), path+".wav"); err == nil {
		t.Fatal("unsupported format must return an error")
	}
	if _, err := ReadDuration(context.Background(), path+"missing.mp3"); err == nil {
		t.Fatal("missing MP3 must return an error")
	}
}

func TestFFprobeCapability(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("FFPROBE_BIN", "")
	if got := FFprobeCapability(); got.Available || got.Reason == "" {
		t.Fatalf("missing ffprobe = %+v", got)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	name := "ffprobe"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	tool := filepath.Join(dir, name)
	if err := os.WriteFile(tool, contents, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := FFprobeCapability(); !got.Available || got.Reason != "" {
		t.Fatalf("PATH ffprobe = %+v", got)
	}
	for _, invalid := range []string{filepath.Join(dir, "missing"), dir, "   "} {
		t.Setenv("FFPROBE_BIN", invalid)
		if got := FFprobeCapability(); got.Available || !strings.Contains(got.Reason, "FFPROBE_BIN") {
			t.Fatalf("invalid override must not use PATH: %+v", got)
		}
		if _, err := ReadDuration(context.Background(), "test.flac"); err == nil {
			t.Fatal("duration read accepted invalid override")
		}
	}
	t.Setenv("FFPROBE_BIN", tool)
	if got := FFprobeCapability(); !got.Available || got.Reason != "" {
		t.Fatalf("explicit ffprobe = %+v", got)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tool, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := FFprobeCapability(); got.Available || got.Reason == "" {
			t.Fatalf("nonexecutable override = %+v", got)
		}
	}
}
