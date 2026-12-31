package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"harness/agent"
	"harness/session"
	"harness/tools"
)

func contractMain(t testing.TB) mainScreen {
	t.Helper()
	st, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "viewport fixture", "stealth/ox-alpha")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	a := agent.New(cfg, st, "synthetic test", reg, io.Discard)
	m := newMainScreen(cfg, st, agent.NewService(a), meta.ID, meta.Model)
	m.resize(100, 30)
	return m
}

func TestContractMarkdownColdWarmEquality(t *testing.T) {
	r, err := arkenMarkdownRenderer(48)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{
		"first paragraph\n\nsecond paragraph",
		"Read [the source][ref].\n\n[ref]: https://example.invalid/reference\n",
		"- one\n\n  continuation\n- two\n\nend",
		"> quote\n>\n> more\n\n```go\nvar x = 1\n```",
	} {
		cache := newStreamMD(r)
		cold := cache.Render(src)
		for range 3 {
			if got := cache.Render(src); got != cold {
				t.Fatalf("cache changed %q", src)
			}
		}
		cache.resetWid()
		if cache.Render(src) != cold {
			t.Fatalf("reset changed %q", src)
		}
	}
}

func TestContractHeldSelectionSurvivesSettlementAndPromotion(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{id: "old", kind: kindAsst, text: "alpha beta gamma"}}
	m.renders()
	m.follow = false
	m.held = m.layout
	m.selActive = true
	m.selAnchor, m.selCursor = selPoint{0, 0}, selPoint{0, 5}
	held := m.held
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnStarted, TurnID: "next", MessageID: "next", Text: "new prompt"})
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventChunk, TurnID: "next", MessageID: "answer", Text: "new answer"})
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone, TurnID: "next"})
	if m.held != held || !m.selActive {
		t.Fatal("settlement replaced selection layout")
	}
	if got, ok := m.held.selectedText(m.selAnchor, m.selCursor); !ok || got != "alpha" {
		t.Fatalf("selected %q", got)
	}
	previous := clipboardWrite
	defer func() { clipboardWrite = previous }()
	var copied string
	clipboardWrite = func(s string) error { copied = s; return nil }
	m, cmd := m.copySelection()
	if cmd == nil {
		t.Fatal("no copy command")
	}
	m, _ = m.Update(cmd())
	if copied != "alpha" || m.selActive || m.held != nil {
		t.Fatalf("copy=%q active=%v held=%v", copied, m.selActive, m.held != nil)
	}
	if strings.Contains(m.viewportView(), "48;2;55;65;86") {
		t.Fatal("ghost selection")
	}
}

func TestContractClipboardFailureRetainsSelection(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{kind: kindAsst, text: "keep me"}}
	m.renders()
	m.held = m.layout
	m.selActive = true
	m.selCursor = selPoint{0, 4}
	previous := clipboardWrite
	defer func() { clipboardWrite = previous }()
	clipboardWrite = func(string) error { return errors.New("injected clipboard failure") }
	m, cmd := m.copySelection()
	m, _ = m.Update(cmd())
	if !m.selActive || m.held == nil || !strings.Contains(m.notice, "injected") {
		t.Fatal("failed copy discarded selection or error")
	}
}

func TestContractWholeGraphemesAndRightEdge(t *testing.T) {
	for _, tc := range []struct {
		s    string
		end  int
		want string
	}{
		{"e\u0301x", 1, "e\u0301"}, {"👩‍💻x", 2, "👩‍💻"}, {"👍🏽x", 2, "👍🏽"}, {"界x", 1, "界"},
	} {
		if got := sliceCells(tc.s, 0, tc.end); got != tc.want {
			t.Errorf("slice %q = %q", tc.s, got)
		}
		if got := sliceCells(tc.s, tc.end, 0); got != tc.want {
			t.Errorf("reverse slice = %q", got)
		}
	}
	m := contractMain(t)
	p := m.clampToViewport(2+m.vp.Width(), 1)
	if p.cell != m.vp.Width() {
		t.Fatalf("right boundary %d != %d", p.cell, m.vp.Width())
	}
	sp := findSearchSpans("👩‍💻 here", "💻")
	if len(sp) != 1 || sp[0].start != 0 || sp[0].end != 2 {
		t.Fatalf("emoji match cells: %+v", sp)
	}
}

func TestContractLongToolWrapSearchAndCopy(t *testing.T) {
	m := contractMain(t)
	m.resize(40, 20)
	command := "printf " + strings.Repeat("abcdefghij", 10) + "TARGET"
	m.items = []item{{id: "tool/x", kind: kindTool, text: "bash", summary: clipSingleLine(command, 120), detail: command, open: true}}
	m.renders()
	for _, row := range m.layout.plain {
		if ansi.StringWidth(row) > m.vp.Width() {
			t.Fatalf("overwide row %q", row)
		}
	}
	m, _ = m.openSearch("ijabcdefgh")
	if m.searchCount == 0 || m.vp.XOffset() != 0 {
		t.Fatalf("search count=%d x=%d", m.searchCount, m.vp.XOffset())
	}
	last := len(m.layout.plain) - 1
	got, ok := m.layout.selectedText(selPoint{0, 0}, selPoint{last, ansi.StringWidth(m.layout.plain[last])})
	if !ok || !strings.Contains(got, command) {
		t.Fatalf("wrapped command corrupted: %q", got)
	}
	m.vp.SetXOffset(100)
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.vp.XOffset() != 0 {
		t.Fatal("search left horizontal drift")
	}
}

