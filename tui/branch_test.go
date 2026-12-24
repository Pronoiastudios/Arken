package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/agent"
	"harness/session"
	"harness/tools"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// TestBranchPickerHopAndLabel drives the real main screen: resume a synthetic
// session, open the branch picker, hop back one turn, and label the entry.
func TestBranchPickerHopAndLabel(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"session","version":1,"id":"br0000","timestamp":"2026-08-28T00:00:00Z","cwd":"/tmp","title":"branchy"}
{"type":"message","id":"m1","parentId":"","timestamp":"2026-08-28T00:00:01Z","message":{"role":"user","text":"first turn question"}}
{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-08-28T00:00:02Z","message":{"role":"assistant","text":"first reply text"}}
{"type":"message","id":"m3","parentId":"m2","timestamp":"2026-08-28T00:00:03Z","message":{"role":"user","text":"second turn question"}}
{"type":"message","id":"m4","parentId":"m3","timestamp":"2026-08-28T00:00:04Z","message":{"role":"assistant","text":"second reply text"}}
{"type":"leaf","id":"l1","parentId":"m4","timestamp":"2026-08-28T00:00:05Z","targetId":"m4"}
`
	if err := os.WriteFile(filepath.Join(dir, "br0000.jsonl"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, _ := tools.Default()
	ag := agent.New(testConfig(), store, "system", reg, os.Stderr)
	svc := agent.NewService(ag)

	m := newMainScreen(testConfig(), store, svc, "br0000", "stealth/ox-alpha")
	m.width, m.height = 80, 24

	// open the branch picker
	mm, _ := m.openBranch()
	m = mm
	if m.bp == nil {
		t.Fatal("branch picker did not open")
	}
	if len(m.bp.entries) != 4 {
		t.Fatalf("picker has %d turns, want 4 (users + assistants)", len(m.bp.entries))
	}

	// move the cursor to the first turn (oldest) and hop
	m.bp.cursor = 0
	tr0, err := m.bp.svc.A.Load("br0000")
	if err != nil {
		t.Fatal(err)
	}
	cands := m.bp.svc.A.BranchTargets(tr0)
	target := cands[0].ID // m1, the first user turn

	// run the hop command synchronously
	done := make(chan struct{})
	var hopErr error
	bp := *m.bp
	go func() {
		_, hopErr = bp.svc.A.BranchTo(newCtx(), bp.sessID, target, false)
		close(done)
	}()
	m.bp = nil
	<-done
	if hopErr != nil {
		t.Fatalf("hop failed: %v", hopErr)
	}

	tr, _ := store.Load("br0000")
	if tr.TipID() != "" || !tr.HasLeaf {
		t.Fatalf("after root hop tip=%q hasLeaf=%v, want explicit empty leaf", tr.TipID(), tr.HasLeaf)
	}

	// label the entry
	if err := svc.A.LabelEntry("br0000", "m1", "ideas"); err != nil {
		t.Fatal(err)
	}
	tr2, _ := store.Load("br0000")
	if got := svc.A.EntryLabelAt(tr2, "m1"); got != "ideas" {
		t.Fatalf("label = %q, want ideas", got)
	}
	picker := newBranchPicker(svc, "br0000")
	if got := stripANSI(picker.View()); !strings.Contains(got, "ideas — first turn question") {
		t.Fatalf("branch picker did not show entry label:\n%s", got)
	}
}

// TestBranchPickerHidesWhitespaceLabelsTools guards the blank-row bug: a
// tool-heavy turn appends one assistant entry per LLM roundtrip, and
// whitespace-only intermediates used to pass the picker filter yet render as
// empty navigable rows. Tool-only steps must show a one-line ⚙ label instead,
// and whitespace without tools must be dropped entirely.
func TestBranchPickerHidesWhitespaceLabelsTools(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := tools.Default()
	ag := agent.New(testConfig(), store, "system", reg, os.Stderr)

	tr := &session.Transcript{Entries: []session.Entry{
		{Type: session.EntryMessage, ID: "u1", Message: &session.MessagePayload{Role: "user", Text: "hello"}},
		{Type: session.EntryMessage, ID: "a1", ParentID: "u1", Message: &session.MessagePayload{Role: "assistant", Text: "  \n  "}},
		{Type: session.EntryMessage, ID: "a2", ParentID: "u1", Message: &session.MessagePayload{
			Role: "assistant", Text: "",
			ToolCalls: []session.ToolCall{{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{"command":"ls /tmp"}`)}},
		}},
		{Type: session.EntryMessage, ID: "t1", ParentID: "a2", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "c1", Text: "out"}},
		{Type: session.EntryMessage, ID: "a3", ParentID: "t1", Message: &session.MessagePayload{Role: "assistant", Text: "done"}},
	}}
	targets := ag.BranchTargets(tr)
	if len(targets) != 3 {
		ids := make([]string, 0, len(targets))
		for _, e := range targets {
			ids = append(ids, e.ID)
		}
		t.Fatalf("targets = %v, want [u1 a2 a3]", ids)
	}
	if targets[0].ID != "u1" || targets[1].ID != "a2" || targets[2].ID != "a3" {
		t.Fatalf("target order = [%s %s %s], want [u1 a2 a3]", targets[0].ID, targets[1].ID, targets[2].ID)
	}

	for _, cursor := range []int{0, 1, 2} {
		bp := branchPicker{entries: targets, labels: map[string]string{}, cursor: cursor}
		plain := stripANSI(bp.View(80, 24))
		if !strings.Contains(plain, "tool   bash ls /tmp") {
			t.Fatalf("cursor %d: tool step missing ⚙ label:\n%s", cursor, plain)
		}
		// Every target must yield a non-blank row: JoinVertical pads
		// separators to full width, so blank entries are indistinguishable
		// from separators in the final view — check the label input instead.
		for _, e := range targets {
			clip := singleLineSummary(e.Message.Text)
			if clip == "" {
				clip = branchToolLabel(e)
			}
			if strings.TrimSpace(clip) == "" {
				t.Fatalf("cursor %d: entry %s renders as a blank selectable row", cursor, e.ID)
			}
		}
		// The selected row itself must carry visible text.
		foundCursor := false
		for _, line := range strings.Split(plain, "\n") {
			if strings.HasPrefix(strings.TrimLeft(line, " "), "› ") {
				foundCursor = true
				if strings.TrimSpace(strings.TrimPrefix(line, "› ")) == "" {
					t.Fatalf("cursor %d: selected row is blank:\n%s", cursor, plain)
				}
			}
		}
		if !foundCursor {
			t.Fatalf("cursor %d: no selected row in:\n%s", cursor, plain)
		}
	}
}

