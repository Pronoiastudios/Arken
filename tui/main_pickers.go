package tui

import (
	tea "charm.land/bubbletea/v2"
)

// refreshEffortPicker rebuilds an open effort picker against the authoritative
// session model and the fresh catalog (Audit F3). Levels are snapshotted at
// open; a model switch or catalog refresh in between would otherwise let
// confirm pin a level the new model cannot act on. Identical levels keep the
// existing picker so the cursor does not jump under the user. On load error
// the picker is left alone so a fallback model never retires live levels.
func (m *mainScreen) refreshEffortPicker() {
	if m.ep == nil {
		return
	}
	model, err := m.svc.A.SessionModelErr(m.sessID)
	if err != nil {
		return
	}
	fresh, ok := newEffortPicker(m.svc.A, model, m.svc.A.SessionReasoningEffort(m.sessID))
	if !ok {
		m.ep = nil
		m.setTransient("(effort levels changed — picker closed)")
		return
	}
	if !sameEffortLevels(m.ep.levels, fresh.levels) {
		m.ep = &fresh
	}
}

func sameEffortLevels(a, b []effortChoice) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (m mainScreen) modelPopupKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	if m.mp == nil {
		return m, nil
	}
	mp, cmd, act := m.mp.updateModelKey(msg)
	m.mp = &mp
	switch act {
	case pickerDismiss:
		m.mp = nil
		m.clearNotice()
		return m, nil
	case pickerConfirm:
		return m.confirmModelSwitch()
	}
	return m, cmd
}

func (m mainScreen) confirmModelSwitch() (mainScreen, tea.Cmd) {
	if m.mp == nil {
		return m, nil
	}
	visible := m.mp.visibleModels()
	if m.mp.loading || len(visible) == 0 || m.mp.cur < 0 || m.mp.cur >= len(visible) {
		return m, nil
	}
	selected := visible[m.mp.cur].name
	// Compare against the authoritative session model, not the cached footer
	// copy (Audit F2): m.model refreshes only on nav/switch/branch.
	// Surface load errors instead of comparing against a fallback.
	if authoritative, err := m.svc.A.SessionModelErr(m.sessID); err != nil {
		m.mp = nil
		m.setNotice(err.Error())
		return m, nil
	} else if selected == authoritative {
		m.mp = nil
		m.setTransient("(already on " + modelLabelFor(m.svc.A, selected) + ")")
		return m, nil
	}
	switched, err := m.svc.A.SwitchModel(m.sessID, selected)
	if err != nil {
		m.mp = nil
		m.setNotice(err.Error())
		return m, nil
	}
	m.mp = nil
	if !switched {
		m.setTransient("(already on " + modelLabelFor(m.svc.A, selected) + ")")
		return m, nil
	}
	if model, yolo, err := m.svc.SyncModelTrustErr(m.sessID); err != nil {
		m.setNotice(err.Error())
		return m, m.startAnimation()
	} else {
		m.model, m.yolo = model, yolo
	}
	m.refreshEffortPicker()
	m.refreshReasoningEffort()
	m.load()
	if m.yolo {
		m.setTransient("(switched to " + modelLabelFor(m.svc.A, selected) + " — yolo on)")
	} else {
		m.setTransient("(switched to " + modelLabelFor(m.svc.A, selected) + " — yolo off)")
	}
	m.renders()
	return m, m.startAnimation()
}

func (m mainScreen) renderModelPopup() string {
	w := m.width - 8
	if w > 72 {
		w = 72
	}
	if w < 20 {
		w = 20
	}
	rows := m.mp.renderModelRows(w, m.height)
	rows = append(rows, "", renderHint(modelPickerStatus(w), "↑↓", "enter", "esc"))
	return lipglossJoinVertical(rows...)
}

func (m mainScreen) effortPopupKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	if m.ep == nil {
		return m, nil
	}
	ep, act := m.ep.updateKey(msg)
	m.ep = &ep
	switch act {
	case pickerDismiss:
		m.ep = nil
		m.clearNotice()
		return m, nil
	case pickerConfirm:
		return m.confirmEffort()
	}
	return m, nil
}

func (m mainScreen) confirmEffort() (mainScreen, tea.Cmd) {
	if m.ep == nil {
		return m, nil
	}
	effort := m.ep.chosen()
	m.ep = nil
	return m.applyEffort(effort)
}

func (m mainScreen) renderEffortPopup() string {
	rows := m.ep.renderRows()
	rows = append(rows, "", renderHint("↑↓ choose · enter confirm · esc back", "↑↓", "enter", "esc"))
	return lipglossJoinVertical(rows...)
}

func (m mainScreen) openBranch() (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsBusy(m.sessID) {
		m.setTransient(busyNotice)
		return m, nil
	}
	m.clearSelection()
	b := newBranchPicker(m.svc, m.sessID)
	if b.err != "" {
		m.setNotice(b.err)
		return m, nil
	}
	m.bp = &b
	return m, nil
}