func TestContractSearchRefreshDoesNotScroll(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{id: "a", kind: kindAsst, text: strings.Repeat("plain line\n\n", 35)}}
	m.renders()
	m, _ = m.openSearch("NEWTARGET")
	if m.searchCount != 0 {
		t.Fatal("unexpected initial match")
	}
	m.live = []item{{id: "live", kind: kindAsst, text: "NEWTARGET\n\nNEWTARGET"}}
	m.renders()
	if m.searchCount != 2 || !strings.Contains(m.notice, "1/2") {
		t.Fatalf("zero to matches: %d %q", m.searchCount, m.notice)
	}
	m.stepSearch(1)
	m.vp.SetYOffset(3)
	before := m.vp.YOffset()
	m.live[0].text += "\n\nNEWTARGET"
	m.renders()
	if m.vp.YOffset() != before || m.searchCount != 3 || !strings.Contains(m.notice, "2/3") {
		t.Fatalf("passive search changed view/count: y=%d %q", m.vp.YOffset(), m.notice)
	}
	m.live = nil
	m.renders()
	if m.searchReady || m.searchCount != 0 || !strings.Contains(m.notice, "no matches") {
		t.Fatal("matches to zero stale")
	}
}

func TestContractPendingToolsAreNotSuccess(t *testing.T) {
	m := contractMain(t)
	it := item{kind: kindTool, text: "bash", summary: "printf example", pending: true}
	if strings.Contains(ansi.Strip(m.renderItem(it)), "✓") {
		t.Fatal("pending call marked successful")
	}
	it.pending = false
	if !strings.Contains(ansi.Strip(m.renderItem(it)), "✓") {
		t.Fatal("successful call has no success mark")
	}
}

func TestContractSearchKeepsMatchIdentityAfterFoldingAbove(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{id: "reason", kind: kindReason, open: true, text: "TARGET above"}, {id: "answer", kind: kindAsst, text: "TARGET below"}}
	m.renders()
	m, _ = m.openSearch("TARGET")
	m.stepSearch(1)
	m.items[0].open = false
	m.renders()
	if m.searchCount != 1 || m.searchIndex != 0 || len(m.searchSpans) != 1 || !strings.HasPrefix(m.searchSpans[0].key, "answer/") {
		t.Fatalf("lost match identity %+v", m.searchSpans)
	}
}

func TestContractLongCodeLineCopiesWithoutSyntheticNewlines(t *testing.T) {
	m := contractMain(t)
	m.resize(42, 18)
	command := "printf " + strings.Repeat("abcdefghij", 30) + "TARGET"
	m.items = []item{{id: "code", kind: kindAsst, text: "```sh\n" + command + "\n```"}}
	m.renders()
	last := len(m.layout.plain) - 1
	got, ok := m.layout.selectedText(selPoint{0, 0}, selPoint{last, ansi.StringWidth(m.layout.plain[last])})
	if !ok || !strings.Contains(got, command) {
		t.Fatalf("code soft wraps corrupt text: %q", got)
	}
	m, _ = m.openSearch(command)
	if m.searchCount != 1 {
		t.Fatalf("wrapped code query has %d matches", m.searchCount)
	}
}

func TestContractWrappedWhitespaceAndRealNewlines(t *testing.T) {
	for _, width := range []int{30, 42, 80} {
		for _, source := range []string{
			strings.Repeat("a", 30) + "   " + strings.Repeat("b", 45),
			"  printf " + strings.Repeat("a", 70) + "\n  echo second",
			strings.Repeat("word  ", 30) + "end",
		} {
			m := contractMain(t)
			m.resize(width, 20)
			m.items = []item{{id: "code", kind: kindAsst, text: "```sh\n" + source + "\n```"}}
			m.renders()
			last := len(m.layout.plain) - 1
			got, _ := m.layout.selectedText(selPoint{0, 0}, selPoint{last, width})
			// Code retains its visible two-cell indentation on real newlines.
			want := strings.ReplaceAll(source, "\n", "\n  ")
			if strings.TrimSpace(got) != strings.TrimSpace(want) {
				t.Fatalf("width %d: got %q want %q", width, got, want)
			}
			if strings.Contains(m.View(), "arken-code") || strings.Contains(got, "arken-space") {
				t.Fatal("layout provenance leaked")
			}
		}
	}
	rows, soft, joins, code := markdownRows("abc   def   ghi", 5)
	l := transcriptLayout{plain: rows, soft: soft, joins: joins, code: code}
	got, _ := l.selectedText(selPoint{0, 0}, selPoint{len(rows) - 1, 5})
	if got != "abc   def   ghi" {
		t.Fatalf("hard-wrapped spaces lost: %q", got)
	}
}

