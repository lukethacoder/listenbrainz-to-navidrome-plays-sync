package playsync

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/match"
)

// OverrideMatch identifies which aggregated ListenBrainz track an override
// applies to. Provide either MBID (matched against the listen's recording MBID)
// or Artist+Track. Album is optional and only used to disambiguate. String
// comparisons use the same normalization as the fuzzy matcher.
type OverrideMatch struct {
	Artist string `json:"artist,omitempty"`
	Track  string `json:"track,omitempty"`
	Album  string `json:"album,omitempty"`
	MBID   string `json:"mbid,omitempty"`
}

// OverrideTarget is where a matched track should be pinned in navidrome.db.
// Exactly one of MediaFileID, MBID, the Artist+Track(+Album) metadata triplet,
// or Skip should be set. Skip forces the track to stay unmatched (nothing is
// written for it), which is how you stop a wrong auto-match.
type OverrideTarget struct {
	MediaFileID string `json:"media_file_id,omitempty"`
	MBID        string `json:"mbid,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Track       string `json:"track,omitempty"`
	Album       string `json:"album,omitempty"`
	Skip        bool   `json:"skip,omitempty"`
}

// Override pins one ListenBrainz track to a specific Navidrome media file (or
// blocks it from matching), taking precedence over MBID and fuzzy matching.
type Override struct {
	Match  OverrideMatch  `json:"match"`
	Target OverrideTarget `json:"target"`
}

// Overrides is the parsed overrides file.
type Overrides struct {
	list []Override
}

// Len reports how many overrides were loaded.
func (ovs *Overrides) Len() int {
	if ovs == nil {
		return 0
	}
	return len(ovs.list)
}

// LoadOverrides reads the overrides file at path. A missing file yields an
// empty set rather than an error — overrides are opt-in. A malformed file is an
// error so typos surface instead of being silently ignored.
func LoadOverrides(path string) (*Overrides, error) {
	if path == "" {
		return &Overrides{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Overrides{}, nil
		}
		return nil, fmt.Errorf("reading overrides %s: %w", path, err)
	}
	var list []Override
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("parsing overrides %s: %w", path, err)
	}
	return &Overrides{list: list}, nil
}

// appliesTo reports whether this override's match clause selects the given
// aggregated track.
func (m OverrideMatch) appliesTo(tp TrackPlays) bool {
	if mbid := strings.TrimSpace(m.MBID); mbid != "" {
		return tp.RecordingMBID != "" && strings.EqualFold(mbid, tp.RecordingMBID)
	}
	if m.Artist == "" || m.Track == "" {
		return false
	}
	if match.Normalize(m.Artist) != match.Normalize(tp.Artist) ||
		match.Normalize(m.Track) != match.Normalize(tp.Track) {
		return false
	}
	if m.Album != "" && match.Normalize(m.Album) != match.Normalize(tp.Album) {
		return false
	}
	return true
}
