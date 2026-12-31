package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// bgCells parses one terminal row into per-cell background colors ("r,g,b"
// or "") by tracking SGR background sequences across the row.
func bgCells(row string) []string {
	var cells []string
	bg := ""
	for len(row) > 0 {
		if strings.HasPrefix(row, "\x1b[") {
			end := strings.IndexByte(row, 'm')
			if end < 0 {
				break
			}
			seq := row[2:end]
			if seq == "" || seq == "0" {
				bg = ""
			} else {
				parts := strings.Split(seq, ";")
				for j := 0; j < len(parts); j++ {
					switch parts[j] {
					case "48":
						if j+2 < len(parts) && parts[j+1] == "2" && j+4 < len(parts) {
							bg = parts[j+2] + "," + parts[j+3] + "," + parts[j+4]
							j += 4
						}
					case "49":
						bg = ""
					}
				}
			}
			row = row[end+1:]
			continue
		}
		cluster, w := ansi.FirstGraphemeCluster(row, ansi.GraphemeWidth)
		row = row[len(cluster):]
		for i := 0; i < w; i++ {
			cells = append(cells, bg)
		}
	}
	return cells
}

func selPress(x, y int) tea.MouseClickMsg {
	return tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}
}

func selMove(x, y int) tea.MouseMotionMsg {
	return tea.MouseMotionMsg{X: x, Y: y}
}

func selRelease(x, y int) tea.MouseReleaseMsg {
	return tea.MouseReleaseMsg{X: x, Y: y}
}

// contentLineOf returns the renderBody line index holding needle.
func contentLineOf(t *testing.T, m Model, needle string) int {
	t.Helper()
	for i, line := range strings.Split(stripANSI(m.main.renderBody()), "\n") {
		if strings.Contains(line, needle) {
			return i
		}
	}
	t.Fatalf("line holding %q not found", needle)
	return -1
}

func dragSelection(t *testing.T, m Model, x0, y0, x1, y1 int) Model {
	t.Helper()
	updated, _ := m.Update(selPress(x0, y0))
	m = updated.(Model)
	updated, _ = m.Update(selMove(x1, y1))
	m = updated.(Model)
	updated, _ = m.Update(selRelease(x1, y1))
	return updated.(Model)
}

func TestSliceCellsHandlesEdgesAndWideRunes(t *testing.T) {
	if got := sliceCells("alpha beta", 0, 5); got != "alpha" {
		t.Fatalf("ascii range = %q", got)
	}
	if got := sliceCells("alpha beta", 6, 10); got != "beta" {
		t.Fatalf("second word = %q", got)
	}
	if got := sliceCells("ab", 0, 99); got != "ab" {
		t.Fatalf("overlong range = %q", got)
	}
	if got := sliceCells("xあy", 1, 2); got != "あ" {
		t.Fatalf("partial wide rune = %q, want whole rune", got)
	}
	if got := sliceCells("xあy", 0, 1); got != "x" {
		t.Fatalf("pre-wide range = %q", got)
	}
}

func TestDragSelectsAndCtrlCCopies(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1 // top margin
	m = dragSelection(t, m, 2, y, 2+5, y)
	if !m.main.selActive {
		t.Fatal("drag did not activate a selection")
	}
	var captured string
	previous := clipboardWrite
	clipboardWrite = func(text string) error {
		captured = text
		return nil
	}
	defer func() { clipboardWrite = previous }()

	updated, cmd := m.Update(keyPress('c', tea.ModCtrl))
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("copy did not schedule clipboard work")
	}
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if captured != "alpha" {
		t.Fatalf("clipboard = %q, want %q", captured, "alpha")
	}
	if !strings.Contains(m.main.notice, "copied") {
		t.Fatalf("copy notice = %q", m.main.notice)
	}
	if m.main.selActive {
		t.Fatal("copy left the selection active")
	}
}

func TestCtrlCStaysInertWithoutSelection(t *testing.T) {
	m, _, _ := routedMain(t)
	writes := 0
	previous := clipboardWrite
	clipboardWrite = func(string) error { writes++; return nil }
	defer func() { clipboardWrite = previous }()

	updated, cmd := m.Update(keyPress('c', tea.ModCtrl))
	m = updated.(Model)
	if writes != 0 || cmd != nil || m.main.notice != "" {
		t.Fatal("ctrl+c without a selection did something")
	}
}

