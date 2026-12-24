package tui

import (
	"strings"
	"testing"
)

// A fresh selection clears a transient confirmation outright (option B):
// the durable record (e.g. footer yolo asterisk) survives, the hint row
// never stacks.
func TestSelectionClearsTransientNotice(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.setTransient("(yolo on)")
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2+5, y)
	if !m.main.selActive {
		t.Fatal("setup drag did not select")
	}
	if m.main.notice != "" {
		t.Fatalf("transient survived selection: %q", m.main.notice)
	}
	hint := stripANSI(m.main.selectionHint())
	if !strings.Contains(hint, "ctrl+c copy") {
		t.Fatalf("hint = %q, want copy keys", hint)
	}
	if strings.Contains(hint, "yolo") {
		t.Fatalf("yolo leaked into the selection hint: %q", hint)
	}
	if strings.Contains(stripANSI(m.main.selectionHint()), "selection") {
		t.Fatalf("selection hint kept the redundant word: %q", m.main.selectionHint())
	}
}

func TestSelectionKeepsBottomRowVisible(t *testing.T) {
	for _, warning := range []string{"", strings.Repeat("warning ", 9)} {
		m, _, _ := routedMain(t)
		m.main.resize(55, 18)
		m.main.items = []item{{kind: kindAsst, text: strings.Repeat("older\n\n", 16) + "last answer"}}
		m.main.setNotice(warning)
		m.main.renders()
		m.main.vp.GotoBottom()
		y := viewportMarginY + m.main.vp.Height() - 1
		m = dragSelection(t, m, 2, y, 6, y)
		view := stripANSI(m.main.View())
		if !strings.Contains(strings.Split(view, "\n")[y], "last answer") ||
			!strings.Contains(view, "ctrl+c copy") || (warning != "" && !strings.Contains(view, "warning")) {
			t.Fatalf("lost selected row, keys or warning:\n%s", view)
		}
	}
}

// Clicking the transcript starts another interaction and dismisses feedback.
func TestPlainClickClearsTransient(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.setTransient("(yolo on)")
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2, y)
	if m.main.selActive {
		t.Fatal("plain click activated a selection")
	}
	if m.main.notice != "" {
		t.Fatalf("plain click retained a transient: %q", m.main.notice)
	}
}
