package playsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/export"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/logger"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/match"
	_ "modernc.org/sqlite"
)

// Syncer matches aggregated listens against navidrome.db and writes play
// counts / last-played dates to the annotation table.
type Syncer struct {
	db      *sql.DB // read-write connection for annotation upserts
	dbPath  string
	matcher *match.Matcher

	userID   string
	userName string

	// mbidIndex maps lowercase mbz_recording_id → media file, loaded once so
	// MBID matching is a map lookup instead of a table scan per track. Empty
	// when the DB predates the mbz_recording_id column.
	mbidIndex map[string]mbidEntry

	// cache holds positive matches from previous runs, keyed by
	// TrackPlays.Key. When set, MatchAll short-circuits tracks already
	// resolved (and still present in the library) instead of re-matching.
	cache *MatchCache

	// overrides are user-authored match pins resolved to concrete media files
	// (or skips). Checked ahead of the cache, MBID, and fuzzy matching.
	overrides []resolvedOverride
}

// resolvedOverride is an Override whose target has been validated against the
// current library and reduced to a concrete media file (or a skip).
type resolvedOverride struct {
	match       OverrideMatch
	skip        bool
	mediaFileID string
	title       string
	artist      string
}

// OverrideProblem describes an override whose target could not be resolved. The
// override is ignored; the problem is surfaced so the user can fix the file.
type OverrideProblem struct {
	Match  OverrideMatch
	Reason string
}

// mbidEntry is one media file in the MBID index.
type mbidEntry struct {
	id, title, artist string
}

// NewSyncer opens navidrome.db read-write and resolves the target user.
// If username is empty the DB must contain exactly one user.
func NewSyncer(dbPath, username string) (*Syncer, error) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=rw", dbPath))
	if err != nil {
		return nil, fmt.Errorf("opening navidrome.db: %w", err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("connecting to navidrome.db: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		db.Close()
		return nil, fmt.Errorf("setting busy timeout: %w", err)
	}

	// Fold any pre-existing WAL into the main file before doing anything. If
	// this DB arrived from another machine with a mismatched -wal beside it,
	// checkpointing reconciles them now (or fails loudly) rather than letting
	// the mismatch surface later as "database disk image is malformed".
	if err := checkpointWAL(db); err != nil {
		db.Close()
		return nil, err
	}

	// Refuse to proceed if the DB is already corrupt, so we never write
	// annotations into a malformed file (which would only compound the damage).
	if err := integrityCheck(db, "before sync"); err != nil {
		db.Close()
		return nil, fmt.Errorf("%w — aborting before any writes; restore a healthy backup first", err)
	}
	logger.Debug("playsync: pre-sync WAL checkpoint + integrity check passed")

	s := &Syncer{db: db, dbPath: dbPath}

	if err := s.resolveUser(username); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.loadMBIDIndex(); err != nil {
		db.Close()
		return nil, err
	}
	logger.Debug("playsync: user=%s (%s) mbid index size=%d", s.userName, s.userID, len(s.mbidIndex))

	matcher, err := match.NewMatcher(dbPath)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.matcher = matcher
	return s, nil
}

// Close releases both database connections.
func (s *Syncer) Close() error {
	if s.matcher != nil {
		s.matcher.Close()
	}
	return s.db.Close()
}

// UserName returns the Navidrome username annotations will be written for.
func (s *Syncer) UserName() string { return s.userName }

func (s *Syncer) resolveUser(username string) error {
	if username != "" {
		row := s.db.QueryRow(`SELECT id, user_name FROM user WHERE user_name = ? COLLATE NOCASE`, username)
		if err := row.Scan(&s.userID, &s.userName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("navidrome user %q not found", username)
			}
			return fmt.Errorf("looking up navidrome user: %w", err)
		}
		return nil
	}

	rows, err := s.db.Query(`SELECT id, user_name FROM user ORDER BY user_name`)
	if err != nil {
		return fmt.Errorf("listing navidrome users: %w", err)
	}
	defer rows.Close()

	var ids, names []string
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		ids = append(ids, id)
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	switch len(ids) {
	case 0:
		return errors.New("navidrome DB has no users")
	case 1:
		s.userID, s.userName = ids[0], names[0]
		return nil
	default:
		return fmt.Errorf("navidrome DB has multiple users (%s) — set NAVIDROME_USERNAME",
			strings.Join(names, ", "))
	}
}

