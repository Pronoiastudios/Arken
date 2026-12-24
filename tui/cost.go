package tui

import (
	"time"

	"harness/session"

	tea "charm.land/bubbletea/v2"
)

type costRefreshMsg struct{ session string }

// Accounting can finish while the conversation is idle. A separate timer
// refreshes only spend, without consuming another turn's event subscription
// or changing live output, selection, scroll, or permission dialogs.
func (m *mainScreen) scheduleCostRefresh() tea.Cmd {
	if !m.costRefreshNeeded || m.costRefreshScheduled || m.costMissing == 0 {
		return nil
	}
	m.costRefreshNeeded = false
	m.costRefreshScheduled = true
	id := m.sessID
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg {
		return costRefreshMsg{session: id}
	})
}

// Keep only this screen's latest completed turn. Freeze its response IDs so
// later maintenance and recovery of older charges cannot inflate its cost.
func (m *mainScreen) finishTurnCost(turnID string, unsaved bool) {
	m.clearTurnCost()
	if turnID == "" {
		return
	}
	m.lastTurnEntries = make(map[string]bool)
	m.lastTurnUnsaved = unsaved
	tr, err := m.store.Load(m.sessID)
	if err != nil {
		m.lastTurnUnsaved = true
		return
	}
	inside := false
	for _, e := range tr.Entries {
		if e.ID == turnID {
			inside = true
		} else if inside && e.Type == session.EntryMessage && e.Message != nil && e.Message.Role == "user" && e.TurnID != turnID {
			break
		}
		// Intermediate retries and automatic summaries also belong to the
		// turn, even when older writers did not stamp their TurnID.
		if inside && len(e.RawResponse) > 0 && !(e.Type == session.EntryProviderUsage && e.TargetID != "") {
			m.lastTurnEntries[e.ID] = true
		}
	}
	m.refreshCost(tr)
}

func (m *mainScreen) clearTurnCost() {
	m.lastTurnEntries = nil
	m.lastTurnCost = session.CostAccounting{}
	m.lastTurnUnsaved = false
}
