package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"harness/agent"
	"harness/session"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func scrollableMain(t *testing.T) Model {
	t.Helper()
	m, _, _ := routedMain(t)
	var items []item
	for i := 0; i < 40; i++ {
		items = append(items, item{kind: kindUser, text: "scroll filler"})
	}
	m.main.items = items
	m.main.renders()
	m.main.vp.GotoTop()
	m.main.follow = false
	return m
}

func TestWheelScrollMovesViewportAndClearsFollow(t *testing.T) {
	m := scrollableMain(t)
	m.main.follow = true
	top := m.main.vp.YOffset()

	updated, _ := m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m = updated.(Model)
	if m.main.vp.YOffset() <= top {
		t.Fatalf("wheel down left viewport at offset %d", m.main.vp.YOffset())
	}
	if m.main.follow {
		t.Fatal("wheel scroll did not clear follow")
	}
}

func TestEndReturnsToBottomAndReengagesFollow(t *testing.T) {
	m := scrollableMain(t)

	updated, _ := m.Update(keyPress(tea.KeyEnd, 0))
	m = updated.(Model)
	if !m.main.vp.AtBottom() || !m.main.follow {
		t.Fatalf("end = bottom %v follow %v", m.main.vp.AtBottom(), m.main.follow)
	}

	updated, _ = m.Update(keyPress(tea.KeyHome, 0))
	m = updated.(Model)
	if m.main.vp.AtBottom() || m.main.follow {
		t.Fatal("home stayed pinned to the live edge")
	}
}

func TestLiveChunkHoldsExaminationScrollUntilTurnSettles(t *testing.T) {
	m := scrollableMain(t)
	m.main.streaming = true

	updated, _ := m.Update(eventMsg{ev: agent.Event{Kind: agent.EventChunk, Text: "more"}})
	m = updated.(Model)
	if m.main.follow || m.main.vp.AtBottom() {
		t.Fatalf("chunk yanked an examination scroll: follow=%v bottom=%v", m.main.follow, m.main.vp.AtBottom())
	}
}

func TestChunkAtBottomRelocksFollow(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.follow = false
	if !m.main.vp.AtBottom() {
		m.main.vp.GotoBottom()
	}
	updated, _ := m.Update(eventMsg{ev: agent.Event{Kind: agent.EventChunk, Text: "more text"}})
	m = updated.(Model)
	if !m.main.follow || !m.main.vp.AtBottom() {
		t.Fatalf("chunk at bottom did not relock: follow=%v bottom=%v", m.main.follow, m.main.vp.AtBottom())
	}
}

func TestScrolledUpAddsNoHintRow(t *testing.T) {
	m := scrollableMain(t)
	bare := m.main.chromeExtra()
	m.main.vp.GotoTop()
	m.main.follow = false
	m.main.syncGeometry()
	if got := m.main.chromeExtra(); got != bare {
		t.Fatalf("scrolled-up chrome = %d, want %d (no hint row)", got, bare)
	}
	if view := m.main.View(); strings.Contains(view, "end for live") {
		t.Fatalf("scrolled-up view kept a hint row:\n%s", stripANSI(view))
	}
}

func TestChromeExtraGrowsWithNoticeButNotQueue(t *testing.T) {
	m, _, _ := routedMain(t)
	bare := m.main.chromeExtra()
	m.main.notice = "a notice that should reserve space"
	withNotice := m.main.chromeExtra()
	if withNotice <= bare {
		t.Fatalf("notice did not grow chrome: %d -> %d", bare, withNotice)
	}
	m.main.notice = ""
	m.main.queue = 1
	if got := m.main.chromeExtra(); got != bare {
		t.Fatalf("queue reserved a permanent row: %d -> %d", bare, got)
	}
}

func TestClickOutsideViewportNeverFolds(t *testing.T) {
	m, _, _ := routedMain(t)
	if m.main.clickInViewport(0, 0) {
		t.Fatal("margin click counted as viewport")
	}
	if !m.main.clickInViewport(2, 1) {
		t.Fatal("viewport origin rejected")
	}
}

