package tui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/agent"
	"harness/session"
	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

func TestModelChangeHoldsPromptUntilExplicitRetry(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := testConfig()
	cfg.BaseURL = srv.URL
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create(t.TempDir(), "changed model", "other")
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.New(cfg, store, "test", tools.NewRegistry(), io.Discard)
	if err := ag.InitFreshResearch(meta.ID, false); err != nil {
		t.Fatal(err)
	}
	svc := agent.NewService(ag)
	defer svc.Shutdown()
	for _, e := range []session.Entry{
		{ID: "previous", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "earlier"}},
		{ID: "cost", TurnID: "previous", Type: session.EntryProviderUsage, RawResponse: []byte(`{"usage":{"cost":0.12}}`)},
	} {
		if err := store.Append(meta.ID, e); err != nil {
			t.Fatal(err)
		}
	}
	m := newMainScreen(cfg, store, svc, meta.ID, "other")
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone, TurnID: "previous"})
	if _, err := ag.SwitchModel(meta.ID, cfg.DefaultModel); err != nil {
		t.Fatal(err)
	}
	m, _ = m.send("once")
	next := func() agent.Event {
		select {
		case ev := <-svc.Events(meta.ID):
			m, _ = m.Update(eventBatchMsg{ev})
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no service event")
			return agent.Event{}
		}
	}
	held := next()
	if got := stripANSI(m.spendText()); got != "$0.12 · $0.12" {
		t.Fatalf("held prompt replaced previous turn cost: %q", got)
	}
	if !held.Retained || m.queue != 1 || !m.yolo || m.model != cfg.DefaultModel || requests.Load() != 0 {
		t.Fatalf("changed model was not held and displayed: %+v", held)
	}
	m.resize(55, 18)
	m, _ = runQueue(m)
	checkDestination := func() {
		t.Helper()
		view := stripANSI(m.View())
		if !strings.Contains(view, cfg.DefaultModel) || !strings.Contains(view, "yolo on") || !strings.Contains(view, "Model changed") {
			t.Fatalf("queue obscured the new destination or trust setting: %s", view)
		}
	}
	checkDestination()
	m, _ = m.queuePickerKey(keyPress(tea.KeyEnter, 0))
	checkDestination()
	m, _ = m.queuePickerKey(keyPress(tea.KeyEscape, 0))
	if m.queue != 1 {
		t.Fatal("abandoning an edit released a refused prompt")
	}
	m, _ = m.queuePickerKey(keyPress(tea.KeyEnter, 0))
	m, _ = m.queuePickerKey(keyPress(tea.KeyEnter, 0))
	if ev := next(); ev.Kind != agent.EventTurnStarted || m.turnID != held.TurnID || !m.streaming {
		t.Fatalf("retry was ignored by the UI: %+v", ev)
	}
	for ev := next(); ev.Kind != agent.EventTurnDone; ev = next() {
		if ev.Kind == agent.EventError {
			t.Fatal(ev.Text)
		}
	}
	if m.streaming || m.queue != 0 || requests.Load() != 1 {
		t.Fatal("retry failed to settle exactly once")
	}
}

func TestAuditNewSessionReceivesCatalog(t *testing.T) {
	root, _, _ := routedMain(t)
	updated, _ := root.Update(navMsg{to: screenNewflow, from: screenEntry})
	root = updated.(Model)
	root.newf.fb.current = t.TempDir()
	root.newf.fb.refresh()
	updated, cmd := root.Update(keyPress(tea.KeyEnter, 0))
	root = updated.(Model)
	if cmd == nil || root.newf.loading == nil {
		t.Fatal("setup did not start catalogue loading")
	}
	updated, _ = root.Update(catalogMsg{models: []agent.ModelInfo{{ID: "background"}}})
	root = updated.(Model)
	if _, premature := root.Update(keyPress(tea.KeyEnter, 0)); premature != nil {
		t.Fatal("background refresh allowed early model confirmation")
	}
	updated, _ = root.Update(catalogMsg{request: root.newf.loading, models: []agent.ModelInfo{{ID: "vendor/current"}}})
	root = updated.(Model)
	if root.newf.loading != nil {
		t.Fatal("successful catalogue response discarded: new-session picker remains loading and Enter cannot create a session")
	}
	updated, cmd = root.Update(keyPress(tea.KeyEnter, 0))
	root = updated.(Model)
	if cmd == nil {
		t.Fatal("loaded model could not be confirmed")
	}
	updated, _ = root.Update(cmd())
	root = updated.(Model)
	if root.screen != screenMain || root.main.model != "vendor/current" {
		t.Fatalf("new session did not reach its selected model: screen=%v model=%q", root.screen, root.main.model)
	}
}

