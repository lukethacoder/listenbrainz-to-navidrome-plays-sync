package dedupe_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/dedupe"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPAnalysisRetainsMalformedPageAndUnknownMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	calls := 0
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.Query().Get("max_ts") != "800" {
			t.Fatalf("unexpected remote request: %s %s", r.Method, r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
			`{"payload":{"listens":[
			{"listened_at":350,"recording_msid":"a","unknown_server_field":{"retain":true},"track_metadata":{"artist_name":"Artist","track_name":"Song","additional_info":{"music_service":"claimed-service","custom_field":42}}},
			{"listened_at":300,"recording_msid":"b","track_metadata":{"artist_name":"Artist"}},
			{"listened_at":50,"track_metadata":{"artist_name":"Other","track_name":"Track"}}]}}`,
		))}, nil
	})
	client := listenbrainz.NewEvidenceClient("user", "secret-test-token", &http.Client{Transport: transport})
	err := dedupe.Analyze(context.Background(), client, dedupe.Options{
		Account: "user", WindowSeconds: 120, MaxPages: 3, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 800}},
	})
	if err != nil {
		t.Fatal(err)
	}
	bits, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p dedupe.Plan
	if err := json.Unmarshal(bits, &p); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || p.Samples[0].Complete || p.Samples[0].Problem == "" || len(p.Samples[0].Pages[0]) != 3 ||
		!strings.Contains(string(bits), `"unknown_server_field"`) || !strings.Contains(string(bits), `"custom_field"`) ||
		strings.Contains(string(bits), "secret-test-token") || len(p.Recommended) != 0 {
		t.Fatal("HTTP evidence lost, unsafe coverage claimed, or secret persisted")
	}
}

type source struct {
	pages   [][]listenbrainz.Listen
	calls   int
	cursors []int64
	failAt  int
}

func (s *source) GetListens(_ context.Context, cursor int64) ([]listenbrainz.Listen, error) {
	s.calls++
	s.cursors = append(s.cursors, cursor)
	if s.calls == s.failAt {
		return nil, errors.New("controlled retrieval failure")
	}
	if len(s.pages) == 0 {
		return nil, nil
	}
	p := s.pages[0]
	s.pages = s.pages[1:]
	return p, nil
}

func TestInterruptedAndBudgetLimitedAcquisitionRetainsIncompleteEvidence(t *testing.T) {
	for _, failure := range []bool{true, false} {
		t.Run(map[bool]string{true: "retrieval failure", false: "budget exhausted"}[failure], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "plan.json")
			s := &source{pages: [][]listenbrainz.Listen{{listen(350, "Song", "a"), listen(300, "Song", "a")}}}
			budget := 1
			if failure {
				s.failAt = 2
				budget = 3
			}
			err := dedupe.Analyze(context.Background(), s, dedupe.Options{
				Account: "user", WindowSeconds: 120, MaxPages: budget, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 800}},
			})
			if (err != nil) != failure {
				t.Fatalf("unexpected error: %v", err)
			}
			bits, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			var p dedupe.Plan
			if err := json.Unmarshal(bits, &p); err != nil {
				t.Fatal(err)
			}
			if p.Samples[0].Complete || p.Samples[0].Problem == "" || len(p.Samples[0].Records) != 2 || len(p.Blocked) != 1 || len(p.ReviewOnly) != 0 {
				t.Fatal("partial evidence was discarded or incorrectly treated as complete")
			}
		})
	}
}

func TestTimestampOverlapRetainsDistinctRecordsAndBlocksStalls(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete overlap", true: "stalled boundary"}[stalled], func(t *testing.T) {
			a, b := listen(350, "Song", "id"), listen(300, "Song", "id")
			c := listen(300, "Different", "other")
			second := []listenbrainz.Listen{b, c, listen(50, "Other", "")}
			if stalled {
				second = []listenbrainz.Listen{b, c}
			}
			s := &source{pages: [][]listenbrainz.Listen{{a, b}, second}}
			path := filepath.Join(t.TempDir(), "plan.json")
			if err := dedupe.Analyze(context.Background(), s, dedupe.Options{
				Account: "user", WindowSeconds: 120, MaxPages: 3, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 600}},
			}); err != nil {
				t.Fatal(err)
			}
			bits, _ := os.ReadFile(path)
			var p dedupe.Plan
			if err := json.Unmarshal(bits, &p); err != nil {
				t.Fatal(err)
			}
			if len(s.cursors) != 2 || s.cursors[1] != 301 || len(p.Samples[0].Records) != 3 || p.Samples[0].Complete == stalled {
				t.Fatalf("lost boundary evidence or incorrectly claimed completeness: cursors=%v, records=%d, complete=%t", s.cursors, len(p.Samples[0].Records), p.Samples[0].Complete)
			}
			if stalled && (len(p.Blocked) != 1 || len(p.ReviewOnly) != 0) {
				t.Fatal("incomplete retrieval did not block group")
			}
		})
	}
}

