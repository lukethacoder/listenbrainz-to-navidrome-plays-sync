package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/logger"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/match"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/playsync"
)

type playsyncState int

const (
	playsyncStateLoading playsyncState = iota
	playsyncStateMatching
	playsyncStateReviewing // interactive review of near-miss/unmatched tracks
	playsyncStateConfirm
	playsyncStateApplying
	playsyncStateDone
	playsyncStateError
)

type playsyncModel struct {
	lbDir         string
	dbPath        string
	navidromeUser string
	overridesPath string
	spinner       spinner.Model

	// reviewOnly runs the flow for --sync-review-listens-only: review is
	// entered automatically after matching and Apply writes only the tracks
	// resolved during review.
	reviewOnly bool

	// minListens excludes unmatched tracks with fewer listens from the review
	// queue, so low-play noise doesn't clog manual review.
	minListens int

	state playsyncState

	syncer *playsync.Syncer
	tracks []playsync.TrackPlays
	cache  *playsync.MatchCache

	listenCount int

	// matching progress
	matchDone    int
	matchTotal   int
	currentTrack string

	// match results
	outcomes        []playsync.Outcome
	mbidMatched     int
	fuzzyMatched    int
	manualMatched   int
	overrideMatched int
	skippedCount    int // tracks blocked by an override skip:true
	manualPlays     int
	reviewCount     int
	unmatched       int
	matchedPlays    int
	reportPath      string

	// overrides
	overrideIssues []playsync.OverrideProblem

	// interactive review
	reviewQueue      []int // outcome indexes still unmatched, near-misses first
	reviewCursor     int
	reviewSub        reviewSubState
	searchInput      textinput.Model
	searchResults    []match.Candidate
	autoSearchResult *match.Candidate

	// apply progress
	applyDone  int
	applyTotal int
	result     *playsync.ApplyResult

	err error
}

func newPlaysyncModel(lbDir, dbPath, navidromeUser, overridesPath string, reviewOnly bool, minListens int) playsyncModel {
	s := spinner.New()
	s.Spinner = spinner.Dot

	ti := textinput.New()
	ti.Placeholder = "search title or artist..."
	ti.CharLimit = 100
	ti.Width = 46
	ti.PromptStyle = styleSelected
	ti.TextStyle = lipgloss.NewStyle()

	return playsyncModel{
		lbDir:         lbDir,
		dbPath:        dbPath,
		navidromeUser: navidromeUser,
		overridesPath: overridesPath,
		reviewOnly:    reviewOnly,
		minListens:    minListens,
		spinner:       s,
		searchInput:   ti,
	}
}

func (m playsyncModel) Init() tea.Cmd {
	return tea.Batch(m.spinner.Tick, m.startLoad())
}

// startLoad reads cached listens, aggregates them, and opens the DB.
func (m playsyncModel) startLoad() tea.Cmd {
	lbDir, dbPath, user, overridesPath := m.lbDir, m.dbPath, m.navidromeUser, m.overridesPath
	return func() tea.Msg {
		store, err := listenbrainz.NewStore(lbDir)
		if err != nil {
			return syncLoadedMsg{err: err}
		}
		listens, err := store.LoadAll()
		if err != nil {
			return syncLoadedMsg{err: fmt.Errorf("loading cached listens: %w", err)}
		}
		if len(listens) == 0 {
			return syncLoadedMsg{err: fmt.Errorf(
				"no ListenBrainz data found in %s — run \"ListenBrainz – Fetch Listening Data\" first", lbDir)}
		}
		tracks := playsync.Aggregate(listens)
		syncer, err := playsync.NewSyncer(dbPath, user)
		if err != nil {
			return syncLoadedMsg{err: err}
		}
		// Attach the persistent match cache so tracks resolved on previous
		// runs (including hand-reviewed picks) skip re-matching.
		cache := playsync.LoadMatchCache(lbDir)
		syncer.SetCache(cache)

		// Load user overrides and resolve their targets against the library. A
		// malformed file is fatal (the user asked for pins that can't be read);
		// individual unresolved entries are surfaced as issues, not errors.
		overrides, err := playsync.LoadOverrides(overridesPath)
		if err != nil {
			syncer.Close()
			return syncLoadedMsg{err: err}
		}
		issues := syncer.SetOverrides(overrides)

		return syncLoadedMsg{
			syncer: syncer, tracks: tracks, cache: cache, listenCount: len(listens),
			overrideCount: overrides.Len(), overrideIssues: issues,
		}
	}
}

