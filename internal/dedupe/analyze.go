// Package dedupe implements read-only calibration, never remote mutation.
package dedupe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
)

type Sample struct {
	Start  int64  `json:"start_inclusive"`
	End    int64  `json:"end_exclusive"`
	Reason string `json:"selection_reason"`
}

type Options struct {
	Account       string
	WindowSeconds int64
	MaxPages      int
	Samples       []Sample
	Output        string
	Cache         *listenbrainz.Store
	SampleCount   int
}

type Acquisition struct {
	Sample
	FetchedAt time.Time               `json:"fetched_at"`
	Complete  bool                    `json:"complete"`
	Problem   string                  `json:"problem,omitempty"`
	Records   []listenbrainz.Listen   `json:"records"`
	Pages     [][]listenbrainz.Listen `json:"fetched_pages"`
	Cursors   []int64                 `json:"request_max_ts"`
}

type Group struct {
	Sample         int      `json:"sample"`
	Records        []int    `json:"record_indices"`
	Offsets        []int64  `json:"adjacent_offsets_seconds"`
	Reasons        []string `json:"reasons"`
	Survivor       *int     `json:"proposed_survivor_index"`
	SurvivorReason string   `json:"survivor_reason"`
}

type Plan struct {
	Version       int           `json:"version"`
	Stage         string        `json:"stage"`
	Account       string        `json:"account"`
	CreatedAt     time.Time     `json:"created_at"`
	WindowSeconds int64         `json:"window_seconds"`
	MaxPages      int           `json:"max_pages_per_sample"`
	Limitations   []string      `json:"limitations"`
	Samples       []Acquisition `json:"samples"`
	Recommended   []Group       `json:"recommended_deletions"`
	ReviewOnly    []Group       `json:"review_only"`
	Blocked       []Group       `json:"blocked"`
}

