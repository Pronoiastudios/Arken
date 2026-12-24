package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/agent"
	"harness/session"
	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

func exportSearchMain(t *testing.T) (mainScreen, *session.Store, *agent.Agent, string, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create(dir, "Zircon discussion", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "u1", Message: &session.MessagePayload{Role: "user", Text: "zircon one"}},
		{Type: session.EntryMessage, ID: "a1", ParentID: "u1", Message: &session.MessagePayload{
			Role: "assistant", Text: "ZIRCON two", ToolCalls: []session.ToolCall{{ID: "tc1", Name: "read", Arguments: json.RawMessage(`{"path":"notes.md"}`)}},
		}, RawResponse: json.RawMessage(`{"reasoning":"secret internal reasoning"}`)},
		{Type: session.EntryMessage, ID: "tr1", ParentID: "a1", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "tc1", Text: "tool result body"}},
		{Type: session.EntryMessage, ID: "u2", ParentID: "tr1", Message: &session.MessagePayload{Role: "user", Text: "zircon three"}},
		{Type: session.EntryMessage, ID: "a2", ParentID: "u2", Message: &session.MessagePayload{Role: "assistant", Text: "active answer"}},
		{Type: session.EntryMessage, ID: "parked", ParentID: "a1", Message: &session.MessagePayload{Role: "assistant", Text: "parked branch must stay out"}},
	}
	for _, entry := range entries {
		if err := store.Append(meta.ID, entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetLeaf(meta.ID, "a2"); err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	m := newMainScreen(testConfig(), store, agent.NewService(ag), meta.ID, meta.Model)
	m.resize(80, 24)
	return m, store, ag, meta.ID, dir
}

func TestExportWritesPrivateActiveBranchMarkdownWithoutReasoning(t *testing.T) {
	m, _, _, _, dir := exportSearchMain(t)
	m, _ = typeCommand(m, ":export")
	if !m.exportMode || m.exportPath != "arken-zircon-discussion.md" {
		t.Fatalf("bare export input = mode %v path %q", m.exportMode, m.exportPath)
	}
	m.exportMode = false

	target := filepath.Join(dir, "conversation")
	m, cmd := typeCommand(m, ":export "+target)
	if cmd == nil || !m.exportBusy {
		t.Fatal("direct export did not start a file write")
	}
	m, _ = m.Update(cmd())
	path := target + ".md"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"# Zircon discussion", "## You", "zircon one", "## Assistant", "active answer", "### Tool: `read`", "tool result body"} {
		if !strings.Contains(text, want) {
			t.Fatalf("export missing %q:\n%s", want, text)
		}
	}
	for _, excluded := range []string{"secret internal reasoning", "parked branch must stay out"} {
		if strings.Contains(text, excluded) {
			t.Fatalf("export leaked %q:\n%s", excluded, text)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("export permissions = %04o, want 0600", got)
	}

	m, cmd = typeCommand(m, ":export "+path)
	if cmd == nil {
		t.Fatal("repeat export returned no completion command")
	}
	m, _ = m.Update(cmd())
	if !strings.Contains(m.notice, "refused to overwrite") {
		t.Fatalf("existing export notice = %q", m.notice)
	}
}

func TestSearchHighlightsRenderedViewportAndNavigatesMatches(t *testing.T) {
	m, _, _, _, _ := exportSearchMain(t)
	m.showReason = false
	m.renders()

	m, _ = typeCommand(m, ":search zircon")
	if !m.searchMode || !m.searchReady || m.searchCount != 3 || m.searchIndex != 0 {
		t.Fatalf("search state = mode %v ready %v count %d index %d", m.searchMode, m.searchReady, m.searchCount, m.searchIndex)
	}
	if view := m.vp.View(); !strings.Contains(view, "48;2;122;162;247") {
		t.Fatalf("selected search match was not visibly highlighted:\n%q", view)
	}
	m.streaming = true
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventChunk, Text: "zircon live reply"})
	if !m.searchReady || m.searchCount != 4 {
		t.Fatalf("live viewport search = ready %v count %d, want 4", m.searchReady, m.searchCount)
	}
	m.streaming = false
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.searchIndex != 1 {
		t.Fatalf("next match index = %d", m.searchIndex)
	}
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.searchIndex != 0 {
		t.Fatalf("previous match index = %d", m.searchIndex)
	}
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.searchMode || m.searchReady {
		t.Fatal("escape did not close viewport search")
	}

	m, _ = typeCommand(m, ":search secret internal")
	if m.searchReady || m.searchCount != 0 {
		t.Fatal("search matched reasoning hidden from the viewport")
	}
}

