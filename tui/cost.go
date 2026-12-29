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

func (m *mainScreen) refreshCost(tr *session.Transcript) {
	m.costByEntry = nil
	m.cost, m.costMissing = 0, 0
	m.lastTurnCost = session.CostAccounting{}
	session.WalkResponseCosts(tr, func(c session.ResponseCost) {
		m.addSessionCost(c)
		if m.lastTurnEntries[c.EntryID] {
			m.lastTurnCost.Add(c)
		}
	})
}

func (m *mainScreen) addSessionCost(c session.ResponseCost) {
	if m.costByEntry == nil {
		m.costByEntry = make(map[string]session.ResponseCost)
	}
	m.costByEntry[c.EntryID] = c
	if c.Known {
		m.cost += c.Amount
	} else {
		m.costMissing++
	}
}

func (m *mainScreen) recordTurnCost(c session.ResponseCost) {
	if m.lastTurnEntries[c.EntryID] {
		return
	}
	// A history or recovery refresh can read the saved response before
	// its event arrives. Keep the recovered amount and count it only once.
	if saved, ok := m.costByEntry[c.EntryID]; ok {
		c = saved
	} else {
		m.addSessionCost(c)
	}
	if m.lastTurnEntries == nil {
		m.lastTurnEntries = make(map[string]bool)
	}
	m.lastTurnEntries[c.EntryID] = true
	m.lastTurnCost.Add(c)
}

// Keep only this screen's latest completed turn. Freeze its response IDs so
// later maintenance and recovery of older charges cannot inflate its cost.
func (m *mainScreen) finishTurnCost(turnID string, unsaved bool) {
	if turnID == "" {
		m.clearTurnCost()
		return
	}
	tr, err := m.store.Load(m.sessID)
	if err != nil {
		// Preserve the confirmed running amount if the final read fails.
		if turnID != m.turnID || m.lastTurnEntries == nil {
			m.clearTurnCost()
			m.lastTurnEntries = make(map[string]bool)
		}
		m.lastTurnUnsaved = true
		return
	}
	m.lastTurnEntries = make(map[string]bool)
	m.lastTurnUnsaved = unsaved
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