// Analyze fetches fixed sample ranges and saves a new, non-executable plan.
// It never writes shared monthly caches: partial samples cannot refresh a month.
func Analyze(ctx context.Context, src listenbrainz.ListenSource, opts Options) error {
	if strings.TrimSpace(opts.Account) == "" || opts.WindowSeconds < 1 || opts.WindowSeconds > 86400 || opts.MaxPages < 1 {
		return fmt.Errorf("account, window (1..86400 seconds), page budget and samples are required")
	}
	if len(opts.Samples) == 0 && opts.Cache != nil {
		var err error
		opts.Samples, err = discover(opts.Cache, opts.WindowSeconds, opts.SampleCount)
		if err != nil {
			return err
		}
	}
	if len(opts.Samples) == 0 {
		return fmt.Errorf("no samples; provide a range or cached candidates")
	}
	for _, s := range opts.Samples {
		if s.Start < 1 || s.End <= s.Start {
			return fmt.Errorf("invalid sample range")
		}
	}
	// Reserve output before any network requests; never overwrite prior evidence.
	f, err := os.OpenFile(opts.Output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	p := Plan{
		Version: 1, Stage: "calibration-only", Account: opts.Account,
		CreatedAt: time.Now().UTC(), WindowSeconds: opts.WindowSeconds, MaxPages: opts.MaxPages,
		Recommended: []Group{}, ReviewOnly: []Group{}, Blocked: []Group{},
		Limitations: []string{
			"No approval or execution support. All identity/proximity matches require review.",
			"Source/client fields are submitted claims, not verified provenance.",
			"Completeness describes cursor coverage of a sample, not an atomic snapshot or full history.",
			"Legacy cache used only for discovery. Fresh sample evidence does not replace monthly cache.",
			"Fuzzy identity is not calibrated or included; no absence outside sampled ranges is established.",
		},
	}
	var fetchErr error
	for _, sample := range opts.Samples {
		a, err := acquire(ctx, src, sample, opts.MaxPages)
		sort.SliceStable(a.Records, func(i, j int) bool { return a.Records[i].Timestamp.Before(a.Records[j].Timestamp) })
		p.Samples = append(p.Samples, a)
		classify(&p, len(p.Samples)-1)
		if err != nil {
			fetchErr = err
			break
		}
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(p); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return fetchErr
}

func acquire(ctx context.Context, src listenbrainz.ListenSource, sample Sample, budget int) (Acquisition, error) {
	a := Acquisition{Sample: sample, FetchedAt: time.Now().UTC(), Records: []listenbrainz.Listen{}}
	cursor := sample.End
	seen := map[string]int{}
	for n := 0; n < budget; n++ {
		page, err := src.GetListens(ctx, cursor)
		if err != nil {
			a.Problem = "retrieval failed; sample incomplete"
			return a, err
		}
		a.Cursors = append(a.Cursors, cursor)
		a.Pages = append(a.Pages, page)
		if len(page) == 0 {
			if n == 0 {
				a.Complete = true
			} else {
				a.Problem = "overlap disappeared during retrieval"
			}
			return a, nil
		}
		oldest := cursor
		pageKeys := map[string]int{}
		for _, l := range page {
			ts := l.Timestamp.Unix()
			if ts <= 0 || ts >= cursor || ts > oldest || l.Track == "" || len(l.Raw) == 0 {
				a.Problem = "invalid, unsorted or reduced response; cannot establish completeness"
				return a, nil
			}
			oldest = ts
			// Canonical full-record equality, never artist/title or timestamp alone.
			var value any
			decoder := json.NewDecoder(bytes.NewReader(l.Raw))
			decoder.UseNumber()
			if err := decoder.Decode(&value); err != nil {
				a.Problem = "invalid raw evidence"
				return a, nil
			}
			canonical, _ := json.Marshal(value)
			key := string(canonical)
			pageKeys[key]++
			if ts >= sample.Start && pageKeys[key] > seen[key] {
				a.Records = append(a.Records, l)
			}
		}
		for key, count := range pageKeys {
			seen[key] = max(seen[key], count)
		}
		if oldest < sample.Start {
			a.Complete = true
			break
		}
		next := oldest + 1 // overlap the boundary second to include split ties
		if next >= cursor {
			a.Problem = "timestamp pagination stalled; boundary may contain hidden listens"
			break
		}
		cursor = next
	}
	if !a.Complete && a.Problem == "" {
		a.Problem = "page budget exhausted"
	}
	sort.SliceStable(a.Records, func(i, j int) bool { return a.Records[i].Timestamp.Before(a.Records[j].Timestamp) })
	return a, nil
}

func sameCandidateIdentity(a, b listenbrainz.Listen) bool {
	return (norm(a.Artist) != "" && norm(a.Track) != "" && norm(a.Artist) == norm(b.Artist) && norm(a.Track) == norm(b.Track)) ||
		(a.RecordingMBID != "" && strings.EqualFold(a.RecordingMBID, b.RecordingMBID))
}

func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func classify(p *Plan, sample int) {
	a := p.Samples[sample]
	// Connected components flag chains as ambiguous; they never collapse them.
	used := make([]bool, len(a.Records))
	for i := range a.Records {
		if used[i] {
			continue
		}
		indices := []int{i}
		used[i] = true
		for k := 0; k < len(indices); k++ {
			x := indices[k]
			for j := range a.Records {
				delta := a.Records[j].Timestamp.Unix() - a.Records[x].Timestamp.Unix()
				if !used[j] && delta >= -p.WindowSeconds && delta <= p.WindowSeconds && sameCandidateIdentity(a.Records[x], a.Records[j]) {
					used[j] = true
					indices = append(indices, j)
				}
			}
		}
		if len(indices) < 2 {
			continue
		}
		sort.Ints(indices)
		g := Group{Sample: sample, Records: indices, Reasons: []string{"Conservative identity and proximity only; not proof of one playback."},
			SurvivorReason: "Unresolved: no calibrated timestamp or metadata reliability rule."}
		for k := 1; k < len(indices); k++ {
			g.Offsets = append(g.Offsets, a.Records[indices[k]].Timestamp.Unix()-a.Records[indices[k-1]].Timestamp.Unix())
		}
		blocked := false
		block := func(reason string) { blocked = true; g.Reasons = append(g.Reasons, reason) }
		if !a.Complete {
			block("Incomplete acquisition: " + a.Problem)
		}
		if len(indices) >= 3 {
			block("Ambiguous group of three or more; no transitive deletion.")
		}
		mbids := map[string]bool{}
		identities := map[string]bool{}
		sources := map[string]bool{}
		missingSource := false
		for _, idx := range indices {
			l := a.Records[idx]
			if l.RecordingMBID != "" {
				mbids[norm(l.RecordingMBID)] = true
			}
			if l.Timestamp.Unix()-a.Start <= p.WindowSeconds || a.End-l.Timestamp.Unix() <= p.WindowSeconds {
				block("Sample boundary may hide neighboring plays.")
			}
			var raw struct {
				MSID     string `json:"recording_msid"`
				Metadata struct {
					Info struct {
						Client  string `json:"submission_client"`
						Service string `json:"music_service"`
					} `json:"additional_info"`
				} `json:"track_metadata"`
			}
			_ = json.Unmarshal(l.Raw, &raw)
			claim := strings.TrimSpace(raw.Metadata.Info.Service + " " + raw.Metadata.Info.Client)
			if claim == "" {
				missingSource = true
			} else {
				sources[claim] = true
			}
			if raw.MSID == "" {
				block("Missing recording MSID; MBID is not a deletion identifier.")
			} else {
				key := fmt.Sprintf("%d/%s", l.Timestamp.Unix(), raw.MSID)
				if identities[key] {
					block("Records share a deletion identity; survivor cannot be protected.")
				}
				identities[key] = true
			}
			if l.DurationMs > 0 && len(g.Offsets) == 1 && g.Offsets[0]*1000 >= int64(l.DurationMs) {
				g.Reasons = append(g.Reasons, "Gap permits a full playback at the submitted duration; genuine repeat is plausible.")
			}
		}
		if len(mbids) > 1 {
			block("Conflicting recording MBIDs; recording identity unresolved.")
		}
		switch {
		case missingSource:
			g.Reasons = append(g.Reasons, "Missing source/client claims; provenance cannot corroborate this group.")
		case len(sources) > 1:
			g.Reasons = append(g.Reasons, "Different submitted source/client claims observed; reliability and timestamp semantics remain uncalibrated.")
		default:
			g.Reasons = append(g.Reasons, "Same submitted source/client claims; no cross-import corroboration established.")
		}
		if blocked {
			p.Blocked = append(p.Blocked, g)
		} else {
			p.ReviewOnly = append(p.ReviewOnly, g)
		}
	}
}
