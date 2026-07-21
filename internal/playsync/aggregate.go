package playsync

import (
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/match"
)

// Key returns the stable identity of a track for aggregation and caching:
// "mbid:<recording-id>" when a MusicBrainz recording ID is present, otherwise
// "<normalized-artist>|<normalized-title>".
func (tp TrackPlays) Key() string {
	if tp.RecordingMBID != "" {
		return "mbid:" + tp.RecordingMBID
	}
	return match.Normalize(tp.Artist) + "|" + match.Normalize(tp.Track)
}

// Aggregate collapses raw listens into one TrackPlays per unique track,
// counting plays and tracking the most recent listen.
//
// Tracks are keyed by recording MBID when present, otherwise by normalized
// artist+title. The same song listened to both with and without an MBID
// produces two aggregates; Apply merges them once both resolve to the same
// media file.
func Aggregate(listens []listenbrainz.Listen) []TrackPlays {
	byKey := make(map[string]*TrackPlays)
	var order []string

	for _, l := range listens {
		if l.Track == "" || l.Artist == "" {
			continue
		}
		// Mirror TrackPlays.Key(): MBID key when present, else normalized
		// artist|title. Computed inline here because the accumulator is keyed
		// before the fields are populated.
		key := "mbid:" + l.RecordingMBID
		if l.RecordingMBID == "" {
			key = match.Normalize(l.Artist) + "|" + match.Normalize(l.Track)
		}

		tp := byKey[key]
		if tp == nil {
			tp = &TrackPlays{
				Artist:        l.Artist,
				Track:         l.Track,
				RecordingMBID: l.RecordingMBID,
			}
			byKey[key] = tp
			order = append(order, key)
		}
		tp.PlayCount++
		if l.Timestamp.After(tp.LastPlayed) {
			tp.LastPlayed = l.Timestamp
		}
		if tp.Album == "" && l.Album != "" {
			tp.Album = l.Album
		}
		if tp.DurationMs == 0 && l.DurationMs > 0 {
			tp.DurationMs = l.DurationMs
		}
	}

	out := make([]TrackPlays, 0, len(order))
	for _, key := range order {
		out = append(out, *byKey[key])
	}
	return out
}