func TestContractCodeProvenanceKeepsNativeMarkdownAppearance(t *testing.T) {
	for _, width := range []int{26, 40, 76} {
		cfg := arkenMarkdownStyle()
		native, err := glamour.NewTermRenderer(glamour.WithStyles(cfg), glamour.WithCompactPadding(), glamour.WithWordWrap(width))
		if err != nil {
			t.Fatal(err)
		}
		m := contractMain(t)
		m.md, err = arkenMarkdownRenderer(width)
		if err != nil {
			t.Fatal(err)
		}
		for _, src := range []string{
			"text\n\n```go\nfunc main() { fmt.Println(\"hello world\") }\n```",
			"```sh\nprintf " + strings.Repeat("abc ", 30) + "\n  echo done\n```",
			"before\n\n> ```text\n> " + strings.Repeat("word ", 30) + "\n> ```\n\nafter",
		} {
			want, err := native.Render(src)
			if err != nil {
				t.Fatal(err)
			}
			got := m.renderMarkdown(src)
			if got != trimBlockEdges(want) {
				t.Fatalf("code layout altered native styling/wrapping at width %d\ngot: %q\nwant: %q", width, got, trimBlockEdges(want))
			}
		}
	}
}

func TestReportCodeBlocksStayPlain(t *testing.T) {
	report := "30e876b Fix menus: JavaFX 19.0.2.1 → 21.0.12\nb09d146 Import upstream 0.12 ← baseline\n"
	renderer, err := arkenMarkdownRenderer(76)
	if err != nil {
		t.Fatal(err)
	}
	want, err := renderer.Render("```text\n" + report + "```\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"", "unknown-report-format"} {
		got, err := renderer.Render("```" + label + "\n" + report + "```\n")
		if err != nil {
			t.Fatal(err)
		}
		assertVisibleCells(t, stripLayoutMarks(got), stripLayoutMarks(want))
	}
}

func TestContractLargeRenderCoalescesAndPinsOwnedSnapshot(t *testing.T) {
	for _, kind := range []itemKind{kindAsst, kindReason, kindUser} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			m := contractMain(t)
			m.showReason = true
			m.items = []item{{id: "old", kind: kindAsst, text: "old visible answer"}}
			m.renders()
			old := m.layout
			source := strings.Repeat("long **answer**\n\n", 600)
			m.live = []item{{id: "live", kind: kind, text: source, open: true}}
			m.inUpdate = true
			m.renders()
			m.inUpdate = false
			cmd := m.startLayout()
			if cmd == nil || m.layout != old {
				t.Fatal("large Markdown rendered on the input loop")
			}
			m.live[0].text += "LATEST"
			m.renders()
			if m.startLayout() != nil {
				t.Fatal("more than one render in flight")
			}
			m.held = old
			m.selActive = true
			done := cmd().(layoutDoneMsg)
			if strings.Contains(done.snapshot.layout.body, "LATEST") {
				t.Fatal("worker read a mutated live slice")
			}
			m.finishLayout(done)
			if m.layout != old || m.startLayout() != nil {
				t.Fatal("background render replaced a held view")
			}
			m.clearSelection()
			cmd = m.startLayout()
			if cmd == nil {
				t.Fatal("coalesced latest state was lost")
			}
			m.finishLayout(cmd().(layoutDoneMsg))
			if !strings.Contains(m.layout.body, "LATEST") {
				t.Fatal("latest received text was not displayed")
			}
			// A width/projection change must reject a completed old render.
			m.live[0].text += " changed"
			m.inUpdate = true
			m.renders()
			m.inUpdate = false
			cmd = m.startLayout()
			m.resize(45, 20)
			before := m.layout
			m.finishLayout(cmd().(layoutDoneMsg))
			if m.layout != before || !m.renderPending {
				t.Fatal("stale-width layout installed")
			}
		})
	}
}

func TestCompactMarkdownKeepsVisibleCells(t *testing.T) {
	for _, width := range []int{26, 76} {
		cfg := arkenMarkdownStyle()
		native, err := glamour.NewTermRenderer(glamour.WithStyles(cfg), glamour.WithWordWrap(width))
		if err != nil {
			t.Fatal(err)
		}
		compact, err := arkenMarkdownRenderer(width)
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range []string{
			"# Heading\n\nshort paragraph\n\n**bold** *italic* ~~struck~~ `code`",
			"- first item\n  - nested item\n\n> " + strings.Repeat("quoted words ", 12),
			"```go\nfunc main() { fmt.Println(\"界 é\") }\n```",
			"| Name | Value |\n| --- | --- |\n| a | b |\n| c | d |",
			"[a wrapped link " + strings.Repeat("label ", 10) + "](https://example.invalid/path)\n\nafter",
			"term\n: definition\n\n---\n\nlast paragraph",
		} {
			want, err := native.Render(source)
			if err != nil {
				t.Fatal(err)
			}
			got, err := compact.Render(source)
			if err != nil {
				t.Fatal(err)
			}
			assertVisibleCells(t, stripLayoutMarks(got), want)
		}
	}
}

// Compare what the terminal draws, allowing a missing unpainted right margin.
// Text, backgrounds, emphasis, wide cells and hyperlinks must still agree.
func assertVisibleCells(t *testing.T, got, want string) {
	t.Helper()
	decode := func(s string) []uv.Line {
		lines := uv.NewStyledString(trimBlockEdges(s)).Lines(ansi.GraphemeWidth)
		for y := range lines {
			for x := range lines[y] {
				c := &lines[y][x]
				if c.Content == " " && c.Style.Bg == nil && c.Style.Underline == uv.UnderlineNone && c.Style.Attrs&(uv.AttrReverse|uv.AttrStrikethrough) == 0 && c.Link.IsZero() {
					*c = uv.EmptyCell
				}
			}
			for len(lines[y]) > 0 && lines[y][len(lines[y])-1].Equal(&uv.EmptyCell) {
				lines[y] = lines[y][:len(lines[y])-1]
			}
		}
		return lines
	}
	a, b := decode(got), decode(want)
	if len(a) != len(b) {
		t.Fatalf("visible row count changed: %d != %d", len(a), len(b))
	}
	for y := range a {
		if len(a[y]) != len(b[y]) {
			t.Fatalf("visible row %d changed width: %d != %d", y, len(a[y]), len(b[y]))
		}
		for x := range a[y] {
			if !a[y][x].Equal(&b[y][x]) {
				t.Fatalf("visible cell %d,%d changed: %#v != %#v", x, y, a[y][x], b[y][x])
			}
		}
	}
}

