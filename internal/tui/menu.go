package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type menuOption int

const (
	menuListenBrainz menuOption = iota // ListenBrainz – Fetch Listening Data
	menuSyncListens                    // Navidrome – Sync ListenBrainz Plays
)

var menuItems = []struct{ label, hint string }{
	{"ListenBrainz", "Fetch Listening Data"},
	{"Navidrome", "Sync ListenBrainz Plays → navidrome.db"},
}

type menuModel struct {
	cursor int
	err    string
}

func newMenuModel() menuModel { return menuModel{} }

func (m menuModel) Init() tea.Cmd { return nil }

func (m menuModel) Update(msg tea.Msg) (menuModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(menuItems)-1 {
				m.cursor++
			}
		case "enter":
			return m, func() tea.Msg { return menuSelectedMsg{option: menuOption(m.cursor)} }
		case "1", "2":
			n := int(msg.String()[0] - '1')
			if n >= 0 && n < len(menuItems) {
				opt := menuOption(n)
				return m, func() tea.Msg { return menuSelectedMsg{option: opt} }
			}
		}
	}
	return m, nil
}

func (m menuModel) View() string {
	var b strings.Builder
	b.WriteString(styleTitle.Render("lb2nd — ListenBrainz → Navidrome plays sync") + "\n\n")

	for i, item := range menuItems {
		cursor := "  "
		line := fmt.Sprintf("%d. %s – %s", i+1, item.label, item.hint)
		if i == m.cursor {
			cursor = styleSelected.Render("> ")
			b.WriteString(cursor + styleSelected.Render(line) + "\n")
		} else {
			b.WriteString(cursor + line + "\n")
		}
	}

	b.WriteString("\n")
	if m.err != "" {
		b.WriteString(styleError.Render(m.err) + "\n\n")
	}
	b.WriteString(styleHint.Render("↑/↓ or 1–2 select · Enter confirm · Q quit") + "\n")
	return b.String()
}
