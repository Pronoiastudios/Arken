package tui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const popupHeaderRuleWidth = 26

// Header, filter and gaps (5), two scroll indicators, footer and gap (2),
// and the top and bottom edges of the frame.
const filteredPickerFixedRows = 11

// Keep the dialog distinct even when it fills a split terminal. Give up
// padding or individual edges before displacing content or controls.
func placePopup(width, height int, content string) string {
	w, h := lipgloss.Size(content)
	frame := popupFrame
	if w+frame.GetHorizontalFrameSize() > width {
		frame = frame.Padding(0)
	}
	if w+frame.GetHorizontalBorderSize() > width {
		frame = frame.BorderLeft(false).BorderRight(false)
	}
	if h+frame.GetVerticalBorderSize() > height {
		frame = frame.BorderTop(false).BorderBottom(false)
	}
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, frame.Render(content))
}

// Resize a copy so opening a narrow split never changes the search or
// cursor. SetWidth alone leaves the text input's old scroll offsets intact.
func pickerFilterView(f textinput.Model, width int) string {
	if width > 0 && f.Width()+2 > width { // ":" and the cursor
		pos := f.Position()
		f.SetWidth(max(1, width-2))
		f.CursorEnd()
		f.SetCursor(pos)
	}
	return f.View()
}

func pickerStatus(width int, status string) string {
	if width > 0 && lipgloss.Width(status) > width {
		status = "type search · ↑↓ choose · enter · esc back"
		if lipgloss.Width(status) > width {
			return "type · ↑↓ · enter · esc back"
		}
	}
	return status
}

func pickerRowLimit(height, chrome, limit int) int {
	if height <= 0 {
		return limit
	}
	return min(limit, max(1, height-chrome))
}

// Keep the cursor or final path component visible when a single row is full.
func visibleTail(value string, width int) string {
	if width <= 0 {
		return ""
	}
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
