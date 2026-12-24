package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const popupHeaderRuleWidth = 26

func pickerRowLimit(height, chrome, limit int) int {
	if height <= 0 {
		return limit
	}
	return min(limit, max(1, height-chrome))
}

// Keep the cursor or final path component visible when a single row is full.
func visibleTail(value string, width int) string {
	if lipgloss.Width(value) <= width {
		return value
	}
	prefix := "…"
	if width <= 1 {
		prefix = ""
	}
	cut := lipgloss.Width(value) - width + lipgloss.Width(prefix)
	tail := ansi.TruncateLeft(value, cut, prefix)
	// TruncateLeft retains a wide grapheme intersecting the cut. Move past
	// that whole grapheme rather than letting it overflow the input row.
	for lipgloss.Width(tail) > width {
		cut++
		tail = ansi.TruncateLeft(value, cut, prefix)
	}
	return tail
}

func popupHeader(title string) string {
	return lipgloss.JoinVertical(
		lipgloss.Left,
		identityPink.Render(title),
		dim.Render(strings.Repeat("─", popupHeaderRuleWidth)),
	)
}

func lipglossJoinVertical(parts ...string) string {
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

func lipglossJoinHorizontal(parts ...string) string {
	return lipgloss.JoinHorizontal(lipgloss.Center, parts...)
}
