package tui

import (
	"harness/agent"

	tea "charm.land/bubbletea/v2"
)

type effortChoice struct {
	value string
	label string
}

type effortPicker struct {
	levels []effortChoice
	cur    int
}

func newEffortPicker(ag *agent.Agent, model, current string) (effortPicker, bool) {
	info, ok := ag.CachedModelInfo(model)
	if !ok || !info.HasActionableReasoning() {
		return effortPicker{}, false
	}
	p := effortPicker{levels: []effortChoice{{value: "", label: "default"}}}
	for _, effort := range info.Reasoning.SupportedEfforts {
		if info.EffortAllowed(effort) {
			p.levels = append(p.levels, effortChoice{value: effort, label: effort})
		}
	}
	if info.CanEnableReasoning() {
		p.levels = append(p.levels, effortChoice{value: "on", label: "on"})
	}
	if info.CanDisableReasoning() {
		p.levels = append(p.levels, effortChoice{value: "off", label: "off"})
	}
	for i, l := range p.levels {
		if l.value == current {
			p.cur = i
			break
		}
	}
	return p, true
}

func (p effortPicker) updateKey(msg tea.KeyPressMsg) (effortPicker, pickerAction) {
	switch msg.String() {
	case "esc":
		return p, pickerDismiss
	case "up":
		p.cur = clampInt(p.cur-1, 0, len(p.levels)-1)
	case "down":
		p.cur = clampInt(p.cur+1, 0, len(p.levels)-1)
	case "enter":
		return p, pickerConfirm
	}
	return p, pickerNone
}

func (p effortPicker) chosen() string {
	return p.levels[p.cur].value
}

func (p effortPicker) renderRows() []string {
	rows := []string{popupHeader("Effort"), ""}
	for i, l := range p.levels {
		mark := "  "
		label := text.Render(l.label)
		if i == p.cur {
			mark = "› "
			label = accent.Render(l.label)
		}
		rows = append(rows, mark+label)
	}
	return rows
}