// startMatch runs the read-only matching pass in a goroutine.
func (m playsyncModel) startMatch() tea.Cmd {
	syncer, tracks, lbDir := m.syncer, m.tracks, m.lbDir
	return func() tea.Msg {
		progressCh := make(chan playsync.MatchProgress, 64)
		resultCh := make(chan syncMatchDoneMsg, 1)
		go func() {
			outcomes, err := syncer.MatchAll(context.Background(), tracks, progressCh)
			close(progressCh)
			var reportPath string
			if err == nil {
				reportPath, _ = playsync.WriteUnmatchedReport(lbDir, outcomes)
			}
			resultCh <- syncMatchDoneMsg{outcomes: outcomes, reportPath: reportPath, err: err}
		}()
		return syncMatchStartedMsg{progressCh: progressCh, resultCh: resultCh}
	}
}

// startApply backs up the DB and writes annotations in a goroutine.
// In review-only mode, only tracks resolved during review are written.
func (m playsyncModel) startApply() tea.Cmd {
	syncer := m.syncer
	outcomes := m.outcomes
	if m.reviewOnly {
		var picked []playsync.Outcome
		for _, o := range outcomes {
			if o.Matched && o.Method == playsync.MethodManual {
				picked = append(picked, o)
			}
		}
		outcomes = picked
	}
	return func() tea.Msg {
		progressCh := make(chan playsync.ApplyProgress, 64)
		resultCh := make(chan syncApplyDoneMsg, 1)
		go func() {
			result, err := syncer.Apply(context.Background(), outcomes, progressCh)
			close(progressCh)
			resultCh <- syncApplyDoneMsg{result: result, err: err}
		}()
		return syncApplyStartedMsg{progressCh: progressCh, resultCh: resultCh}
	}
}

// applyable returns how many tracks Apply would write.
func (m playsyncModel) applyable() int {
	if m.reviewOnly {
		return m.manualMatched
	}
	return m.mbidMatched + m.fuzzyMatched + m.manualMatched + m.overrideMatched
}

// recountOutcomes recomputes the confirm-screen stats from the outcomes.
func (m *playsyncModel) recountOutcomes() {
	m.mbidMatched, m.fuzzyMatched, m.manualMatched, m.overrideMatched = 0, 0, 0, 0
	m.reviewCount, m.unmatched, m.skippedCount, m.matchedPlays, m.manualPlays = 0, 0, 0, 0, 0
	for _, o := range m.outcomes {
		switch {
		case o.Skipped:
			m.skippedCount++
		case o.Matched && o.Method == playsync.MethodOverride:
			m.overrideMatched++
		case o.Matched && o.Method == playsync.MethodMBID:
			m.mbidMatched++
		case o.Matched && o.Method == playsync.MethodManual:
			m.manualMatched++
			m.manualPlays += o.Plays.PlayCount
		case o.Matched:
			m.fuzzyMatched++
		case o.NeedsReview:
			m.reviewCount++
		default:
			m.unmatched++
		}
		if o.Matched {
			m.matchedPlays += o.Plays.PlayCount
		}
	}
}

