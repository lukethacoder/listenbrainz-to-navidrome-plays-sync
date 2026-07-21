package tui

import "github.com/charmbracelet/lipgloss"

var (
	colorPrimary  = lipgloss.Color("#EB743B") // ListenBrainz orange
	colorMuted    = lipgloss.Color("#6B7280")
	colorError    = lipgloss.Color("#EF4444")
	colorWarning  = lipgloss.Color("#F59E0B")
	colorSelected = lipgloss.Color("#EB743B")
	colorSubtle   = lipgloss.Color("#9CA3AF")

	styleTitle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorPrimary).
			MarginBottom(1)

	styleSelected = lipgloss.NewStyle().
			Foreground(colorSelected).
			Bold(true)

	styleDim = lipgloss.NewStyle().
			Foreground(colorMuted)

	styleError = lipgloss.NewStyle().
			Foreground(colorError)

	styleSuccess = lipgloss.NewStyle().
			Foreground(colorPrimary)

	styleWarning = lipgloss.NewStyle().
			Foreground(colorWarning)

	styleHint = lipgloss.NewStyle().
			Foreground(colorSubtle).
			Italic(true)
)

// reviewSubState tracks which part of the interactive review UI is active for
// the current unmatched track.
type reviewSubState int

const (
	reviewSubStateShow          reviewSubState = iota // showing best match + alternatives
	reviewSubStateSearchInput                         // user is typing a search query
	reviewSubStateSearchResults                       // showing manual search results
)

// truncate shortens s to at most max runes, appending an ellipsis when cut.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}
