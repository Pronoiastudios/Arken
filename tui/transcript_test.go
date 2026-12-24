package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"harness/agent"
	"harness/session"

	"charm.land/lipgloss/v2"
)

func TestTranscriptPreservesMultilinePromptAndMatchesToolResultsByID(t *testing.T) {
	tr := &session.Transcript{Entries: []session.Entry{
		{Type: session.EntryMessage, ID: "u", Message: &session.MessagePayload{Role: "user", Text: "first line\nsecond line"}},
		{Type: session.EntryMessage, ID: "a", ParentID: "u", Message: &session.MessagePayload{
			Role: "assistant",
			ToolCalls: []session.ToolCall{
				{ID: "one", Name: "read", Arguments: json.RawMessage(`{"path":"one"}`)},
				{ID: "two", Name: "read", Arguments: json.RawMessage(`{"path":"two"}`)},
			},
		}},
		{Type: session.EntryMessage, ID: "r1", ParentID: "a", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "one", Text: "first result"}},
		{Type: session.EntryMessage, ID: "r2", ParentID: "r1", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "two", Text: "second result"}},
	}}
	tr.LeafID = "r2"
	tr.HasLeaf = true

	items := buildItems(tr)
	if items[0].text != "first line\nsecond line" {
		t.Fatalf("multiline user prompt was truncated: %q", items[0].text)
	}
	if items[1].callID != "one" || items[1].summary != "one" || items[1].result != "first result" {
		t.Fatalf("first result attached to wrong tool: %+v", items[1])
	}
	if items[2].callID != "two" || items[2].summary != "two" || items[2].result != "second result" {
		t.Fatalf("second result attached to wrong tool: %+v", items[2])
	}
}

func TestTranscriptKeepsToolRowsWithReusedProviderIDs(t *testing.T) {
	tr := &session.Transcript{LeafID: "r2", HasLeaf: true, Entries: []session.Entry{
		{Type: session.EntryMessage, ID: "a1", Message: &session.MessagePayload{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "reused", Name: "read"}}}},
		{Type: session.EntryMessage, ID: "r1", ParentID: "a1", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "reused", Text: "first result"}},
		{Type: session.EntryMessage, ID: "a2", ParentID: "r1", Message: &session.MessagePayload{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "reused", Name: "grep"}}}},
		{Type: session.EntryMessage, ID: "r2", ParentID: "a2", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "reused", Text: "second result"}},
	}}
	items := buildItems(tr)
	if len(items) != 2 || items[0].id == items[1].id || items[0].result != "first result" || items[1].result != "second result" {
		t.Fatalf("tool rows collided or lost a result: %+v", items)
	}
}

func TestStoredReasoningPrecedesAssistantAnswer(t *testing.T) {
	tr := &session.Transcript{Entries: []session.Entry{{
		Type: session.EntryMessage,
		ID:   "a",
		Message: &session.MessagePayload{
			Role: "assistant",
			Text: "the answer",
		},
		RawResponse: json.RawMessage(`{"reasoning":"the thought"}`),
	}}}
	tr.LeafID = "a"
	tr.HasLeaf = true

	items := buildItems(tr)
	if len(items) != 2 || items[0].kind != kindReason || items[1].kind != kindAsst {
		t.Fatalf("assistant turn order = %+v, want reasoning then answer", items)
	}
}

func TestUserBubbleFillsViewportWidth(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(76)

	got := m.renderItem(item{kind: kindUser, text: "short prompt"})
	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("user bubble has %d rows, want 3", len(lines))
	}
	for i, line := range lines {
		if width := lipgloss.Width(line); width != m.vp.Width() {
			t.Fatalf("user bubble row %d width = %d, want viewport width %d", i, width, m.vp.Width())
		}
		if !strings.Contains(line, "48;2;58;63;82") {
			t.Fatalf("user bubble row %d does not carry its background", i)
		}
	}
	if plain := stripANSI(got); strings.Contains(plain, "›") || !strings.Contains(plain, "  short prompt") {
		t.Fatalf("viewport bubble retained the editor prompt or lost inner padding: %q", plain)
	}
}

