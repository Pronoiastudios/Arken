package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"harness/agent"
	"harness/session"
)

func footerFixture(t *testing.T) mainScreen {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	svc := agent.NewService(ag)
	meta, err := store.Create(t.TempDir(), "footer", "stealth/ox-alpha")
	if err != nil {
		t.Fatal(err)
	}
	m := newMainScreen(testConfig(), store, svc, meta.ID, "stealth/ox-alpha")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = mm
	return m
}

func TestFooterModelIdentityTiedToEffort(t *testing.T) {
	m := footerFixture(t)
	m.yolo = false
	got := m.footer()
	if strings.Contains(got, "stealth/") {
		t.Fatalf("provider prefix leaked into the footer: %q", got)
	}
	// No catalog seeded: honest unknown shows no effort suffix at all
	// (Audit F1/D3) — the wire sends nothing, so nothing is claimed.
	if strings.Contains(stripANSI(got), "[") {
		t.Fatalf("effort suffix without actionable reasoning config: %q", stripANSI(got))
	}
	if !strings.Contains(stripANSI(got), "ox-alpha") {
		t.Fatalf("model identity lost while hiding effort: %q", stripANSI(got))
	}
	// The model name carries Chewllama's footer pink: bold #FF85C8.
	if !strings.Contains(got, "38;2;255;133;200mox-alpha") {
		t.Fatalf("model name is not in the footer pink: %q", got)
	}
	// With actionable reasoning config the suffix returns, tied to the
	// model with a space (seeded default is medium).
	seedEffortCatalog(t, m.svc.A)
	m.refreshReasoningEffort()
	got = m.footer()
	if !strings.Contains(stripANSI(got), "ox-alpha [medium]") {
		t.Fatalf("effort not tied to the model with a space: %q", stripANSI(got))
	}
	// The shown effort wears Chewllama's status-thinking purple #C678DD.
	if !strings.Contains(got, "38;2;198;120;221m [medium]") {
		t.Fatalf("effort marker is not in the thinking purple: %q", got)
	}
	m.showReason = false
	if got := m.footer(); strings.Contains(got, "38;2;198;120;221") {
		t.Fatalf("hidden effort must stay dimmed, not purple: %q", got)
	}
}

func TestFooterYoloBadgeAppearsAndVanishes(t *testing.T) {
	m := footerFixture(t)
	got := m.footer()
	if !strings.Contains(got, "*") {
		t.Fatalf("no badge asterisk while armed: %q", stripANSI(got))
	}
	if strings.Contains(got, "yolo") {
		t.Fatalf("badge must carry yolo alone, word leaked: %q", stripANSI(got))
	}
	if !strings.Contains(got, "48;2;255;244;79") {
		t.Fatalf("yolo asterisk is not on the lemon wash: %q", got)
	}
	plain := stripANSI(got)
	if strings.Index(plain, "*") > strings.Index(plain, "ox-alpha") {
		t.Fatalf("badge must front the model name footnote-style, not trail it: %q", plain)
	}
	m.yolo = false
	if got := m.footer(); strings.Contains(got, "yolo") || strings.Contains(got, "*") {
		t.Fatalf("yolo trace while off: %q", stripANSI(got))
	}
}

func TestFooterBusySpeaksThroughMotion(t *testing.T) {
	m := footerFixture(t)
	m.streaming = true
	m.turnStart = time.Now().Add(-47 * time.Second)
	got := m.footer()
	if strings.Contains(got, "working") {
		t.Fatalf("dead word leaked: %q", got)
	}
	if !strings.Contains(got, "47s") {
		t.Fatalf("missing the ticking turn age: %q", got)
	}
	m.turnStart = time.Now().Add(-93 * time.Second)
	if got := m.footer(); !strings.Contains(got, "1m33s") {
		t.Fatalf("elapsed did not roll into minutes: %q", got)
	}
}