func TestLiveReasoningFoldsFromViewportClick(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.items = nil
	m.main.showReason = true
	m.main.live = []item{{kind: kindReason, text: "live thought", open: true}}
	m.main.renders()
	// With no history, the live reasoning block is the first viewport row;
	// screen X 2 is its arrow cell (left margin 2 plus content column 0).
	if !m.main.toggleReasonAt(2, 1) {
		t.Fatal("click on live reasoning did not fold it")
	}
	if m.main.live[0].open {
		t.Fatal("live reasoning stayed open after fold")
	}
}

func TestNewSessionOpensAtLiveEdge(t *testing.T) {
	m, _, _ := routedMain(t)
	if !m.main.vp.AtBottom() {
		t.Fatal("fresh main screen did not open at the live edge")
	}
}

func TestCallArgsSummarizesObjectAndToleratesDoubleEncoding(t *testing.T) {
	if got := callArgs(session.ToolCall{Arguments: json.RawMessage(`{"path":"main.go","pattern":"flag."}`)}); got != "main.go flag." {
		t.Fatalf("object args summary = %q", got)
	}
	if got := callArgs(session.ToolCall{Arguments: json.RawMessage(`"{\"path\":\"main.go\",\"pattern\":\"flag.\"}"`)}); got != "main.go flag." {
		t.Fatalf("doubly-encoded args summary = %q", got)
	}
}

func TestCallArgsCollapsesMultilineCommandToOneLine(t *testing.T) {
	got := callArgs(session.ToolCall{Arguments: json.RawMessage(`{"command":"cd /tmp && python3 - <<'EOF'\n# Generate XMLs\nimport subprocess, os\nEOF"}`)})
	if strings.ContainsAny(got, "\n\r\t") {
		t.Fatalf("multiline command survived single-lining: %q", got)
	}
	if !strings.HasPrefix(got, "cd /tmp && python3 - <<'EOF'") {
		t.Fatalf("summary lost its first line: %q", got)
	}
	if strings.Contains(got, "Generate XMLs") {
		t.Fatalf("summary kept lines past the first: %q", got)
	}
}

// A tool row is one line with its command preview intact. The transcript row
// budget depends on it, and a multiline command must never break the row.
func TestToolRowStaysSingleLineWithItsPreview(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(80)
	summary := callArgs(session.ToolCall{Arguments: json.RawMessage(`{"command":"cd /tmp && python3 - <<'EOF'\n# Generate XMLs\nimport os"}`)})
	got := m.renderItem(item{kind: kindTool, text: "bash", summary: summary})
	if lines := strings.Split(stripANSI(got), "\n"); len(lines) != 1 {
		t.Fatalf("tool row split into %d lines: %q", len(lines), stripANSI(got))
	}
	if !strings.Contains(stripANSI(got), "cd /tmp && python3") {
		t.Fatalf("tool row lost its command preview: %q", stripANSI(got))
	}
}

func TestSearchHighlightsLandOnMatchingLines(t *testing.T) {
	m, _, _, _, _ := exportSearchMain(t)
	m.showReason = false
	m.renders()

	m, _ = typeCommand(m, ":search zircon")
	if !m.searchMode || !m.searchReady || m.searchCount != 3 {
		t.Fatalf("search state = mode %v ready %v count %d", m.searchMode, m.searchReady, m.searchCount)
	}
	matched, selected := 0, 0
	for _, line := range strings.Split(m.vp.GetContent(), "\n") {
		if !strings.Contains(strings.ToLower(stripANSI(line)), "zircon") {
			if strings.Contains(line, "48;2;122;162;247") || strings.Contains(line, "48;2;59;52;36") {
				t.Fatalf("highlight leaked onto a non-matching line: %q", stripANSI(line))
			}
			continue
		}
		matched++
		if strings.Contains(line, "48;2;122;162;247") {
			selected++
		}
	}
	if matched != 3 {
		t.Fatalf("matching lines = %d, want 3", matched)
	}
	if selected != 1 {
		t.Fatalf("selected-match lines = %d, want 1", selected)
	}
}