func TestShortParagraphThinkingDoesNotExpandIntoPadding(t *testing.T) {
	m := contractMain(t)
	m.showReason = true
	source := strings.Repeat("Let me think.\n\n", 2000)
	m.live = []item{{id: "reason", kind: kindReason, text: source, open: true}}
	m.renders()
	if len(m.layout.body) > len(source)*8 {
		t.Fatalf("%d source bytes expanded into %d rendered bytes", len(source), len(m.layout.body))
	}
	if strings.Count(strings.Join(m.layout.plain, "\n"), "Let me think.") != 2000 {
		t.Fatal("long reasoning content was lost")
	}
	renderer, layout := m.mdThk, m.layout
	m.resize(m.width, m.height+5)
	if m.mdThk != renderer || m.renderCache["reason"].text != layout.blocks[0].text {
		t.Fatal("height-only resize reformatted thinking")
	}
	// The same source must be fully available after folding and expanding.
	m.live[0].open = false
	m.renders()
	if !strings.Contains(m.layout.body, "thinking") || len(m.layout.plain) != 1 {
		t.Fatal("fold did not reduce thinking to its label")
	}
	m.live[0].open = true
	m.renders()
	if strings.Count(strings.Join(m.layout.plain, "\n"), "Let me think.") != 2000 {
		t.Fatal("expansion did not recover the complete thinking block")
	}
}

func TestResumeLargeThinkingSchedulesFirstRender(t *testing.T) {
	m := contractMain(t)
	m.svc.SetReasoningShown(m.sessID, true)
	source := strings.Repeat("Stored thinking paragraph.\n\n", 1000)
	raw, err := json.Marshal(map[string]string{"reasoning": source})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.store.Append(m.sessID, session.Entry{
		Type: session.EntryMessage, ID: "large-reason",
		Message: &session.MessagePayload{Role: "assistant"}, RawResponse: raw,
	}); err != nil {
		t.Fatal(err)
	}
	resumed := newMainScreen(m.cfg, m.store, m.svc, m.sessID, m.model)
	if resumed.layout != nil || !resumed.renderPending {
		t.Fatal("resuming a large conversation rendered synchronously")
	}
	resumed, _ = resumed.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if resumed.renderJob == nil {
		t.Fatal("first update failed to schedule the resumed layout")
	}
	resumed, _ = resumed.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if resumed.input.Value() != "x" {
		t.Fatal("pending resumed layout blocked input")
	}
}

func BenchmarkShortParagraphThinking(b *testing.B) {
	m := contractMain(b)
	m.showReason = true
	m.live = []item{{id: "reason", kind: kindReason, text: strings.Repeat("Let me think.\n\n", 18550), open: true}}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		m.renderCache = nil
		m.renders()
	}
}

func TestContractBackgroundRenderDoesNotRaceInputOrBranchChange(t *testing.T) {
	m := contractMain(t)
	m.live = []item{{id: "live", kind: kindAsst, text: strings.Repeat("long **answer**\n\n", 1000)}}
	m.inUpdate = true
	m.renders()
	m.inUpdate = false
	cmd := m.startLayout()
	if cmd == nil {
		t.Fatal("large render was not deferred")
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	for range 20 {
		m.live[0].text += "new chunk"
		m, _ = m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
		_ = m.View()
	}
	m, _ = m.handleBranchDone(branchDoneMsg{sessID: m.sessID})
	before := m.layout
	m.finishLayout((<-done).(layoutDoneMsg))
	if m.layout != before || !m.renderPending {
		t.Fatal("old branch projection installed")
	}
}

func TestContractSearchUsesHeldLayoutAndDefersExplicitReveal(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{id: "answer", kind: kindAsst, text: "held TARGET"}}
	m.renders()
	m.held = m.layout
	m.selActive = true
	m.items[0].text = "different source"
	m, _ = m.openSearch("TARGET")
	if m.searchCount != 1 || m.layout != m.held {
		t.Fatal("search ignored or replaced held layout")
	}
	m.clearSelection()
	m.searchMode = false
	m.items[0].text = strings.Repeat("long paragraph\n\n", 1000) + "ENDTARGET"
	m.inUpdate = true
	m.renders()
	m.inUpdate = false
	cmd := m.startLayout()
	m, _ = m.openSearch("ENDTARGET")
	if !m.searchReveal {
		t.Fatal("explicit search reveal lost while renderer busy")
	}
	m.finishLayout(cmd().(layoutDoneMsg))
	if m.searchCount != 1 || m.searchReveal || m.searchSpans[0].line < m.vp.YOffset() || m.searchSpans[0].line >= m.vp.YOffset()+m.vp.Height() {
		t.Fatal("completed layout did not reveal explicitly requested match")
	}
}