func TestBranchPickerWindowsLongUnicodeHistory(t *testing.T) {
	entries := make([]session.Entry, 100)
	for i := range entries {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		entries[i] = session.Entry{ID: fmt.Sprintf("target-%03d", i), Message: &session.MessagePayload{
			Role: role, Text: fmt.Sprintf("%s target %03d %s", role, i, strings.Repeat("界", 80)),
		}}
	}
	for _, size := range []struct{ width, height int }{{100, 30}, {80, 24}, {55, 18}} {
		for _, cursor := range []int{0, 50, 99} {
			bp := branchPicker{entries: entries, labels: map[string]string{}, cursor: cursor, summ: true}
			got := bp.View(size.width-4, size.height-1)
			plain := stripANSI(got)
			if !strings.Contains(plain, "Branch") || !strings.Contains(plain, "summary [on]") || !strings.Contains(plain, "esc close") {
				t.Fatalf("fixed controls missing at %dx%d cursor %d:\n%s", size.width, size.height, cursor, plain)
			}
			if !strings.Contains(plain, fmt.Sprintf("target %03d", cursor)) || !strings.Contains(plain, "›") {
				t.Fatalf("selection not visible at %dx%d cursor %d:\n%s", size.width, size.height, cursor, plain)
			}
			if lipgloss.Width(got) > size.width-4 || lipgloss.Height(got) > size.height-1 {
				t.Fatalf("picker exceeds bounded area at %dx%d: got %dx%d", size.width, size.height, lipgloss.Width(got), lipgloss.Height(got))
			}
		}
	}
}

