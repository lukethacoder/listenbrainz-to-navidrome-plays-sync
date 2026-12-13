package dedupe

import (
	"fmt"
	"sort"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
)

// discover deliberately uses cheap artist/title equality only. This is sample
// selection, not classification; fresh analysis also considers shared MBIDs.
func discover(store *listenbrainz.Store, window int64, count int) ([]Sample, error) {
	if count < 1 || count > 32 {
		return nil, fmt.Errorf("sample count must be 1..32")
	}
	all, err := store.LoadAll()
	if err != nil {
		return nil, err
	}
	sort.SliceStable(all, func(i, j int) bool {
		if norm(all[i].Artist) != norm(all[j].Artist) {
			return norm(all[i].Artist) < norm(all[j].Artist)
		}
		if norm(all[i].Track) != norm(all[j].Track) {
			return norm(all[i].Track) < norm(all[j].Track)
		}
		return all[i].Timestamp.Before(all[j].Timestamp)
	})
	type candidate struct {
		ts       int64
		category string
	}
	var candidates []candidate
	for i := 0; i < len(all); {
		j := i + 1
		for j < len(all) && norm(all[i].Artist) == norm(all[j].Artist) && norm(all[i].Track) == norm(all[j].Track) &&
			all[j].Timestamp.Unix()-all[j-1].Timestamp.Unix() <= window {
			j++
		}
		if j-i >= 2 && norm(all[i].Artist) != "" && norm(all[i].Track) != "" {
			a, b := all[i], all[i+1]
			gap := b.Timestamp.Unix() - a.Timestamp.Unix()
			category := "gap 61..window seconds"
			switch {
			case a.RecordingMBID != "" && b.RecordingMBID != "" && a.RecordingMBID != b.RecordingMBID:
				category = "conflicting MBIDs"
			case j-i >= 3:
				category = "group of three or more"
			case a.Timestamp.Format("2006-01") != b.Timestamp.Format("2006-01"):
				category = "cross-month"
			case a.DurationMs > 0 && int64(a.DurationMs) <= gap*1000:
				category = "possible short-track repeat"
			case gap <= 15:
				category = "gap 0..15 seconds"
			case gap <= 30:
				category = "gap 16..30 seconds"
			case gap <= 60:
				category = "gap 31..60 seconds"
			}
			candidates = append(candidates, candidate{a.Timestamp.Unix(), category})
		}
		i = j
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].ts != candidates[j].ts {
			return candidates[i].ts < candidates[j].ts
		}
		return candidates[i].category < candidates[j].category
	})
	var selected []Sample
	padding := int64(600) + window*2
	add := func(c candidate) bool {
		for _, s := range selected {
			if c.ts-padding < s.End && c.ts+padding+1 > s.Start {
				return false
			}
		}
		start := c.ts - padding
		if start < 1 {
			start = 1
		}
		selected = append(selected, Sample{Start: start, End: c.ts + padding + 1, Reason: "cached discovery: " + c.category})
		return true
	}
	// Cover rare counterexamples before common pairs, then spread across eras.
	for _, category := range []string{"conflicting MBIDs", "group of three or more", "cross-month", "possible short-track repeat", "gap 0..15 seconds", "gap 16..30 seconds", "gap 31..60 seconds", "gap 61..window seconds"} {
		var subset []candidate
		for _, c := range candidates {
			if c.category == category {
				subset = append(subset, c)
			}
		}
		if len(selected) < count && len(subset) > 0 {
			add(subset[len(subset)/2])
		}
	}
	for k := 0; k < count && len(selected) < count && len(candidates) > 0; k++ {
		add(candidates[k*(len(candidates)-1)/max(1, count-1)])
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Start < selected[j].Start })
	return selected, nil
}