func BenchmarkViewportLongLiveInput(b *testing.B) {
	m := contractMain(b)
	src := strings.Repeat("One **Markdown** paragraph.\n\n", 1000)
	m.live = []item{{id: "live", kind: kindAsst, text: src}}
	m.renders()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.live[0].text = src + fmt.Sprint(i)
		m.inUpdate = true
		m.renders()
		m.inUpdate = false
		cmd := m.startLayout()
		b.StopTimer()
		m.finishLayout(cmd().(layoutDoneMsg))
		b.StartTimer()
	}
}

func TestContractSmallTerminalDoesNotOverflow(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{kind: kindAsst, text: strings.Repeat("answer ", 50)}}
	for _, size := range [][2]int{{40, 10}, {30, 8}, {20, 5}} {
		m.resize(size[0], size[1])
		m.notice = "a notice that must not displace the input outside the terminal"
		m.syncGeometry()
		if got := strings.Count(m.View(), "\n") + 1; got > size[1] {
			t.Fatalf("height %d > %d", got, size[1])
		}
		if m.vp.Height() < 0 {
			t.Fatal("negative viewport")
		}
	}
}

func TestContractHistoryChangeRefreshesCompactionProjection(t *testing.T) {
	m := contractMain(t)
	for _, e := range []session.Entry{
		{Type: session.EntryMessage, ID: "old", Message: &session.MessagePayload{Role: "user", Text: "old history"}},
		{Type: session.EntryMessage, ID: "kept", ParentID: "old", Message: &session.MessagePayload{Role: "assistant", Text: "kept answer"}},
	} {
		if err := m.store.Append(m.sessID, e); err != nil {
			t.Fatal(err)
		}
	}
	m.load()
	m.renders()
	e := session.Entry{Type: session.EntryCompaction, ID: "compact", ParentID: "kept", Summary: "summary replaces old history", FirstKeptEntryID: "kept"}
	if err := m.store.Append(m.sessID, e); err != nil {
		t.Fatal(err)
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventHistoryChanged, SessionID: m.sessID})
	if len(m.items) != 2 || m.items[0].kind != kindCompact || m.items[1].text != "kept answer" {
		t.Fatalf("stale compaction projection: %+v", m.items)
	}
	tr, err := m.store.Load(m.sessID)
	if err != nil {
		t.Fatal(err)
	}
	exported, err := exportMarkdown(tr)
	if err != nil || !strings.Contains(exported, "old history") {
		t.Fatal("compaction lost originals from export")
	}
}

func BenchmarkViewportDenseSearch(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			base := strings.Repeat("TARGET on a line\n", n)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = findSearchSpans(base, "TARGET")
			}
		})
	}
}

func BenchmarkViewportLongLiveBlock(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			m := contractMain(b)
			src := strings.Repeat("One **Markdown** paragraph with a [reference](https://example.invalid).\n\n", n)
			m.live = []item{{id: "live", kind: kindAsst, text: src}}
			m.renders()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.live[0].text = src + fmt.Sprint(i)
				m.renders()
			}
		})
	}
}

func TestContractLateEventsCannotReviveFinishedTurn(t *testing.T) {
	m := contractMain(t)
	m.turnID = "new"
	m.streaming = true
	m.localUser = "new prompt"
	m.finishedTurns = map[string]bool{"old": true}
	done := make(chan struct{})
	close(done)
	for _, ev := range []agent.Event{
		{Kind: agent.EventTurnDone, TurnID: "old"},
		{Kind: agent.EventTurnStarted, TurnID: "old", Text: "old prompt"},
		{Kind: agent.EventPermission, TurnID: "old", Done: done, Reply: make(chan bool, 1)},
		{Kind: agent.EventPermission, TurnID: "new", Done: done, Reply: make(chan bool, 1)},
	} {
		m, _ = m.handleEvent(ev)
	}
	if m.turnID != "new" || !m.streaming || m.localUser != "new prompt" || m.perm != nil {
		t.Fatal("late event mutated current controls")
	}
}

func TestContractQueuedPromptSnapshotIsNotDuplicated(t *testing.T) {
	m := contractMain(t)
	e := session.Entry{Type: session.EntryMessage, ID: "queued", Message: &session.MessagePayload{Role: "user", Text: "same prompt"}}
	if err := m.store.Append(m.sessID, e); err != nil {
		t.Fatal(err)
	}
	m.load()
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnStarted, TurnID: "queued", MessageID: "queued", Text: "same prompt"})
	if n := strings.Count(ansi.Strip(m.renderBody()), "same prompt"); n != 1 {
		t.Fatalf("prompt displayed %d times", n)
	}
	e.ID, e.ParentID = "another", "queued"
	if err := m.store.Append(m.sessID, e); err != nil {
		t.Fatal(err)
	}
	m.load()
	m.renders()
	if n := strings.Count(ansi.Strip(m.renderBody()), "same prompt"); n != 2 {
		t.Fatalf("identical intentional prompts collapsed: %d", n)
	}
}