func TestToolRowKeepsCallTargetAndUsesOneErrorMark(t *testing.T) {
	m := mainScreen{}
	got := stripANSI(m.renderItem(item{
		kind: kindTool, text: "read", summary: "TUI-SMOKE.txt",
		result: "error: permission denied", err: true,
	}))
	if !strings.Contains(got, "TUI-SMOKE.txt") || strings.Contains(got, "✗ error") {
		t.Fatalf("tool row replaced its call target or duplicated the failure mark: %q", got)
	}
	if strings.Count(got, "✗") != 1 || !strings.Contains(got, "permission denied") {
		t.Fatalf("tool failure row is ambiguous: %q", got)
	}
	if !strings.HasPrefix(got, "▸ ✗") {
		t.Fatalf("tool row left the transcript column: %q", got)
	}
}

func TestBashToolRowShowsFailedExitWithOutputCollapsedOrExpanded(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(55)
	call := item{
		kind: kindTool, text: "bash", summary: "printf " + strings.Repeat("x", 100),
		result: "partial output\n[bash exit=7 truncated=false]",
	}
	for _, open := range []bool{false, true} {
		call.open = open
		got := stripANSI(m.renderItem(call))
		header, _, _ := strings.Cut(got, "\n")
		if !strings.Contains(header, "✗ bash  exit 7") {
			t.Fatalf("open=%t: exit status missing from header %q", open, header)
		}
		if strings.Contains(got, "partial output") != open {
			t.Fatalf("open=%t: incorrect output visibility: %q", open, got)
		}
	}
	for _, result := range []string{"success", "partial output\n[bash exit=0 truncated=true]"} {
		call.result = result
		got := stripANSI(m.renderItem(call))
		if !strings.Contains(got, "✓ bash") {
			t.Fatalf("exit zero should retain the success mark: %q", got)
		}
	}
}

func TestFooterFitsViewportAndShowsActualReasoningEffort(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/a/very/long/path/that/must/be/clipped", "footer", "openai/gpt-5.6-luna")
	if err != nil {
		t.Fatal(err)
	}
	m := mainScreen{
		svc: agent.NewService(testAgent(t, store)), sessID: meta.ID,
		cwd: "/a/very/long/path/that/must/be/clipped", model: "openai/gpt-5.6-luna",
		reasoningEffort: "medium", showReason: true,
	}
	m.vp.SetWidth(69)
	got := m.footer()
	if lipgloss.Width(got) != m.vp.Width() {
		t.Fatalf("footer width = %d, want %d: %q", lipgloss.Width(got), m.vp.Width(), stripANSI(got))
	}
	plain := stripANSI(got)
	if !strings.Contains(plain, "[medium]") || !strings.Contains(plain, "$0.00") {
		t.Fatalf("footer lost reasoning effort or spend: %q", plain)
	}
}

func TestBusyMovesAndYoloBadgeCarriesIt(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := agent.NewService(testAgent(t, store))
	m := mainScreen{svc: svc, streaming: true, yolo: true, model: "model/x"}
	firstBusy := stripANSI(m.stateCluster(false))
	m.animFrame++
	secondBusy := stripANSI(m.stateCluster(false))
	if firstBusy == secondBusy {
		t.Fatalf("busy indicator is static: %q", firstBusy)
	}
	m.animFrame = 0
	firstFooter := m.footer()
	m.animFrame++
	secondFooter := m.footer()
	identity := func(footer string) string {
		if i := strings.Index(footer, gapZone); i >= 0 {
			return footer[:i]
		}
		return footer
	}
	firstIdentity := identity(firstFooter)
	if !strings.Contains(stripANSI(firstIdentity), "*") {
		t.Fatal("armed yolo shows no badge asterisk")
	}
	if strings.Contains(stripANSI(firstIdentity), "yolo") {
		t.Fatalf("the yolo word leaked beside the badge: %q", stripANSI(firstIdentity))
	}
	if firstIdentity != identity(secondFooter) {
		t.Fatal("the yolo badge blinks; the law says it must not")
	}
	if firstFooter == secondFooter {
		t.Fatal("the busy spinner stopped moving")
	}
}