func TestIdenticalRecordsWithinOnePageRemainVisible(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	a := listen(300, "Song", "id")
	s := &source{pages: [][]listenbrainz.Listen{{a, a, listen(50, "Other", "")}}}
	if err := dedupe.Analyze(context.Background(), s, dedupe.Options{
		Account: "user", WindowSeconds: 120, MaxPages: 3, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 600}},
	}); err != nil {
		t.Fatal(err)
	}
	bits, _ := os.ReadFile(path)
	var p dedupe.Plan
	json.Unmarshal(bits, &p)
	if len(p.Samples[0].Records) != 2 || len(p.Blocked) != 1 {
		t.Fatal("same-page multiplicity was lost")
	}
}

func TestOverlapPreservesMaximumObservedMultiplicity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	a, b := listen(350, "Song", "id"), listen(300, "Song", "id")
	s := &source{pages: [][]listenbrainz.Listen{{a, b}, {b, b, listen(50, "Other", "")}}}
	if err := dedupe.Analyze(context.Background(), s, dedupe.Options{
		Account: "user", WindowSeconds: 120, MaxPages: 3, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 600}},
	}); err != nil {
		t.Fatal(err)
	}
	bits, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p dedupe.Plan
	if err := json.Unmarshal(bits, &p); err != nil {
		t.Fatal(err)
	}
	if !p.Samples[0].Complete || len(p.Samples[0].Records) != 3 || len(p.Blocked) != 1 || len(p.ReviewOnly) != 0 {
		t.Fatal("overlap hid a third record and its ambiguity")
	}
}

func TestOverlapDoesNotRoundDistinctNumericEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	a, b := listen(350, "Song", "id"), listen(300, "Song", "id")
	c := b
	b.Raw = json.RawMessage(strings.TrimSuffix(string(b.Raw), "}") + `,"large_id":9007199254740992}`)
	c.Raw = json.RawMessage(strings.TrimSuffix(string(c.Raw), "}") + `,"large_id":9007199254740993}`)
	s := &source{pages: [][]listenbrainz.Listen{{a, b}, {c, listen(50, "Other", "")}}}
	if err := dedupe.Analyze(context.Background(), s, dedupe.Options{
		Account: "user", WindowSeconds: 120, MaxPages: 3, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 600}},
	}); err != nil {
		t.Fatal(err)
	}
	bits, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p dedupe.Plan
	if err := json.Unmarshal(bits, &p); err != nil {
		t.Fatal(err)
	}
	if !p.Samples[0].Complete || len(p.Samples[0].Records) != 3 || len(p.Blocked) != 1 {
		t.Fatal("distinct numeric evidence was rounded into the same record")
	}
}

func TestIdentityWindowAndPreservationCounterexamples(t *testing.T) {
	for _, tc := range []struct {
		name   string
		a, b   listenbrainz.Listen
		groups int
	}{
		{"window inclusive", listen(420, "Song", "a"), listen(300, "Song", "a"), 1},
		{"outside window", listen(421, "Song", "a"), listen(300, "Song", "a"), 0},
		{"live version is distinct", listen(350, "Song (Live)", ""), listen(300, "Song", ""), 0},
		{"remix is distinct", listen(350, "Song (Remix)", ""), listen(300, "Song", ""), 0},
		{"fuzzy only is not identity", listen(350, "Songs", ""), listen(300, "Song", ""), 0},
		{"shared identifier discovers metadata variation", listen(350, "Other spelling", "a"), listen(300, "Song", "a"), 1},
		{"missing recording identifier still review only", listen(350, "Song", ""), listen(300, "Song", ""), 1},
		{"restart cannot authorize deletion", listen(310, "Song", "a"), listen(300, "Song", "a"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "plan.json")
			err := dedupe.Analyze(context.Background(), &source{pages: [][]listenbrainz.Listen{{tc.a, tc.b, listen(50, "Other", "")}}}, dedupe.Options{
				Account: "user", WindowSeconds: 120, MaxPages: 3, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 800}},
			})
			if err != nil {
				t.Fatal(err)
			}
			bits, _ := os.ReadFile(path)
			var p dedupe.Plan
			if err := json.Unmarshal(bits, &p); err != nil {
				t.Fatal(err)
			}
			if len(p.Recommended) != 0 || len(p.ReviewOnly) != tc.groups || len(p.Blocked) != 0 {
				t.Fatalf("unexpected classifications: recommendations=%d review=%d blocked=%d", len(p.Recommended), len(p.ReviewOnly), len(p.Blocked))
			}
		})
	}
}