func TestBranchPickerLeadingWhitespaceAndMultilineLabel(t *testing.T) {
	entry := session.Entry{ID: "reply", Message: &session.MessagePayload{
		Role: "assistant", Text: " \n\t\nVisible reply\nMore text",
	}}
	bp := branchPicker{entries: []session.Entry{entry}}
	if got := stripANSI(bp.View()); !strings.Contains(got, "    › reply  Visible reply") {
		t.Fatalf("leading blank lines hid a navigable reply:\n%s", got)
	}
	bp.labels = map[string]string{"reply": " \nMy label\nAnother line"}
	got := stripANSI(bp.View())
	if !strings.Contains(got, "    › reply  My label — Visible reply") || strings.Contains(got, "Another line") {
		t.Fatalf("multiline label escaped its row:\n%s", got)
	}
}

func TestBranchPickerLoadFailureIsVisible(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.sessID = "missing-session"
	m.main, _ = m.main.openBranch()
	if m.main.bp != nil || !strings.Contains(m.main.notice, "could not load branch history") {
		t.Fatalf("load failure presented as an empty picker: picker=%v notice=%q", m.main.bp != nil, m.main.notice)
	}
}

func TestBranchWindowFitsCapacity(t *testing.T) {
	for capacity := 1; capacity <= 20; capacity++ {
		for total := 1; total <= 50; total++ {
			for cursor := range total {
				start, end := branchWindow(total, cursor, capacity)
				used := end - start
				if start < 0 || end > total || cursor < start || cursor >= end || used > capacity {
					t.Fatalf("total=%d cursor=%d capacity=%d: window [%d,%d) uses %d rows", total, cursor, capacity, start, end, used)
				}
			}
		}
	}
}

func TestBranchPickerTwoRowWindow(t *testing.T) {
	entries := make([]session.Entry, 10)
	for i := range entries {
		entries[i] = session.Entry{Message: &session.MessagePayload{Role: "user", Text: fmt.Sprintf("turn %d", i)}}
	}
	for cursor := range entries {
		bp := branchPicker{entries: entries, cursor: cursor}
		view := bp.View(51, 14) // Ten inner rows: eight fixed, two for history.
		if lipgloss.Height(view) > 10 || !strings.Contains(stripANSI(view), fmt.Sprintf("› query  turn %d", cursor)) {
			t.Fatalf("short window overflowed or lost selection %d:\n%s", cursor, stripANSI(view))
		}
	}
}

func TestBranchPickerIndentedRepliesAndUnmarkedQueries(t *testing.T) {
	bp := branchPicker{
		entries: []session.Entry{
			{ID: "query", Message: &session.MessagePayload{Role: "user", Text: "question"}},
			{ID: "partial", Message: &session.MessagePayload{Role: "assistant", Text: "unfinished answer"}},
			{ID: "empty", Type: session.EntryCustomMessage, CustomType: "turn_outcome"},
			{ID: "reasoning", Message: &session.MessagePayload{Role: "assistant"}},
		},
		canceled: map[string]bool{"partial": true, "empty": true, "reasoning": true},
	}
	for cursor, selected := range []string{
		"› query  question", "    › reply  unfinished answer",
		"    › ├─     (canceled before output)", "    › └─     (canceled before reply text)",
	} {
		bp.cursor = cursor
		plain := stripANSI(bp.View(80, 24))
		if !strings.Contains(plain, selected) || strings.Contains(plain, "•") || strings.Contains(plain, "×") {
			t.Fatalf("cursor %d: cancellation or query marker hidden:\n%s", cursor, plain)
		}
		if strings.Contains(plain, "× query") {
			t.Fatal("canceled reply incorrectly marked its query")
		}
	}
	// A window beginning inside the run must restore its role label.
	bp.cursor = 2
	plain := stripANSI(bp.View(51, 13))
	if !strings.Contains(plain, "    › reply  (canceled before output)") {
		t.Fatalf("clipped reply group lost its role label:\n%s", plain)
	}

}