func (s *Syncer) probeColumn(table, column string) bool {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil && name == column {
			return true
		}
	}
	return false
}

// loadMBIDIndex reads every media file's MusicBrainz recording ID into memory.
// The same recording can appear on multiple releases; the lowest media file ID
// wins so matches are deterministic.
func (s *Syncer) loadMBIDIndex() error {
	s.mbidIndex = make(map[string]mbidEntry)
	if !s.probeColumn("media_file", "mbz_recording_id") {
		return nil
	}
	rows, err := s.db.Query(`
		SELECT id, LOWER(mbz_recording_id), title, artist FROM media_file
		WHERE mbz_recording_id IS NOT NULL AND mbz_recording_id <> ''
		ORDER BY id
	`)
	if err != nil {
		return fmt.Errorf("loading MBID index: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e mbidEntry
		var mbid string
		if err := rows.Scan(&e.id, &mbid, &e.title, &e.artist); err != nil {
			return fmt.Errorf("loading MBID index: %w", err)
		}
		if _, seen := s.mbidIndex[mbid]; !seen {
			s.mbidIndex[mbid] = e
		}
	}
	return rows.Err()
}

// MatchAll resolves each aggregated track to a media file. It is read-only.
// Progress events are sent on progressCh; the caller closes the channel.
//
// Matching runs across a pool of workers: MBID lookups are map reads and fuzzy
// matches run entirely against the matcher's in-memory index, so the work is
// pure CPU with no shared mutable state and parallelizes cleanly. Output order
// mirrors the input (outcomes[i] corresponds to tracks[i]).
func (s *Syncer) MatchAll(ctx context.Context, tracks []TrackPlays, progressCh chan<- MatchProgress) ([]Outcome, error) {
	outcomes := make([]Outcome, len(tracks))

	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	if workers > len(tracks) {
		workers = len(tracks)
	}
	if workers == 0 {
		return outcomes, nil
	}

	var (
		next     atomic.Int64 // next index to claim
		done     atomic.Int64 // completed count, for progress
		firstErr atomic.Value // holds error
		wg       sync.WaitGroup
	)

	worker := func() {
		defer wg.Done()
		for {
			i := int(next.Add(1)) - 1
			if i >= len(tracks) {
				return
			}
			if ctx.Err() != nil {
				if firstErr.Load() == nil {
					firstErr.Store(ctx.Err())
				}
				return
			}
			t := tracks[i]
			o := s.matchOne(ctx, t)
			outcomes[i] = o

			d := int(done.Add(1))
			progressCh <- MatchProgress{
				Done:    d,
				Total:   len(tracks),
				Track:   t.Artist + " – " + t.Track,
				Matched: o.Matched,
			}
		}
	}

	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go worker()
	}
	wg.Wait()

	if err, ok := firstErr.Load().(error); ok && err != nil {
		return nil, err
	}
	return outcomes, nil
}

// SetCache attaches a match cache. Tracks found in the cache (and still present
// in the library) skip fuzzy matching on the next MatchAll. Pass nil to disable.
func (s *Syncer) SetCache(c *MatchCache) { s.cache = c }

// SetOverrides resolves each override's target against the current library and
// stores the ones that resolve. It returns a problem per override that could
// not be resolved (unknown target, ambiguous metadata, incomplete match
// clause); those are ignored rather than silently applied so the caller can
// show them. Safe to call with a nil/empty set.
func (s *Syncer) SetOverrides(ovs *Overrides) []OverrideProblem {
	s.overrides = nil
	if ovs == nil {
		return nil
	}
	var problems []OverrideProblem
	for _, o := range ovs.list {
		ro, prob := s.resolveOverride(o)
		if prob != nil {
			problems = append(problems, *prob)
			continue
		}
		s.overrides = append(s.overrides, ro)
	}
	return problems
}