func TestBareSearchAcceptsPasteAndTypedLabelAcceptsKeys(t *testing.T) {
	m, store, ag, sessID, _ := exportSearchMain(t)
	m, _ = typeCommand(m, ":search")
	if !m.searchMode {
		t.Fatal("bare :search did not open inline search")
	}
	m, _ = m.Update(tea.PasteMsg{Content: "ZiRcOn"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.searchReady || m.searchCount != 3 {
		t.Fatalf("pasted search = query %q ready %v count %d", m.searchQuery, m.searchReady, m.searchCount)
	}
	m, _ = m.searchKey(tea.KeyPressMsg{Code: tea.KeyEscape})

	m, _ = typeCommand(m, ":label")
	for _, r := range "typed label" {
		m, _ = m.Update(tea.KeyPressMsg{Code: r})
	}
	if m.label != "typed label" {
		t.Fatalf("typed label input = %q", m.label)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	tr, err := store.Load(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if got := ag.EntryLabelAt(tr, "a2"); got != "typed label" {
		t.Fatalf("typed label saved as %q", got)
	}
}

func TestExportIncludesCompactionSummary(t *testing.T) {
	_, store, _, id, _ := exportSearchMain(t)
	entry := session.Entry{Type: session.EntryCompaction, ID: "compact", ParentID: "a2", FirstKeptEntryID: "u2", Summary: "compacted context here"}
	if err := store.AppendToBranch(id, entry); err != nil {
		t.Fatal(err)
	}
	tr, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exportMarkdown(tr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "### Compacted context\n\n> compacted context here") != 1 {
		t.Fatalf("missing or repeated compaction summary:\n%s", out)
	}
	if !strings.Contains(out, "zircon one") || strings.Index(out, "active answer") > strings.Index(out, "### Compacted context") {
		t.Fatalf("export lost original history or reordered summary:\n%s", out)
	}
	if strings.Contains(out, "secret internal reasoning") || strings.Contains(out, "parked branch must stay out") {
		t.Fatal("export leaked reasoning or another branch")
	}
	for _, summary := range []string{"", "standalone summary"} {
		only := &session.Transcript{Entries: []session.Entry{{Type: session.EntryCompaction, ID: "c", Summary: summary}}, LeafID: "c", HasLeaf: true}
		out, err := exportMarkdown(only)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "_No conversation turns yet._") {
			t.Fatal("summary counted as a conversation turn")
		}
		if summary == "" && strings.Contains(out, "### Compacted context") {
			t.Fatal("empty summary emitted heading")
		}
	}
}

func TestExportPreservesLeadingWhitespaceInReply(t *testing.T) {
	tr := &session.Transcript{
		Entries: []session.Entry{
			{Type: session.EntryMessage, ID: "u1", Message: &session.MessagePayload{Role: "user", Text: "show the snippet"}},
			{Type: session.EntryMessage, ID: "a1", ParentID: "u1", Message: &session.MessagePayload{Role: "assistant", Text: "    indented first line\nnext line"}},
		},
		LeafID: "a1", HasLeaf: true,
	}
	out, err := exportMarkdown(tr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "## Assistant\n\n    indented first line\nnext line\n\n") {
		t.Fatalf("export trimmed reply indentation:\n%s", out)
	}
}

func TestExportUserChosenPathExemptFromModelFloor(t *testing.T) {
	m, _, _, _, dir := exportSearchMain(t)
	protected := filepath.Join(dir, "synthetic-protected")
	if err := os.Mkdir(protected, 0o700); err != nil {
		t.Fatal(err)
	}
	tools.PathFloor([]string{protected})
	t.Cleanup(func() { tools.PathFloor(nil) })
	target := filepath.Join(protected, "chosen-export.md")
	if _, blocked := tools.IsPathProtected(target); !blocked {
		t.Fatal("fixture is not protected")
	}
	m, cmd := typeCommand(m, ":export "+target)
	if cmd == nil {
		t.Fatalf("export refused user-selected path: %s", m.notice)
	}
	m, _ = m.Update(cmd())
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "active answer") {
		t.Fatal("missing exported conversation")
	}
}
