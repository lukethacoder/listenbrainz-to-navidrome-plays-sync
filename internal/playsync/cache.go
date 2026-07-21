package playsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/logger"
)

// cacheFileName is the match cache stored in the ListenBrainz output dir.
const cacheFileName = "match-cache.json"

// cacheVersion is bumped when the on-disk format changes so stale caches are
// ignored rather than mis-read.
const cacheVersion = 1

// cachedMatch is one resolved match persisted between runs.
type cachedMatch struct {
	MediaFileID string      `json:"media_file_id"`
	Method      MatchMethod `json:"method"`
	Score       float64     `json:"score"`
	MediaTitle  string      `json:"media_title"`
	MediaArtist string      `json:"media_artist"`
}

// MatchCache stores positive matches keyed by TrackPlays.Key so repeat runs
// skip re-matching tracks that were already resolved — including tracks picked
// by hand during review. Only matches are cached; misses are never stored, so
// they are always retried and the cache stays correct as the library grows.
type MatchCache struct {
	Version int                    `json:"version"`
	Matches map[string]cachedMatch `json:"matches"`
}

// cachePath returns the cache file path inside the given directory.
func cachePath(dir string) string {
	return filepath.Join(dir, cacheFileName)
}

// LoadMatchCache reads the match cache from dir. A missing, unreadable, or
// stale-version cache yields an empty cache rather than an error — the cache is
// an optimization, never a correctness dependency.
func LoadMatchCache(dir string) *MatchCache {
	empty := &MatchCache{Version: cacheVersion, Matches: map[string]cachedMatch{}}
	if dir == "" {
		return empty
	}
	data, err := os.ReadFile(cachePath(dir))
	if err != nil {
		return empty
	}
	var c MatchCache
	if err := json.Unmarshal(data, &c); err != nil || c.Version != cacheVersion || c.Matches == nil {
		logger.Debug("playsync: ignoring match cache (unreadable or stale)")
		return empty
	}
	logger.Debug("playsync: loaded %d cached matches", len(c.Matches))
	return &c
}

// Save writes the cache to dir atomically (temp file + rename).
func (c *MatchCache) Save(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating cache dir: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding match cache: %w", err)
	}
	tmp := cachePath(dir) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("writing match cache: %w", err)
	}
	if err := os.Rename(tmp, cachePath(dir)); err != nil {
		return fmt.Errorf("replacing match cache: %w", err)
	}
	return nil
}

// Get returns the cached match for a key, if present.
func (c *MatchCache) Get(key string) (cachedMatch, bool) {
	m, ok := c.Matches[key]
	return m, ok
}

// Put records a positive match under the given key.
func (c *MatchCache) Put(key string, m cachedMatch) {
	if c.Matches == nil {
		c.Matches = map[string]cachedMatch{}
	}
	c.Matches[key] = m
}

// UpdateFromOutcomes records every matched outcome into the cache, keyed by the
// track's aggregate key. Unmatched outcomes are left untouched so they retry
// next run.
func (c *MatchCache) UpdateFromOutcomes(outcomes []Outcome) {
	for _, o := range outcomes {
		if !o.Matched || o.MediaFileID == "" {
			continue
		}
		if o.Method == MethodOverride {
			continue // overrides are re-applied live each run; never bake them in
		}
		c.Put(o.Plays.Key(), cachedMatch{
			MediaFileID: o.MediaFileID,
			Method:      o.Method,
			Score:       o.Score,
			MediaTitle:  o.MediaTitle,
			MediaArtist: o.MediaArtist,
		})
	}
}
