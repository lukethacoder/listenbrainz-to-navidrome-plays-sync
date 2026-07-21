package match

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/export"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/logger"
	_ "modernc.org/sqlite"
)

const (
	// Maximum candidates to return for interactive review
	maxCandidates = 5

	// ftsTable is Navidrome's FTS5 virtual table name (if it exists)
	ftsTable = "media_file_fts"
)

// record is one media file held in memory for fuzzy matching, with its
// title and artist pre-normalized so scoring never re-normalizes per query.
type record struct {
	Candidate
	normTitle  string
	normArtist string
}

// Matcher queries navidrome.db to find matching tracks.
//
// For bulk matching (Match), the entire media_file table is loaded into memory
// once and matched in-process — no per-track SQL round-trips. An inverted index
// maps normalized title tokens to the records containing them, so each query
// only scores the handful of records that share a title word (mirroring the old
// FTS "OR" retrieval) instead of the whole library.
//
// The DB connection is kept open for interactive Search only.
type Matcher struct {
	db     *sql.DB
	hasFTS bool

	// records is every media file, loaded once. tokenIndex maps a normalized
	// title token to the indexes into records that contain it. byID lets
	// callers check whether a media file ID still exists in the library
	// (used to validate cached matches after a rescan).
	records    []record
	tokenIndex map[string][]int
	byID       map[string]int
}

// NewMatcher opens navidrome.db read-only, probes for FTS5 support, and loads
// the whole media_file table into memory for in-process matching.
func NewMatcher(dbPath string) (*Matcher, error) {
	logger.Debug("matcher: opening DB at %s", dbPath)
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro", dbPath))
	if err != nil {
		return nil, fmt.Errorf("opening navidrome.db: %w", err)
	}

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("connecting to navidrome.db: %w", err)
	}
	logger.Debug("matcher: DB connected")

	m := &Matcher{db: db}
	m.hasFTS = m.probeFTS()
	logger.Debug("matcher: FTS5 available=%v", m.hasFTS)

	if err := m.loadRecords(); err != nil {
		db.Close()
		return nil, err
	}
	logger.Debug("matcher: loaded %d media files into memory (%d title tokens)",
		len(m.records), len(m.tokenIndex))
	return m, nil
}

// loadRecords reads the entire media_file table into memory, normalizing
// title/artist once and building the title-token inverted index.
func (m *Matcher) loadRecords() error {
	rows, err := m.db.Query(`SELECT id, title, artist, album, duration, path FROM media_file`)
	if err != nil {
		return fmt.Errorf("loading media files: %w", err)
	}
	defer rows.Close()

	m.tokenIndex = make(map[string][]int)
	m.byID = make(map[string]int)
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.ID, &c.Title, &c.Artist, &c.Album, &c.Duration, &c.Path); err != nil {
			return fmt.Errorf("scanning media file: %w", err)
		}
		r := record{
			Candidate:  c,
			normTitle:  Normalize(c.Title),
			normArtist: Normalize(c.Artist),
		}
		idx := len(m.records)
		m.records = append(m.records, r)
		m.byID[c.ID] = idx
		for _, tok := range indexTokens(r.normTitle) {
			m.tokenIndex[tok] = append(m.tokenIndex[tok], idx)
		}
	}
	return rows.Err()
}

// Lookup returns the candidate for a media file ID and whether it exists in the
// current library. Used to validate cached matches after a library rescan.
func (m *Matcher) Lookup(id string) (Candidate, bool) {
	idx, ok := m.byID[id]
	if !ok {
		return Candidate{}, false
	}
	return m.records[idx].Candidate, true
}

// FindExact returns every media file whose normalized title and artist equal
// the given track and artist. When album is non-empty it must match too. Used
// to resolve a metadata-specified override target to a concrete media file.
func (m *Matcher) FindExact(artist, track, album string) []Candidate {
	nt, na, nal := Normalize(track), Normalize(artist), Normalize(album)
	if nt == "" || na == "" {
		return nil
	}
	var out []Candidate
	for i := range m.records {
		r := &m.records[i]
		if r.normTitle != nt || r.normArtist != na {
			continue
		}
		if nal != "" && Normalize(r.Album) != nal {
			continue
		}
		out = append(out, r.Candidate)
	}
	return out
}

