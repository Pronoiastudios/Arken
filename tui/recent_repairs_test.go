package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/agent"
	"harness/session"

	tea "charm.land/bubbletea/v2"
)

func routedRawSession(t *testing.T, id, raw string) Model {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, id+".jsonl"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	m := New(testConfig(), store, ag)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updated.(Model)
	updated, _ = m.Update(navMsg{to: screenMain, sess: id, model: "stealth/ox-alpha"})
	return updated.(Model)
}

func TestRootResumeRestoresStoredReasoning(t *testing.T) {
	raw := `{"type":"session","version":1,"id":"reason00","timestamp":"2026-08-29T00:00:00Z","cwd":"/tmp","title":"reasoning","model":"stealth/ox-alpha"}
{"type":"message","id":"u1","parentId":"","timestamp":"2026-08-29T00:00:01Z","message":{"role":"user","text":"inspect it"}}
{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-08-29T00:00:02Z","message":{"role":"assistant","text":"I will inspect it.","toolCalls":[{"id":"tc1","name":"read","arguments":{"path":"main.go"}}]},"rawResponse":{"reasoning":"stored first-pass reasoning"}}
{"type":"message","id":"tr1","parentId":"a1","timestamp":"2026-08-29T00:00:03Z","message":{"role":"toolResult","toolCallId":"tc1","text":"package main","isError":false}}
{"type":"message","id":"a2","parentId":"tr1","timestamp":"2026-08-29T00:00:04Z","message":{"role":"assistant","text":"Inspection complete."},"rawResponse":{"choices":[{"message":{"reasoning":"stored legacy reasoning"}}]}}
{"type":"leaf","id":"l1","parentId":"a2","timestamp":"2026-08-29T00:00:05Z","targetId":"a2"}
`
	m := routedRawSession(t, "reason00", raw)

	var reasons []string
	var toolSummary, toolResult string
	for _, it := range m.main.items {
		switch it.kind {
		case kindReason:
			reasons = append(reasons, it.text)
		case kindTool:
			toolSummary = it.summary
			toolResult = it.result
		}
	}
	if len(reasons) != 2 || reasons[0] != "stored first-pass reasoning" || reasons[1] != "stored legacy reasoning" {
		t.Fatalf("restored reasoning = %q", reasons)
	}
	if toolSummary != "main.go" || toolResult != "package main" {
		t.Fatalf("tool call/result detached while restoring reasoning: args=%q result=%q", toolSummary, toolResult)
	}
	if body := stripANSI(m.main.renderBody()); !strings.Contains(body, "stored first-pass reasoning") {
		t.Fatalf("restored reasoning not rendered: %q", body)
	}
}

func TestRootResumePersistsLegacySessionWorkingDirectory(t *testing.T) {
	raw := `{"type":"session","version":1,"id":"legacy00","timestamp":"2026-08-29T00:00:00Z","cwd":"","title":"legacy","model":"stealth/ox-alpha"}
`
	m := routedRawSession(t, "legacy00", raw)
	tr, err := m.store.Load("legacy00")
	if err != nil {
		t.Fatal(err)
	}
	if tr.Header.CWD == "" || m.main.cwd != tr.Header.CWD {
		t.Fatalf("legacy cwd migration was not durable: header=%q screen=%q", tr.Header.CWD, m.main.cwd)
	}
}

func TestRootStreamingUsesCacheAndRelocksFollow(t *testing.T) {
	raw := `{"type":"session","version":1,"id":"stream00","timestamp":"2026-08-29T00:00:00Z","cwd":"/tmp","title":"stream","model":"stealth/ox-alpha"}
{"type":"message","id":"u1","parentId":"","timestamp":"2026-08-29T00:00:01Z","message":{"role":"user","text":"start"}}
{"type":"leaf","id":"l1","parentId":"u1","timestamp":"2026-08-29T00:00:02Z","targetId":"u1"}
`
	m := routedRawSession(t, "stream00", raw)
	updated, _ := m.Update(eventMsg{ev: eventFor(agent.EventTurnStarted, "next")})
	m = updated.(Model)
	m.main.follow = false

	updated, _ = m.Update(eventMsg{ev: eventFor(agent.EventChunk, "first paragraph\n\nsecond paragraph")})
	m = updated.(Model)
	if len(m.main.renderCache) == 0 || !strings.Contains(stripANSI(m.main.layout.body), "first paragraph") {
		t.Fatal("live assistant text did not populate the block cache")
	}
	if !m.main.follow || !m.main.vp.AtBottom() {
		t.Fatalf("new stream text did not relock follow: follow=%v bottom=%v", m.main.follow, m.main.vp.AtBottom())
	}

	oldCache := m.main.md
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	if m.main.md == oldCache {
		t.Fatal("width change reused the old Markdown cache")
	}
}

func TestTurnErrorClearsOptimisticTranscriptAndReloadsDisk(t *testing.T) {
	raw := `{"type":"session","version":1,"id":"error000","timestamp":"2026-08-29T00:00:00Z","cwd":"/tmp","title":"error","model":"stealth/ox-alpha"}
{"type":"message","id":"u1","parentId":"","timestamp":"2026-08-29T00:00:01Z","message":{"role":"user","text":"stored"}}
{"type":"leaf","id":"l1","parentId":"u1","timestamp":"2026-08-29T00:00:02Z","targetId":"u1"}
`
	m := routedRawSession(t, "error000", raw)
	m.main.streaming = true
	m.main.localUser = "optimistic duplicate"
	m.main.live = []item{{kind: kindAsst, text: "partial"}}
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventError, Text: "provider failed"})
	if m.main.streaming || m.main.localUser != "" || len(m.main.live) != 0 {
		t.Fatalf("failed turn left optimistic state behind: %+v", m.main)
	}
	if m.main.notice != "provider failed" || !itemsContain(m.main.items, "stored") {
		t.Fatalf("failed turn did not reload durable transcript: notice=%q items=%+v", m.main.notice, m.main.items)
	}
}

