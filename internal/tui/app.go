package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/config"
	"github.com/lukethacoder/listenbrainz-to-navidrome-plays-sync/internal/listenbrainz"
)

// Flags controls which stage the app runs directly (skipping the menu).
type Flags struct {
	ListenBrainzOnly      bool
	SyncListensOnly       bool
	SyncReviewListensOnly bool // review-only play sync: resolve unmatched tracks, apply just the picks
	MinListens            int  // skip unmatched tracks with fewer listens than this during review
}

type appScreen int

const (
	screenMenu         appScreen = iota // main menu — shown when no flags are passed
	screenListenBrainz                  // ListenBrainz data fetch
	screenPlaySync                      // ListenBrainz → Navidrome play sync
)

type appModel struct {
	cfg    *config.Config
	flags  Flags
	screen appScreen
	width  int
	height int

	// sub-models
	menu  menuModel
	lb    lbModel
	psync playsyncModel

	err string
}

// Run initialises and starts the Bubbletea program.
func Run(cfg *config.Config, flags Flags) error {
	m := appModel{
		cfg:   cfg,
		flags: flags,
	}

	switch {
	case flags.ListenBrainzOnly:
		m.screen = screenListenBrainz
		if err := m.initListenBrainz(); err != nil {
			return err
		}
	case flags.SyncListensOnly, flags.SyncReviewListensOnly:
		m.screen = screenPlaySync
		if err := m.initPlaySync(); err != nil {
			return err
		}
	default:
		// No flags — show the main menu.
		m.screen = screenMenu
		m.menu = newMenuModel()
	}

	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func (m appModel) Init() tea.Cmd {
	switch m.screen {
	case screenMenu:
		return m.menu.Init()
	case screenListenBrainz:
		return m.lb.Init()
	case screenPlaySync:
		return m.psync.Init()
	}
	return nil
}

func (m appModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case menuSelectedMsg:
		return m.handleMenuSelection(msg.option)

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "q":
			if m.screen == screenMenu {
				return m, tea.Quit
			}
			if m.screen == screenListenBrainz &&
				(m.lb.state == lbStateDone || m.lb.state == lbStateError) {
				return m, tea.Quit
			}
			if m.screen == screenPlaySync &&
				(m.psync.state == playsyncStateDone || m.psync.state == playsyncStateError || m.psync.state == playsyncStateConfirm) {
				return m, tea.Quit
			}
		}
	}

	return m.delegateUpdate(msg)
}

func (m appModel) handleMenuSelection(option menuOption) (appModel, tea.Cmd) {
	switch option {
	case menuListenBrainz:
		if err := m.cfg.ValidateListenBrainz(); err != nil {
			m.menu.err = err.Error()
			return m, nil
		}
		if err := m.initListenBrainz(); err != nil {
			m.menu.err = err.Error()
			return m, nil
		}
		m.screen = screenListenBrainz
		return m, m.lb.Init()

	case menuSyncListens:
		if err := m.cfg.ValidateSyncListens(); err != nil {
			m.menu.err = err.Error()
			return m, nil
		}
		if err := m.initPlaySync(); err != nil {
			m.menu.err = err.Error()
			return m, nil
		}
		m.screen = screenPlaySync
		return m, m.psync.Init()
	}
	return m, nil
}

func (m appModel) delegateUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m.screen {
	case screenMenu:
		updated, cmd := m.menu.Update(msg)
		m.menu = updated
		return m, cmd

	case screenListenBrainz:
		updated, cmd := m.lb.Update(msg)
		m.lb = updated
		return m, cmd

	case screenPlaySync:
		updated, cmd := m.psync.Update(msg)
		m.psync = updated
		return m, cmd
	}

	return m, nil
}

func (m appModel) View() string {
	if m.err != "" {
		return styleError.Render("Fatal error: "+m.err) + "\n" +
			styleHint.Render("Press Ctrl+C to quit") + "\n"
	}

	var content string
	switch m.screen {
	case screenMenu:
		content = m.menu.View()
	case screenListenBrainz:
		content = m.lb.View()
	case screenPlaySync:
		content = m.psync.View()
	}

	// Pad to terminal height so the alt screen stays stable.
	lines := strings.Count(content, "\n")
	if m.height > lines+2 {
		content += strings.Repeat("\n", m.height-lines-2)
	}

	return content
}

// initListenBrainz sets up the ListenBrainz client, store, and TUI model.
func (m *appModel) initListenBrainz() error {
	store, err := listenbrainz.NewStore(m.cfg.ListenBrainzOutputDir)
	if err != nil {
		return fmt.Errorf("creating ListenBrainz store: %w", err)
	}
	client := listenbrainz.NewClient(m.cfg.ListenBrainzUsername, m.cfg.ListenBrainzToken)
	m.lb = newLBModel(client, store)
	return nil
}

// initPlaySync sets up the ListenBrainz → Navidrome play sync model.
// Loading listens and opening the DB happens asynchronously in the model.
func (m *appModel) initPlaySync() error {
	m.psync = newPlaysyncModel(m.cfg.ListenBrainzOutputDir, m.cfg.NavidromeDB, m.cfg.NavidromeUsername,
		m.cfg.MatchOverridesPath, m.flags.SyncReviewListensOnly, m.flags.MinListens)
	return nil
}
