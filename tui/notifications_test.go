package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
)

func TestDesktopNotificationsFromBatchedTurns(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux desktop integration")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "notifications")
	t.Setenv("ARKEN_NOTIFICATION_LOG", log)
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "notify-send"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$ARKEN_NOTIFICATION_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	app := Model{screen: screenEntry, main: contractMain(t)}
	if !app.View().ReportFocus {
		t.Fatal("terminal focus reporting is disabled")
	}
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd != nil {
			if batch, ok := cmd().(tea.BatchMsg); ok {
				for _, child := range batch {
					run(child)
				}
			}
		}
	}
	update := func(msg tea.Msg) {
		next, cmd := app.Update(msg)
		app = next.(Model)
		run(cmd)
	}
	deliver := func(events ...agent.Event) { update(eventBatchMsg(events)) }
	app.screen = screenMain
	deliver(agent.Event{Kind: agent.EventTurnDone, TurnID: "initially-focused"})
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("focused startup sent a notification: %v", err)
	}
	// Focus belongs to the terminal and must survive screen transitions.
	app.screen = screenEntry
	update(tea.BlurMsg{})
	app.screen = screenMain
	// Multiple completed turns can arrive in one UI update. Duplicate and
	// foreign events must not notify, and tool/recovery events aren't turn ends.
	deliver(
		agent.Event{Kind: agent.EventToolResult, TurnID: "one"},
		agent.Event{Kind: agent.EventProviderStatus, TurnID: "one"},
		agent.Event{Kind: agent.EventTurnDone, TurnID: "one", Text: "private reply"},
		agent.Event{Kind: agent.EventTurnDone, TurnID: "one"},
		agent.Event{Kind: agent.EventTurnDone, TurnID: "foreign", SessionID: "another session"},
		agent.Event{Kind: agent.EventTurnDone, TurnID: "canceled", Canceled: true},
		agent.Event{Kind: agent.EventError, TurnID: "failed", Text: "private error"},
		agent.Event{Kind: agent.EventTurnDone, TurnID: "two"},
	)
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(got), "--app-name=Arken\n") != 3 ||
		strings.Count(string(got), "Turn complete.\n") != 2 ||
		strings.Count(string(got), "Turn failed. Check Arken for details.\n") != 1 ||
		strings.Contains(string(got), "private") {
		t.Fatalf("unexpected notification delivery: %s", got)
	}
	update(tea.FocusMsg{})
	deliver(
		agent.Event{Kind: agent.EventTurnDone, TurnID: "returned-before-completion"},
		agent.Event{Kind: agent.EventError, TurnID: "focused-error"},
	)
	update(tea.BlurMsg{})
	// A completion suppressed while focused must not replay on leaving.
	deliver(agent.Event{Kind: agent.EventTurnDone, TurnID: "returned-before-completion"})
	afterFocus, err := os.ReadFile(log)
	if err != nil || string(afterFocus) != string(got) {
		t.Fatalf("focused or replayed completion wrote output: %s (%v)", afterFocus, err)
	}
	disabled := false
	app.main.cfg.DesktopNotificationsOpt = &disabled
	deliver(agent.Event{Kind: agent.EventTurnDone, TurnID: "disabled"})
	after, err := os.ReadFile(log)
	if err != nil || string(after) != string(got) {
		t.Fatalf("disabled notifications wrote output: %s (%v)", after, err)
	}
	app.main.cfg.DesktopNotificationsOpt = nil
	if err := os.Remove(filepath.Join(dir, "notify-send")); err != nil {
		t.Fatal(err)
	}
	deliver(agent.Event{Kind: agent.EventTurnDone, TurnID: "unavailable"})
}

func TestLoopNotificationIsAdvisoryAndOncePerTurn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux desktop integration")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "notifications")
	t.Setenv("ARKEN_NOTIFICATION_LOG", log)
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "notify-send"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$ARKEN_NOTIFICATION_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	m := contractMain(t)
	m.batching = true
	m.streaming = true
	m.turnID = "suspected"
	m.terminalBlurred = false
	deliver := func(ev agent.Event) {
		var cmd tea.Cmd
		m, cmd = m.handleEvent(ev)
		if cmd != nil {
			cmd()
		}
	}
	ev := agent.Event{Kind: agent.EventLoopSuspected, TurnID: m.turnID, SessionID: m.sessID, Text: "private transcript text"}
	deliver(ev)
	deliver(ev)
	if !m.streaming || m.turnID != "suspected" || !m.noticeTurn {
		t.Fatal("loop alert changed active turn lifecycle")
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(got), "Possible repetition detected.") != 1 || strings.Contains(string(got), "private") {
		t.Fatalf("wrong advisory notification: %s", got)
	}
	m.finishedTurns[ev.TurnID] = true
	deliver(ev)
	ev.TurnID = "foreign"
	ev.SessionID = "another session"
	deliver(ev)
	disabled := false
	m.cfg.DesktopNotificationsOpt = &disabled
	m.turnID = "disabled"
	ev.TurnID = m.turnID
	ev.SessionID = m.sessID
	deliver(ev)
	after, err := os.ReadFile(log)
	if err != nil || string(after) != string(got) {
		t.Fatalf("stale, foreign or disabled alert notified: %s (%v)", after, err)
	}
	m.cfg.DesktopNotificationsOpt = nil
	m.turnID = "next"
	ev.TurnID = m.turnID
	m.terminalBlurred = true
	deliver(ev)
	after, err = os.ReadFile(log)
	if err != nil || strings.Count(string(after), "Possible repetition detected.") != 2 {
		t.Fatalf("next turn did not alert while unfocused: %s (%v)", after, err)
	}
}
