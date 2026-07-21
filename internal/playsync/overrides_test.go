package playsync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOverridesMissingFileIsEmpty(t *testing.T) {
	ovs, err := LoadOverrides(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if ovs.Len() != 0 {
		t.Fatalf("want 0 overrides, got %d", ovs.Len())
	}
}

func TestLoadOverridesMalformedErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "overrides.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOverrides(path); err == nil {
		t.Fatal("malformed overrides should error")
	}
}

func TestOverrideAppliesTo(t *testing.T) {
	tests := []struct {
		name  string
		match OverrideMatch
		track TrackPlays
		want  bool
	}{
		{
			name:  "artist+track case/punct insensitive",
			match: OverrideMatch{Artist: "The Artist!", Track: "Song (Instrumental)"},
			track: TrackPlays{Artist: "the artist", Track: "song instrumental"},
			want:  true,
		},
		{
			name:  "artist+track mismatch",
			match: OverrideMatch{Artist: "Artist", Track: "Song"},
			track: TrackPlays{Artist: "Artist", Track: "Different"},
			want:  false,
		},
		{
			name:  "album must match when set",
			match: OverrideMatch{Artist: "Artist", Track: "Song", Album: "Album A"},
			track: TrackPlays{Artist: "Artist", Track: "Song", Album: "Album B"},
			want:  false,
		},
		{
			name:  "mbid match case-insensitive",
			match: OverrideMatch{MBID: "ABC-123"},
			track: TrackPlays{RecordingMBID: "abc-123"},
			want:  true,
		},
		{
			name:  "mbid clause ignores artist/track",
			match: OverrideMatch{MBID: "abc-123"},
			track: TrackPlays{Artist: "x", Track: "y", RecordingMBID: "zzz"},
			want:  false,
		},
		{
			name:  "incomplete clause never matches",
			match: OverrideMatch{Artist: "Artist"},
			track: TrackPlays{Artist: "Artist", Track: "Song"},
			want:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.match.appliesTo(tt.track); got != tt.want {
				t.Errorf("appliesTo = %v, want %v", got, tt.want)
			}
		})
	}
}