func TestSearchSpansHandleWideCharacters(t *testing.T) {
	base := dim.Render("あいうえお after")
	spans := findSearchSpans(base, "after")
	if len(spans) != 1 {
		t.Fatalf("spans = %+v, want 1", spans)
	}
	// Five wide characters (2 cells each) plus a space precede the match.
	if spans[0].line != 0 || spans[0].start != 11 || spans[0].end != 16 {
		t.Fatalf("span = %+v, want line 0 cells 11-16", spans[0])
	}
	out := applySearchSpans(base, spans, 0)
	if stripANSI(out) != stripANSI(base) {
		t.Fatal("highlighting changed the visible text")
	}
	if !strings.Contains(out, "48;2;122;162;247") {
		t.Fatal("selected match was not visibly highlighted")
	}
}

func TestTypingAppliesSearchWithoutEnter(t *testing.T) {
	m, _, _, _, _ := exportSearchMain(t)
	m.showReason = false
	m.renders()

	m, _ = typeCommand(m, ":search")
	for _, r := range "zirc" {
		m, _ = m.Update(tea.KeyPressMsg{Code: r})
	}
	if !m.searchMode || !m.searchReady || m.searchCount == 0 {
		t.Fatalf("typed query did not highlight live: ready %v count %d", m.searchReady, m.searchCount)
	}
}

func TestUpOnFreshQuerySelectsPreviousMatch(t *testing.T) {
	m, _, _, _, _ := exportSearchMain(t)
	m.showReason = false
	m.renders()

	m, _ = typeCommand(m, ":search zircon")
	m.searchReady = false
	m.searchIndex = 0
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyUp})
	if !m.searchReady || m.searchIndex != 0 {
		t.Fatalf("up = ready %v index %d, want single-match index 0", m.searchReady, m.searchIndex)
	}
}

func TestEnterIsNoopInSearchAndHintAdvertisesArrows(t *testing.T) {
	m, _, _, _, _ := exportSearchMain(t)
	m.showReason = false
	m.renders()

	m, _ = typeCommand(m, ":search zircon")
	if !m.searchReady || m.searchCount != 3 {
		t.Fatalf("search state = ready %v count %d, want 3", m.searchReady, m.searchCount)
	}
	if !strings.Contains(m.notice, "up/down") {
		t.Fatalf("search hint = %q, want up/down", m.notice)
	}
	if strings.Contains(m.notice, "match ") || strings.Contains(m.notice, "navigate") ||
		strings.Contains(m.notice, "enter next") || strings.Contains(m.notice, "shift+enter") {
		t.Fatalf("search hint still verbose: %q", m.notice)
	}
	before := m.searchIndex
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.searchMode || m.searchIndex != before {
		t.Fatalf("enter in search = mode %v index %d, want mode true index %d", m.searchMode, m.searchIndex, before)
	}
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	if !m.searchMode || m.searchIndex != before {
		t.Fatalf("shift+enter in search = mode %v index %d, want mode true index %d", m.searchMode, m.searchIndex, before)
	}
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.searchIndex != (before+1)%m.searchCount {
		t.Fatalf("down index = %d, want %d", m.searchIndex, (before+1)%m.searchCount)
	}
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.searchIndex != before {
		t.Fatalf("up index = %d, want %d", m.searchIndex, before)
	}
}

func TestEscapeClearsBakedInHighlights(t *testing.T) {
	m, _, _, _, _ := exportSearchMain(t)
	m.showReason = false
	m.renders()

	m, _ = typeCommand(m, ":search zircon")
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.searchMode || m.searchReady {
		t.Fatal("escape did not close search")
	}
	if got := m.vp.GetContent(); strings.Contains(got, "48;2;122;162;247") || strings.Contains(got, "48;2;59;52;36") {
		t.Fatal("highlight escapes survived closing search")
	}
}