func TestPressReleaseOnProseSelectsNothing(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	m.main.items = []item{
		{kind: kindReason, text: "thought here", open: true},
		{kind: kindAsst, text: "answer"},
	}
	m.main.renders()
	line := contentLineOf(t, m, "thought here")
	y := line + 1
	m = dragSelection(t, m, 2+6, y, 2+6, y)
	if !m.main.items[0].open {
		t.Fatal("prose click folded the thinking block")
	}
	if m.main.selActive {
		t.Fatal("click without drag activated a selection")
	}
}

func TestPressReleaseOnArrowStillFolds(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.streaming = true
	m.main.follow = true
	m.main.showReason = true
	m.main.items = []item{
		{kind: kindReason, text: "thought here", open: true},
		{kind: kindAsst, text: "answer"},
	}
	m.main.renders()
	line := contentLineOf(t, m, "thought here")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2, y)
	if m.main.items[0].open {
		t.Fatal("press-release on the arrow did not fold")
	}
	if m.main.selActive {
		t.Fatal("arrow click left a selection active")
	}
	if !m.main.follow {
		t.Fatal("folding at the live edge paused follow")
	}
}

func TestJitterOnArrowStillFolds(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	m.main.items = []item{{kind: kindReason, text: "thought here", open: true}}
	m.main.renders()
	line := contentLineOf(t, m, "thought here")
	y := line + 1
	// One-cell jitter around the arrow is not a drag: release still folds.
	updated, _ := m.Update(selPress(2, y))
	m = updated.(Model)
	updated, _ = m.Update(selMove(3, y))
	m = updated.(Model)
	updated, _ = m.Update(selRelease(3, y))
	m = updated.(Model)
	if m.main.items[0].open {
		t.Fatal("jitter on the arrow blocked the fold")
	}
	if m.main.selActive {
		t.Fatal("jitter on the arrow left a selection active")
	}
}

func TestTwoCellDragFromArrowCancelsFold(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	m.main.items = []item{{kind: kindReason, text: "thought here", open: true}}
	m.main.renders()
	line := contentLineOf(t, m, "thought here")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2+2, y)
	if !m.main.items[0].open {
		t.Fatal("two-cell drag from the arrow folded the block")
	}
	if !m.main.selActive {
		t.Fatal("two-cell drag from the arrow did not select")
	}
}

func TestDragFromArrowCancelsFold(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	m.main.items = []item{{kind: kindReason, text: "thought here", open: true}}
	m.main.renders()
	line := contentLineOf(t, m, "thought here")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2+9, y)
	if !m.main.items[0].open {
		t.Fatal("drag starting on the arrow folded the block")
	}
	if !m.main.selActive {
		t.Fatal("drag from the arrow did not select")
	}
}

func TestEscapeClearsSelection(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2+5, y)
	if !m.main.selActive {
		t.Fatal("setup drag did not select")
	}
	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.main.selActive {
		t.Fatal("esc left the selection active")
	}
}

func TestSelectionFreezesFollowUntilNextChunk(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.follow = true
	if !m.main.vp.AtBottom() {
		m.main.vp.GotoBottom()
	}
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	updated, _ := m.Update(selPress(2, y))
	m = updated.(Model)
	if m.main.follow {
		t.Fatal("press did not pause follow")
	}
	updated, _ = m.Update(eventMsg{ev: agent.Event{Kind: agent.EventChunk, Text: "more"}})
	m = updated.(Model)
	if m.main.follow {
		t.Fatal("chunk yanked a selecting view back to the live edge")
	}
}

func TestPlainClickRestoresFollowAtLiveEdge(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.follow = true
	if !m.main.vp.AtBottom() {
		m.main.vp.GotoBottom()
	}
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	updated, _ := m.Update(selPress(2, y))
	m = updated.(Model)
	if m.main.follow {
		t.Fatal("press did not provisionally pause follow")
	}
	updated, _ = m.Update(selRelease(2, y))
	m = updated.(Model)
	if m.main.selActive || m.main.held != nil {
		t.Fatal("plain click left a selection behind")
	}
	if !m.main.follow {
		t.Fatal("plain click did not restore follow at the live edge")
	}
}

