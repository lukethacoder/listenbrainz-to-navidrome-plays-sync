package match

import "github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/export"

// Confidence thresholds for match quality decisions.
const (
	AutoMatchThreshold        = 0.85 // >= auto-accept
	InteractiveMatchThreshold = 0.60 // >= flag for interactive review
	// < InteractiveMatchThreshold → skip / no match
)

// Candidate is a track from navidrome.db that could match a Spotify track.
type Candidate struct {
	ID         string
	Title      string
	Artist     string
	Album      string
	Duration   float64 // seconds
	Path       string
	Score      float64 // computed similarity score [0, 1]
}

// MatchStatus describes the outcome of matching a single track.
type MatchStatus int

const (
	StatusMatched     MatchStatus = iota // auto-matched above threshold
	StatusNeedsReview                    // score in interactive range
	StatusUnmatched                      // no candidate above minimum threshold
)

// Result is the outcome of attempting to match one export track.
type Result struct {
	Track      export.ExportTrack
	Best       *Candidate  // nil if StatusUnmatched
	Candidates []Candidate // all candidates above InteractiveMatchThreshold
	Status     MatchStatus
}