func (m playsyncModel) Update(msg tea.Msg) (playsyncModel, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case tea.KeyMsg:
		switch m.state {
		case playsyncStateConfirm:
			switch strings.ToLower(msg.String()) {
			case "enter":
				if m.applyable() == 0 {
					return m, nil // nothing to write
				}
				m.state = playsyncStateApplying
				return m, m.startApply()
			case "r":
				if queue := m.buildReviewQueue(); len(queue) > 0 {
					return m.startReview(queue)
				}
			}
		case playsyncStateReviewing:
			return m.handleReviewKey(msg)
		}
		return m, nil

	case syncLoadedMsg:
		if msg.err != nil {
			m.state = playsyncStateError
			m.err = msg.err
			return m, nil
		}
		m.syncer = msg.syncer
		m.tracks = msg.tracks
		m.cache = msg.cache
		m.listenCount = msg.listenCount
		m.overrideIssues = msg.overrideIssues
		m.matchTotal = len(msg.tracks)
		m.state = playsyncStateMatching
		return m, m.startMatch()

	case syncMatchStartedMsg:
		return m, waitForSyncMatchEvent(msg.progressCh, msg.resultCh)

	case syncMatchProgressMsg:
		m.matchDone = msg.progress.Done
		m.matchTotal = msg.progress.Total
		m.currentTrack = msg.progress.Track
		return m, waitForSyncMatchEvent(msg.progressCh, msg.resultCh)

	case syncMatchDoneMsg:
		if msg.err != nil {
			m.state = playsyncStateError
			m.err = msg.err
			m.syncer.Close()
			return m, nil
		}
		m.outcomes = msg.outcomes
		m.reportPath = msg.reportPath
		m.recountOutcomes()
		if m.reviewOnly {
			if queue := m.buildReviewQueue(); len(queue) > 0 {
				return m.startReview(queue)
			}
		}
		m.state = playsyncStateConfirm
		return m, nil

	case searchResultsMsg:
		if m.state != playsyncStateReviewing || msg.err != nil {
			return m, nil
		}
		if m.reviewSub == reviewSubStateShow {
			// Auto-search response: score the top result. A near-perfect
			// score is accepted automatically; otherwise it becomes
			// candidate #1 for the user to confirm.
			if len(msg.candidates) > 0 {
				idx := m.reviewQueue[m.reviewCursor]
				o := m.outcomes[idx]
				c := msg.candidates[0]
				title := match.Normalize(o.Plays.Track)
				artist := match.NormalizeArtists([]string{o.Plays.Artist})
				c.Score = match.ScoreCandidate(&c, title, artist, o.Plays.DurationMs)
				if c.Score >= 0.995 {
					m.acceptReview(idx, c)
					return m.advanceReview()
				}
				m.autoSearchResult = &c
			}
		} else {
			m.searchResults = msg.candidates
			m.reviewSub = reviewSubStateSearchResults
		}
		return m, nil

	case syncReportMsg:
		m.reportPath = msg.path
		return m, nil

	case syncApplyStartedMsg:
		return m, waitForSyncApplyEvent(msg.progressCh, msg.resultCh)

	case syncApplyProgressMsg:
		m.applyDone = msg.progress.Done
		m.applyTotal = msg.progress.Total
		return m, waitForSyncApplyEvent(msg.progressCh, msg.resultCh)

	case syncApplyDoneMsg:
		m.syncer.Close()
		if msg.err != nil {
			m.state = playsyncStateError
			m.err = msg.err
			return m, nil
		}
		// Persist every resolved match (including this run's review picks) so
		// future runs skip re-matching them. Best-effort — a cache write
		// failure doesn't fail the sync.
		if m.cache != nil {
			m.cache.UpdateFromOutcomes(m.outcomes)
			if err := m.cache.Save(m.lbDir); err != nil {
				logger.Debug("playsync: saving match cache: %v", err)
			}
		}
		m.result = msg.result
		m.state = playsyncStateDone
		return m, nil
	}
	return m, nil
}

// buildReviewQueue returns the outcome indexes still unmatched, ordered by play
// count descending so the listens that matter most are reviewed first. Tracks
// with fewer than minListens listens are excluded to keep low-play noise out of
// manual review.
func (m playsyncModel) buildReviewQueue() []int {
	var queue []int
	for i, o := range m.outcomes {
		if !o.Matched && !o.Skipped && o.Plays.PlayCount >= m.minListens {
			queue = append(queue, i)
		}
	}
	sort.Slice(queue, func(a, b int) bool {
		return m.outcomes[queue[a]].Plays.PlayCount > m.outcomes[queue[b]].Plays.PlayCount
	})
	return queue
}

