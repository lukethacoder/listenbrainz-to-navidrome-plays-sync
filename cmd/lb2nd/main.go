package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/config"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/logger"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/match"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/tui"
)

func main() {
	var (
		lbOnly         = flag.Bool("listenbrainz-only", false, "Only fetch ListenBrainz listening data")
		syncOnly       = flag.Bool("sync-listens-only", false, "Only sync ListenBrainz plays → navidrome.db")
		syncReviewOnly = flag.Bool("sync-review-listens-only", false, "Only review unmatched ListenBrainz tracks and sync the picks")
		minListens     = flag.Int("min-listens", 10, "Skip unmatched tracks with fewer than this many listens during review")
		dbPath         = flag.String("db", "", "Override NAVIDROME_DB path")
		overridesPath  = flag.String("overrides", "", "Override the match overrides file path (default <listenbrainz dir>/overrides.json)")
		find           = flag.String("find", "", "Search navidrome.db for tracks and print their media_file_id + path (for authoring overrides), then exit")
		debug          = flag.Bool("debug", false, "Write debug logs to ./debug.log")
	)
	flag.Parse()

	if *debug {
		if err := logger.Init("./debug.log"); err != nil {
			fatal(err)
		}
		defer logger.Close()
		logger.Debug("startup: listenbrainz-only=%v sync-listens-only=%v sync-review-listens-only=%v",
			*lbOnly, *syncOnly, *syncReviewOnly)
	}

	cfg, err := config.Load(*dbPath)
	if err != nil {
		fatal(err)
	}
	if *overridesPath != "" {
		cfg.MatchOverridesPath = *overridesPath
	}

	// --find is a standalone lookup helper for discovering media_file_ids to
	// pin in the overrides file. It needs the DB but not any ListenBrainz data.
	if *find != "" {
		if err := cfg.ValidateSyncListens(); err != nil {
			fatal(err)
		}
		if err := runFind(cfg.NavidromeDB, *find); err != nil {
			fatal(err)
		}
		return
	}

	flags := tui.Flags{
		ListenBrainzOnly:      *lbOnly,
		SyncListensOnly:       *syncOnly,
		SyncReviewListensOnly: *syncReviewOnly,
		MinListens:            *minListens,
	}

	// Validate only what's needed for the selected path.
	// In menu mode (no flags) validation is deferred until the user picks an option.
	switch {
	case *lbOnly:
		if err := cfg.ValidateListenBrainz(); err != nil {
			fatal(err)
		}
	case *syncOnly, *syncReviewOnly:
		if err := cfg.ValidateSyncListens(); err != nil {
			fatal(err)
		}
	}

	if err := tui.Run(cfg, flags); err != nil {
		fatal(err)
	}
}

// runFind prints library tracks matching query, with the media_file_id and path
// needed to author an overrides entry.
func runFind(dbPath, query string) error {
	m, err := match.NewMatcher(dbPath)
	if err != nil {
		return err
	}
	defer m.Close()

	candidates, err := m.Search(context.Background(), query)
	if err != nil {
		return err
	}
	if len(candidates) == 0 {
		fmt.Printf("No tracks found for %q\n", query)
		return nil
	}
	fmt.Printf("%d result(s) for %q:\n\n", len(candidates), query)
	for _, c := range candidates {
		fmt.Printf("  %s — %s\n", c.Artist, c.Title)
		if c.Album != "" {
			fmt.Printf("    album:         %s\n", c.Album)
		}
		fmt.Printf("    media_file_id: %s\n", c.ID)
		fmt.Printf("    path:          %s\n\n", c.Path)
	}
	return nil
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}
