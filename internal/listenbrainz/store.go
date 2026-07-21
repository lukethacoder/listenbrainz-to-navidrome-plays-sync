package listenbrainz

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Store manages the on-disk cache of ListenBrainz listen data.
type Store struct {
	listensDir string
}

// NewStore creates a Store rooted at dir, creating the listens/ subdirectory.
func NewStore(dir string) (*Store, error) {
	listensDir := filepath.Join(dir, "listens")
	if err := os.MkdirAll(listensDir, 0755); err != nil {
		return nil, fmt.Errorf("creating listens dir: %w", err)
	}
	return &Store{listensDir: listensDir}, nil
}

// ListMonths returns a sorted list of all cached "YYYY-MM" months.
func (s *Store) ListMonths() ([]string, error) {
	pattern := filepath.Join(s.listensDir, "listenbrainz-*.json")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	months := make([]string, 0, len(files))
	for _, f := range files {
		months = append(months, monthFromPath(f))
	}
	sort.Strings(months)
	return months, nil
}

// HasCompleteMonth reports whether month (format "YYYY-MM") is cached and
// complete — i.e. its file was written after the month had ended. A month
// fetched while it was still in progress is missing any listens recorded
// after that fetch, so it is treated as absent and re-fetched. Unreadable or
// corrupt files are likewise treated as absent.
func (s *Store) HasCompleteMonth(month string) bool {
	f, err := os.Open(s.monthPath(month))
	if err != nil {
		return false
	}
	defer f.Close()
	var mf struct {
		FetchedAt time.Time `json:"fetched_at"`
	}
	if err := json.NewDecoder(f).Decode(&mf); err != nil {
		return false
	}
	monthStart, err := time.Parse("2006-01", month)
	if err != nil {
		return false
	}
	return !mf.FetchedAt.Before(monthStart.AddDate(0, 1, 0))
}

// SaveMonth writes listens for the given month to disk.
func (s *Store) SaveMonth(month string, listens []Listen) error {
	mf := MonthFile{
		Month:     month,
		FetchedAt: time.Now().UTC(),
		Total:     len(listens),
		Listens:   listens,
	}
	f, err := os.Create(s.monthPath(month))
	if err != nil {
		return fmt.Errorf("creating month file: %w", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(mf)
}

// LoadMonth reads a cached month file from disk.
func (s *Store) LoadMonth(month string) (*MonthFile, error) {
	f, err := os.Open(s.monthPath(month))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var mf MonthFile
	if err := json.NewDecoder(f).Decode(&mf); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", month, err)
	}
	return &mf, nil
}

// LoadAll reads every cached month and returns all listens.
func (s *Store) LoadAll() ([]Listen, error) {
	months, err := s.ListMonths()
	if err != nil {
		return nil, err
	}
	var all []Listen
	for _, month := range months {
		mf, err := s.LoadMonth(month)
		if err != nil {
			return nil, err
		}
		all = append(all, mf.Listens...)
	}
	return all, nil
}

func (s *Store) monthPath(month string) string {
	return filepath.Join(s.listensDir, "listenbrainz-"+month+".json")
}

// monthFromPath extracts the "YYYY-MM" part from a path like ".../listenbrainz-2019-05.json".
func monthFromPath(path string) string {
	base := filepath.Base(path)
	s := strings.TrimPrefix(base, "listenbrainz-")
	s = strings.TrimSuffix(s, ".json")
	return s
}
