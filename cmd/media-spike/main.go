//go:build desktop

// The Phase 0 spike deliberately has no database or library API integration.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"sync/atomic"
	"time"

	"web-music-player/internal/mediaspike"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:assets
var packagedAssets embed.FS

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	autoRun := flag.Bool("auto", false, "run native media checks on startup and quit after saving the report")
	quitAfterReport := flag.Bool("quit-after-report", false, "quit after a user-initiated check; exit nonzero on failure")
	reportPath := flag.String("report", "", "required path for a NEW JSON evidence file (never overwritten)")
	flag.Parse()
	shouldQuitAfterReport := *autoRun || *quitAfterReport
	if *reportPath == "" {
		return errors.New("-report is required; supply media files as positional arguments")
	}
	assets, err := fs.Sub(packagedAssets, "assets")
	if err != nil {
		return err
	}
	spike, err := mediaspike.Start(context.Background(), flag.Args(), *autoRun)
	if err != nil {
		return err
	}
	closeServer := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := spike.Close(ctx); err != nil {
			log.Printf("media listener shutdown: %v", err)
		}
	}
	defer closeServer()
	handler, err := spike.Assets(assets)
	if err != nil {
		return err
	}
	reportFile, err := os.OpenFile(*reportPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create report: %w", err)
	}
	defer reportFile.Close()
	var exitCode atomic.Int32
	exitCode.Store(1) // Auto mode succeeds only after a complete passing report.
	done := make(chan struct{})
	app := application.New(application.Options{
		Name:        "Music Player — Media Spike",
		Description: "Phase 0 native WebView / loopback media qualification",
		Assets:      application.AssetOptions{Handler: handler, DisableLogging: true},
		Mac:         application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		OnShutdown: func() {
			close(done)
			closeServer()
			if err := reportFile.Close(); err != nil {
				log.Printf("close report: %v", err)
			}
		},
		PostShutdown: func() {
			if shouldQuitAfterReport {
				os.Exit(int(exitCode.Load()))
			}
		},
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Media transport qualification — Phase 0",
		Width: 1000, Height: 780,
		URL: "/",
	})
	go func() {
		select {
		case report := <-spike.Reports:
			encoder := json.NewEncoder(reportFile)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(spike.Evidence(report)); err != nil {
				log.Printf("save report: %v", err)
			} else if err := reportFile.Sync(); err != nil {
				log.Printf("sync report: %v", err)
			} else {
				passed := true
				for i, result := range report.Results {
					if !result.Played || !result.SeekForward || !result.SeekBackward || !result.Ended || result.Error != "" ||
						(i > 0 && (result.TransitionFromPrevious == nil || !*result.TransitionFromPrevious)) {
						passed = false
					}
				}
				if passed {
					exitCode.Store(0)
				}
				log.Printf("Native media report saved to %s (all checks passed: %t)", *reportPath, passed)
			}
			if shouldQuitAfterReport {
				app.Quit()
			}
		case err := <-spike.Errors:
			log.Printf("media listener: %v", err)
			app.Quit()
		case <-done:
		}
	}()
	if shouldQuitAfterReport {
		timer := time.AfterFunc(time.Duration(len(flag.Args())*45+60)*time.Second, func() {
			log.Print("media qualification timed out without a complete report")
			app.Quit()
		})
		defer timer.Stop()
	}
	return app.Run()
}
