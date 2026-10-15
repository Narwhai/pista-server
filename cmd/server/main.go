package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"web-music-player/internal/analyzer"
	"web-music-player/internal/app"
	"web-music-player/internal/httpsecurity"
)

const (
	draftCleanupInterval      = 24 * time.Hour
	httpShutdownTimeout       = 10 * time.Second
	readHeaderTimeout         = 5 * time.Second
	idleTimeout               = 2 * time.Minute
	backgroundTaskConcurrency = 4
	runtimeShutdownWait       = 3 * httpShutdownTimeout
	launcherFinalCleanupWait  = 30 * time.Second
)

type stringList []string

func (values *stringList) String() string {
	return strings.Join(*values, string(filepath.ListSeparator))
}
func (values *stringList) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("library root cannot be empty")
	}
	*values = append(*values, value)
	return nil
}

type trustedProxyList []string

func (values *trustedProxyList) String() string { return strings.Join(*values, ",") }

func (values *trustedProxyList) Set(value string) error {
	address, err := netip.ParseAddr(value)
	if err != nil || address.Zone() != "" || !address.Unmap().IsLoopback() {
		return errors.New("trusted proxy must be a literal loopback IP address")
	}
	*values = append(*values, value)
	return nil
}

func proxiesFromEnvironment() (trustedProxyList, error) {
	value, present := os.LookupEnv("WMP_TRUSTED_PROXIES")
	if !present {
		return nil, nil
	}
	var proxies trustedProxyList
	for _, part := range strings.Split(value, ",") {
		if err := proxies.Set(part); err != nil {
			return nil, err
		}
	}
	return proxies, nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Printf("server stopped: %v", err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	flags := flag.NewFlagSet("server", flag.ContinueOnError)
	listenAddress := environmentListenAddress()
	dataDir := os.Getenv("WMP_DATA_DIR")
	cacheDir := os.Getenv("WMP_CACHE_DIR")
	legacyPathRoot := os.Getenv("WMP_LEGACY_PATH_ROOT")
	libraryRoots := rootsFromEnvironment(os.Getenv("WMP_LIBRARY_ROOTS"))
	publicBaseURL := os.Getenv("WMP_PUBLIC_BASE_URL")
	transport := os.Getenv("WMP_TRANSPORT")
	trustedProxies, err := proxiesFromEnvironment()
	if err != nil {
		return err
	}

	flags.StringVar(&listenAddress, "listen", listenAddress, "HTTP listen address (or WMP_LISTEN_ADDR / PORT)")
	flags.StringVar(&dataDir, "data-dir", dataDir, "absolute mutable data directory (or WMP_DATA_DIR)")
	flags.StringVar(&cacheDir, "cache-dir", cacheDir, "absolute disposable cache directory (or WMP_CACHE_DIR)")
	flags.StringVar(&legacyPathRoot, "legacy-path-root", legacyPathRoot, "original absolute working root for legacy relative paths")
	flags.Var(&libraryRoots, "library-root", "absolute library root; repeat for multiple roots")
	flags.StringVar(&publicBaseURL, "public-base-url", publicBaseURL, "canonical slash-terminated public HTTPS URL (or WMP_PUBLIC_BASE_URL)")
	flags.StringVar(&transport, "transport", transport, "required transport: trusted-proxy (or WMP_TRANSPORT)")
	flags.Var(&trustedProxies, "trusted-proxy", "literal loopback proxy IP; repeat for multiple peers (or comma-separated WMP_TRUSTED_PROXIES)")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %s", strings.Join(flags.Args(), " "))
	}
	if strings.TrimSpace(listenAddress) == "" {
		return errors.New("listen address is required; set -listen, WMP_LISTEN_ADDR, or PORT")
	}

	deployment := httpsecurity.Config{
		PublicBaseURL:  publicBaseURL,
		Transport:      transport,
		TrustedProxies: trustedProxies,
	}
	if _, err := httpsecurity.New(deployment); err != nil {
		return err
	}
	listen, err := netip.ParseAddrPort(listenAddress)
	if err != nil || listen.Addr().Zone() != "" || !listen.Addr().Unmap().IsLoopback() {
		return errors.New("listen address must be literal loopback TCP with an explicit port")
	}

	// Bind first so an occupied address cannot trigger database migration or workers.
	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listenAddress, err)
	}

	signalContext, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	logger := log.New(os.Stderr, "", log.LstdFlags)
	runtime, err := app.Start(signalContext, app.Config{
		HTTPDeployment:            deployment,
		DataDir:                   dataDir,
		CacheDir:                  cacheDir,
		LibraryRoots:              libraryRoots,
		LegacyPathRoot:            legacyPathRoot,
		AnalysisWorkers:           analyzer.DefaultWorkers(),
		BackgroundTaskConcurrency: backgroundTaskConcurrency,
		DraftCleanupInterval:      draftCleanupInterval,
		HTTPShutdownTimeout:       httpShutdownTimeout,
		ReadHeaderTimeout:         readHeaderTimeout,
		IdleTimeout:               idleTimeout,
		Logger:                    logger,
	}, listener)
	if err != nil {
		return err
	}
	logger.Printf("server listening on %s", runtime.Addr())

	wait := make(chan error, 1)
	go func() { wait <- runtime.Wait() }()
	select {
	case err := <-wait:
		return err
	case <-signalContext.Done():
		return shutdownAndWait(runtime, runtimeShutdownWait, launcherFinalCleanupWait)
	}
}

type runtimeLifecycle interface {
	Shutdown(context.Context) error
	Wait() error
}

// shutdownAndWait gives callers a bounded first wait without confusing that
// bound with cleanup completion. If cleanup is still cooperative, the launcher
// waits once more; exhausting that final bound means the process will exit and
// in-process cleanup cannot continue.
func shutdownAndWait(runtime runtimeLifecycle, initialWait time.Duration, finalWait time.Duration) error {
	if runtime == nil {
		return errors.New("runtime lifecycle is required")
	}
	if initialWait <= 0 || finalWait <= 0 {
		return errors.New("runtime shutdown waits must be positive")
	}
	shutdownContext, cancelShutdown := context.WithTimeout(context.Background(), initialWait)
	shutdownErr := runtime.Shutdown(shutdownContext)
	cancelShutdown()
	if !errors.Is(shutdownErr, context.DeadlineExceeded) && !errors.Is(shutdownErr, context.Canceled) {
		return shutdownErr
	}

	completion := make(chan error, 1)
	go func() {
		completion <- runtime.Wait()
	}()
	finalTimer := time.NewTimer(finalWait)
	defer finalTimer.Stop()
	select {
	case err := <-completion:
		return err
	case <-finalTimer.C:
		return fmt.Errorf(
			"launcher hard cleanup timeout after %s; process exit will stop unfinished in-process cleanup: %w",
			finalWait,
			context.DeadlineExceeded,
		)
	}
}

func environmentListenAddress() string {
	if address := strings.TrimSpace(os.Getenv("WMP_LISTEN_ADDR")); address != "" {
		return address
	}
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		return net.JoinHostPort("", port)
	}
	return ""
}

func rootsFromEnvironment(value string) stringList {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := filepath.SplitList(value)
	roots := make(stringList, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			roots = append(roots, part)
		}
	}
	return roots
}
