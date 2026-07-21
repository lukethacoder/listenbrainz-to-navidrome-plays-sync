package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/joho/godotenv"
)

// Config holds all runtime configuration for the ListenBrainz → Navidrome
// plays sync.
type Config struct {
	// Path to the Navidrome SQLite database written during play sync.
	NavidromeDB string

	// ListenBrainz
	ListenBrainzUsername  string
	ListenBrainzToken     string // optional — grants relaxed rate limits
	ListenBrainzOutputDir string

	// Navidrome user annotations are written for during play sync.
	// Optional when the DB has exactly one user.
	NavidromeUsername string

	// Path to the hand-authored match overrides file. Defaults to
	// <ListenBrainzOutputDir>/overrides.json.
	MatchOverridesPath string
}

// Load reads configuration from the .env file (if present) and environment
// variables. Environment variables take precedence over .env values.
// dbOverride, if non-empty, overrides NAVIDROME_DB.
func Load(dbOverride string) (*Config, error) {
	// Load .env silently — it's optional if env vars are already set.
	_ = godotenv.Load()

	cfg := &Config{
		NavidromeDB:           os.Getenv("NAVIDROME_DB"),
		ListenBrainzUsername:  os.Getenv("LISTENBRAINZ_USERNAME"),
		ListenBrainzToken:     os.Getenv("LISTENBRAINZ_TOKEN"),
		ListenBrainzOutputDir: os.Getenv("LISTENBRAINZ_OUTPUT_DIR"),
		NavidromeUsername:     os.Getenv("NAVIDROME_USERNAME"),
		MatchOverridesPath:    os.Getenv("MATCH_OVERRIDES"),
	}

	if cfg.ListenBrainzOutputDir == "" {
		cfg.ListenBrainzOutputDir = "./listenbrainz"
	}
	if cfg.MatchOverridesPath == "" {
		cfg.MatchOverridesPath = filepath.Join(cfg.ListenBrainzOutputDir, "overrides.json")
	}
	if dbOverride != "" {
		cfg.NavidromeDB = dbOverride
	}

	return cfg, nil
}

// ValidateListenBrainz checks that the config needed for ListenBrainz fetching
// is present.
func (c *Config) ValidateListenBrainz() error {
	if c.ListenBrainzUsername == "" {
		return errors.New("missing configuration:\n  - LISTENBRAINZ_USERNAME is not set")
	}
	return nil
}

// ValidateSyncListens checks the config needed to sync ListenBrainz plays into
// navidrome.db. Presence of fetched listen data is checked at runtime.
func (c *Config) ValidateSyncListens() error {
	if c.NavidromeDB == "" {
		return errors.New("NAVIDROME_DB is not set — provide it in .env or with --db")
	}
	if _, err := os.Stat(c.NavidromeDB); err != nil {
		return fmt.Errorf("navidrome DB not found at %s: %w", c.NavidromeDB, err)
	}
	return nil
}