func TestDragKeepsFollowPaused(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.follow = true
	if !m.main.vp.AtBottom() {
		m.main.vp.GotoBottom()
	}
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2+5, y)
	if !m.main.selActive {
		t.Fatal("setup drag did not select")
	}
	if m.main.follow {
		t.Fatal("drag restored follow even though a selection is held")
	}
}

func TestEscapeAbortsArmedPress(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.follow = true
	if !m.main.vp.AtBottom() {
		m.main.vp.GotoBottom()
	}
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	updated, _ := m.Update(selPress(2, y))
	m = updated.(Model)
	if !m.main.selArmed {
		t.Fatal("press did not arm a selection")
	}
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.main.selArmed || m.main.selActive || m.main.held != nil {
		t.Fatal("esc left an armed press behind")
	}
	if !m.main.follow {
		t.Fatal("esc did not restore follow after aborting the press")
	}
}

func TestReleaseOutsideWithoutDragCancels(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.follow = true
	if !m.main.vp.AtBottom() {
		m.main.vp.GotoBottom()
	}
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	updated, _ := m.Update(selPress(2, y))
	m = updated.(Model)
	updated, _ = m.Update(selRelease(0, 0))
	m = updated.(Model)
	if m.main.selActive || m.main.held != nil {
		t.Fatal("slipped click pinned a selection")
	}
	if !m.main.follow {
		t.Fatal("slipped click did not restore follow")
	}
}

func TestDragOutsideExtendsToEdge(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	m.main.follow = true
	if !m.main.vp.AtBottom() {
		m.main.vp.GotoBottom()
	}
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	m = dragSelection(t, m, 2+3, y, 0, 0)
	if !m.main.selActive {
		t.Fatal("drag off the viewport edge did not select")
	}
	if m.main.follow {
		t.Fatal("off-edge drag restored follow while holding a selection")
	}
}

func TestSearchEndReengagesFollow(t *testing.T) {
	m := scrollableMain(t)
	m.main, _ = typeCommand(m.main, ":search filler")
	if !m.main.searchMode {
		t.Fatal("search did not open")
	}
	if m.main.follow {
		t.Fatal("opening search left follow engaged")
	}
	updated, _ := m.Update(keyPress(tea.KeyEnd, 0))
	m = updated.(Model)
	if !m.main.vp.AtBottom() || !m.main.follow {
		t.Fatalf("search end = bottom %v follow %v", m.main.vp.AtBottom(), m.main.follow)
	}
	if !m.main.searchMode {
		t.Fatal("search end closed the search")
	}
}

func TestSelectionOverSearchHighlightsOverlap(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.resize(100, 30)
	m.main.items = []item{{kind: kindAsst, text: "alpha TARGET beta"}}
	m.main.renders()
	m.main, _ = typeCommand(m.main, ":search TARGET")
	if m.main.searchCount != 1 {
		t.Fatalf("search count = %d, want 1", m.main.searchCount)
	}
	line := -1
	for i, l := range strings.Split(stripANSI(m.main.renderBody()), "\n") {
		if strings.Contains(l, "alpha TARGET") {
			line = i
		}
	}
	if line < 0 {
		t.Fatal("rendered search line not found")
	}
	// "alpha "=6 cells, "TARGET"=cells 6-12, " beta"=cells 12-17.
	// Select cells 9-15: overlapping the match tail and running past it.
	m.main.held = m.main.layout
	m.main.follow = false
	m.main.selActive = true
	m.main.selAnchor = selPoint{line: line, cell: 9}
	m.main.selCursor = selPoint{line: line, cell: 15}
	var row string
	for _, l := range strings.Split(m.main.viewportView(), "\n") {
		if strings.Contains(stripANSI(l), "alpha TARGET") {
			row = l
		}
	}
	if row == "" {
		t.Fatal("selected search line not visible")
	}
	if got := stripANSI(row); !strings.Contains(got, "alpha TARGET beta") {
		t.Fatalf("highlighting corrupted visible text: %q", got)
	}
	const searchBG, selectionBG = "122,162,247", "92,81,72"
	cells := bgCells(row)
	check := func(from, to int, want string, what string) {
		t.Helper()
		if to > len(cells) {
			t.Fatalf("row has %d cells, want range %d-%d (%s)", len(cells), from, to, what)
		}
		for c := from; c < to; c++ {
			if cells[c] != want {
				t.Fatalf("cell %d bg = %q, want %q (%s)", c, cells[c], want, what)
			}
		}
	}
	check(0, 6, "", "unmatched head")
	check(6, 9, searchBG, "search-only match head")
	check(9, 15, selectionBG, "selection wins the overlap")
	check(15, 17, "", "unmatched tail")
}