// A filter change and a late catalogue response must leave the cursor inside
// the visible list — an out-of-range cursor panics the picker — and a filter
// that still contains the preselected model must keep that model highlighted.
func TestAuditModelSwitchFilteredPreselection(t *testing.T) {
	catalog := catalogMsg{models: []agent.ModelInfo{{ID: "stealth/ox-alpha"}, {ID: "vendor/beta"}, {ID: "vendor/current"}}}
	for _, tc := range []struct{ filter, want string }{
		{"beta", "vendor/beta"},      // preselect filtered out: its match stays
		{"vendor", "vendor/current"}, // preselect still visible: it stays selected
	} {
		t.Run(tc.filter, func(t *testing.T) {
			p := newModelPicker(testConfig(), nil, "vendor/current")
			p.filter.SetValue(tc.filter)
			p.applyCatalog(catalog)
			visible := p.visibleModels()
			if p.cur < 0 || p.cur >= len(visible) {
				t.Fatalf("cursor %d outside filtered list of %d models", p.cur, len(visible))
			}
			if got := visible[p.cur].name; got != tc.want {
				t.Fatalf("filter %q highlights %q, want %q", tc.filter, got, tc.want)
			}
		})
	}
}

func TestAuditBranchRestoresModelAndResearch(t *testing.T) {
	root, ag, id := routedMain(t)
	m := switchFixturePicker(root.main)
	m.mp.cur = 1
	m, _ = m.confirmModelSwitch()
	ag.SetSessionResearch(id, false)
	if _, err := ag.ToggleResearch(id); err != nil {
		t.Fatal(err)
	}
	tr, _ := root.store.Load(id)
	e := session.Entry{Type: session.EntryMessage, ID: session.NewID(), ParentID: tr.TipID(), Message: &session.MessagePayload{Role: "user", Text: "branch target"}}
	if err := root.store.Append(id, e); err != nil {
		t.Fatal(err)
	}
	if err := root.store.SetLeaf(id, e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ag.ToggleResearch(id); err != nil {
		t.Fatal(err)
	}
	m = switchFixturePicker(m)
	m.mp.cur = 0
	m, _ = m.confirmModelSwitch()
	if _, err := ag.BranchTo(context.Background(), id, e.ID, false); err != nil {
		t.Fatal(err)
	}
	m, _ = m.handleBranchDone(branchDoneMsg{sessID: id})
	if got := ag.SessionModel(id); m.model != got {
		t.Errorf("after branch hop footer model=%q but actual request model=%q", m.model, got)
	}
	if m.svc.Yolo(id) && !trust(m.cfg, ag.SessionModel(id)) {
		t.Error("after branch hop untrusted actual model retains trusted model's yolo")
	}
	if recorded, _ := ag.RecordedResearchState(id); ag.ResearchMode() != recorded {
		t.Errorf("after branch hop active research=%v but branch records research=%v", ag.ResearchMode(), recorded)
	}
}

func TestAuditResumingDoesNotRearmLoweredYolo(t *testing.T) {
	root, _, id := routedMain(t)
	updated, _ := root.Update(keyPress('y', tea.ModCtrl))
	root = updated.(Model)
	if root.svc.Yolo(id) {
		t.Fatal("setup failed to lower yolo")
	}
	updated, _ = root.Update(navMsg{to: screenMain, sess: id})
	root = updated.(Model)
	if root.svc.Yolo(id) {
		t.Fatal("reopening the same session silently rearmed manually lowered yolo")
	}
}

func TestAuditPermissionNavigationDoesNotCreateAnotherPump(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.streaming = true
	m, wait := m.Update(eventMsg{agent.Event{Kind: agent.EventPermission, Tool: "write", Reply: make(chan bool, 1)}})
	defer m.stopReader()
	reader := m.reader
	if wait == nil || reader == nil {
		t.Fatal("setup did not schedule existing event pump")
	}
	reply := m.perm.reply
	for _, code := range []rune{tea.KeyDown, tea.KeyUp, tea.KeyDown, tea.KeyEnter} {
		var another tea.Cmd
		m, another = m.Update(keyPress(code, 0))
		if another != nil || m.reader != reader {
			t.Fatal("permission keys start an additional concurrent reader of the same event channel")
		}
	}
	// This synthetic event has no registered service request. Navigation must
	// not give it authority; real approvals are covered by the installed probe.
	select {
	case <-reply:
		t.Fatal("unregistered permission event received approval")
	default:
	}

}

func TestAuditPickerEscapeReturnsToCurrentSession(t *testing.T) {
	for _, screen := range []screenID{screenResume, screenNewflow} {
		root, _, id := routedMain(t)
		root.main.setEditorValue("unfinished draft")
		updated, _ := root.Update(navMsg{to: screen, from: screenMain})
		root = updated.(Model)
		updated, cmd := root.Update(keyPress(tea.KeyEscape, 0))
		root = updated.(Model)
		if cmd == nil {
			t.Fatal("Escape did not navigate")
		}
		updated, _ = root.Update(cmd())
		root = updated.(Model)
		if root.screen != screenMain || root.main.sessID != id {
			t.Errorf("Escape from picker %v goes to screen=%v notice=%q instead of returning to current session", screen, root.screen, root.notice)
		}
		if root.main.input.Value() != "unfinished draft" {
			t.Fatal("returning from picker lost the draft")
		}
	}
}

func TestAuditResumeFilterAcceptsOrdinaryLetters(t *testing.T) {
	root, _, _ := routedMain(t)
	p := newResumePicker(root.store, screenEntry)
	for _, ch := range "joke" {
		p, _ = p.Update(tea.KeyPressMsg{Code: ch, Text: string(ch)})
	}
	if p.filter.Value() != "joke" {
		t.Fatalf("typing joke searches for %q instead", p.filter.Value())
	}
}

func TestAuditFailedAttachmentKeepsDraft(t *testing.T) {
	root, ag, id := routedMain(t)
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\nsynthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ag.AttachImage(id, path); err != nil {
		t.Fatal(err)
	}
	root.main.pending = pendingFrom(ag, id, false)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	root.main.setEditorValue("A carefully written unsent prompt")
	m, _ := root.main.handleEnter()
	if m.input.Value() != "A carefully written unsent prompt" {
		t.Fatalf("failed send erased draft: editor=%q history=%v notice=%q", m.input.Value(), m.history, m.notice)
	}
}

func TestBranchChangeHoldsStaleSendWithSameModel(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := testConfig()
	cfg.BaseURL = srv.URL
	st, _ := session.NewStore(t.TempDir())
	meta, _ := st.Create(t.TempDir(), "other window", cfg.DefaultModel)
	svc := agent.NewService(agent.New(cfg, st, "synthetic", tools.NewRegistry(), io.Discard))
	defer svc.Shutdown()
	if err := svc.A.InitFreshResearch(meta.ID, false); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	if err := st.AppendToBranch(meta.ID, session.Entry{ID: "first", ParentID: tr.TipID(), Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "first"}}); err != nil {
		t.Fatal(err)
	}
	m := newMainScreen(cfg, st, svc, meta.ID, meta.Model)
	other, _ := session.NewStore(st.Dir)
	if err := other.SetLeaf(meta.ID, tr.TipID()); err != nil {
		t.Fatal(err)
	}
	m, _ = m.send("private draft")
	select {
	case ev := <-svc.Events(meta.ID):
		if !ev.Retained || ev.Kind != agent.EventError || posts.Load() != 0 {
			t.Fatalf("stale send entered new branch: %+v", ev)
		}
		m, _ = m.handleEvent(ev)
		if len(m.queueItems) != 1 || m.queueItems[0].Text != "private draft" || itemsContain(m.items, "first") {
			t.Fatal("failed to hold and refresh")
		}
		m.resize(55, 18)
		m, _ = runQueue(m)
		if !strings.Contains(stripANSI(m.View()), "Conversation changed") {
			t.Fatal("queue hid the change of branch")
		}
		m, _ = m.queuePickerKey(keyPress(tea.KeyEnter, 0))
		m, _ = m.queuePickerKey(keyPress(tea.KeyEnter, 0))
		for {
			select {
			case retry := <-svc.Events(meta.ID):
				if retry.Kind == agent.EventError {
					t.Fatal(retry.Text)
				}
				if retry.Kind == agent.EventTurnDone {
					if retry.TurnID != ev.TurnID || posts.Load() != 1 {
						t.Fatal("retry lost ownership or duplicated the prompt")
					}
					return
				}
			case <-time.After(3 * time.Second):
				t.Fatal("retry did not complete")
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing refusal")
	}
}