func TestContractSavedInterleavingAndFolds(t *testing.T) {
	m := contractMain(t)
	for i, part := range []struct {
		kind agent.EventKind
		text string
	}{{agent.EventChunk, "A1"}, {agent.EventReasoning, "R1"}, {agent.EventChunk, "A2"}, {agent.EventReasoning, "R2"}} {
		m, _ = m.handleEvent(agent.Event{Kind: part.kind, MessageID: "answer", Part: i, Text: part.text})
	}
	want := []string{"A1", "R1", "A2", "R2"}
	for i, it := range m.live {
		if it.text != want[i] {
			t.Fatalf("live order %+v", m.live)
		}
	}
	m.folds = map[string]bool{partID("answer", 1): false}
	e := session.Entry{Type: session.EntryMessage, ID: "answer", Message: &session.MessagePayload{Role: "assistant", Text: "A1A2"}, RawResponse: json.RawMessage(`{"reasoning":"R1R2"}`), Parts: []session.MessagePart{{Kind: "text", Start: 0, End: 2}, {Kind: "reasoning", Start: 0, End: 2}, {Kind: "text", Start: 2, End: 4}, {Kind: "reasoning", Start: 2, End: 4}}}
	if err := m.store.Append(m.sessID, e); err != nil {
		t.Fatal(err)
	}
	m.finalize()
	m.renders()
	for i, it := range m.items {
		if it.text != want[i] {
			t.Fatalf("saved order %+v", m.items)
		}
	}
	if m.items[1].open || !m.items[3].open {
		t.Fatal("fold choice lost or applied to neighbor")
	}
	m.resize(55, 18)
	if m.items[1].open {
		t.Fatal("resize lost fold")
	}
}

func TestConfiguredFoldingAcrossLiveAndSavedBlocks(t *testing.T) {
	m := contractMain(t)
	m.cfg.ThinkingDisplay = "folded"
	m.cfg.ToolOutputDisplay = "expanded"
	m.appendEventPart(agent.Event{MessageID: "answer", Text: "thought"}, kindReason)
	if m.live[0].open {
		t.Fatal("live reasoning ignored folded preference")
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventToolCall, MessageID: "answer", CallID: "read-1", Tool: "read"})
	m.renderBody()
	for _, b := range m.blocks {
		if b.kind != kindTool {
			continue
		}
		if got := ansi.Strip(b.text); !strings.HasPrefix(got, "  … read") {
			t.Fatalf("pending tool displayed a fold control: %q", got)
		}
		if m.toggleReasonAt(viewportMarginX, viewportMarginY+b.start) {
			t.Fatal("pending tool accepted a fold click")
		}
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventToolResult, MessageID: "answer", CallID: "read-1", Text: "first\nLAST_RESULT_LINE", Summary: "first"})
	if !strings.Contains(m.renderBody(), "LAST_RESULT_LINE") {
		t.Fatal("expanded live result omitted its tail")
	}
	// Click the tool arrow, then settle the same blocks to disk.
	m.vp.GotoTop()
	for _, b := range m.blocks {
		if b.kind == kindTool && !m.toggleReasonAt(viewportMarginX, viewportMarginY+b.start) {
			t.Fatal("tool arrow did not fold")
		}
	}
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "answer", Message: &session.MessagePayload{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "read-1", Name: "read"}}}, RawResponse: json.RawMessage(`{"reasoning":"thought"}`), Parts: []session.MessagePart{{Kind: "reasoning", Start: 0, End: 7}}},
		{Type: session.EntryMessage, ID: "result", ParentID: "answer", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "read-1", Text: "first\nLAST_RESULT_LINE"}},
	}
	for _, e := range entries {
		if err := m.store.Append(m.sessID, e); err != nil {
			t.Fatal(err)
		}
	}
	m.finalize()
	if strings.Contains(m.renderBody(), "LAST_RESULT_LINE") {
		t.Fatal("settlement forgot manual fold")
	}
	for _, it := range m.items {
		if it.kind == kindReason && it.open {
			t.Fatal("saved reasoning ignored folded preference")
		}
		if it.kind == kindTool && !strings.Contains(it.result, "LAST_RESULT_LINE") {
			t.Fatal("saved result truncated")
		}
	}
	// A newly opened view uses the configured defaults again.
	m.folds = nil
	m.load()
	if !strings.Contains(m.renderBody(), "LAST_RESULT_LINE") {
		t.Fatal("reopened tool did not use expanded default")
	}
}

func TestCompletionScrollPreference(t *testing.T) {
	for _, pref := range []string{"bottom", "preserve"} {
		t.Run(pref, func(t *testing.T) {
			m := contractMain(t)
			m.cfg.CompletionScroll = pref
			e := session.Entry{Type: session.EntryMessage, ID: "long", Message: &session.MessagePayload{Role: "assistant", Text: strings.Repeat("A paragraph.\n\n", 70)}}
			if err := m.store.Append(m.sessID, e); err != nil {
				t.Fatal(err)
			}
			m.load()
			m.renders()
			m.follow = false
			m.vp.SetYOffset(5)
			m.finalize()
			m.renders()
			if pref == "preserve" && (m.follow || m.vp.YOffset() != 5) {
				t.Fatal("completion moved the reading position")
			}
			if pref == "bottom" && (!m.follow || !m.vp.AtBottom()) {
				t.Fatal("completion did not follow the answer")
			}
		})
	}
}

func TestExpandedToolOutputCopyAcrossWraps(t *testing.T) {
	result := "    " + strings.Repeat("word  ", 35) + "fim café 世界\n  next line\nLAST_LINE"
	for _, width := range []int{55, 80, 100} {
		m := contractMain(t)
		m.resize(width, 30)
		m.items = []item{{id: "tool/result", kind: kindTool, text: "read", open: true, result: result}}
		m.renderBody()
		last := len(m.layout.plain) - 1
		got, ok := m.layout.selectedText(selPoint{line: 1}, selPoint{line: last, cell: ansi.StringWidth(m.layout.plain[last])})
		if !ok || got != result {
			t.Fatalf("width %d changed copied tool text:\n%q\nwant:\n%q", width, got, result)
		}
	}
}