func TestIdleYoloDoesNotAnimateButMaintenanceDoes(t *testing.T) {
	m := footerFixture(t)
	m.yolo = true
	if m.animationActive() || m.startAnimation() != nil {
		t.Fatal("static yolo badge started an idle animation loop")
	}

	op := m.svc.BeginMaintenance(m.sessID)
	if op == nil {
		t.Fatal("could not reserve maintenance lane")
	}
	m.maintenance, m.maintenanceKind = op, "compact"
	m.maintenanceStart = time.Now().Add(-3 * time.Second)
	if !m.animationActive() || m.startAnimation() == nil {
		t.Fatal("active maintenance did not start animation")
	}
	if got := stripANSI(m.footer()); !strings.Contains(got, "3s") {
		t.Fatalf("maintenance elapsed time did not advance: %q", got)
	}
	op.Finish(nil, "")
	m, _ = m.handleEvent(<-m.svc.Events(m.sessID))
	if m.maintenance != nil || m.maintenanceStart != (time.Time{}) {
		t.Fatal("maintenance completion retained timing state")
	}
	m, cmd := m.Update(m.animation)
	if !m.animation.started.IsZero() {
		t.Fatal("completion left a recurring animation chain")
	}
	if cmd == nil || m.noticeScheduled.IsZero() {
		t.Fatal("completion did not schedule its one-shot hint expiry")
	}
	// The hint timer is not an animation loop: a further paint is inert.
	m, cmd = m.Update(animationTickMsg{})
	if cmd != nil || !m.animation.started.IsZero() {
		t.Fatal("idle hint scheduled recurring work")
	}

	m.streaming = true
	if m.startAnimation() == nil {
		t.Fatal("live work did not restart animation after idle")
	}
}

func TestFooterScrollHintUsesViewportPosition(t *testing.T) {
	m := scrollableMain(t).main
	m.resize(100, 30)
	for _, streaming := range []bool{false, true} {
		m.streaming = streaming
		m.queue = 2
		m.follow = true // The visible position, rather than follow, owns the hint.
		m.vp.GotoTop()
		m.footerHoverX = 0
		got := m.footer()
		if !strings.Contains(stripANSI(got), "↓ · +2q") || strings.Contains(got, "End") {
			t.Fatalf("scrolled footer (streaming %v): %q", streaming, stripANSI(got))
		}
		before := m.layoutFooter()
		m.footerHoverX = viewportMarginX + before.arrow
		got = m.footer()
		if !strings.Contains(got, "38;2;195;203;241m↓") || !strings.Contains(got, "38;2;139;147;184mEnd scroll to bottom") {
			t.Fatalf("scroll hint colors: %q", got)
		}
		m.footerHoverX = viewportMarginX + before.queue
		after := m.layoutFooter()
		if before.arrow != after.arrow || before.queue != after.queue || lipgloss.Width(before.row) != lipgloss.Width(after.row) {
			t.Fatal("hover moved a footer target")
		}
		if !strings.Contains(after.row, "38;2;224;175;104m+2q") || !strings.Contains(after.row, "38;2;139;147;184mclick to manage queue") {
			t.Fatalf("queue or hover color: %q", after.row)
		}
		m.vp.GotoBottom()
		m.follow = false // A selection may pause follow at the bottom.
		if m.layoutFooter().queue != before.queue {
			t.Fatal("queue target moved when the arrow disappeared")
		}
		if got := stripANSI(m.footer()); strings.Contains(got, "↓") {
			t.Fatalf("bottom footer retained scroll hint: %q", got)
		}
	}
}

func TestFooterQueueHitAreaAndTimer(t *testing.T) {
	m := footerFixture(t)
	m.cwd = "/home/example/Projects/arken"
	m.model = "test/muse-ember"
	m.yolo, m.effortHidden, m.streaming = false, false, true
	m.reasoningEffort = "medium"
	m.queue = 2
	m.turnStart = time.Now().Add(-time.Second)
	row := stripANSI(m.footer())
	index := strings.Index(row, "+2q")
	if index < 0 || !strings.Contains(row, "muse-ember [medium]") {
		t.Fatalf("hover reservation displaced the model or queue: %q", row)
	}
	x, y := viewportMarginX+lipgloss.Width(row[:index]), m.height-1
	if m.footerTargetAt(x+3, y) != footerNone {
		t.Fatal("blank cell after +2q opens the queue")
	}
	m, _ = m.Update(tea.MouseMotionMsg{X: x, Y: y})
	for _, age := range []time.Duration{12 * time.Second, time.Minute, 10 * time.Minute} {
		m.turnStart = time.Now().Add(-age)
		if got := stripANSI(m.footer()); !strings.Contains(got, "+2q · :queue") || m.footerTargetAt(x, y) != footerQueue {
			t.Fatalf("timer moved the queue under the pointer: %q", got)
		}
	}
	// The folder can change while the mouse is still. Don't keep showing
	// help for a count that moved away from the original screen cell.
	m.cwd = "/tmp"
	if got := stripANSI(m.footer()); strings.Contains(got, ":queue") || strings.Contains(got, "manage queue") {
		t.Fatalf("stale hover after reflow: %q", got)
	}
}