// indexTokens returns the normalized-title tokens used for the inverted index,
// deduplicated. Tokens shorter than 3 chars are skipped, matching tokenize().
func indexTokens(normTitle string) []string {
	toks := tokenize(normTitle)
	if len(toks) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(toks))
	out := make([]string, 0, len(toks))
	for _, t := range toks {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// Close releases the database connection.
func (m *Matcher) Close() error {
	return m.db.Close()
}

// Match attempts to find the best matching track for the given export track,
// scoring only records that share a title token with the query (retrieved from
// the in-memory inverted index). It performs no DB access and is safe to call
// concurrently from multiple goroutines.
func (m *Matcher) Match(ctx context.Context, track export.ExportTrack) Result {
	title := Normalize(track.Name)
	artist := NormalizeArtists(track.Artists)

	// Gather candidate record indexes sharing any title token — the in-memory
	// equivalent of the old FTS "OR" retrieval.
	var candIdx []int
	seen := make(map[int]bool)
	for _, tok := range indexTokens(title) {
		for _, idx := range m.tokenIndex[tok] {
			if !seen[idx] {
				seen[idx] = true
				candIdx = append(candIdx, idx)
			}
		}
	}

	if len(candIdx) == 0 {
		return Result{Track: track, Status: StatusUnmatched}
	}

	// Score the retrieved records, keeping only those above the interactive
	// threshold. Scoring reuses the pre-normalized title/artist.
	var viable []Candidate
	for _, idx := range candIdx {
		r := &m.records[idx]
		c := r.Candidate
		c.Score = scoreCandidateNorm(r.normTitle, r.normArtist, r.Duration, title, artist, track.DurationMs)
		if c.Score >= InteractiveMatchThreshold {
			viable = append(viable, c)
		}
	}

	if len(viable) == 0 {
		return Result{Track: track, Status: StatusUnmatched}
	}

	sort.Slice(viable, func(i, j int) bool {
		return viable[i].Score > viable[j].Score
	})

	// Cap the list for interactive display
	if len(viable) > maxCandidates {
		viable = viable[:maxCandidates]
	}

	best := &viable[0]

	if best.Score >= AutoMatchThreshold {
		return Result{Track: track, Best: best, Candidates: viable, Status: StatusMatched}
	}
	return Result{Track: track, Best: best, Candidates: viable, Status: StatusNeedsReview}
}

// Search runs a free-form user query against the DB and returns up to 20 candidates.
// It tries FTS5 first and falls back to a broad LIKE search.
func (m *Matcher) Search(ctx context.Context, query string) ([]Candidate, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}

	// Split into raw word tokens (preserves apostrophes for FTS5's own tokenizer)
	rawTokens := splitSearchTokens(query)
	if len(rawTokens) == 0 {
		return nil, nil
	}

	if m.hasFTS {
		// Wrap each raw word in quotes (FTS5 syntax) — space-separated quoted
		// terms are an implicit AND, so all words must appear in the record.
		// Preserving apostrophes lets FTS5's own tokenizer handle "Earth's".
		quotedTerms := make([]string, len(rawTokens))
		for i, t := range rawTokens {
			quotedTerms[i] = fmt.Sprintf(`"%s"`, strings.ReplaceAll(t, `"`, ""))
		}
		ftsQuery := strings.Join(quotedTerms, " ")
		rows, err := m.db.QueryContext(ctx, fmt.Sprintf(`
			SELECT mf.id, mf.title, mf.artist, mf.album, mf.duration, mf.path
			FROM %s fts
			JOIN media_file mf ON fts.rowid = mf.rowid
			WHERE fts MATCH ?
			LIMIT 20
		`, ftsTable), ftsQuery)
		if err == nil {
			candidates, err := scanCandidates(rows)
			rows.Close()
			if err == nil && len(candidates) > 0 {
				return candidates, nil
			}
		}
	}

	// LIKE fallback — normalize tokens (strips apostrophes) and also strip
	// apostrophes from the DB columns so "earths" matches "Earth's Dust".
	// All word clauses joined with AND so every word must appear somewhere.
	normTokens := make([]string, 0, len(rawTokens))
	for _, t := range rawTokens {
		if n := Normalize(t); n != "" {
			normTokens = append(normTokens, n)
		}
	}
	if len(normTokens) == 0 {
		return nil, nil
	}
	var whereParts []string
	var args []any
	for _, t := range normTokens {
		pattern := "%" + t + "%"
		// REPLACE strips apostrophes from the stored value before matching,
		// mirroring what Normalize() does to the query token.
		whereParts = append(whereParts,
			"(REPLACE(LOWER(title), '''', '') LIKE ? OR REPLACE(LOWER(artist), '''', '') LIKE ?)")
		args = append(args, pattern, pattern)
	}
	sqlStr := fmt.Sprintf(`
		SELECT id, title, artist, album, duration, path
		FROM media_file
		WHERE %s
		LIMIT 20
	`, strings.Join(whereParts, " AND "))
	rows, err := m.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCandidates(rows)
}

// splitSearchTokens splits a raw query string into word tokens on whitespace and
// common separators (dash, comma, slash) while preserving apostrophes so that
// FTS5's own tokenizer can handle contractions like "Earth's" correctly.
func splitSearchTokens(query string) []string {
	// Replace separators with spaces, then split on whitespace
	replacer := strings.NewReplacer("-", " ", ",", " ", "/", " ", "–", " ")
	normalized := replacer.Replace(query)
	var tokens []string
	for _, w := range strings.Fields(normalized) {
		if len(w) >= 2 {
			tokens = append(tokens, w)
		}
	}
	return tokens
}

func (m *Matcher) probeFTS() bool {
	row := m.db.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, ftsTable,
	)
	var name string
	return row.Scan(&name) == nil
}

func scanCandidates(rows *sql.Rows) ([]Candidate, error) {
	var candidates []Candidate
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.ID, &c.Title, &c.Artist, &c.Album, &c.Duration, &c.Path); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

func tokenize(s string) []string {
	words := strings.Fields(s)
	var tokens []string
	for _, w := range words {
		if len(w) >= 3 { // skip short stop words
			tokens = append(tokens, w)
		}
	}
	return tokens
}
