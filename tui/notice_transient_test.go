package tui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
)

func TestNoticeExpiresWithoutInputAndReclaimsRow(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setTransient("(reasoning hidden — still stored)")
	m, cmd := m.Update(animationTickMsg{})
	if cmd == nil || !m.noticeScheduled.Equal(m.noticeExpires) {
		t.Fatal("expiry was not scheduled through the normal update loop")
	}
	if m.scheduleNoticeExpiry() != nil {
		t.Fatal("ordinary repaint scheduled a duplicate timer")
	}
	height := m.vp.Height()
	due := m.noticeExpires
	m, _ = m.Update(noticeExpiredMsg{session: m.sessID, deadline: due, at: due})
	if m.notice != "" || m.vp.Height() <= height || strings.Contains(stripANSI(m.View()), "reasoning hidden") {
		t.Fatal("expired hint or its reserved row remained on screen")
	}
}

func TestOldNoticeTimerCannotEraseReplacement(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setTransient("(copied)")
	old := noticeExpiredMsg{session: m.sessID, deadline: m.noticeExpires, at: m.noticeExpires}
	for _, sticky := range []bool{false, true} {
		if sticky {
			m.setNotice("could not save")
		} else {
			m.setTransient("(copied)") // Same text, new lifetime.
		}
		want := m.notice
		m, _ = m.Update(old)
		if m.notice != want {
			t.Fatal("old timer erased newer feedback or an error")
		}
	}
	m.setTransient("(new session)")
	m, _ = m.Update(noticeExpiredMsg{session: "another-session", deadline: m.noticeExpires, at: m.noticeExpires})
	if m.notice == "" {
		t.Fatal("another session's timer cleared this hint")
	}
}

func TestNoticeClearsOnNavigationAndPaste(t *testing.T) {
	for _, msg := range []tea.Msg{keyPress(tea.KeyLeft, 0), keyPress(tea.KeyDown, 0), tea.PasteMsg{Content: ""}, tea.MouseWheelMsg{Button: tea.MouseWheelUp}} {
		root, _, _ := routedMain(t)
		m := root.main
		m.setTransient("(effort default)")
		m, _ = m.Update(msg)
		if m.notice != "" {
			t.Fatalf("%T retained old feedback: %q", msg, m.notice)
		}
	}
}

func TestHintsForErrorsInputsAndPermissionsHaveNoTimeout(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	for _, hint := range []string{"could not save", "attach path:", "(1/3 · up/down · esc close)", "(compacting…)"} {
		m.setNotice(hint)
		m.expireNotice(time.Now().Add(24 * time.Hour))
		if m.notice != hint || m.scheduleNoticeExpiry() != nil {
			t.Fatalf("persistent hint was timed: %q", hint)
		}
	}
	reply := make(chan bool, 1)
	m.perm = &permDialog{tool: "bash", reply: reply}
	m.setTransient("(copied)")
	due := m.noticeExpires
	m, _ = m.Update(noticeExpiredMsg{session: m.sessID, deadline: due, at: due})
	if m.perm == nil || len(reply) != 0 {
		t.Fatal("hint timeout affected a pending permission")
	}
}

func TestTurnNoticeEndsWithTurnButDoesNotClearLaterError(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventNotice, Text: "retrying provider"})
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone})
	if m.notice != "" {
		t.Fatalf("finished turn retained progress: %q", m.notice)
	}
	m.setTurnNotice("canceling")
	m.setNotice("could not save")
	m.finalize()
	if m.notice != "could not save" {
		t.Fatal("turn completion erased an independently owned error")
	}
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventNotice, Text: "stopped repeated tool calls", IsError: true})
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnDone})
	if m.notice != "stopped repeated tool calls" || m.noticeTransient {
		t.Fatal("turn completion hid a backend warning")
	}
}

func TestProviderStatusClearsOnlyItsOwnNotice(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.streaming = true
	m.turnID = "active"
	status := func(turn, text string) agent.Event {
		return agent.Event{Kind: agent.EventProviderStatus, TurnID: turn, Text: text}
	}
	m, _ = m.handleEvent(status("active", "retry in 1s"))
	height := m.vp.Height()
	m, _ = m.handleEvent(status("active", "retrying"))
	if m.notice != "retrying" || m.noticeTransient {
		t.Fatalf("recovery state not replaced: %q", m.notice)
	}
	m, _ = m.handleEvent(status("old", ""))
	if m.notice != "retrying" {
		t.Fatal("stale turn cleared active recovery")
	}
	m, _ = m.handleEvent(status("active", ""))
	if m.notice != "" || m.vp.Height() <= height || !m.streaming {
		t.Fatal("recovery notice did not release its row during the running turn")
	}
	for _, replacement := range []string{"could not save", "canceling"} {
		m, _ = m.handleEvent(status("active", "retrying"))
		if replacement == "canceling" {
			m.setTurnNotice(replacement)
		} else {
			m.setNotice(replacement)
		}
		m, _ = m.handleEvent(status("active", ""))
		if m.notice != replacement {
			t.Fatalf("recovery erased newer notice %q", replacement)
		}
	}
}