func TestQueuePopupPreservesDraftAndEditsByIdentity(t *testing.T) {
	m := footerFixture(t)
	op := m.svc.BeginMaintenance(m.sessID)
	if op == nil {
		t.Fatal("could not reserve queue fixture")
	}
	defer op.Finish(nil, "")
	defer m.svc.ClearQueue(m.sessID)
	m, _ = m.send(strings.Repeat("Long 日本語 prompt ", 12))
	m, _ = m.send("second waiting message")
	m.input.SetValue("unsent draft")
	for _, width := range []int{100, 80, 55, 40} {
		m.resize(width, 24)
		if !strings.Contains(m.footer(), "+2q") {
			t.Fatalf("queue badge missing at %d", width)
		}
	}
	m.resize(100, 30)
	layout := m.layoutFooter()
	m, _ = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: viewportMarginX + layout.queue, Y: m.height - 1})
	if m.queuePicker == nil || !strings.Contains(stripANSI(m.View()), "Queue · 2 waiting") {
		t.Fatal("footer click did not open the queue popup")
	}
	m, _ = m.Update(keyPress(tea.KeyDown, 0))
	id := m.queuePicker.selected
	m, _ = m.Update(keyPress(tea.KeyEnter, 0))
	if m.queuePicker.editing != id {
		t.Fatal("editor did not hold the selected message")
	}
	m.queuePicker.editor.SetValue("changed 日本語\nsecond line")
	m, _ = m.Update(keyPress(tea.KeyEnter, 0))
	if got := m.svc.QueuedMessages(m.sessID); len(got) != 2 || got[1].ID != id || got[1].Text != "changed 日本語\nsecond line" {
		t.Fatalf("save changed queue identity or position: %+v", got)
	}
	m, _ = m.Update(keyPress(tea.KeyDelete, 0))
	if m.queue != 1 || m.queueItems[0].ID == id {
		t.Fatal("delete did not cancel the selected message")
	}
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	if m.queuePicker != nil || m.input.Value() != "unsent draft" {
		t.Fatal("popup close changed the unsent draft")
	}
	m, _ = m.Update(keyPress(tea.KeyEscape, tea.ModCtrl))
	if m.queue != 0 || strings.Contains(m.footer(), "+1q") {
		t.Fatal("empty queue retained its footer badge")
	}
}

func TestFooterNeverOverflows(t *testing.T) {
	for _, width := range []int{100, 90, 80, 72, 64, 60, 56, 52, 48, 44, 40} {
		m := footerFixture(t)
		mm, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m = mm
		m.streaming = true
		m.turnStart = time.Now()
		m.queue = 2
		m.vp.SetContent(strings.Repeat("scrollable\n", 50))
		m.vp.GotoTop()
		got := m.footer()
		if got == "" {
			t.Fatalf("empty footer at width %d", width)
		}
		if w := lipgloss.Width(got); w > m.vp.Width() {
			t.Fatalf("footer width %d > %d at width %d:\n%s", w, m.vp.Width(), width, got)
		}
	}
}

func TestFooterDirNeverDegradesToBareEllipsis(t *testing.T) {
	m := footerFixture(t)
	m.cwd = "/home/example/Projects/arken"
	for _, width := range []int{60, 52, 48, 44, 40} {
		mm, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m = mm
		got := m.footer()
		if strings.Contains(got, " · … · ") || strings.HasSuffix(strings.TrimSpace(got), "… ·") {
			t.Fatalf("bare ellipsis dir at width %d: %q", width, got)
		}
	}
}

func TestFooterCrampedPrioritiesAndSafetyStates(t *testing.T) {
	for _, width := range []int{16, 18, 24, 40, 55, 80, 100} {
		m := footerFixture(t)
		mm, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m = mm
		m.model = "provider/界モデル"
		m.yolo = true
		m.streaming = true
		m.turnStart = time.Now()
		m.queue = 9
		m.svc.A.SetSessionResearch(m.sessID, true)
		plain := stripANSI(m.footer())
		if strings.TrimSpace(plain) == "" || strings.TrimSpace(plain) == "…" {
			t.Fatalf("meaningless footer at width %d: %q", width, plain)
		}
		for _, required := range []string{"*", "[discuss]", "0s"} {
			if !strings.Contains(plain, required) {
				t.Fatalf("safety/busy state %q missing at width %d: %q", required, width, plain)
			}
		}
		if strings.Contains(plain, "*…") {
			t.Fatalf("model identity became a bare ellipsis at width %d: %q", width, plain)
		}
	}

	for _, width := range []int{55, 80, 100} {
		m := footerFixture(t)
		mm, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m = mm
		m.streaming = true
		m.turnStart = time.Now()
		m.queue = 9
		plain := stripANSI(m.footer())
		if !strings.Contains(plain, "$0.00") {
			t.Fatalf("spend disappeared at width %d: %q", width, plain)
		}
	}
}

