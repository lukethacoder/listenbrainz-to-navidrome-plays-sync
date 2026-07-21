package listenbrainz

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// fakeSource serves a fixed descending listen history in small pages and
// records the max_ts of every request it receives.
type fakeSource struct {
	listens  []Listen // sorted newest first
	pageSize int
	calls    []int64
}

func (f *fakeSource) GetListens(_ context.Context, maxTs int64) ([]Listen, error) {
	f.calls = append(f.calls, maxTs)
	var page []Listen
	for _, l := range f.listens {
		if l.Timestamp.Unix() < maxTs {
			page = append(page, l)
			if len(page) == f.pageSize {
				break
			}
		}
	}
	return page, nil
}

func listenAt(t time.Time) Listen {
	return Listen{Artist: "Artist", Track: "Track", Timestamp: t.UTC()}
}

// drain collects all progress events after Fetch returns.
func drain(ch chan FetchProgress) []FetchProgress {
	close(ch)
	var events []FetchProgress
	for p := range ch {
		events = append(events, p)
	}
	return events
}

func mustStore(t *testing.T) *Store {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestFetchBucketsMonths(t *testing.T) {
	// 7 listens across three months, paged 3 at a time so pages straddle
	// month boundaries.
	times := []time.Time{
		time.Date(2025, 3, 20, 10, 0, 0, 0, time.UTC),
		time.Date(2025, 3, 5, 10, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 25, 10, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 10, 10, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC), // exactly on a month boundary
		time.Date(2025, 1, 15, 10, 0, 0, 0, time.UTC),
		time.Date(2025, 1, 2, 10, 0, 0, 0, time.UTC),
	}
	src := &fakeSource{pageSize: 3}
	for _, tm := range times {
		src.listens = append(src.listens, listenAt(tm))
	}
	store := mustStore(t)

	ch := make(chan FetchProgress, 1024)
	if err := Fetch(context.Background(), src, store, ch); err != nil {
		t.Fatal(err)
	}
	drain(ch)

	want := map[string]int{"2025-03": 2, "2025-02": 3, "2025-01": 2}
	months, _ := store.ListMonths()
	if len(months) != len(want) {
		t.Fatalf("got months %v, want %v", months, want)
	}
	for month, count := range want {
		mf, err := store.LoadMonth(month)
		if err != nil {
			t.Fatalf("loading %s: %v", month, err)
		}
		if mf.Total != count {
			t.Errorf("%s: got %d listens, want %d", month, mf.Total, count)
		}
	}
}

func TestFetchSkipsCachedMonths(t *testing.T) {
	times := []time.Time{
		time.Date(2025, 3, 20, 10, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 10, 10, 0, 0, 0, time.UTC), // cached — must not be refetched
		time.Date(2025, 1, 15, 10, 0, 0, 0, time.UTC),
	}
	src := &fakeSource{pageSize: 2}
	for _, tm := range times {
		src.listens = append(src.listens, listenAt(tm))
	}
	store := mustStore(t)

	// Pre-cache 2025-02 with sentinel content that a refetch would overwrite.
	sentinel := []Listen{listenAt(times[1]), listenAt(times[1]), listenAt(times[1])}
	if err := store.SaveMonth("2025-02", sentinel); err != nil {
		t.Fatal(err)
	}

	ch := make(chan FetchProgress, 1024)
	if err := Fetch(context.Background(), src, store, ch); err != nil {
		t.Fatal(err)
	}
	events := drain(ch)

	mf, err := store.LoadMonth("2025-02")
	if err != nil {
		t.Fatal(err)
	}
	if mf.Total != 3 {
		t.Errorf("cached month was refetched: got %d listens, want sentinel 3", mf.Total)
	}

	skipped := false
	for _, e := range events {
		if e.Skipped && e.Month == "2025-02" {
			skipped = true
		}
	}
	if !skipped {
		t.Error("no Skipped event for cached month 2025-02")
	}

	for _, month := range []string{"2025-03", "2025-01"} {
		mf, err := store.LoadMonth(month)
		if err != nil {
			t.Fatalf("loading %s: %v", month, err)
		}
		if mf.Total != 1 {
			t.Errorf("%s: got %d listens, want 1", month, mf.Total)
		}
	}

	// No request may have been able to return the cached month's listens:
	// every call must have max_ts above the month end or at/below its start.
	febStart := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC).Unix()
	marStart := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, maxTs := range src.calls {
		if maxTs > febStart && maxTs <= marStart {
			t.Errorf("request with max_ts=%d could fetch inside cached 2025-02", maxTs)
		}
	}
}