func TestNoticeExpiredWhileAwayDoesNotReappear(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setTransient("(copied)")
	m.noticeExpires = time.Now().Add(-time.Second)
	m.noticeScheduled = m.noticeExpires
	// Navigation back sends a size message, even if the timer was delivered
	// to the session picker and therefore never reached this screen.
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if m.notice != "" {
		t.Fatal("returning from navigation resurrected expired feedback")
	}
}

func TestTransientNoticeClearsOnTyping(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setTransient("(yolo off)")
	if !m.noticeTransient {
		t.Fatal("setTransient did not mark transient")
	}
	m, _ = m.updateEditor(tea.KeyPressMsg{Code: 'x', Text: "x"}, false)
	if m.notice != "" {
		t.Fatalf("transient survived typing: %q", m.notice)
	}
}

func TestStickyNoticeSurvivesTyping(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setNotice("no session abc")
	m, _ = m.updateEditor(tea.KeyPressMsg{Code: 'x', Text: "x"}, false)
	if m.notice == "" {
		t.Fatal("sticky error cleared on typing")
	}
}

func TestYoloOffNoticeIsTransient(t *testing.T) {
	root, _, id := routedMain(t)
	m, _ := runDiscuss(root.main)
	if err := m.svc.SetYolo(id, true); err != nil {
		t.Fatal(err)
	}
	m.yolo = m.svc.Yolo(id)
	m, _ = typeCommand(m, ":yolo")
	if !strings.Contains(m.notice, "yolo off") {
		t.Fatalf("toggle-off notice = %q", m.notice)
	}
	if !m.noticeTransient {
		t.Fatalf("yolo off notice must be transient: %q", m.notice)
	}
}

func TestResetEditorClearsTransientKeepsSticky(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setTransient("(effort default)")
	m.resetEditor()
	if m.notice != "" {
		t.Fatalf("resetEditor left transient: %q", m.notice)
	}
	m.setNotice("attach path:")
	m.resetEditor()
	if m.notice == "" {
		t.Fatal("resetEditor cleared a sticky mode prompt")
	}
}

func TestQueuedSendNoticeExpiresWithoutHidingFooterCount(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	op := m.svc.BeginMaintenance(m.sessID)
	if op == nil {
		t.Fatal("could not reserve the lane")
	}
	defer op.Finish(nil, "")
	defer m.svc.ClearQueue(m.sessID)
	m, _ = m.send("queued prompt for test")
	if m.notice != "Message queued · 1 waiting" || !m.noticeTransient {
		t.Fatalf("queued send needs a transient confirmation: %q", m.notice)
	}
	if m.queue != 1 {
		t.Fatalf("queue = %d, want 1", m.queue)
	}
	view := stripANSI(m.View())
	if got := strings.Count(view, "Message queued"); got != 1 {
		t.Fatalf("queue confirmations = %d, want 1:\n%s", got, view)
	}
	m.expireNotice(m.noticeExpires)
	view = stripANSI(m.View())
	if strings.Contains(view, "Message queued") || !strings.Contains(view, "+1q") {
		t.Fatalf("expired confirmation lost queue state:\n%s", view)
	}
}

func TestQueuedImageCountAppearsInPopup(t *testing.T) {
	root, ag, _ := routedMain(t)
	m := root.main
	path := filepath.Join(t.TempDir(), "pixel.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.White)
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ag.AttachImage(m.sessID, path); err != nil {
		t.Fatal(err)
	}
	op := m.svc.BeginMaintenance(m.sessID)
	if op == nil {
		t.Fatal("could not reserve the lane")
	}
	defer op.Finish(nil, "")
	defer m.svc.ClearQueue(m.sessID)
	m, _ = m.send("queued with image")
	m, _ = runQueue(m)
	view := stripANSI(m.View())
	if !strings.Contains(view, "Queue · 1 waiting") {
		t.Fatalf("queue popup not visible:\n%s", view)
	}
	if !strings.Contains(view, "1 image attached") {
		t.Fatalf("queue line lost the image count:\n%s", view)
	}
}