func TestPerTurnTokenLineDoesNotRoundSmallTurnsToZero(t *testing.T) {
	got := perTurnTokens(agent.TurnUsage{Input: 987, Output: 43, Reasoning: 12, CacheRead: 400, CacheReadKnown: true})
	for _, want := range []string{"987 tok in", "43 tok out", "12 reasoning", "cache 40.5%"} {
		if !strings.Contains(got, want) {
			t.Fatalf("per-turn line %q missing %q", got, want)
		}
	}
}

func TestPerTurnCacheReporting(t *testing.T) {
	for _, tc := range []struct {
		usage agent.TurnUsage
		want  string
	}{
		{agent.TurnUsage{Input: 100}, "cache unreported"},
		{agent.TurnUsage{Input: 100, CacheReadKnown: true}, "cache 0.0%"},
		{agent.TurnUsage{Input: 100, CacheRead: 50}, "cache partly unreported"},
		{agent.TurnUsage{Input: 100, CacheRead: 50, CacheReadKnown: true}, "cache 50.0%"},
		{agent.TurnUsage{Input: 10000, CacheRead: 9990, CacheReadKnown: true}, "cache 99.9%"},
		{agent.TurnUsage{Input: 10000, CacheRead: 9991, CacheReadKnown: true}, "cache >99.9%"},
		{agent.TurnUsage{Input: 10000, CacheRead: 9999, CacheReadKnown: true}, "cache >99.9%"},
		{agent.TurnUsage{Input: 10000, CacheRead: 10000, CacheReadKnown: true}, "cache 100%"},
	} {
		if got := perTurnTokens(tc.usage); !strings.Contains(got, tc.want) {
			t.Fatalf("%+v: got %q, want %q", tc.usage, got, tc.want)
		}
	}
}

func TestReasoningBlockFoldsWithoutHidingItsNeighbors(t *testing.T) {
	m := mainScreen{showReason: true, items: []item{
		{kind: kindReason, text: "first thought", open: true},
		{kind: kindAsst, text: "answer"},
		{kind: kindReason, text: "second thought", open: true},
	}}
	m.vp.SetWidth(40)
	m.renders()
	// Screen X 2 is the arrow cell: left margin 2 plus content column 0.
	if !m.toggleReasonAt(2, 1) {
		t.Fatal("click on first reasoning row did not fold it")
	}
	if m.items[0].open || !m.items[2].open {
		t.Fatalf("fold was not block-local: %+v", m.items)
	}
}

func TestReasoningWrapsInsideViewport(t *testing.T) {
	m := mainScreen{}
	m.vp.SetWidth(32)
	m.md, _ = arkenMarkdownRenderer(max(1, m.vp.Width()-4))
	m.mdThk, _ = arkenThinkingRenderer(max(1, m.vp.Width()-2))
	got := m.renderItem(item{kind: kindReason, text: strings.Repeat("reasoning ", 8), open: true})
	for i, line := range strings.Split(got, "\n") {
		if width := lipgloss.Width(line); width > m.vp.Width() {
			t.Fatalf("reasoning row %d width = %d, viewport = %d", i, width, m.vp.Width())
		}
		if i > 0 && !strings.HasPrefix(stripANSI(line), "  ") {
			t.Fatalf("reasoning continuation left its inset: %q", stripANSI(line))
		}
	}
}

func TestEmptyComposerIsActiveWithoutPlaceholderText(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "composer", "stealth/ox-alpha")
	if err != nil {
		t.Fatal(err)
	}
	m := newMainScreen(testConfig(), store, agent.NewService(testAgent(t, store)), meta.ID, meta.Model)
	got := stripANSI(m.inputLine())
	if strings.Contains(got, "type a message") || !strings.Contains(got, "›") {
		t.Fatalf("empty composer is not visibly empty and active: %q", got)
	}
}

func TestSubCentSpendDoesNotRenderAsZero(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "cost")
	if err != nil {
		t.Fatal(err)
	}
	entry := session.Entry{
		Type: session.EntryMessage, ID: "a", Message: &session.MessagePayload{Role: "assistant", Text: "x"},
		RawResponse: json.RawMessage(`{"usage":{"cost":0.0023}}`),
	}
	if err := store.Append(meta.ID, entry); err != nil {
		t.Fatal(err)
	}
	m := newMainScreen(testConfig(), store, agent.NewService(testAgent(t, store)), meta.ID, meta.Model)
	if got := stripANSI(m.spendText()); got != "$0.0023" {
		t.Fatalf("sub-cent spend = %q", got)
	}
}

