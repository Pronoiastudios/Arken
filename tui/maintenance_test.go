package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
)

// Execute the submitted batch, including the service-event consumer. A worker
// returning is no longer itself the completion event presented to the TUI.
func runMaintenanceCommands(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, child := range batch {
			m = runMaintenanceCommands(t, m, child)
		}
		return m
	}
	if msg != nil {
		updated, _ := m.Update(msg)
		m = updated.(Model)
	}
	return m
}

func TestEscapeCancelsMaintenanceBeforeWorkerStarts(t *testing.T) {
	for _, kind := range []string{"compact", "branch"} {
		t.Run(kind, func(t *testing.T) {
			m, _, id := routedMain(t)
			appendCopyFixture(t, m.store, id)
			before, err := m.store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			m.main.load()
			m.main.turnID = "previous-completed-turn"
			var cmd tea.Cmd
			if kind == "compact" {
				m.main.input.SetValue(":compact")
			} else {
				m.main, _ = m.main.openBranch()
				// Enter on the current reply closes the picker without starting a jump.
				m.main, _ = m.main.Update(keyPress(tea.KeyUp, 0))
			}
			m.main, cmd = m.main.Update(keyPress(tea.KeyEnter, 0))
			op := m.main.maintenance
			if op == nil {
				t.Fatal("operation not tracked by UI")
			}
			updated, _ := m.Update(keyPress(tea.KeyEscape, 0))
			m = updated.(Model)
			if op.Context.Err() != context.Canceled {
				t.Fatal("Escape missed maintenance")
			}
			m = runMaintenanceCommands(t, m, cmd)
			if m.main.maintenance != nil || m.main.bp != nil || m.svc.IsAnyBusy() || !strings.Contains(m.main.notice, "canceled") {
				t.Fatalf("canceled operation not settled: %q", m.main.notice)
			}
			after, err := m.store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if after.TipID() != before.TipID() || len(after.Entries) != len(before.Entries) {
				t.Fatal("canceled operation changed history")
			}
		})
	}
}

func TestLateMaintenanceCompletionCannotResetNewTurn(t *testing.T) {
	m, _, id := routedMain(t)
	op := m.svc.BeginMaintenance(id)
	m.main.maintenance, m.main.maintenanceKind = op, "branch"
	op.Finish(nil, "")
	ev := <-m.svc.Events(id)
	m.main, _ = m.main.handleEvent(agent.Event{Kind: agent.EventTurnStarted, SessionID: id, TurnID: "new-turn", MessageID: "new-user", Text: "new prompt"})
	m.main.live = []item{{kind: kindAsst, text: "new partial"}}
	m.main.notice = "new notice"
	m.main, _ = m.main.handleEvent(ev)
	if !m.main.streaming || m.main.turnID != "new-turn" || len(m.main.live) != 1 || m.main.notice != "new notice" {
		t.Fatal("old maintenance reset the promoted turn")
	}
	m.main, _ = m.main.handleEvent(ev)
	if !m.main.streaming || m.main.turnID != "new-turn" {
		t.Fatal("duplicate completion affected current work")
	}
}

func TestOnlyOneServiceEventPumpCanBeScheduled(t *testing.T) {
	m, _, _ := routedMain(t)
	if m.main.pump() == nil || m.main.pump() != nil {
		t.Fatal("multiple readers could race for the same session events")
	}
	// Receiving the scheduled batch releases the reader reservation.
	m.main, _ = m.main.Update(eventBatchMsg{})
	if m.main.reader != nil {
		t.Fatal("idle batch left a phantom event reader")
	}
}

func TestMaintenanceStorageFailureIsNotHiddenByCancellation(t *testing.T) {
	for _, kind := range []string{"compact", "branch"} {
		t.Run(kind, func(t *testing.T) {
			m, _, id := routedMain(t)
			op := m.svc.BeginMaintenance(id)
			m.main.maintenance, m.main.maintenanceKind = op, kind
			op.Finish(errors.Join(context.Canceled, agent.ErrUnsaved), "")
			m.main, _ = m.main.handleEvent(<-m.svc.Events(id))
			if !strings.Contains(m.main.notice, agent.ErrUnsaved.Error()) {
				t.Fatalf("save failure hidden by cancellation: %q", m.main.notice)
			}
		})
	}
}

// Settlement used to stop the reader even when a later completion was already
// buffered. This catches that silent fast-queue reply loss without timing sleeps.
func TestIdleBatchDrainsBufferedServiceEvents(t *testing.T) {
	m, _, id := routedMain(t)
	op := m.svc.BeginMaintenance(id)
	op.Finish(nil, "")
	if m.svc.IsAnyBusy() {
		t.Fatal("fixture did not settle")
	}
	m.main, _ = m.main.Update(eventBatchMsg{})
	if m.main.reader == nil {
		t.Fatal("idle UI stopped before draining a buffered completion")
	}
	ev := <-m.svc.Events(id)
	m.main, _ = m.main.Update(eventBatchMsg{ev})
	if m.main.reader != nil {
		t.Fatal("drained idle UI retained a phantom reader")
	}
}
