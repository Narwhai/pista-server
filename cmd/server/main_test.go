package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRuntimeLifecycle struct {
	cleanupDone chan struct{}
	finalError  error
}

func (runtime *fakeRuntimeLifecycle) Shutdown(ctx context.Context) error {
	select {
	case <-runtime.cleanupDone:
		return runtime.finalError
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (runtime *fakeRuntimeLifecycle) Wait() error {
	<-runtime.cleanupDone
	return runtime.finalError
}

func TestShutdownAndWaitAllowsDelayedCooperativeCleanup(t *testing.T) {
	finalError := errors.New("late final cleanup error")
	runtime := &fakeRuntimeLifecycle{
		cleanupDone: make(chan struct{}),
		finalError:  finalError,
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(runtime.cleanupDone)
	}()
	started := time.Now()
	err := shutdownAndWait(runtime, 10*time.Millisecond, time.Second)
	if !errors.Is(err, finalError) {
		t.Fatalf("shutdown error = %v, want final cleanup error", err)
	}
	if elapsed := time.Since(started); elapsed < 40*time.Millisecond {
		t.Fatalf("launcher returned before delayed cleanup completed: %v", elapsed)
	}
}

func TestShutdownAndWaitReportsFinalHardTimeoutHonestly(t *testing.T) {
	runtime := &fakeRuntimeLifecycle{cleanupDone: make(chan struct{})}
	err := shutdownAndWait(runtime, 5*time.Millisecond, 20*time.Millisecond)
	close(runtime.cleanupDone)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "hard cleanup timeout") || !strings.Contains(err.Error(), "process exit") {
		t.Fatalf("hard-timeout error = %v", err)
	}
}

func TestTrustedProxyEnvironmentHasNoEmptyInferredValues(t *testing.T) {
	for _, value := range []string{"", ",", "127.0.0.1,", ",127.0.0.1", "127.0.0.1,,::1", "127.0.0.1, ::1", "localhost", "127.0.0.0/8", "192.168.1.1", "[::1]", "127.0.0.1:8080"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("WMP_TRUSTED_PROXIES", value)
			if _, err := proxiesFromEnvironment(); err == nil {
				t.Fatal("accepted malformed proxy environment")
			}
		})
	}
	t.Setenv("WMP_TRUSTED_PROXIES", "127.0.0.1,::1")
	proxies, err := proxiesFromEnvironment()
	if err != nil || len(proxies) != 2 || proxies[0] != "127.0.0.1" || proxies[1] != "::1" {
		t.Fatalf("explicit proxy list = %v, %v", proxies, err)
	}
	if err := os.Unsetenv("WMP_TRUSTED_PROXIES"); err != nil {
		t.Fatal(err)
	}
	proxies, err = proxiesFromEnvironment()
	if err != nil || len(proxies) != 0 {
		t.Fatalf("missing proxy environment inferred values: %v, %v", proxies, err)
	}
}

func TestTrustedProxyFlagIsRepeatedSingleLiteralAddress(t *testing.T) {
	var proxies trustedProxyList
	for _, value := range []string{"127.0.0.1", "::1"} {
		if err := proxies.Set(value); err != nil {
			t.Fatal(err)
		}
	}
	if proxies.String() != "127.0.0.1,::1" {
		t.Fatalf("repeated proxies = %s", proxies.String())
	}
	for _, value := range []string{"", "127.0.0.1,::1", "localhost", "127.0.0.1/32", " 127.0.0.1"} {
		if err := proxies.Set(value); err == nil {
			t.Fatalf("accepted invalid single proxy %q", value)
		}
	}
}

func TestLauncherRejectsDeploymentAndUnsafeListenBeforeStorage(t *testing.T) {
	for _, entry := range []struct {
		name, base, transport, proxies, listen, want string
	}{
		{"missing URL", "", "trusted-proxy", "127.0.0.1", "127.0.0.1:0", "public base URL"},
		{"missing transport", "https://music.example.test/", "", "127.0.0.1", "127.0.0.1:0", "transport"},
		{"unsupported transport", "https://music.example.test/", "direct-tls", "127.0.0.1", "127.0.0.1:0", "transport"},
		{"missing proxy", "https://music.example.test/", "trusted-proxy", "", "127.0.0.1:0", "trusted proxy"},
		{"unsafe URL", "http://music.example.test/", "trusted-proxy", "127.0.0.1", "127.0.0.1:0", "public base URL"},
		{"wildcard IPv4", "https://music.example.test/", "trusted-proxy", "127.0.0.1", "0.0.0.0:0", "literal loopback"},
		{"wildcard IPv6", "https://music.example.test/", "trusted-proxy", "::1", "[::]:0", "literal loopback"},
		{"hostname", "https://music.example.test/", "trusted-proxy", "127.0.0.1", "localhost:0", "literal loopback"},
		{"LAN", "https://music.example.test/", "trusted-proxy", "127.0.0.1", "192.168.1.2:8080", "literal loopback"},
	} {
		t.Run(entry.name, func(t *testing.T) {
			t.Setenv("WMP_LISTEN_ADDR", entry.listen)
			t.Setenv("WMP_PUBLIC_BASE_URL", entry.base)
			t.Setenv("WMP_TRANSPORT", entry.transport)
			t.Setenv("WMP_TRUSTED_PROXIES", entry.proxies)
			if entry.proxies == "" {
				if err := os.Unsetenv("WMP_TRUSTED_PROXIES"); err != nil {
					t.Fatal(err)
				}
			}
			base := t.TempDir()
			data, cache := filepath.Join(base, "data"), filepath.Join(base, "cache")
			t.Setenv("WMP_DATA_DIR", data)
			t.Setenv("WMP_CACHE_DIR", cache)
			err := run(nil)
			if err == nil || !strings.Contains(err.Error(), entry.want) {
				t.Fatalf("launcher rejection = %v, want %q", err, entry.want)
			}
			for _, directory := range []string{data, cache} {
				if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("invalid launcher configuration touched storage: %v", err)
				}
			}
		})
	}
}

func TestLauncherAcceptsExplicitDeploymentFlagsBeforeListenerValidation(t *testing.T) {
	t.Setenv("WMP_PUBLIC_BASE_URL", "")
	t.Setenv("WMP_TRANSPORT", "")
	t.Setenv("WMP_TRUSTED_PROXIES", "127.0.0.1")
	if err := os.Unsetenv("WMP_TRUSTED_PROXIES"); err != nil {
		t.Fatal(err)
	}
	err := run([]string{
		"-public-base-url", "https://music.example.test/music/",
		"-transport", "trusted-proxy",
		"-trusted-proxy", "127.0.0.1",
		"-trusted-proxy", "::1",
		"-listen", "localhost:0",
	})
	if err == nil || !strings.Contains(err.Error(), "listen address must be literal loopback") {
		t.Fatalf("explicit deployment flags did not reach listener validation: %v", err)
	}
}