func TestLastTurnCostLifecycleAndRecovery(t *testing.T) {
	m := footerFixture(t)
	t.Cleanup(func() { _ = m.svc.Shutdown() })
	appendEntry := func(e session.Entry) {
		t.Helper()
		if err := m.store.Append(m.sessID, e); err != nil {
			t.Fatal(err)
		}
	}
	user := func(id string) session.Entry {
		return session.Entry{ID: id, TurnID: id, Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: id}}
	}
	appendEntry(session.Entry{ID: "old-missing", Type: session.EntryProviderUsage, RawResponse: []byte(`{"generation_id":"old"}`)})
	appendEntry(user("first"))
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnStarted, TurnID: "first"})
	appendEntry(session.Entry{ID: "summary", Type: session.EntryCompaction, FirstKeptEntryID: "first", RawResponse: []byte(`{"usage":{"cost":0.02}}`)})
	steering := user("steering")
	steering.TurnID = "first"
	appendEntry(steering)
	appendEntry(session.Entry{ID: "first-response", Type: session.EntryProviderUsage, TurnID: "first", RawResponse: []byte(`{"generation_id":"first"}`)})
	// A refresh can see the saved summary before its event reaches the UI.
	m.load()
	summary := agent.Event{Kind: agent.EventResponseCost, TurnID: "first", Cost: &session.ResponseCost{EntryID: "summary", Amount: 0.02, Known: true}}
	m, _ = m.handleEvent(summary)
	m, _ = m.handleEvent(summary)
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventResponseCost, TurnID: "first", Cost: &session.ResponseCost{EntryID: "first-response", GenerationID: "first"}})
	if got := stripANSI(m.spendText()); got != "$0.02" {
		t.Fatalf("live charges after history refresh: %q", got)
	}
	// The service can already have persisted the queued turn before the UI
	// consumes the previous completion event.
	appendEntry(user("second"))
	appendEntry(session.Entry{ID: "second-response", Type: session.EntryProviderUsage, TurnID: "second", RawResponse: []byte(`{"usage":{"cost":0.10}}`)})
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone, TurnID: "first", Canceled: true})
	if got := stripANSI(m.spendText()); got != "$0.02 (incomplete) · $0.12" {
		t.Fatalf("canceled turn: %q", got)
	}
	for _, width := range []int{40, 55, 80, 100} {
		m.resize(width, 24)
		if lipgloss.Width(m.footer()) > m.vp.Width() {
			t.Fatalf("cost overflows at %d", width)
		}
	}
	appendEntry(session.Entry{ID: "old-recovery", Type: session.EntryProviderUsage, TargetID: "old-missing", RawResponse: []byte(`{"generation_id":"old","usage":{"cost":0.50}}`)})
	appendEntry(session.Entry{ID: "first-recovery", Type: session.EntryProviderUsage, TargetID: "first-response", RawResponse: []byte(`{"generation_id":"first","usage":{"cost":0.03}}`)})
	m.load()
	if got := stripANSI(m.spendText()); got != "$0.05 · $0.65" {
		t.Fatalf("recovered turn mixed with old charge: %q", got)
	}
	if !strings.Contains(m.spendText(), "38;2;158;206;106m$0.05") {
		t.Fatal("turn cost lost requested green")
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnStarted, TurnID: "second"})
	if got := stripANSI(m.spendText()); got != "$0.65" {
		t.Fatalf("next turn retained result: %q", got)
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventResponseCost, TurnID: "second", Cost: &session.ResponseCost{EntryID: "second-response", Amount: 0.10, Known: true}})
	m, _ = m.handleEvent(summary)
	if got := stripANSI(m.spendText()); got != "$0.65" {
		t.Fatalf("queued turn double-counted or mixed with previous response: %q", got)
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone, TurnID: "second"})
	if got := stripANSI(m.spendText()); got != "$0.10 · $0.65" {
		t.Fatalf("second turn: %q", got)
	}
	resumed := newMainScreen(m.cfg, m.store, m.svc, m.sessID, m.model)
	if got := stripANSI(resumed.spendText()); got != "$0.65" {
		t.Fatalf("resume restored ephemeral result: %q", got)
	}
	// Duplicate/late events cannot restore an old result.
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone, TurnID: "first"})
	if got := stripANSI(m.spendText()); got != "$0.10 · $0.65" {
		t.Fatalf("stale event changed result: %q", got)
	}
}