func TestAnimationTickLeavesViewportContentAlone(t *testing.T) {
	m := scrollableMain(t)
	m.main.streaming = true
	m.main.live = []item{{kind: kindAsst, text: "streaming line"}}
	m.main.renders()
	before := m.main.vp.GetContent()
	offset := m.main.vp.YOffset()

	updated, _ := m.Update(animationTickMsg{})
	m = updated.(Model)
	if got := m.main.vp.GetContent(); got != before {
		t.Fatal("animation tick rebuilt the transcript content")
	}
	if m.main.vp.YOffset() != offset || m.main.follow {
		t.Fatalf("animation tick moved the viewport: offset %d follow %v", m.main.vp.YOffset(), m.main.follow)
	}
}

// Every user-bubble row fills the band exactly. Short rows and overflowing
// rows are both visible defects; the exact padding itself is pinned by the
// thinking golden rather than asserted here.
func TestUserBubbleRowsFillTheBand(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(40)
	got := m.renderItem(item{kind: kindUser, text: strings.Repeat("word ", 30)})
	lines := strings.Split(got, "\n")
	if len(lines) < 3 {
		t.Fatalf("user bubble has %d rows, want at least 3", len(lines))
	}
	for i, line := range lines {
		if width := lipgloss.Width(line); width != m.vp.Width() {
			t.Fatalf("user bubble row %d width = %d, want %d", i, width, m.vp.Width())
		}
	}
}

// A long code line wraps inside the thinking band instead of escaping it.
func TestThinkingCodeWrapStaysInsideBand(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(40)
	m.mdThk, _ = arkenThinkingRenderer(max(1, m.vp.Width()-2))
	long := "func selectRetrievalChunks(query string, candidates []ScoredChunk) ([]ScoredChunk, int) {"
	got := m.renderItem(item{kind: kindReason, open: true,
		text: "before\n```go\n" + long + "\n```\nafter"})
	rows, _, _, _ := markdownRows(got, m.vp.Width())
	// Five source lines, but the long code line must wrap inside its band.
	if len(rows) <= 5 {
		t.Fatalf("long thinking code line did not wrap: %d rows", len(rows))
	}
	for i, line := range rows {
		plain := stripANSI(line)
		if strings.TrimSpace(plain) == "" {
			continue
		}
		if width := lipgloss.Width(line); width > m.vp.Width() {
			t.Fatalf("thinking row %d width = %d, want at most %d: %q", i, width, m.vp.Width(), plain)
		}
		if i == 0 {
			if !strings.HasPrefix(plain, "\u25be ") {
				t.Fatalf("thinking first row lost its arrow: %q", plain)
			}
			continue
		}
		if !strings.HasPrefix(plain, "  ") {
			t.Fatalf("thinking row %d escapes the band: %q", i, plain)
		}
	}
}

// Thinking gets real Markdown: markers are consumed, fence contents stay
// literal, and no prose is lost. Colour, emphasis attributes and the code
// chip live in the thinking golden, not as escape sequences here.
func TestThinkingRendersMarkdownWithoutRawMarkers(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(60)
	m.mdThk, _ = arkenThinkingRenderer(max(1, m.vp.Width()-2))
	got := m.renderItem(item{kind: kindReason, open: true,
		text: "## The gate\nThis is **bold** and *ital* with `code` here\n```go\n**not bold** and # not head\n```\na*b and 2*3*4 stay raw"})
	plain := stripANSI(got)
	for _, raw := range []string{"##", "**bold**", "*ital*", "`code`", "a*b", "2*3*4"} {
		if strings.Contains(plain, raw) {
			t.Fatalf("thinking kept raw marker %q:\n%s", raw, plain)
		}
	}
	if !strings.Contains(plain, "The gate") || !strings.Contains(plain, "not bold") {
		t.Fatalf("thinking text went missing:\n%s", plain)
	}
	// Markers inside the fence stay literal; intraword stars are emphasis per
	// CommonMark, so they dissolve like any other marker. Over-eager
	// formatting must not swallow the fenced text.
	for _, raw := range []string{"**not bold**", "# not head"} {
		if !strings.Contains(plain, raw) {
			t.Fatalf("over-eager formatting swallowed %q:\n%s", raw, plain)
		}
	}
}

