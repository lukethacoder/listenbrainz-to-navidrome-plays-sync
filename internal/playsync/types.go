package playsync

import (
	"time"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/match"
)

// TrackPlays is the aggregate of all listens for one unique track.
type TrackPlays struct {
	Artist        string
	Track         string
	Album         string
	RecordingMBID string // lowercase MusicBrainz recording ID, "" if unknown
	DurationMs    int
	PlayCount     int
	LastPlayed    time.Time
}

// MatchMethod describes how a track was resolved to a media file.
type MatchMethod string

const (
	MethodMBID     MatchMethod = "mbid"     // exact MusicBrainz recording ID match
	MethodFuzzy    MatchMethod = "fuzzy"    // FTS/LIKE + Jaro-Winkler above auto threshold
	MethodManual   MatchMethod = "manual"   // picked by the user during interactive review
	MethodOverride MatchMethod = "override" // pinned (or blocked) by the overrides file
)

// Outcome is the result of matching one aggregated track against navidrome.db.
type Outcome struct {
	Plays       TrackPlays
	Matched     bool
	NeedsReview bool // a candidate existed but scored below the auto threshold
	Skipped     bool // intentionally left unmatched by an overrides file skip:true entry
	Method      MatchMethod
	Score       float64
	MediaFileID string
	MediaTitle  string // matched (or best-candidate) title, for reporting
	MediaArtist string

	// Candidates holds the fuzzy candidates for NeedsReview outcomes so
	// interactive review can offer them without re-matching.
	Candidates []match.Candidate
}

// MatchProgress is sent on the progress channel during MatchAll.
type MatchProgress struct {
	Done    int
	Total   int
	Track   string // "Artist – Title" currently being matched
	Matched bool
}

// ApplyProgress is sent on the progress channel during Apply.
type ApplyProgress struct {
	Done  int
	Total int
}

// ApplyStats counts annotation writes for one item type.
type ApplyStats struct {
	Inserted  int // new annotation rows
	Updated   int // existing rows with raised play_count/play_date
	Unchanged int // existing rows already at or above the synced values
}

// ApplyResult summarises the annotation writes performed by Apply.
type ApplyResult struct {
	BackupPath string
	Tracks     ApplyStats
	Albums     ApplyStats
	Artists    ApplyStats
}