func (s *Syncer) resolveOverride(o Override) (resolvedOverride, *OverrideProblem) {
	ro := resolvedOverride{match: o.Match}
	fail := func(reason string) (resolvedOverride, *OverrideProblem) {
		return ro, &OverrideProblem{Match: o.Match, Reason: reason}
	}

	if strings.TrimSpace(o.Match.MBID) == "" && (o.Match.Artist == "" || o.Match.Track == "") {
		return fail("match needs either an mbid or both artist and track")
	}

	t := o.Target
	switch {
	case t.Skip:
		ro.skip = true
		return ro, nil

	case t.MediaFileID != "":
		c, ok := s.matcher.Lookup(t.MediaFileID)
		if !ok {
			return fail(fmt.Sprintf("target media_file_id %q is not in the library", t.MediaFileID))
		}
		ro.mediaFileID, ro.title, ro.artist = c.ID, c.Title, c.Artist
		return ro, nil

	case strings.TrimSpace(t.MBID) != "":
		e, ok := s.mbidIndex[strings.ToLower(strings.TrimSpace(t.MBID))]
		if !ok {
			return fail(fmt.Sprintf("target mbid %q is not on any tagged media file", t.MBID))
		}
		ro.mediaFileID, ro.title, ro.artist = e.id, e.title, e.artist
		return ro, nil

	case t.Artist != "" && t.Track != "":
		cands := s.matcher.FindExact(t.Artist, t.Track, t.Album)
		switch len(cands) {
		case 0:
			return fail(fmt.Sprintf("target %q by %q matched no media file", t.Track, t.Artist))
		case 1:
			ro.mediaFileID, ro.title, ro.artist = cands[0].ID, cands[0].Title, cands[0].Artist
			return ro, nil
		default:
			return fail(fmt.Sprintf("target %q by %q matched %d media files — add an album to disambiguate",
				t.Track, t.Artist, len(cands)))
		}

	default:
		return fail("target needs one of: media_file_id, mbid, artist+track, or skip:true")
	}
}

func (s *Syncer) matchOne(ctx context.Context, t TrackPlays) Outcome {
	o := Outcome{Plays: t}

	// User overrides win over everything else, including the cache and MBID.
	for _, ro := range s.overrides {
		if !ro.match.appliesTo(t) {
			continue
		}
		o.Method = MethodOverride
		if ro.skip {
			o.Skipped = true // stays Matched=false, but not reported as a miss
			return o
		}
		o.Matched = true
		o.Score = 1.0
		o.MediaFileID = ro.mediaFileID
		o.MediaTitle = ro.title
		o.MediaArtist = ro.artist
		return o
	}

	// Cache fast-path: a previously resolved match, validated against the
	// current library so a rescan that changed IDs falls through to re-match.
	if s.cache != nil {
		if cm, ok := s.cache.Get(t.Key()); ok {
			if c, exists := s.matcher.Lookup(cm.MediaFileID); exists {
				o.Matched = true
				o.Method = cm.Method
				o.Score = cm.Score
				o.MediaFileID = cm.MediaFileID
				o.MediaTitle = c.Title
				o.MediaArtist = c.Artist
				return o
			}
		}
	}

	// Exact match on MusicBrainz recording ID first — cheap and unambiguous.
	if t.RecordingMBID != "" {
		if e, ok := s.mbidIndex[t.RecordingMBID]; ok {
			o.Matched = true
			o.Method = MethodMBID
			o.Score = 1.0
			o.MediaFileID = e.id
			o.MediaTitle = e.title
			o.MediaArtist = e.artist
			return o
		}
	}

	// Fall back to the fuzzy matcher used by the M3U convert stage.
	res := s.matcher.Match(ctx, export.ExportTrack{
		Name:       t.Track,
		Artists:    []string{t.Artist},
		Album:      t.Album,
		DurationMs: t.DurationMs,
	})
	switch res.Status {
	case match.StatusMatched:
		o.Matched = true
		o.Method = MethodFuzzy
		o.Score = res.Best.Score
		o.MediaFileID = res.Best.ID
		o.MediaTitle = res.Best.Title
		o.MediaArtist = res.Best.Artist
	case match.StatusNeedsReview:
		// Below the auto threshold — don't write, but keep the candidates so
		// the unmatched report shows what it almost was and interactive
		// review can offer them.
		o.NeedsReview = true
		o.Score = res.Best.Score
		o.MediaTitle = res.Best.Title
		o.MediaArtist = res.Best.Artist
		o.Candidates = res.Candidates
	}
	return o
}