func (m playsyncModel) startReview(queue []int) (playsyncModel, tea.Cmd) {
	m.reviewQueue = queue
	m.reviewCursor = 0
	m.state = playsyncStateReviewing
	return m.initReviewItem()
}

// initReviewItem sets the sub-state for the current queue item. Tracks with no
// candidates go straight to search input; near-misses show their candidates
// and fire an auto-search on the track title so a direct title match appears
// as candidate #1 without the user having to search manually.
func (m playsyncModel) initReviewItem() (playsyncModel, tea.Cmd) {
	m.autoSearchResult = nil
	m.searchResults = nil
	m.searchInput.SetValue("")
	o := m.outcomes[m.reviewQueue[m.reviewCursor]]
	if len(o.Candidates) == 0 {
		m.reviewSub = reviewSubStateSearchInput
		m.searchInput.Focus()
		return m, textinput.Blink
	}
	m.searchInput.Blur()
	m.reviewSub = reviewSubStateShow
	return m, m.doSearch(o.Plays.Track)
}

func (m playsyncModel) handleReviewKey(msg tea.KeyMsg) (playsyncModel, tea.Cmd) {
	idx := m.reviewQueue[m.reviewCursor]
	o := m.outcomes[idx]

	switch m.reviewSub {
	case reviewSubStateShow:
		candidates := m.reviewCandidates(o)
		switch strings.ToLower(msg.String()) {
		case "enter", "1":
			if len(candidates) > 0 {
				m.acceptReview(idx, candidates[0])
				return m.advanceReview()
			}
		case "s":
			return m.advanceReview()
		case "f":
			return m.finishReview()
		case "/":
			m.reviewSub = reviewSubStateSearchInput
			m.searchInput.SetValue("")
			m.searchInput.Focus()
			return m, textinput.Blink
		default:
			var n int
			if _, err := fmt.Sscanf(msg.String(), "%d", &n); err == nil && n >= 2 && n <= len(candidates) {
				m.acceptReview(idx, candidates[n-1])
				return m.advanceReview()
			}
		}

	case reviewSubStateSearchInput:
		switch msg.String() {
		case "enter":
			query := strings.TrimSpace(m.searchInput.Value())
			if query == "" {
				return m, nil
			}
			return m, m.doSearch(query)
		case "esc":
			if len(o.Candidates) > 0 {
				m.reviewSub = reviewSubStateShow
				m.searchInput.Blur()
				return m, nil
			}
			return m.advanceReview() // no candidates — skip
		default:
			var cmd tea.Cmd
			m.searchInput, cmd = m.searchInput.Update(msg)
			return m, cmd
		}

	case reviewSubStateSearchResults:
		switch strings.ToLower(msg.String()) {
		case "s", "esc":
			return m.advanceReview()
		case "f":
			return m.finishReview()
		case "/":
			m.reviewSub = reviewSubStateSearchInput
			m.searchInput.SetValue("")
			m.searchInput.Focus()
			return m, textinput.Blink
		default:
			var n int
			if _, err := fmt.Sscanf(msg.String(), "%d", &n); err == nil && n >= 1 && n <= len(m.searchResults) {
				m.acceptReview(idx, m.searchResults[n-1])
				return m.advanceReview()
			}
		}
	}
	return m, nil
}

// acceptReview marks an outcome as manually matched to the chosen candidate.
func (m *playsyncModel) acceptReview(idx int, c match.Candidate) {
	o := &m.outcomes[idx]
	o.Matched = true
	o.NeedsReview = false
	o.Method = playsync.MethodManual
	o.Score = c.Score
	o.MediaFileID = c.ID
	o.MediaTitle = c.Title
	o.MediaArtist = c.Artist
}

func (m playsyncModel) advanceReview() (playsyncModel, tea.Cmd) {
	m.reviewCursor++
	if m.reviewCursor >= len(m.reviewQueue) {
		return m.finishReview()
	}
	return m.initReviewItem()
}