// Open thinking leaves air before the answer, and live rows separate exactly
// the way settled ones do.
func TestThinkingAndAnswerKeepAir(t *testing.T) {
	m := mainScreen{showReason: true}
	m.items = []item{
		{kind: kindReason, text: "first thought", open: true},
		{kind: kindAsst, text: "answer"},
	}
	m.vp.SetWidth(40)
	m.renders()
	lines := strings.Split(stripANSI(m.vp.GetContent()), "\n")
	thought, answer := rowWith(lines, "first thought"), rowWith(lines, "answer")
	if thought < 0 || answer < 0 {
		t.Fatalf("transcript lost rows:\n%s", strings.Join(lines, "\n"))
	}
	if answer-thought < 2 {
		t.Fatal("open thinking runs straight into the answer with no air")
	}

	live := mainScreen{showReason: true}
	live.localUser = "live query"
	live.live = []item{
		{kind: kindReason, text: "live thought", open: true},
		{kind: kindAsst, text: "live answer"},
	}
	live.vp.SetWidth(40)
	live.renders()
	llines := strings.Split(stripANSI(live.vp.GetContent()), "\n")
	query, lthought, lanswer := rowWith(llines, "live query"), rowWith(llines, "live thought"), rowWith(llines, "live answer")
	if query < 0 || lthought < 0 || lanswer < 0 {
		t.Fatalf("live transcript lost rows:\n%s", strings.Join(llines, "\n"))
	}
	if lthought-query < 2 || lanswer-lthought < 2 {
		t.Fatal("live rows are glued without separators")
	}
}

func TestRepliesStartAtTheTranscriptEdge(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(76)
	m.md, _ = arkenMarkdownRenderer(72)
	got := stripANSI(m.renderMarkdown("Let me check the current flag block."))
	for _, line := range strings.Split(got, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, " ") {
			t.Fatalf("reply indented away from the edge: %q", line)
		}
	}
}

func TestLiveBlocksKeepArrivalOrderAroundToolCalls(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	updated, _ := m.Update(eventMsg{ev: eventFor(agent.EventTurnStarted, "fix the flag")})
	m = updated.(Model)
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventReasoning, Text: "first thought"})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "let me check"})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventToolCall, Tool: "read", CallID: "c1", Arguments: json.RawMessage(`{"path":"a.go"}`)})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventToolResult, Tool: "read", CallID: "c1", Summary: "file contents"})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventReasoning, Text: "second thought"})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "now the fix"})
	body := m.main.renderBody()

	var order []itemKind
	for _, it := range m.main.live {
		order = append(order, it.kind)
	}
	want := []itemKind{kindReason, kindAsst, kindTool, kindReason, kindAsst}
	if len(order) != len(want) {
		t.Fatalf("live block order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("live block order = %v, want %v", order, want)
		}
	}

	lines := strings.Split(stripANSI(body), "\n")
	pos := map[string]int{}
	for i, line := range lines {
		for _, needle := range []string{"first thought", "let me check", "read", "second thought", "now the fix"} {
			if strings.Contains(line, needle) {
				if _, seen := pos[needle]; !seen {
					pos[needle] = i
				}
			}
		}
	}
	seq := []string{"first thought", "let me check", "read", "second thought", "now the fix"}
	for i := 1; i < len(seq); i++ {
		if pos[seq[i-1]] >= pos[seq[i]] {
			t.Fatalf("live rows out of arrival order: %v\n%s", pos, strings.Join(lines, "\n"))
		}
	}
	// Air between blocks is uniform: exactly one blank separates any two
	// blocks, and nothing stacks above a tool row. Blank means
	// whitespace-only: lipgloss pads separators and glamour pads content to
	// full width, so a visual blank is spaces, not "".
	isBlank := func(i int) bool { return strings.TrimSpace(lines[i]) == "" }
	if !isBlank(pos["read"]-1) || isBlank(pos["read"]-2) {
		t.Fatalf("stacked blanks above the tool row:\n%s", strings.Join(lines, "\n"))
	}
	if !isBlank(pos["read"]+1) || isBlank(pos["read"]+2) {
		t.Fatalf("the tool row is not separated from what follows by one blank:\n%s", strings.Join(lines, "\n"))
	}
}