// Search runs a free-form query against the library, for interactive review.
func (s *Syncer) Search(ctx context.Context, query string) ([]match.Candidate, error) {
	return s.matcher.Search(ctx, query)
}

// checkpointWAL folds any write-ahead log into the main DB file and truncates
// it, leaving a single self-contained file with no -wal/-shm side-cars. This
// guards against the corruption class where a .db is moved between machines
// while a mismatched -wal is left beside it: after a checkpoint the -wal holds
// nothing that isn't already in the main file.
//
// A non-zero "busy" result means another connection still holds the WAL, so we
// surface it rather than silently leaving frames un-checkpointed.
func checkpointWAL(db *sql.DB) error {
	var busy, logFrames, checkpointed int
	row := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := row.Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("checkpointing WAL: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("checkpointing WAL: database is busy (another process has it open) — "+
			"stop Navidrome before syncing (wal_checkpoint returned busy=%d)", busy)
	}
	return nil
}

// integrityCheck runs PRAGMA integrity_check and returns an error unless the
// result is the single row "ok". Run before writing so we never modify an
// already-corrupt DB, and after writing so a corrupt file is never handed back.
//
// Note: integrity_check validates the b-tree structure but not FTS5 shadow
// tables; it is a necessary, not sufficient, health signal.
func integrityCheck(db *sql.DB, when string) error {
	rows, err := db.Query(`PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("integrity check (%s): %w", when, err)
	}
	defer rows.Close()

	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("integrity check (%s): %w", when, err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("integrity check (%s): %w", when, err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("integrity check (%s) found %d problem(s): %s",
			when, len(problems), strings.Join(problems, "; "))
	}
	return nil
}

// Backup writes a transactionally-consistent copy of the DB next to the
// original using VACUUM INTO, and returns its path.
func (s *Syncer) Backup() (string, error) {
	path := fmt.Sprintf("%s.backup-%s", s.dbPath, time.Now().Format("20060102-150405"))
	if _, err := s.db.Exec(`VACUUM INTO ?`, path); err != nil {
		return "", fmt.Errorf("backing up DB: %w", err)
	}
	return path, nil
}

// target accumulates the values to sync into one annotation row.
type target struct {
	count int
	last  time.Time
}

func accumulate(m map[string]*target, id string, count int, last time.Time) {
	tgt := m[id]
	if tgt == nil {
		tgt = &target{}
		m[id] = tgt
	}
	tgt.count += count
	if last.After(tgt.last) {
		tgt.last = last
	}
}

// Apply backs up the DB and then upserts annotation rows for every matched
// track — and the albums and artists those tracks roll up to — in a single
// transaction, mirroring how Navidrome's own scrobble handler bumps all three.
//
// ListenBrainz is treated as the source of truth for play_count: the annotation
// is set to the synced value, overwriting whatever Navidrome had even if it was
// higher (never summed, so re-running is idempotent and existing Navidrome
// scrobbles aren't double-counted). play_date is still only raised to the most
// recent listen if newer, so a more recent local scrobble isn't clobbered.
func (s *Syncer) Apply(ctx context.Context, outcomes []Outcome, progressCh chan<- ApplyProgress) (*ApplyResult, error) {
	// Merge matched outcomes by media file — distinct aggregates (e.g. MBID
	// and non-MBID listens of the same song) may resolve to the same file, in
	// which case their play counts are genuinely separate listens and sum.
	tracks := make(map[string]*target)
	for _, o := range outcomes {
		if !o.Matched {
			continue
		}
		accumulate(tracks, o.MediaFileID, o.Plays.PlayCount, o.Plays.LastPlayed)
	}

	// Roll track plays up to albums and artists. Navidrome counts one album
	// and artist play per track scrobble, so counts sum across tracks.
	albums := make(map[string]*target)
	artists := make(map[string]*target)
	for id, tgt := range tracks {
		var albumID, artistID string
		err := s.db.QueryRowContext(ctx,
			`SELECT album_id, artist_id FROM media_file WHERE id = ?`, id,
		).Scan(&albumID, &artistID)
		if err != nil {
			return nil, fmt.Errorf("reading album/artist for %s: %w", id, err)
		}
		if albumID != "" {
			accumulate(albums, albumID, tgt.count, tgt.last)
		}
		if artistID != "" {
			accumulate(artists, artistID, tgt.count, tgt.last)
		}
	}

	backupPath, err := s.Backup()
	if err != nil {
		return nil, fmt.Errorf("%w (nothing was written)", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback()

	res := &ApplyResult{BackupPath: backupPath}
	groups := []struct {
		itemType string
		targets  map[string]*target
		stats    *ApplyStats
	}{
		{"media_file", tracks, &res.Tracks},
		{"album", albums, &res.Albums},
		{"artist", artists, &res.Artists},
	}

	total := len(tracks) + len(albums) + len(artists)
	done := 0
	for _, g := range groups {
		ids := make([]string, 0, len(g.targets))
		for id := range g.targets {
			ids = append(ids, id)
		}
		sort.Strings(ids)

		for _, id := range ids {
			tgt := g.targets[id]
			if err := s.upsertAnnotation(ctx, tx, id, g.itemType, tgt, g.stats); err != nil {
				return nil, err
			}
			done++
			progressCh <- ApplyProgress{Done: done, Total: total}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing: %w", err)
	}

	// Fold the just-written changes out of the WAL and into the main file, so
	// the DB we leave behind is a single self-contained file safe to copy back
	// to the Navidrome host without carrying -wal/-shm side-cars.
	if err := checkpointWAL(s.db); err != nil {
		return nil, fmt.Errorf("%w — changes were committed but the WAL could not be folded in; "+
			"run 'PRAGMA wal_checkpoint(TRUNCATE)' before moving the DB", err)
	}

	// Verify the write didn't corrupt anything before we report success. The
	// pre-write backup at res.BackupPath is the recovery point if it did.
	if err := integrityCheck(s.db, "after sync"); err != nil {
		return nil, fmt.Errorf("%w — changes were committed but the DB is now malformed; "+
			"restore the pre-sync backup at %s", err, res.BackupPath)
	}
	logger.Debug("playsync: post-sync WAL checkpoint + integrity check passed")

	return res, nil
}

// upsertAnnotation writes one annotation row, setting play_count to the synced
// value (ListenBrainz wins, even over a higher existing count) and raising
// play_date to the target if it's more recent than what's already there.
func (s *Syncer) upsertAnnotation(ctx context.Context, tx *sql.Tx, itemID, itemType string, tgt *target, stats *ApplyStats) error {
	var count int
	var dateStr sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT play_count, play_date FROM annotation
		WHERE user_id = ? AND item_id = ? AND item_type = ?
	`, s.userID, itemID, itemType).Scan(&count, &dateStr)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err := tx.ExecContext(ctx, `
			INSERT INTO annotation (user_id, item_id, item_type, play_count, play_date)
			VALUES (?, ?, ?, ?, ?)
		`, s.userID, itemID, itemType, tgt.count, formatPlayDate(tgt.last))
		if err != nil {
			return fmt.Errorf("inserting %s annotation for %s: %w", itemType, itemID, err)
		}
		stats.Inserted++

	case err != nil:
		return fmt.Errorf("reading %s annotation for %s: %w", itemType, itemID, err)

	default:
		// ListenBrainz is the source of truth for play_count: overwrite the
		// existing value even if it's higher, rather than taking the max.
		newCount := tgt.count
		existing := parsePlayDate(dateStr.String)
		newDate := tgt.last
		if existing.After(newDate) {
			newDate = existing
		}
		if newCount == count && !newDate.After(existing) {
			stats.Unchanged++
		} else {
			_, err := tx.ExecContext(ctx, `
				UPDATE annotation SET play_count = ?, play_date = ?
				WHERE user_id = ? AND item_id = ? AND item_type = ?
			`, newCount, formatPlayDate(newDate), s.userID, itemID, itemType)
			if err != nil {
				return fmt.Errorf("updating %s annotation for %s: %w", itemType, itemID, err)
			}
			stats.Updated++
		}
	}
	return nil
}

// playDateLayouts covers the datetime formats found in Navidrome DBs
// (written by go-sqlite3 / modernc drivers across versions).
var playDateLayouts = []string{
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999-07:00",
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
}

func parsePlayDate(s string) time.Time {
	for _, layout := range playDateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// formatPlayDate matches the format Navidrome's own writes use,
// e.g. "2024-09-14 05:23:00.422572185+00:00".
func formatPlayDate(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.999999999-07:00")
}
