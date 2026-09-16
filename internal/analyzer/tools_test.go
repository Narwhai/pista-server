package analyzer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Run this test binary as aubio.exe to verify wrapper arguments and cancellation
// without depending on a system installation or a shell.
func TestMain(m *testing.M) {
	if mode := os.Getenv("WMP_AUBIO_TEST_HELPER"); mode != "" {
		if len(os.Args) != 4 || os.Args[1] != "tempo" || os.Args[2] != "-i" || os.Args[3] != "test audio.flac" {
			os.Exit(20)
		}
		switch mode {
		case "output":
			fmt.Print("120.0 bpm\n")
		case "wait":
			time.Sleep(10 * time.Second)
		default:
			os.Exit(21)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestAubioCapabilityAndExeInvocation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv(aubioBinEnv, "")
	if got := AubioCapability(); got.Available || got.Reason == "" || IsAubioAvailable() {
		t.Fatalf("missing aubio = %+v", got)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(dir, "aubio.exe")
	if err := os.WriteFile(tool, contents, 0o700); err != nil {
		t.Fatal(err)
	}
	// On Unix, PATH lookup uses the extensionless name; Windows uses PATHEXT.
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(dir, "aubio"), contents, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if got := AubioCapability(); !got.Available || got.Reason != "" || !IsAubioAvailable() {
		t.Fatalf("PATH aubio = %+v", got)
	}
	for _, invalid := range []string{filepath.Join(dir, "missing-aubio"), dir, "   "} {
		t.Setenv(aubioBinEnv, invalid)
		if got := AubioCapability(); got.Available || !strings.Contains(got.Reason, aubioBinEnv) || IsAubioAvailable() {
			t.Fatalf("invalid override must not use PATH: %+v", got)
		}
		if _, err := DetectBPMWithAubio("test audio.flac"); err == nil {
			t.Fatal("analysis must reject invalid explicit override")
		}
	}
	t.Setenv(aubioBinEnv, tool)
	if got := AubioCapability(); !got.Available || got.Reason != "" {
		t.Fatalf("explicit aubio.exe = %+v", got)
	}
	t.Setenv("WMP_AUBIO_TEST_HELPER", "output")
	bpm, err := DetectBPMWithAubioContext(context.Background(), "test audio.flac")
	if err != nil || bpm != 120 {
		t.Fatalf("aubio.exe invocation = %v, %v; want 120 BPM", bpm, err)
	}
	t.Setenv("WMP_AUBIO_TEST_HELPER", "wait")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := DetectBPMWithAubioContext(ctx, "test audio.flac"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("analysis error = %v, want deadline exceeded", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("aubio did not stop promptly after cancellation")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tool, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := AubioCapability(); got.Available || got.Reason == "" {
			t.Fatalf("nonexecutable override = %+v", got)
		}
	}
}

func TestAubioExeWrapperNameIsCaseInsensitive(t *testing.T) {
	t.Setenv(aubioBinEnv, "AUBIO.EXE")
	original := lookPath
	lookPath = func(file string) (string, error) { return file, nil }
	t.Cleanup(func() { lookPath = original })
	_, args, err := resolveAubioCommand()
	if err != nil || len(args) != 1 || args[0] != "tempo" {
		t.Fatalf("wrapper arguments = %v, %v; want [tempo]", args, err)
	}
}