func TestLabelBeforeFirstTurnAcceptsPasteAndNamesRoot(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.New(testConfig(), store, "system", reg, os.Stderr)
	m := newMainScreen(testConfig(), store, agent.NewService(ag), meta.ID, meta.Model)
	m, _ = typeCommand(m, ":label")
	if !m.labelMode {
		t.Fatal("bare :label did not open label input")
	}
	m, _ = m.Update(tea.PasteMsg{Content: "before first reply"})
	if m.label != "before first reply" {
		t.Fatalf("pasted label = %q", m.label)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	tr, err := store.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := ag.EntryLabelAt(tr, ""); got != "before first reply" {
		t.Fatalf("root label = %q", got)
	}
	if got := resumeName(store, *meta); got != "before first reply" {
		t.Fatalf("resume name = %q", got)
	}
}

func TestLabelCanBeEnteredBeforeRunningTurnReplies(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "waiting", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := tools.Default()
	ag := agent.New(testConfig(), store, "system", reg, os.Stderr)
	svc := agent.NewService(ag)
	m := newMainScreen(testConfig(), store, svc, meta.ID, meta.Model)
	op := svc.BeginMaintenance(meta.ID)
	if op == nil {
		t.Fatal("could not reserve simulated running-turn lane")
	}
	m.streaming = true

	m, _ = runLabel(m)
	if !m.labelMode {
		t.Fatal(":label was refused while a turn was running")
	}
	m.label = "waiting branch"
	m, cmd := m.labelKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || !m.labelBusy {
		t.Fatal("label was not queued to save after the running turn")
	}
	op.Finish(nil, "")
	m, _ = m.Update(cmd())
	if m.labelBusy {
		t.Fatal("label remained busy after save completed")
	}
	tr, err := store.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := ag.EntryLabelAt(tr, ""); got != "waiting branch" {
		t.Fatalf("deferred root label = %q", got)
	}
}

func TestLabelCurrentSkipsEarlierLabelMetadata(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "labels", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	message := session.Entry{
		Type: session.EntryMessage, ID: "message",
		Message: &session.MessagePayload{Role: "assistant", Text: "reply"},
	}
	if err := store.Append(meta.ID, message); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLeaf(meta.ID, message.ID); err != nil {
		t.Fatal(err)
	}
	reg, _ := tools.Default()
	ag := agent.New(testConfig(), store, "system", reg, os.Stderr)
	if err := ag.LabelCurrent(meta.ID, "first"); err != nil {
		t.Fatal(err)
	}
	if err := ag.LabelCurrent(meta.ID, "replacement"); err != nil {
		t.Fatal(err)
	}
	tr, _ := store.Load(meta.ID)
	if got := ag.EntryLabelAt(tr, message.ID); got != "replacement" {
		t.Fatalf("replacement label targeted metadata instead of message: %q", got)
	}
}

// TestLabelVerbDirect covers :label <name> through the dispatcher.
func TestLabelVerbDirect(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"session","version":1,"id":"lb0000","timestamp":"2026-08-28T00:00:00Z","cwd":"/tmp","title":"lab"}
{"type":"message","id":"m1","parentId":"","timestamp":"2026-08-28T00:00:01Z","message":{"role":"user","text":"hi"}}
{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-08-28T00:00:02Z","message":{"role":"assistant","text":"yo"}}
{"type":"leaf","id":"l1","parentId":"m2","timestamp":"2026-08-28T00:00:03Z","targetId":"m2"}
`
	if err := os.WriteFile(filepath.Join(dir, "lb0000.jsonl"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, _ := tools.Default()
	ag := agent.New(testConfig(), store, "system", reg, os.Stderr)
	svc := agent.NewService(ag)
	m := newMainScreen(testConfig(), store, svc, "lb0000", "stealth/ox-alpha")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = mm
	m.input.SetValue(":label zoomies")
	mm2, cmd := m.handleEnter()
	m = mm2
	_ = cmd
	tr, _ := store.Load("lb0000")
	if got := svc.A.EntryLabelAt(tr, "m2"); got != "zoomies" {
		t.Fatalf("label = %q, want zoomies", got)
	}
}
