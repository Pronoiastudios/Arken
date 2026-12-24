package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// The footer must sit on the last terminal row: the viewport gets exactly
// what is left after the top margin, chrome, input block, and footer, and the
// bubbles viewport pads short content to its height. Any accounting drift
// shows up as blank padding below the footer (outer Place top-aligns).
func assertFooterPinned(t *testing.T, m *Model) {
	t.Helper()
	m.main.renders()
	m.main.syncGeometry()
	view := m.main.View()
	rows := strings.Split(view, "\n")
	if len(rows) != m.main.height {
		t.Fatalf("frame rows = %d, want terminal height %d", len(rows), m.main.height)
	}
	last := strings.TrimSpace(stripANSI(rows[len(rows)-1]))
	if last == "" {
		t.Fatalf("last row is blank; footer is not pinned to the bottom:\n%s", stripANSI(view))
	}
	if !strings.Contains(last, "$") {
		t.Fatalf("last row %q does not look like the footer (no spend)", last)
	}
}

func TestFooterPinnedWithLongTranscript(t *testing.T) {
	m, _, _ := routedMain(t)
	var items []item
	for i := 0; i < 40; i++ {
		items = append(items, item{kind: kindUser, text: "scroll filler"})
	}
	m.main.items = items
	m.main.follow = true
	assertFooterPinned(t, &m)
}

func TestFooterPinnedWithShortTranscript(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "short answer"}}
	m.main.follow = true
	assertFooterPinned(t, &m)
}

func TestFooterPinnedWithNoticeAndMultilineInput(t *testing.T) {
	m, _, _ := routedMain(t)
	updated, _ := m.Update(tea.PasteMsg{Content: "first\nsecond"})
	m = updated.(Model)
	m.main.notice = "a notice that must not lift the footer off the bottom"
	assertFooterPinned(t, &m)
	// Viewport must have yielded exactly the notice + grown editor rows.
	want := m.main.height - viewportMarginY - 3 - m.main.inputHeight() - m.main.chromeExtra()
	if m.main.vp.Height() != want {
		t.Fatalf("viewport height = %d, want %d", m.main.vp.Height(), want)
	}
}