func TestLiveTextAfterToolDoesNotJoinThePreviousBlock(t *testing.T) {
	m, _, _ := routedMain(t)
	updated, _ := m.Update(eventMsg{ev: eventFor(agent.EventTurnStarted, "work")})
	m = updated.(Model)
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "before the call"})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventToolCall, Tool: "bash", CallID: "c1", Arguments: json.RawMessage(`{"command":"ls"}`)})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventToolResult, Tool: "bash", CallID: "c1", Summary: "ok"})
	streamAfterTool := m.main.stream
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "after the call"})

	if m.main.stream == streamAfterTool {
		t.Fatal("a new live block after a tool reused the previous block's Markdown cache")
	}
	body := stripANSI(m.main.renderBody())
	if !strings.Contains(body, "before the call") || !strings.Contains(body, "after the call") {
		t.Fatalf("live blocks lost text:\n%s", body)
	}
	lines := strings.Split(body, "\n")
	if strings.TrimSpace(lines[len(lines)-1]) == "" {
		t.Fatalf("a trailing separator leaves air above the live edge:\n%s", body)
	}
}

func TestFoldClickTracksStreamedReasoningBlock(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	updated, _ := m.Update(eventMsg{ev: eventFor(agent.EventTurnStarted, "think about it")})
	m = updated.(Model)
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventReasoning, Text: "streamed thought one\nstreamed thought two"})
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "the streamed answer"})

	// The click map must come from what is on screen: fold via the actual
	// rendered position of the live reasoning block.
	target := -1
	for _, b := range m.main.blocks {
		if b.live && b.kind == kindReason {
			target = b.start
		}
	}
	if target < 0 {
		t.Fatal("no live reasoning block in the render map")
	}
	if !m.main.toggleReasonAt(2, target+1) { // +1 for the View top margin, X 2 is the arrow cell
		t.Fatal("click on streamed reasoning did not fold it")
	}
	if m.main.live[0].open {
		t.Fatal("streamed reasoning stayed open after fold")
	}
}

func singleBlankAround(lines []string, idx int, what string, t *testing.T) {
	t.Helper()
	isBlank := func(i int) bool {
		if i < 0 || i >= len(lines) {
			return false
		}
		return strings.TrimSpace(lines[i]) == ""
	}
	if !isBlank(idx-1) || isBlank(idx-2) {
		t.Fatalf("no single blank above %s:\n%s", what, strings.Join(lines, "\n"))
	}
	if !isBlank(idx+1) || isBlank(idx+2) {
		t.Fatalf("no single blank below %s:\n%s", what, strings.Join(lines, "\n"))
	}
}

// A tool row is separated from what precedes and follows it by exactly one
// blank line, in live and settled rendering alike. Stacked and missing
// separators were real rendering bugs, and padded source text must not add
// more air.
func TestToolRowKeepsOneBlankOfAir(t *testing.T) {
	tool := item{kind: kindTool, text: "read", summary: "a.go"}
	for _, tc := range []struct {
		name  string
		items []item
	}{
		{"plain thinking", []item{
			{kind: kindReason, text: "settled thought", open: true}, tool,
			{kind: kindAsst, text: "done"}}},
		{"padded thinking", []item{
			{kind: kindReason, text: "\n\npadded thought\n\n", open: true}, tool,
			{kind: kindAsst, text: "done"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mainScreen{showReason: true}
			m.vp.SetWidth(60)
			m.md, _ = arkenMarkdownRenderer(56)
			m.items = tc.items
			m.renders()
			lines := strings.Split(stripANSI(m.vp.GetContent()), "\n")
			idx := rowWith(lines, "✓ read")
			if idx < 0 {
				t.Fatalf("tool row missing:\n%s", strings.Join(lines, "\n"))
			}
			singleBlankAround(lines, idx, "settled tool row", t)
		})
	}
	t.Run("live", func(t *testing.T) {
		m, _, _ := routedMain(t)
		m.main.showReason = true
		updated, _ := m.Update(eventMsg{ev: eventFor(agent.EventTurnStarted, "work")})
		m = updated.(Model)
		m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "para one\n\npara two"})
		m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventToolCall, Tool: "read", CallID: "c1", Arguments: json.RawMessage(`{"path":"a.go"}`)})
		m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventToolResult, Tool: "read", CallID: "c1", Summary: "ok"})
		m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventReasoning, Text: "\n\nlive padded thought\n\n"})
		m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "done"})
		lines := strings.Split(stripANSI(m.main.renderBody()), "\n")
		idx := rowWith(lines, "✓ read")
		if idx < 0 {
			t.Fatalf("live tool row missing:\n%s", strings.Join(lines, "\n"))
		}
		singleBlankAround(lines, idx, "live tool row", t)
	})
}