func TestLateCopyDoesNotClearNewSelection(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma delta"}}
	m.main.renders()
	previous := clipboardWrite
	clipboardWrite = func(string) error { return nil }
	defer func() { clipboardWrite = previous }()

	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2+5, y)
	if !m.main.selActive {
		t.Fatal("setup drag did not select")
	}
	_, cmd := m.main.copySelection()
	if cmd == nil {
		t.Fatal("copy did not schedule clipboard work")
	}
	// A newer selection starts before the stale copy lands.
	m = dragSelection(t, m, 2+6, y, 2+11, y)
	updated, _ := m.Update(cmd())
	m = updated.(Model)
	if !m.main.selActive || m.main.held == nil {
		t.Fatal("stale copy cleared the newer selection")
	}
	if m.main.selAnchor != (selPoint{line: line, cell: 6}) {
		t.Fatalf("newer selection moved: %+v", m.main.selAnchor)
	}
}

func TestFoldClearsSelection(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	m.main.items = []item{
		{kind: kindReason, text: "thought here", open: true},
		{kind: kindAsst, text: "selectable answer"},
	}
	m.main.renders()
	thought := contentLineOf(t, m, "thought here")
	answer := contentLineOf(t, m, "selectable answer")
	m = dragSelection(t, m, 2, answer+1, 2+10, answer+1)
	if !m.main.selActive {
		t.Fatal("setup drag did not select")
	}
	m = dragSelection(t, m, 2, thought+1, 2, thought+1)
	if m.main.items[0].open {
		t.Fatal("arrow click did not fold")
	}
	if m.main.selActive {
		t.Fatal("fold left a stale selection behind")
	}
}

func TestTurnStartPreservesHeldSelection(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.main.renders()
	line := contentLineOf(t, m, "alpha beta")
	y := line + 1
	m = dragSelection(t, m, 2, y, 2+5, y)
	if !m.main.selActive {
		t.Fatal("setup drag did not select")
	}
	updated, _ := m.Update(eventMsg{ev: eventFor(agent.EventTurnStarted, "next")})
	m = updated.(Model)
	if !m.main.selActive {
		t.Fatal("new turn cleared the held selection")
	}
}

func TestWebLinkClickUsesHeldTargetAndDefaultOpener(t *testing.T) {
	bin := t.TempDir()
	capture := filepath.Join(bin, "opened")
	t.Setenv("ARKEN_TEST_OPENED", capture)
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$#\" \"$1\" > \"$ARKEN_TEST_OPENED\"\n"), 0700); err != nil {
		t.Fatal(err)
	}

	m := contractMain(t)
	m.resize(55, 18)
	const target = "https://example.invalid/path?q=a;b&lang=pt#section"
	m.items = []item{{id: "reply", kind: kindAsst, text: strings.Repeat("Earlier paragraph.\n\n", 20) +
		"界 [a long source label that wraps onto another row with CLICKHERE at its end](" + target + ")"}}
	m.renders()
	row, cell := -1, 0
	for i, line := range m.layout.plain {
		if pos := strings.Index(line, "CLICKHERE"); pos >= 0 {
			row, cell = i, ansi.StringWidth(line[:pos])
			break
		}
	}
	if row < 0 {
		t.Fatal("wrapped label missing")
	}
	m.follow = false
	m.vp.SetYOffset(row)
	x, y := viewportMarginX+cell, viewportMarginY+row-m.vp.YOffset()
	m, _ = m.Update(selPress(x, y))
	// A newer answer arrives during the click. The held screen is the one
	// the user clicked, so its old link must win over the new destination.
	m.items[0].text = "[new destination](https://example.invalid/new)"
	m.renders()
	var cmd tea.Cmd
	m, cmd = m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	if cmd == nil {
		t.Fatal("click scheduled no opener")
	}
	m, _ = m.Update(cmd())
	got, err := os.ReadFile(capture)
	if err != nil || string(got) != "1\n"+target+"\n" {
		t.Fatalf("opener arguments = %q, error = %v", got, err)
	}
	if m.selActive || m.held != nil {
		t.Fatal("link click left a selection behind")
	}
}