func TestOldMissingCostDoesNotMarkNewTurnIncomplete(t *testing.T) {
	m := footerFixture(t)
	t.Cleanup(func() { _ = m.svc.Shutdown() })
	for _, e := range []session.Entry{
		{ID: "unknown", Type: session.EntryProviderUsage, RawResponse: []byte(`{"partial":true}`)},
		{ID: "new", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "new"}},
		{ID: "answer", TurnID: "new", Type: session.EntryProviderUsage, RawResponse: []byte(`{"usage":{"cost":0.10}}`)},
	} {
		if err := m.store.Append(m.sessID, e); err != nil {
			t.Fatal(err)
		}
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone, TurnID: "new"})
	if got := stripANSI(m.spendText()); got != "$0.10 · $0.10" {
		t.Fatalf("old missing cost leaked into new turn: %q", got)
	}
}

// Steering may consume the displayed head before its history event is painted.
func TestQueueCancelDoesNotDropSuccessorOfConsumedHead(t *testing.T) {
	m := footerFixture(t)
	op := m.svc.BeginMaintenance(m.sessID)
	if op == nil {
		t.Fatal("could not reserve lane")
	}
	defer op.Finish(nil, "")
	defer m.svc.ClearQueue(m.sessID)
	m, _ = m.send("steering head")
	m, _ = m.send("keep next")
	if err := m.svc.DropQueued(m.sessID, m.queueItems[0].ID); err != nil {
		t.Fatal(err)
	}
	m, _ = m.Update(keyPress(tea.KeyEscape, tea.ModCtrl))
	if m.queue != 1 || m.queueItems[0].Text != "keep next" {
		t.Fatal("stale cancel removed the successor")
	}
}

func TestQueueEditRejectsOverflowBeforeSave(t *testing.T) {
	m := footerFixture(t)
	op := m.svc.BeginMaintenance(m.sessID)
	if op == nil {
		t.Fatal("could not reserve queue fixture")
	}
	defer op.Finish(nil, "")
	defer m.svc.ClearQueue(m.sessID)
	m.resize(100, 30)
	initial := strings.Repeat("x\n", 98) + "99"
	m, _ = m.send(initial)
	m, _ = runQueue(m)
	step := func(msg tea.Msg) { m, _ = m.Update(msg) }
	enter := keyPress(tea.KeyEnter, 0)
	step(enter)
	step(keyPress(tea.KeyEnter, tea.ModShift))
	step(tea.PasteMsg{Content: strings.Repeat("line\r\n", 9900) + "end"})
	want := initial + "\n" + strings.Repeat("line\n", 9900) + "end"
	if m.queuePicker.editor.Value() != want {
		t.Fatal("queue lost newline at 99 rows or rejected valid CRLF paste")
	}
	step(tea.PasteMsg{Content: "partial\nshould never be saved"})
	if !strings.Contains(stripANSI(m.View()), "10,000 lines") {
		t.Fatal("missing overflow warning in queue editor")
	}
	step(enter)
	if got := m.svc.QueuedMessages(m.sessID); len(got) != 1 || got[0].Text != want {
		t.Fatal("Enter saved part of a rejected paste")
	}
}

func TestConcurrentMaintenanceOnlyAddsToSessionTotal(t *testing.T) {
	m := footerFixture(t)
	defer m.svc.Shutdown()
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnStarted, TurnID: "turn"})
	other, _ := session.NewStore(m.store.Dir)
	for _, e := range []session.Entry{
		{ID: "turn", TurnID: "turn", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "question"}},
		{ID: "response", ParentID: "turn", TurnID: "turn", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "answer"}, RawResponse: []byte(`{"usage":{"cost":0.12}}`)},
		{ID: "maintenance", ParentID: "response", Type: session.EntryCompaction, FirstKeptEntryID: "turn", RawResponse: []byte(`{"usage":{"cost":0.34}}`)},
	} {
		if err := other.AppendToBranch(m.sessID, e); err != nil {
			t.Fatal(err)
		}
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone, TurnID: "turn"})
	if got := stripANSI(m.spendText()); got != "$0.12 · $0.46" {
		t.Fatal(got)
	}
}
