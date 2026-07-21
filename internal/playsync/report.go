package playsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

type unmatchedEntry struct {
	Artist        string    `json:"artist"`
	Track         string    `json:"track"`
	Album         string    `json:"album,omitempty"`
	PlayCount     int       `json:"play_count"`
	LastPlayed    time.Time `json:"last_played"`
	NeedsReview   bool      `json:"needs_review"` // a close candidate existed but scored below the auto threshold
	BestCandidate string    `json:"best_candidate,omitempty"`
	BestScore     float64   `json:"best_score,omitempty"`
}

// WriteUnmatchedReport writes tracks that could not be confidently matched to
// <dir>/unmatched-sync.json, most-played first, and returns the file path.
// Returns "" if every track matched.
func WriteUnmatchedReport(dir string, outcomes []Outcome) (string, error) {
	var entries []unmatchedEntry
	for _, o := range outcomes {
		if o.Matched || o.Skipped {
			continue // matched, or intentionally blocked via an override
		}
		e := unmatchedEntry{
			Artist:      o.Plays.Artist,
			Track:       o.Plays.Track,
			Album:       o.Plays.Album,
			PlayCount:   o.Plays.PlayCount,
			LastPlayed:  o.Plays.LastPlayed,
			NeedsReview: o.NeedsReview,
		}
		if o.NeedsReview {
			e.BestCandidate = o.MediaArtist + " – " + o.MediaTitle
			e.BestScore = o.Score
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return "", nil
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].PlayCount > entries[j].PlayCount
	})

	path := filepath.Join(dir, "unmatched-sync.json")
	f, err := os.Create(path)
	if err != nil {
		return "", fmt.Errorf("creating unmatched report: %w", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(entries); err != nil {
		return "", fmt.Errorf("writing unmatched report: %w", err)
	}
	return path, nil
}