func TestWebLinkDragAndInvalidTargetsDoNotOpen(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{kind: kindAsst, text: "[source label](https://example.invalid/)"}}
	m.renders()
	m, _ = m.Update(selPress(viewportMarginX, viewportMarginY))
	m, _ = m.Update(selMove(viewportMarginX+6, viewportMarginY))
	var cmd tea.Cmd
	m, cmd = m.Update(tea.MouseReleaseMsg{X: viewportMarginX + 6, Y: viewportMarginY, Button: tea.MouseLeft})
	if cmd != nil || !m.selActive {
		t.Fatal("dragging a link must select text without opening it")
	}
	if got, ok := m.held.selectedText(m.selAnchor, m.selCursor); !ok || got != "source" {
		t.Fatalf("selected %q, ok=%v", got, ok)
	}
	for _, target := range []string{"file:///tmp/example", "javascript:alert(1)", "mailto:test@example.invalid", "https:", "https://example.invalid/\n"} {
		if isWebURL(target) {
			t.Fatalf("accepted non-web or malformed target %q", target)
		}
	}
}

func TestRepeatedClickAcrossWraps(t *testing.T) {
	for _, tc := range []struct {
		prefix, word string
	}{
		{"", "cafe\u0301"}, {"", "atenção"}, {"", "👩‍💻"},
		{"", strings.Repeat("x", 94)},
		{"> ", strings.Repeat("x", 94)},
		{"> > ", strings.Repeat("x", 94)},
	} {
		word := tc.word
		m := contractMain(t)
		m.resize(38, 18)
		line := "界 one two three four five " + word + " and then the rest."
		m.items = []item{{kind: kindAsst, text: tc.prefix + line + "\n\nNext paragraph."}}
		m.renders()
		needle := word
		if len(word) > 50 {
			needle = "xxxxxxxx"
		}
		row, cell := -1, 0
		for i, s := range m.layout.plain {
			if pos := strings.Index(s, needle); pos >= 0 {
				row, cell = i, ansi.StringWidth(s[:pos])+1
				break
			}
		}
		if row < 0 {
			t.Fatalf("missing word: %q", m.layout.plain)
		}
		x, y := viewportMarginX+cell, viewportMarginY+row
		for _, want := range []string{"", word, line} {
			m, _ = m.Update(selPress(x, y))
			m, _ = m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
			if m.selActive != (want != "") {
				t.Fatalf("selection active = %v, want text %q", m.selActive, want)
			}
			if !m.selActive {
				continue
			}
			got, _ := m.held.selectedText(m.selAnchor, m.selCursor)
			if got != want {
				t.Fatalf("got %q, want %q; rows %q joins %q", got, want, m.layout.plain, m.layout.joins)
			}
		}
	}
}

func TestDragScrollStopsOnReturnAndRelease(t *testing.T) {
	m := scrollableMain(t).main
	y := viewportMarginY + m.vp.Height()
	m, _ = m.Update(selPress(6, 2))
	anchor := m.selAnchor
	m, cmd := m.Update(selMove(6, y))
	for range 2 {
		if cmd == nil {
			t.Fatal("drag stopped at viewport edge")
		}
		m, cmd = m.Update(cmd())
	}
	if m.vp.YOffset() != 2 || m.selAnchor != anchor || m.selCursor.line != m.vp.Height()+1 {
		t.Fatalf("offset %d, selection %v to %v", m.vp.YOffset(), m.selAnchor, m.selCursor)
	}
	stale := m.edgeScroll
	m, _ = m.Update(selMove(6, y-1))
	m, _ = m.Update(stale)
	if m.vp.YOffset() != 2 {
		t.Fatal("continued scrolling inside viewport")
	}
	m, cmd = m.Update(selMove(6, 0))
	m, _ = m.Update(cmd())
	stale = m.edgeScroll
	m, _ = m.Update(selRelease(6, 0))
	m, _ = m.Update(stale)
	if m.vp.YOffset() != 1 || !m.selActive || m.selCursor.line != 1 {
		t.Fatal("scroll outlived drag or selection lost")
	}
}