// Folding must not discard full arguments, and display gutters must never
// enter copied commands or split a search for a long image path.
func TestExpandedToolArgumentsRetainSource(t *testing.T) {
	command := "printf '%s' '" + strings.Repeat("word  ", 30) + "café 世界'\ncat <<'EOF'\n  indented  text  \nEOF"
	path := "/tmp/" + strings.Repeat("long-image-directory/", 10) + "scan.png"
	for _, tc := range []session.ToolCall{
		{ID: "bash", Name: "bash", Arguments: json.RawMessage(fmt.Sprintf(`{"command":%q}`, command))},
		{ID: "vision", Name: "vision", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q}`, path))},
	} {
		for _, width := range []int{55, 80, 100} {
			m := contractMain(t)
			m.resize(width, 30)
			m.cfg.ToolOutputDisplay = "expanded"
			m, _ = m.handleEvent(agent.Event{Kind: agent.EventToolCall, Tool: tc.Name, CallID: tc.ID, Arguments: tc.Arguments})
			m, _ = m.handleEvent(agent.Event{Kind: agent.EventToolResult, Tool: tc.Name, CallID: tc.ID, Text: "done"})
			m.renderBody()
			first, last := -1, -1
			for i, inset := range m.layout.insets {
				if inset > 0 {
					if first < 0 {
						first = i
					}
					last = i
				} else if first >= 0 {
					break
				}
			}
			if first < 0 {
				t.Fatal("expanded arguments missing")
			}
			got, ok := m.layout.selectedText(selPoint{line: first}, selPoint{line: last, cell: ansi.StringWidth(m.layout.plain[last])})
			if !ok || got != callDetail(tc) {
				t.Fatalf("%s width %d corrupted full arguments: %q", tc.Name, width, got)
			}
			if _, ok := m.layout.selectedText(selPoint{line: first}, selPoint{line: first, cell: 3}); ok {
				t.Fatal("gutter copied as source")
			}
			query := "word  word  word"
			if tc.Name == "vision" {
				query = path
			}
			spans := findMappedSpans(m.layout.body, query, m.layout.soft, m.layout.joins, m.layout.code, m.layout.insets)
			if len(spans) == 0 {
				t.Fatalf("%s width %d cannot search wrapped source", tc.Name, width)
			}
			if tc.Name == "vision" {
				cells := uv.NewStyledString(m.layout.body).Lines(ansi.GraphemeWidth)
				first := spans[0]
				ink := cells[first.line][first.start].Style
				for _, span := range spans {
					for x := span.start; x < span.end; x++ {
						if !cells[span.line][x].Style.Equal(&ink) {
							t.Fatal("image path lost its highlighting after wrapping")
						}
					}
				}
			}
			saved := buildItems(&session.Transcript{Entries: []session.Entry{
				{Type: session.EntryMessage, ID: "call", Message: &session.MessagePayload{Role: "assistant", ToolCalls: []session.ToolCall{tc}}},
				{Type: session.EntryMessage, ID: "result", ParentID: "call", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: tc.ID, Text: "done"}},
			}})
			if len(saved) != 1 || saved[0].detail != m.live[0].detail {
				t.Fatal("reopening lost full arguments")
			}
			for _, row := range m.layout.plain {
				if ansi.StringWidth(row) > m.vp.Width() {
					t.Fatalf("overwide tool row: %q", row)
				}
			}
		}
	}
}

func TestHiddenThinkingDefaultAndManualVisibility(t *testing.T) {
	m := contractMain(t)
	m.cfg.ThinkingDisplay = "hidden"
	reopened := newMainScreen(m.cfg, m.store, m.svc, m.sessID, m.model)
	if reopened.showReason {
		t.Fatal("hidden default not applied on opening")
	}
	m.svc.SetReasoningShown(m.sessID, true)
	reopened = newMainScreen(m.cfg, m.store, m.svc, m.sessID, m.model)
	if !reopened.showReason {
		t.Fatal("manual visibility lost to TOML")
	}
	restarted := newMainScreen(m.cfg, m.store, agent.NewService(m.svc.A), m.sessID, m.model)
	if restarted.showReason {
		t.Fatal("new service failed to restore hidden default")
	}
}

func TestContractGeometryAndModalIsolation(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{kind: kindAsst, text: strings.Repeat("line\n\n", 60)}}
	m.renders()
	m.resize(60, 18)
	if !m.vp.AtBottom() || !m.follow {
		t.Fatal("resize lost following bottom")
	}
	m.follow = false
	m.vp.GotoTop()
	m.perm = &permDialog{}
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.vp.YOffset() != 0 {
		t.Fatal("wheel scrolled through permission modal")
	}
	m.perm = nil
	before := m.vp.Height()
	m, _ = m.openSearch("")
	if m.vp.Height() >= before {
		t.Fatal("search notice did not reserve chrome")
	}
}

func TestContractDragDoesNotRebuildOrReadHistory(t *testing.T) {
	m := contractMain(t)
	m.items = []item{{kind: kindAsst, text: "alpha beta gamma"}}
	m.renders()
	m.held = m.layout
	m.selArmed = true
	m.follow = false
	m.cost = 0.0023
	m.store.Dir = "/nonexistent/viewport-test-store"
	layout := m.layout
	for i := 0; i < 20; i++ {
		m, _ = m.Update(tea.MouseMotionMsg{X: 3 + i%8, Y: 1})
		_ = m.View()
	}
	if m.layout != layout || stripANSI(m.spendText()) != "$0.0023" {
		t.Fatal("drag rebuilt layout or read unavailable history")
	}
}

func BenchmarkViewportDragFrame(b *testing.B) {
	for _, n := range []int{10, 50, 150} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			m := contractMain(b)
			for i := 0; i < n; i++ {
				m.items = append(m.items, item{id: fmt.Sprint(i), kind: kindAsst, text: strings.Repeat("A **Markdown** paragraph with `code` and words.\n\n", 12)})
			}
			m.renders()
			m.follow = false
			m.vp.GotoTop()
			m.held = m.layout
			m.selArmed = true
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m, _ = m.Update(tea.MouseMotionMsg{X: 3 + i%35, Y: 2 + i%10})
				_ = m.View()
			}
		})
	}
}

func TestContractProseWrapKeepsCopyAndPhraseSearch(t *testing.T) {
	for _, width := range []int{30, 42, 80} {
		for _, tc := range []struct{ source, want string }{
			{"Alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma.", "Alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma."},
			{"Português café **atenção** 日本語 e\u0301 " + strings.Repeat("word   ", 20) + "end", "Português café atenção 日本語 e\u0301 " + strings.Repeat("word   ", 20) + "end"},
			{strings.Repeat("界", 55) + " " + strings.Repeat("z", 110), strings.Repeat("界", 55) + " " + strings.Repeat("z", 110)},
			{"first paragraph continues with several words\n\nsecond paragraph continues with several words", "first paragraph continues with several words\n\nsecond paragraph continues with several words"},
			{"a hard break after several words  \nnext authored line after the break", "a hard break after several words\nnext authored line after the break"},
		} {
			m := mainScreen{}
			m.vp.SetWidth(width)
			m.md, _ = arkenMarkdownRenderer(width)
			m.items = []item{{id: "prose", kind: kindAsst, text: tc.source}}
			m.renderBody()
			got, ok := m.layout.selectedText(selPoint{}, selPoint{line: len(m.layout.plain) - 1, cell: 1000})
			if !ok || got != tc.want {
				t.Fatalf("width=%d source=%q copied=%q want=%q", width, tc.source, got, tc.want)
			}
			spans := findMappedSpans(m.layout.body, tc.want, m.layout.soft, m.layout.joins, m.layout.code, m.layout.insets)
			if len(spans) == 0 {
				t.Fatalf("width=%d cannot search visible prose %q", width, tc.want)
			}
		}
	}
}

func TestCopyAndSearchAcrossEveryProseWrapPath(t *testing.T) {
	phrase := "alpha beta gamma delta epsilon zeta eta theta iota kappa"
	for _, width := range []int{18, 24, 40} {
		for _, tc := range []struct {
			kind         itemKind
			source, want string
		}{
			{kindAsst, phrase, phrase},
			{kindAsst, "# " + phrase, phrase},
			{kindAsst, "- " + phrase, "• " + phrase},
			{kindAsst, "> " + phrase, phrase},
			{kindAsst, "> > " + phrase, phrase},
			{kindReason, phrase, phrase},
			{kindUser, phrase, phrase},
			{kindUser, "first authored line\n" + phrase, "first authored line\n" + phrase},
			{kindUser, "café 日本語 e\u0301 " + phrase, "café 日本語 e\u0301 " + phrase},
		} {
			m := mainScreen{showReason: true}
			m.vp.SetWidth(width)
			m.md, _ = arkenMarkdownRenderer(width)
			m.mdThk, _ = arkenThinkingRenderer(width - 2)
			m.items = []item{{id: "wrap", kind: tc.kind, text: tc.source, open: true}}
			m.renderBody()
			got, ok := m.layout.selectedText(selPoint{}, selPoint{line: len(m.layout.plain) - 1, cell: 10000})
			if !ok || got != tc.want {
				t.Fatalf("width=%d kind=%d source=%q copy=%q want=%q", width, tc.kind, tc.source, got, tc.want)
			}
			m.searchMode = true
			m.searchQuery = phrase
			m.decorateViewport(m.layout.body)
			if len(m.searchSpans) == 0 {
				t.Fatalf("width=%d kind=%d source=%q cannot search across wraps", width, tc.kind, tc.source)
			}
		}
	}
}

func TestBlankPromptKeepsTranscriptRowsAligned(t *testing.T) {
	m := contractMain(t)
	m.showReason = true
	m.items = []item{{kind: kindUser, text: "  \n "}, {kind: kindAsst, text: "answer"}, {kind: kindReason, text: "thinking"}, {kind: kindAsst, text: "last"}}
	m.renderBody()
	l := m.layout
	n := len(l.lines)
	if len(l.soft) != n || len(l.joins) != n || len(l.code) != n || len(l.insets) != n || len(l.ends) != n {
		t.Fatalf("%d visible rows, %d mapped", n, len(l.soft))
	}
	for _, b := range l.blocks {
		if b.end > n || strings.Join(l.lines[b.start:b.end], "\n") != b.text {
			t.Fatalf("block %s points outside its rendered rows", b.id)
		}
	}
}
