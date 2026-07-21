package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
)

type lbState int

const (
	lbStateFetching lbState = iota
	lbStateDone
	lbStateError
)

type lbModel struct {
	client  *listenbrainz.Client
	store   *listenbrainz.Store
	spinner spinner.Model

	state lbState

	// live progress
	currentMonth string
	currentPage  int

	// completed months
	monthOrder  []string
	monthCounts map[string]int // month → listen count
	skipped     int            // months already cached

	totalListens int
	fetchErr     error
}

func newLBModel(client *listenbrainz.Client, store *listenbrainz.Store) lbModel {
	s := spinner.New()
	s.Spinner = spinner.Dot
	return lbModel{
		client:      client,
		store:       store,
		spinner:     s,
		monthCounts: make(map[string]int),
	}
}

func (m lbModel) Init() tea.Cmd {
	return tea.Batch(m.spinner.Tick, m.startFetch())
}

func (m lbModel) startFetch() tea.Cmd {
	return func() tea.Msg {
		progressCh := make(chan listenbrainz.FetchProgress, 64)
		go func() {
			err := listenbrainz.Fetch(context.Background(), m.client, m.store, progressCh)
			if err != nil {
				progressCh <- listenbrainz.FetchProgress{Err: err}
			} else {
				progressCh <- listenbrainz.FetchProgress{AllDone: true}
			}
			close(progressCh)
		}()
		return lbStartedMsg{ch: progressCh}
	}
}

func (m lbModel) Update(msg tea.Msg) (lbModel, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case lbStartedMsg:
		return m, waitForLBEvent(msg.ch)

	case lbProgressMsg:
		p := msg.progress

		if p.Err != nil {
			m.state = lbStateError
			m.fetchErr = p.Err
			return m, nil
		}
		if p.AllDone {
			m.state = lbStateDone
			return m, nil
		}
		if p.Skipped {
			m.skipped++
			return m, waitForLBEvent(msg.ch)
		}

		m.currentMonth = p.Month
		m.currentPage = p.Page

		if p.MonthDone {
			if _, seen := m.monthCounts[p.Month]; !seen {
				m.monthOrder = append(m.monthOrder, p.Month)
			}
			m.monthCounts[p.Month] = p.Listens
			m.totalListens += p.Listens
		}
		return m, waitForLBEvent(msg.ch)
	}
	return m, nil
}

func waitForLBEvent(ch <-chan listenbrainz.FetchProgress) tea.Cmd {
	return func() tea.Msg {
		p, ok := <-ch
		if !ok {
			return lbProgressMsg{progress: listenbrainz.FetchProgress{AllDone: true}}
		}
		return lbProgressMsg{progress: p, ch: ch}
	}
}

func (m lbModel) View() string {
	var b strings.Builder
	b.WriteString(styleTitle.Render("ListenBrainz – Fetch Listening Data") + "\n\n")

	switch m.state {
	case lbStateFetching:
		b.WriteString(m.spinner.View() + " Fetching listens...\n\n")
		if m.currentMonth != "" {
			b.WriteString(fmt.Sprintf("  Month:   %s\n", m.currentMonth))
			if m.currentPage > 1 {
				b.WriteString(fmt.Sprintf("  Page:    %d\n", m.currentPage))
			}
		}
		parts := []string{}
		if len(m.monthOrder) > 0 {
			parts = append(parts, fmt.Sprintf("%d months fetched", len(m.monthOrder)))
		}
		if m.skipped > 0 {
			parts = append(parts, fmt.Sprintf("%d skipped (cached)", m.skipped))
		}
		if m.totalListens > 0 {
			parts = append(parts, fmt.Sprintf("%d listens", m.totalListens))
		}
		if len(parts) > 0 {
			b.WriteString("\n  " + styleDim.Render(strings.Join(parts, " · ")) + "\n")
		}

	case lbStateDone:
		b.WriteString(styleSuccess.Render("Done!") + "\n\n")

		// Months arrive newest-first; show the 10 most recent.
		shown := m.monthOrder
		if len(shown) > 10 {
			shown = shown[:10]
		}
		for _, month := range shown {
			b.WriteString(fmt.Sprintf("  %s  %s\n",
				month,
				styleDim.Render(fmt.Sprintf("%d listens", m.monthCounts[month])),
			))
		}
		if len(m.monthOrder) > 10 {
			b.WriteString(styleDim.Render(fmt.Sprintf("  … and %d earlier months\n", len(m.monthOrder)-10)))
		}

		b.WriteString("\n")
		b.WriteString(styleSuccess.Render(fmt.Sprintf(
			"Total: %d listens across %d months", m.totalListens, len(m.monthOrder),
		)) + "\n")
		if m.skipped > 0 {
			b.WriteString(styleDim.Render(fmt.Sprintf("(%d months already cached and skipped)", m.skipped)) + "\n")
		}
		b.WriteString("\n" + styleHint.Render("Q to quit") + "\n")

	case lbStateError:
		b.WriteString(styleError.Render(fmt.Sprintf("Error: %v", m.fetchErr)) + "\n")
		b.WriteString("\n" + styleHint.Render("Q to quit") + "\n")
	}

	return b.String()
}
