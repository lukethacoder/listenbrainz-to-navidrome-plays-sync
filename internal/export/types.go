package export

// ExportTrack is the normalized per-track shape the matcher consumes. It
// originated as the Spotify export schema; the play-sync flow reuses it as the
// common input type when matching ListenBrainz listens against navidrome.db.
type ExportTrack struct {
	Name       string   `json:"name"`
	Artists    []string `json:"artists"`
	Album      string   `json:"album"`
	DurationMs int      `json:"duration_ms"`
	ISRC       string   `json:"isrc"`
}
