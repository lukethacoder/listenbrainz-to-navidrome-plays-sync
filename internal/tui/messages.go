package tui

import (
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/match"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/playsync"
)

// --- Menu ---

// menuSelectedMsg is sent when the user picks an option from the main menu.
type menuSelectedMsg struct{ option menuOption }

// --- ListenBrainz fetch ---

// lbStartedMsg is sent once the fetch goroutine is running.
type lbStartedMsg struct{ ch <-chan listenbrainz.FetchProgress }

// lbProgressMsg carries one progress event from the fetch goroutine.
type lbProgressMsg struct {
	progress listenbrainz.FetchProgress
	ch       <-chan listenbrainz.FetchProgress
}

// --- ListenBrainz → Navidrome play sync ---

// syncLoadedMsg is sent once cached listens are aggregated and the DB is open.
type syncLoadedMsg struct {
	syncer         *playsync.Syncer
	tracks         []playsync.TrackPlays
	cache          *playsync.MatchCache
	listenCount    int
	overrideCount  int
	overrideIssues []playsync.OverrideProblem
	err            error
}

type syncMatchStartedMsg struct {
	progressCh <-chan playsync.MatchProgress
	resultCh   <-chan syncMatchDoneMsg
}

type syncMatchProgressMsg struct {
	progress   playsync.MatchProgress
	progressCh <-chan playsync.MatchProgress
	resultCh   <-chan syncMatchDoneMsg
}

type syncMatchDoneMsg struct {
	outcomes   []playsync.Outcome
	reportPath string
	err        error
}

// searchResultsMsg is the response from a manual DB search in the review screen.
type searchResultsMsg struct {
	candidates []match.Candidate
	err        error
}

type syncApplyStartedMsg struct {
	progressCh <-chan playsync.ApplyProgress
	resultCh   <-chan syncApplyDoneMsg
}

type syncApplyProgressMsg struct {
	progress   playsync.ApplyProgress
	progressCh <-chan playsync.ApplyProgress
	resultCh   <-chan syncApplyDoneMsg
}

type syncApplyDoneMsg struct {
	result *playsync.ApplyResult
	err    error
}

// syncReportMsg carries the rewritten unmatched-report path after a review pass.
type syncReportMsg struct{ path string }