func TestFetchRefetchesPartialMonth(t *testing.T) {
	// A month cached while it was still in progress (FetchedAt inside the
	// month) is missing any listens recorded after that fetch, so it must be
	// re-fetched rather than skipped.
	times := []time.Time{
		time.Date(2025, 3, 20, 10, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 25, 10, 0, 0, 0, time.UTC), // recorded after the stale fetch
		time.Date(2025, 2, 10, 10, 0, 0, 0, time.UTC),
	}
	src := &fakeSource{pageSize: 5}
	for _, tm := range times {
		src.listens = append(src.listens, listenAt(tm))
	}
	store := mustStore(t)

	// Simulate a fetch that ran mid-February: the cached file has only the
	// Feb 10 listen and a FetchedAt inside the month.
	stale := MonthFile{
		Month:     "2025-02",
		FetchedAt: time.Date(2025, 2, 12, 0, 0, 0, 0, time.UTC),
		Total:     1,
		Listens:   []Listen{listenAt(times[2])},
	}
	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.monthPath("2025-02"), data, 0644); err != nil {
		t.Fatal(err)
	}

	ch := make(chan FetchProgress, 1024)
	if err := Fetch(context.Background(), src, store, ch); err != nil {
		t.Fatal(err)
	}
	events := drain(ch)

	for _, e := range events {
		if e.Skipped && e.Month == "2025-02" {
			t.Error("partial month 2025-02 was skipped")
		}
	}
	mf, err := store.LoadMonth("2025-02")
	if err != nil {
		t.Fatal(err)
	}
	if mf.Total != 2 {
		t.Errorf("partial month not refetched: got %d listens, want 2", mf.Total)
	}
}

func TestFetchEmptyHistory(t *testing.T) {
	src := &fakeSource{pageSize: 5}
	store := mustStore(t)

	ch := make(chan FetchProgress, 1024)
	if err := Fetch(context.Background(), src, store, ch); err != nil {
		t.Fatal(err)
	}
	drain(ch)

	months, _ := store.ListMonths()
	if len(months) != 0 {
		t.Errorf("expected no month files, got %v", months)
	}
	if len(src.calls) != 1 {
		t.Errorf("expected exactly 1 request, got %d", len(src.calls))
	}
}

func TestFetchCurrentMonthAlwaysRefetched(t *testing.T) {
	now := time.Now().UTC()
	currentMonth := now.Format("2006-01")
	src := &fakeSource{pageSize: 5, listens: []Listen{
		listenAt(now.Add(-time.Hour)),
		listenAt(now.Add(-2 * time.Hour)),
	}}
	store := mustStore(t)

	// Pre-cache the current month with stale content.
	if err := store.SaveMonth(currentMonth, []Listen{listenAt(now.Add(-3 * time.Hour))}); err != nil {
		t.Fatal(err)
	}

	ch := make(chan FetchProgress, 1024)
	if err := Fetch(context.Background(), src, store, ch); err != nil {
		t.Fatal(err)
	}
	drain(ch)

	mf, err := store.LoadMonth(currentMonth)
	if err != nil {
		t.Fatal(err)
	}
	if mf.Total != 2 {
		t.Errorf("current month: got %d listens, want 2 (refetched)", mf.Total)
	}
}