func TestResumedPartialTurnKeepsAccountingWithoutTransientMarker(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "cost")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []session.Entry{
		{
			Type: session.EntryMessage, ID: "a", Message: &session.MessagePayload{Role: "assistant", Text: "x"},
			RawResponse: json.RawMessage(`{"partial":true}`),
		},
		{
			Type: session.EntryMessage, ID: "b", Message: &session.MessagePayload{Role: "assistant", Text: "y"},
			RawResponse: json.RawMessage(`{"usage":{"cost":0.12}}`),
		},
	} {
		if err := store.Append(meta.ID, entry); err != nil {
			t.Fatal(err)
		}
	}
	m := newMainScreen(testConfig(), store, agent.NewService(testAgent(t, store)), meta.ID, meta.Model)
	if got := stripANSI(m.spendText()); got != "$0.12" || m.costMissing != 1 {
		t.Fatalf("resumed spend = %q, want known total and retained missing accounting", got)
	}
}

func TestRecoveredCostRefreshPreservesLiveTurn(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "cost refresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendToBranch(meta.ID, session.Entry{
		Type: session.EntryMessage, ID: "partial", Message: &session.MessagePayload{Role: "assistant", Text: "partial"},
		RawResponse: json.RawMessage(`{"generation_id":"gen-partial","partial":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	m := newMainScreen(testConfig(), store, agent.NewService(testAgent(t, store)), meta.ID, meta.Model)
	if stripANSI(m.spendText()) != "$0.00" || m.costMissing != 1 {
		t.Fatal("resumed accounting lost missing cost or restored transient marker")
	}
	m.streaming, m.turnID, m.localUser = true, "new-turn", "next question"
	m.live = []item{{id: "new-answer", kind: kindAsst, text: "still streaming"}}
	m.perm = &permDialog{tool: "bash"}
	if err := store.Append(meta.ID, session.Entry{Type: session.EntryProviderUsage, ID: "recovered", TargetID: "partial",
		RawResponse: json.RawMessage(`{"generation_id":"gen-partial","usage":{"cost":0.02}}`),
	}); err != nil {
		t.Fatal(err)
	}
	m, _ = m.Update(costRefreshMsg{session: meta.ID})
	if stripANSI(m.spendText()) != "$0.02" || !m.streaming || m.turnID != "new-turn" || m.localUser != "next question" || len(m.live) != 1 || m.live[0].text != "still streaming" || m.perm == nil {
		t.Fatal("cost refresh lost the charge or disturbed the active turn")
	}
}

func TestReasoningDetailsRemainReadableWithoutLegacyReasoningText(t *testing.T) {
	raw := json.RawMessage(`{"reasoning_details":[{"type":"reasoning.text","text":"inspect "},{"type":"reasoning.text","text":"carefully"},{"type":"reasoning.encrypted","data":"opaque"}]}`)
	if got := reasoningFromRaw(raw); got != "inspect carefully" {
		t.Fatalf("reasoning details rendered as %q", got)
	}
}

func TestFailedWebPreviewKeepsRetryGuidanceBehindArrow(t *testing.T) {
	m := contractMain(t)
	const detail = "give only one of query, url, or fetch_ref"
	args := json.RawMessage(`{"query":"Inkling 2","url":"stray-url","fetch_ref":"stray-id"}`)
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventToolCall, Tool: "web", CallID: "a", Arguments: args})
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventToolResult, Tool: "web", CallID: "a", IsError: true, Text: "error: " + detail})
	if got := stripANSI(m.renderBody()); !strings.Contains(got, "✗ web  Inkling 2") || strings.Contains(got, "stray") || strings.Contains(got, "give only") {
		t.Fatalf("compact row: %q", got)
	}
	m.live[0].open = true
	if got := stripANSI(m.renderBody()); !strings.Contains(got, detail) || !strings.Contains(got, "stray-url") || !strings.Contains(got, "stray-id") {
		t.Fatalf("expanded call: %q", got)
	}
}