func rowWith(lines []string, needle string) int {
	for i, line := range lines {
		if strings.Contains(line, needle) {
			return i
		}
	}
	return -1
}

func TestOpenReasoningFoldsOnlyFromTheArrow(t *testing.T) {
	m := mainScreen{showReason: true, items: []item{
		{kind: kindReason, text: "line one\nline two", open: true},
		{kind: kindAsst, text: "answer"},
	}}
	m.height = 24
	m.vp.SetWidth(40)
	m.renders()
	// Screen X maps to content columns past the left margin of 2: X 2 is
	// the arrow cell, X 3 its trailing space, X 10 is prose.
	if m.toggleReasonAt(10, 1) {
		t.Fatal("click on thinking prose folded the block")
	}
	if !m.items[0].open {
		t.Fatal("prose click folded the block it must leave alone")
	}
	if m.toggleReasonAt(2, 2) {
		t.Fatal("click on a continuation row folded the block")
	}
	if !m.items[0].open {
		t.Fatal("continuation-row click folded the block it must leave alone")
	}
	if !m.toggleReasonAt(3, 1) {
		t.Fatal("click on the arrow's trailing space did not fold it")
	}
	if m.items[0].open {
		t.Fatal("arrow click left the block open")
	}
}

func TestFoldedStubUnfoldsFromAnywhereOnItsRow(t *testing.T) {
	m := mainScreen{showReason: true, items: []item{
		{kind: kindReason, text: "hidden thought", open: false},
		{kind: kindAsst, text: "answer"},
	}}
	m.vp.SetWidth(40)
	m.renders()
	if !m.toggleReasonAt(10, 1) {
		t.Fatal("click on the folded stub did not unfold it")
	}
	if !m.items[0].open {
		t.Fatal("stub click left the block folded")
	}
}

func TestLiveReasoningFoldsOnlyFromTheArrow(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.showReason = true
	m.main.live = []item{{kind: kindReason, text: "live one\nlive two", open: true}}
	m.main.renders()
	if m.main.toggleReasonAt(10, 1) {
		t.Fatal("click on live thinking prose folded the block")
	}
	if !m.main.live[0].open {
		t.Fatal("live prose click folded the block it must leave alone")
	}
	if !m.main.toggleReasonAt(2, 1) {
		t.Fatal("click on the live arrow did not fold it")
	}
	if m.main.live[0].open {
		t.Fatal("live arrow click left the block open")
	}
}

func TestWrappedSpacesKeepFollowingRowMap(t *testing.T) {
	app, _, _ := routedMain(t)
	m := app.main
	m.vp.SetWidth(8)
	m.items = []item{{id: "first", kind: kindOutcome, text: "123456  "}, {id: "second", kind: kindTool, text: "read", open: true, result: "body"}}
	m.renderBody()
	l := m.layout
	if len(l.lines) != len(l.soft) || len(l.lines) != len(l.insets) || l.insets[l.blocks[1].start+2] != 4 {
		t.Fatalf("wrapped edge shifted tool content: %q, insets %v", l.plain, l.insets)
	}
}
