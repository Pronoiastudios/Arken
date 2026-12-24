package tui

import (
	_ "embed"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const arkenCompactLogo = `   █████╗ ██████╗ ██╗  ██╗███████╗███╗   ██╗
  ██╔══██╗██╔══██╗██║ ██╔╝██╔════╝████╗  ██║
  ███████║██████╔╝█████╔╝ █████╗  ██╔██╗ ██║
  ██╔══██║██╔══██╗██╔═██╗ ██╔══╝  ██║╚██╗██║
  ██║  ██║██║  ██║██║  ██╗███████╗██║ ╚████║
  ╚═╝  ╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚══════╝╚═╝  ╚═══╝`

//go:embed assets/arken-ascii-brutalist.txt
var arkenBrutalistLogo string

const entryChromeHeight = 5 // blank rows, options, hint, and help below the logo

func entryLogo(width, height int) string {
	full := strings.TrimSuffix(arkenBrutalistLogo, "\n")
	if width >= lipgloss.Width(full) && height >= lipgloss.Height(full)+entryChromeHeight {
		return full
	}
	return arkenCompactLogo
}

type entryOption struct {
	label string
	key   string
	hint  string
}

var entryOptions = []entryOption{
	{"new", "n", "start a new session"},
	{"resume", "r", "continue a session"},
	{"quit", "q", "exit the app"},
}

var (
	entryLogoStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Bold(true)
	entryInactiveStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#8b93b8"))
)

func entryHintWidth() int {
	width := 0
	for _, option := range entryOptions {
		width = max(width, lipgloss.Width(option.hint))
	}
	return width
}

func entryHint(cursor int) string {
	return notice.Width(entryHintWidth()).Align(lipgloss.Center).Render(entryOptions[cursor].hint)
}

type entryModel struct {
	width  int
	height int
	cursor int
}

func newEntry() entryModel { return entryModel{} }

func (m entryModel) Update(msg tea.Msg) (entryModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		switch msg.String() {
		case "left":
			m.cursor = (m.cursor + len(entryOptions) - 1) % len(entryOptions)
		case "right":
			m.cursor = (m.cursor + 1) % len(entryOptions)
		case "n":
			m.cursor = 0
		case "r":
			m.cursor = 1
		case "q":
			return m, tea.Quit
		case "enter":
			switch m.cursor {
			case 0:
				return m, nav(screenNewflow)
			case 1:
				return m, nav(screenResume)
			case 2:
				return m, tea.Quit
			}
		case "ctrl+q":
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m entryModel) View() string {
	line := "  "
	for i, o := range entryOptions {
		if i > 0 {
			line += "     "
		}
		label := entryInactiveStyle.Render(o.label)
		if i == m.cursor {
			label = accent.Render(o.label)
		}
		line += label + " " + renderHint("("+o.key+")", o.key)
	}

	hint := entryHint(m.cursor)
	help := renderHint("← → choose · enter confirm", "←", "→", "enter")

	content := lipgloss.JoinVertical(lipgloss.Center, entryLogoStyle.Render(entryLogo(m.width, m.height)), "", line, "", hint, help)
	return content
}
