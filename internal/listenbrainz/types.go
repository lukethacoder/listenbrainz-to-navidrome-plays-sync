package listenbrainz

import (
	"encoding/json"
	"time"
)

// Listen is a single track play record from ListenBrainz.
type Listen struct {
	Artist        string    `json:"artist"`
	Album         string    `json:"album,omitempty"`
	Track         string    `json:"track"`
	Timestamp     time.Time `json:"timestamp"`
	RecordingMBID string    `json:"recording_mbid,omitempty"`
	DurationMs    int       `json:"duration_ms,omitempty"`
	// Raw preserves the complete server record; legacy caches omit this field.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// MonthFile is the on-disk cache for one calendar month of listens.
type MonthFile struct {
	Month     string    `json:"month"` // "YYYY-MM"
	FetchedAt time.Time `json:"fetched_at"`
	Total     int       `json:"total"`
	Listens   []Listen  `json:"listens"`
}

// FetchProgress is sent on the progress channel during a Fetch call.
type FetchProgress struct {
	Month     string // "YYYY-MM"
	Page      int    // pages fetched so far for this month
	Listens   int    // listens collected so far for this month
	Skipped   bool   // true if the month was already cached
	MonthDone bool   // true when the month has been saved
	AllDone   bool   // true when the full history has been processed
	Err       error
}
