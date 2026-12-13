// lb-dedupe is deliberately separate from the Navidrome sync entry point.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/config"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/dedupe"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run() error {
	output := flag.String("output", "", "New calibration JSON path (never overwritten)")
	window := flag.Int64("window", 120, "Candidate proximity in seconds; not a duplicate verdict")
	samples := flag.Int("samples", 8, "Maximum cache-discovered samples (1..32)")
	pages := flag.Int("max-pages", 4, "Maximum pages per sample; exhaustion marks incomplete")
	start := flag.String("start", "", "Explicit range start, RFC3339 (inclusive; requires --end)")
	end := flag.String("end", "", "Explicit range end, RFC3339 (exclusive; requires --start)")
	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected arguments; analysis only, no execution command")
	}
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	if err := cfg.ValidateListenBrainz(); err != nil {
		return err
	}
	if *output == "" {
		dir := filepath.Join(cfg.ListenBrainzOutputDir, "dedupe")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		*output = filepath.Join(dir, "calibration-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".json")
	}
	opts := dedupe.Options{Account: cfg.ListenBrainzUsername, WindowSeconds: *window, MaxPages: *pages, Output: *output, SampleCount: *samples}
	if *start != "" || *end != "" {
		a, err := time.Parse(time.RFC3339, *start)
		if err != nil {
			return fmt.Errorf("--start: %w", err)
		}
		b, err := time.Parse(time.RFC3339, *end)
		if err != nil {
			return fmt.Errorf("--end: %w", err)
		}
		opts.Samples = []dedupe.Sample{{Start: a.Unix(), End: b.Unix(), Reason: "explicit user range"}}
	} else {
		opts.Cache, err = listenbrainz.NewStore(cfg.ListenBrainzOutputDir)
		if err != nil {
			return err
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	fmt.Println("Read-only calibration: no deletion requests, no monthly cache changes.")
	analysisErr := dedupe.Analyze(ctx, listenbrainz.NewEvidenceClient(cfg.ListenBrainzUsername, cfg.ListenBrainzToken, nil), opts)
	if analysisErr != nil {
		return fmt.Errorf("analysis failed (any partial evidence is at %s): %w", *output, analysisErr)
	}
	bits, err := os.ReadFile(*output)
	if err != nil {
		return err
	}
	var p dedupe.Plan
	if err := json.Unmarshal(bits, &p); err != nil {
		return err
	}
	fmt.Printf("Plan: %s\nRecommended deletions: %d | Review-only groups: %d | Blocked groups: %d\n",
		*output, len(p.Recommended), len(p.ReviewOnly), len(p.Blocked))
	for i, s := range p.Samples {
		fmt.Printf("Sample %d: %s — %d records, complete=%t %s\n", i, s.Reason, len(s.Records), s.Complete, s.Problem)
	}
	return nil
}