func TestTurnErrorWithGoldenOutcomeShowsNoGreyHint(t *testing.T) {
	raw := `{"type":"session","version":1,"id":"error001","timestamp":"2026-08-29T00:00:00Z","cwd":"/tmp","title":"error","model":"stealth/ox-alpha"}
{"type":"message","id":"u1","parentId":"","timestamp":"2026-08-29T00:00:01Z","turnId":"t1","message":{"role":"user","text":"stored"}}
{"type":"custom_message","id":"o1","parentId":"u1","timestamp":"2026-08-29T00:00:02Z","turnId":"t1","customType":"turn_outcome","content":"[turn failed — provider returned HTTP 429 — no output received]\n\nSynthetic recovery advice on another line.","display":true}
{"type":"leaf","id":"l1","parentId":"o1","timestamp":"2026-08-29T00:00:03Z","targetId":"o1"}
`
	m := routedRawSession(t, "error001", raw)
	m.main.streaming = true
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventError, TurnID: "t1", Text: "turn failed: provider returned HTTP 429"})
	if m.main.notice != "" {
		t.Fatalf("golden outcome must suppress the grey hint, got notice=%q", m.main.notice)
	}
	if !itemsContain(m.main.items, "provider returned HTTP 429") {
		t.Fatalf("durable amber outcome missing from transcript: %+v", m.main.items)
	}
	if !strings.Contains(stripANSI(m.main.View()), "Synthetic recovery advice on another line.") {
		t.Fatal("visible failure truncated its recovery advice")
	}
}

func TestEmptyEnterDoesNotCreateOrSendATurn(t *testing.T) {
	raw := `{"type":"session","version":1,"id":"empty000","timestamp":"2026-08-29T00:00:00Z","cwd":"/tmp","title":"empty","model":"stealth/ox-alpha"}
`
	m := routedRawSession(t, "empty000", raw)
	m.main.input.SetValue("   ")
	before, err := m.store.Load("empty000")
	if err != nil {
		t.Fatal(err)
	}
	updated, cmd := m.main.handleEnter()
	if cmd != nil || updated.streaming || updated.svc.IsAnyBusy() {
		t.Fatal("empty Enter started a provider turn")
	}
	after, err := m.store.Load("empty000")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Entries) != len(before.Entries) {
		t.Fatalf("empty Enter appended %d entries", len(after.Entries)-len(before.Entries))
	}
}

func TestRootBranchHopReloadsAndKeepsParkedBranchReachable(t *testing.T) {
	raw := `{"type":"session","version":1,"id":"tree0000","timestamp":"2026-08-29T00:00:00Z","cwd":"/tmp","title":"tree","model":"stealth/ox-alpha"}
{"type":"message","id":"a","parentId":"","timestamp":"2026-08-29T00:00:01Z","message":{"role":"user","text":"root turn"}}
{"type":"message","id":"b","parentId":"a","timestamp":"2026-08-29T00:00:02Z","message":{"role":"assistant","text":"root reply"}}
{"type":"message","id":"c","parentId":"b","timestamp":"2026-08-29T00:00:03Z","message":{"role":"user","text":"parked branch c"}}
{"type":"message","id":"d","parentId":"c","timestamp":"2026-08-29T00:00:04Z","message":{"role":"assistant","text":"parked reply d"}}
{"type":"message","id":"e","parentId":"b","timestamp":"2026-08-29T00:00:05Z","message":{"role":"user","text":"active branch e"}}
{"type":"leaf","id":"l1","parentId":"e","timestamp":"2026-08-29T00:00:06Z","targetId":"e"}
`
	m := routedRawSession(t, "tree0000", raw)
	m.main.perTurn = "stale prior turn"
	updated, _ := m.Update(keyPress('b', tea.ModCtrl))
	m = updated.(Model)
	if m.main.bp == nil || m.main.bp.summ {
		t.Fatal("branch picker did not open with summary defaulting off")
	}
	if !selectBranchTarget(m.main.bp, "c") {
		t.Fatal("parked branch c is absent from the complete-tree picker")
	}

	updated, cmd := m.Update(keyPress(tea.KeyEnter, 0))
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("branch hop returned no command")
	}
	m = runMaintenanceCommands(t, m, cmd)
	if m.main.bp != nil {
		t.Fatal("successful branch hop left the picker open")
	}
	if m.main.perTurn != "" {
		t.Fatalf("branch hop retained stale per-turn status: %q", m.main.perTurn)
	}
	if tip := m.main.sessIDLeaf(); tip != "b" {
		t.Fatalf("branch tip after hop = %q, want parent b", tip)
	}
	if itemsContain(m.main.items, "parked branch c") || itemsContain(m.main.items, "active branch e") {
		t.Fatalf("main transcript was not reloaded before c: %+v", m.main.items)
	}

	updated, _ = m.Update(keyPress('b', tea.ModCtrl))
	m = updated.(Model)
	if m.main.bp == nil || !selectBranchTarget(m.main.bp, "e") {
		t.Fatal("previously active branch e became unreachable after the hop")
	}
}

func eventFor(kind agent.EventKind, text string) agent.Event {
	return agent.Event{Kind: kind, Text: text}
}

func selectBranchTarget(bp *branchPicker, id string) bool {
	for i, entry := range bp.entries {
		if entry.ID == id {
			bp.cursor = i
			return true
		}
	}
	return false
}

func itemsContain(items []item, text string) bool {
	for _, it := range items {
		if strings.Contains(it.text, text) {
			return true
		}
	}
	return false
}