// finishReview recounts the stats, rewrites the unmatched report to reflect
// the review decisions, and returns to the confirm screen.
func (m playsyncModel) finishReview() (playsyncModel, tea.Cmd) {
	m.recountOutcomes()
	m.state = playsyncStateConfirm
	lbDir, outcomes := m.lbDir, m.outcomes
	return m, func() tea.Msg {
		path, _ := playsync.WriteUnmatchedReport(lbDir, outcomes)
		return syncReportMsg{path: path}
	}
}

// reviewCandidates builds the ordered candidate list for the current review
// item: the auto-search result first (if any), then the fuzzy candidates,
// skipping duplicates.
func (m playsyncModel) reviewCandidates(o playsync.Outcome) []match.Candidate {
	var out []match.Candidate
	seen := make(map[string]bool)

	if m.autoSearchResult != nil {
		out = append(out, *m.autoSearchResult)
		seen[m.autoSearchResult.ID] = true
	}
	for _, c := range o.Candidates {
		if !seen[c.ID] {
			out = append(out, c)
			seen[c.ID] = true
		}
	}
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func (m playsyncModel) doSearch(query string) tea.Cmd {
	syncer := m.syncer
	return func() tea.Msg {
		candidates, err := syncer.Search(context.Background(), query)
		return searchResultsMsg{candidates: candidates, err: err}
	}
}

func waitForSyncMatchEvent(progressCh <-chan playsync.MatchProgress, resultCh <-chan syncMatchDoneMsg) tea.Cmd {
	return func() tea.Msg {
		p, ok := <-progressCh
		if !ok {
			return <-resultCh
		}
		return syncMatchProgressMsg{progress: p, progressCh: progressCh, resultCh: resultCh}
	}
}

func waitForSyncApplyEvent(progressCh <-chan playsync.ApplyProgress, resultCh <-chan syncApplyDoneMsg) tea.Cmd {
	return func() tea.Msg {
		p, ok := <-progressCh
		if !ok {
			return <-resultCh
		}
		return syncApplyProgressMsg{progress: p, progressCh: progressCh, resultCh: resultCh}
	}
}

func (m playsyncModel) View() string {
	var b strings.Builder
	b.WriteString(styleTitle.Render("Navidrome – Sync ListenBrainz Plays") + "\n\n")

	switch m.state {
	case playsyncStateLoading:
		b.WriteString(m.spinner.View() + " Loading ListenBrainz listens...\n")

	case playsyncStateMatching:
		b.WriteString(m.spinner.View() + fmt.Sprintf(" Matching tracks against navidrome.db  %d / %d\n\n",
			m.matchDone, m.matchTotal))
		if m.currentTrack != "" {
			b.WriteString("  " + styleDim.Render(truncate(m.currentTrack, 70)) + "\n")
		}

	case playsyncStateReviewing:
		b.WriteString(m.viewReview())

	case playsyncStateConfirm:
		b.WriteString(m.viewConfirm())

	case playsyncStateApplying:
		b.WriteString(m.spinner.View() + " Writing annotations")
		if m.applyTotal > 0 {
			b.WriteString(fmt.Sprintf("  %d / %d", m.applyDone, m.applyTotal))
		} else {
			b.WriteString("  (backing up DB first...)")
		}
		b.WriteString("\n")

	case playsyncStateDone:
		b.WriteString(styleSuccess.Render("Done!") + "\n\n")
		b.WriteString("  Annotations   " + styleDim.Render("new / updated / unchanged") + "\n")
		for _, row := range []struct {
			label string
			stats playsync.ApplyStats
		}{
			{"Tracks", m.result.Tracks},
			{"Albums", m.result.Albums},
			{"Artists", m.result.Artists},
		} {
			b.WriteString(fmt.Sprintf("    %-9s %d / %d / %d\n",
				row.label+":", row.stats.Inserted, row.stats.Updated, row.stats.Unchanged))
		}
		b.WriteString("\n")
		b.WriteString(styleDim.Render("  Backup: "+m.result.BackupPath) + "\n")
		if m.reportPath != "" {
			b.WriteString(styleDim.Render(fmt.Sprintf("  %d unmatched tracks: %s", m.reviewCount+m.unmatched, m.reportPath)) + "\n")
		}
		b.WriteString("\n" + styleHint.Render("Q to quit") + "\n")

	case playsyncStateError:
		b.WriteString(styleError.Render(fmt.Sprintf("Error: %v", m.err)) + "\n")
		b.WriteString("\n" + styleHint.Render("Q to quit") + "\n")
	}

	return b.String()
}

func (m playsyncModel) viewReview() string {
	var b strings.Builder
	b.WriteString(styleDim.Render(fmt.Sprintf("Review — %d of %d", m.reviewCursor+1, len(m.reviewQueue))) + "\n\n")

	o := m.outcomes[m.reviewQueue[m.reviewCursor]]

	label := styleWarning.Render("~")
	if len(o.Candidates) == 0 {
		label = styleError.Render("✗")
	}
	b.WriteString(label + " " + styleWarning.Render(fmt.Sprintf("%q", o.Plays.Track)) +
		styleDim.Render(" by "+o.Plays.Artist) + "\n")
	detail := fmt.Sprintf("  %d plays · last played %s", o.Plays.PlayCount, o.Plays.LastPlayed.Format("2006-01-02"))
	if o.Plays.Album != "" {
		detail += " · " + truncate(o.Plays.Album, 40)
	}
	b.WriteString(styleDim.Render(detail) + "\n\n")

	switch m.reviewSub {
	case reviewSubStateShow:
		candidates := m.reviewCandidates(o)
		for i, c := range candidates {
			var prefix string
			if i == 0 {
				prefix = styleSuccess.Render("1.")
			} else {
				prefix = styleDim.Render(fmt.Sprintf("%d.", i+1))
			}
			b.WriteString(
				prefix + " " + c.Artist + " – " + c.Title +
					" " + styleDim.Render(fmt.Sprintf("%.0f%%", c.Score*100)) + "\n",
			)
		}
		b.WriteString("\n")
		hint := fmt.Sprintf("Enter/1 accept  2–%d pick  / search  S skip  F finish review", len(candidates))
		b.WriteString(styleHint.Render(hint) + "\n")

	case reviewSubStateSearchInput:
		b.WriteString(styleDim.Render("Search:") + "\n")
		b.WriteString(m.searchInput.View() + "\n\n")
		if len(o.Candidates) > 0 {
			b.WriteString(styleHint.Render("Enter search  Esc back") + "\n")
		} else {
			b.WriteString(styleHint.Render("Enter search  Esc skip") + "\n")
		}

	case reviewSubStateSearchResults:
		b.WriteString(styleDim.Render(fmt.Sprintf("Results for %q:", m.searchInput.Value())) + "\n\n")
		if len(m.searchResults) == 0 {
			b.WriteString(styleDim.Render("  No results found.") + "\n\n")
		} else {
			for i, c := range m.searchResults {
				dur := fmt.Sprintf("%.0f:%02.0f", c.Duration/60, c.Duration-float64(int(c.Duration/60))*60)
				b.WriteString(
					styleDim.Render(fmt.Sprintf("%2d.", i+1)) + " " +
						c.Artist + " – " + c.Title +
						" " + styleDim.Render(dur) + "\n",
				)
			}
		}
		b.WriteString("\n")
		b.WriteString(styleHint.Render("1–9 pick  / new search  S skip  F finish review") + "\n")
	}

	return b.String()
}

func (m playsyncModel) viewConfirm() string {
	var b strings.Builder
	matched := m.mbidMatched + m.fuzzyMatched + m.manualMatched + m.overrideMatched
	b.WriteString(fmt.Sprintf("  Listens:        %d\n", m.listenCount))
	b.WriteString(fmt.Sprintf("  Unique tracks:  %d\n\n", len(m.tracks)))

	detail := fmt.Sprintf("  (%d by MusicBrainz ID, %d fuzzy", m.mbidMatched, m.fuzzyMatched)
	if m.manualMatched > 0 {
		detail += fmt.Sprintf(", %d reviewed", m.manualMatched)
	}
	if m.overrideMatched > 0 {
		detail += fmt.Sprintf(", %d overridden", m.overrideMatched)
	}
	detail += ")"
	b.WriteString(styleSuccess.Render(fmt.Sprintf("  Matched:        %d", matched)) +
		styleDim.Render(detail) + "\n")
	if m.skippedCount > 0 {
		b.WriteString(styleDim.Render(fmt.Sprintf("  Skipped:        %d  (blocked by overrides)", m.skippedCount)) + "\n")
	}
	if m.reviewCount > 0 {
		b.WriteString(styleWarning.Render(fmt.Sprintf("  Low confidence: %d", m.reviewCount)) +
			styleDim.Render("  (skipped — see report)") + "\n")
	}
	if m.unmatched > 0 {
		b.WriteString(styleWarning.Render(fmt.Sprintf("  Unmatched:      %d", m.unmatched)) + "\n")
	}
	if m.reportPath != "" {
		b.WriteString(styleDim.Render("  Report:         "+m.reportPath) + "\n")
	}
	b.WriteString("\n")

	if m.reviewOnly {
		b.WriteString(fmt.Sprintf("  Will sync %d plays for %d reviewed tracks for user %q\n",
			m.manualPlays, m.manualMatched, m.syncer.UserName()))
	} else {
		b.WriteString(fmt.Sprintf("  Will sync %d plays for user %q\n", m.matchedPlays, m.syncer.UserName()))
	}
	b.WriteString(styleDim.Render("  DB: "+m.dbPath) + "\n\n")
	b.WriteString("  play_count is raised to the synced value (never summed) and\n")
	b.WriteString("  play_date to the latest listen — existing higher values are kept.\n")
	b.WriteString("  Track plays roll up to album and artist play stats too.\n")
	b.WriteString("  A backup copy of the DB is created before anything is written.\n")
	b.WriteString(styleWarning.Render("  Stop Navidrome before applying.") + "\n\n")

	if len(m.overrideIssues) > 0 {
		b.WriteString(styleWarning.Render(fmt.Sprintf("  %d override(s) ignored (unresolved target):", len(m.overrideIssues))) + "\n")
		for _, p := range m.overrideIssues {
			who := p.Match.Artist + " – " + p.Match.Track
			if p.Match.MBID != "" {
				who = "mbid:" + p.Match.MBID
			}
			b.WriteString(styleDim.Render(fmt.Sprintf("    %s: %s", truncate(who, 40), p.Reason)) + "\n")
		}
		b.WriteString("\n")
	}

	reviewable := len(m.buildReviewQueue())
	switch {
	case m.applyable() == 0 && m.reviewOnly:
		b.WriteString(styleWarning.Render("  Nothing to sync — no tracks were resolved in review.") + "\n\n")
		if reviewable > 0 {
			b.WriteString(styleHint.Render(fmt.Sprintf("R review %d unmatched · Q to quit", reviewable)) + "\n")
		} else {
			b.WriteString(styleHint.Render("Q to quit") + "\n")
		}
	case m.applyable() == 0:
		b.WriteString(styleWarning.Render("  Nothing to sync — no tracks matched.") + "\n\n")
		if reviewable > 0 {
			b.WriteString(styleHint.Render(fmt.Sprintf("R review %d unmatched · Q to quit", reviewable)) + "\n")
		} else {
			b.WriteString(styleHint.Render("Q to quit") + "\n")
		}
	case reviewable > 0:
		b.WriteString(styleHint.Render(fmt.Sprintf(
			"Enter to apply · R review %d unmatched · Q to quit without writing", reviewable)) + "\n")
	default:
		b.WriteString(styleHint.Render("Enter to apply · Q to quit without writing") + "\n")
	}

	return b.String()
}