func TestExistingPlanCannotBeOverwrittenOrCauseRefetch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(path, []byte("existing evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &source{}
	err := dedupe.Analyze(context.Background(), s, dedupe.Options{
		Account: "user", WindowSeconds: 120, MaxPages: 3, Output: path, Samples: []dedupe.Sample{{Start: 100, End: 800}},
	})
	bits, _ := os.ReadFile(path)
	if err == nil || s.calls != 0 || string(bits) != "existing evidence" {
		t.Fatal("existing evidence was not protected")
	}
}

func listen(ts int64, track, mbid string) listenbrainz.Listen {
	// Realistic full evidence, including fields not projected by the sync cache.
	raw, _ := json.Marshal(map[string]any{
		"listened_at": ts, "recording_msid": track + "-msid",
		"track_metadata": map[string]any{
			"artist_name": "Artist", "track_name": track,
			"additional_info": map[string]any{"recording_mbid": mbid, "music_service": "last.fm"},
		},
	})
	return listenbrainz.Listen{Artist: "Artist", Track: track, Timestamp: time.Unix(ts, 0).UTC(), RecordingMBID: mbid, Raw: raw}
}

func TestUnsafeAndAmbiguousGroupsAreBlocked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		records []listenbrainz.Listen
	}{
		{"conflicting recording identifiers", []listenbrainz.Listen{listen(240, "Song", "a"), listen(220, "Song", "b")}},
		{"transitive chain of three", []listenbrainz.Listen{listen(400, "Song", "a"), listen(290, "Song", "a"), listen(180, "Song", "a")}},
		{"same deletion identity", []listenbrainz.Listen{listen(240, "Song", "a"), listen(240, "Song", "b")}},
		{"sample edge might hide another listen", []listenbrainz.Listen{listen(200, "Song", "a"), listen(110, "Song", "a")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "plan.json")
			page := append(tc.records, listen(50, "Other", ""))
			if err := dedupe.Analyze(context.Background(), &source{pages: [][]listenbrainz.Listen{page}}, dedupe.Options{
				Account: "user", WindowSeconds: 120, MaxPages: 3,
				Samples: []dedupe.Sample{{Start: 100, End: 600}}, Output: path,
			}); err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(path)
			var p dedupe.Plan
			if err := json.Unmarshal(b, &p); err != nil {
				t.Fatal(err)
			}
			if len(p.Recommended) != 0 || len(p.ReviewOnly) != 0 || len(p.Blocked) != 1 {
				t.Fatalf("unsafe group was not blocked: %+v", p)
			}
		})
	}
}

func TestAnalysisPersistsReviewEvidenceWithoutChangingCache(t *testing.T) {
	dir := t.TempDir()
	store, _ := listenbrainz.NewStore(dir)
	if err := store.SaveMonth("2020-01", []listenbrainz.Listen{listen(1577836900, "Song", "id")}); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(dir, "listens", "listenbrainz-2020-01.json")
	before, _ := os.ReadFile(cache)
	s := &source{pages: [][]listenbrainz.Listen{{listen(300, "Song", "id"), listen(280, "Song", "id"), listen(50, "Other", "")}}}
	path := filepath.Join(dir, "plan.json")
	err := dedupe.Analyze(context.Background(), s, dedupe.Options{
		Account: "user", WindowSeconds: 120, MaxPages: 3,
		Samples: []dedupe.Sample{{Start: 100, End: 500, Reason: "fixture"}}, Output: path,
	})
	if err != nil {
		t.Fatal(err)
	}
	var plan dedupe.Plan
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Version != 1 || plan.Account != "user" || plan.Stage != "calibration-only" {
		t.Fatalf("unexpected plan identity: %+v", plan)
	}
	if len(plan.Recommended) != 0 || len(plan.ReviewOnly) != 1 || len(plan.Blocked) != 0 {
		t.Fatalf("unexpected classification: %+v", plan)
	}
	if len(plan.Samples[0].Records) != 2 || !plan.Samples[0].Complete || len(plan.Samples[0].Records[0].Raw) == 0 {
		t.Fatalf("missing acquisition evidence: %+v", plan.Samples)
	}
	after, _ := os.ReadFile(cache)
	if string(before) != string(after) {
		t.Fatal("analysis changed shared cache")
	}
}

func TestCacheDiscoveryFetchesFreshCrossMonthSample(t *testing.T) {
	dir := t.TempDir()
	store, _ := listenbrainz.NewStore(dir)
	ts := time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC).Unix()
	a, b := listen(ts-30, "Song", "id"), listen(ts+30, "Song", "id")
	a.Raw, b.Raw = nil, nil // Legacy reduced records are discovery only.
	store.SaveMonth("2020-01", []listenbrainz.Listen{a})
	store.SaveMonth("2020-02", []listenbrainz.Listen{b})
	s := &source{pages: [][]listenbrainz.Listen{{listen(ts+30, "Song", "id"), listen(ts-30, "Song", "id"), listen(ts-1000, "Other", "")}}}
	path := filepath.Join(dir, "plan.json")
	if err := dedupe.Analyze(context.Background(), s, dedupe.Options{
		Account: "user", WindowSeconds: 120, MaxPages: 3, Cache: store, SampleCount: 1, Output: path,
	}); err != nil {
		t.Fatal(err)
	}
	bits, _ := os.ReadFile(path)
	var p dedupe.Plan
	if err := json.Unmarshal(bits, &p); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 || len(p.ReviewOnly) != 1 || len(p.Samples[0].Records[0].Raw) == 0 {
		t.Fatal("expected fresh cross-month evidence discovered from reduced cache")
	}
}
