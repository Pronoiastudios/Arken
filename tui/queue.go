package tui

import (
	"fmt"
	"strings"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type queuePicker struct {
	selected string
	index    int
	editing  string
	images   int
	editor   promptEditor
	err      string
}

func (p *queuePicker) sync(items []agent.QueuedMessage) {
	for i, item := range items {
		if item.ID == p.selected {
			p.index = i
			return
		}
	}
	p.index = min(p.index, max(0, len(items)-1))
	p.selected = ""
	if len(items) > 0 {
		p.selected = items[p.index].ID
	}
}

func runQueue(m mainScreen) (mainScreen, tea.Cmd) {
	m.clearSelection()
	m.cp = nil
	m.footerHoverX = 0
	m.queuePicker = &queuePicker{}
	m.refreshQueue()
	return m, nil
}

func (m mainScreen) queuePickerKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	p := m.queuePicker
	if p.editing != "" {
		switch msg.String() {
		case "esc", "enter":
			var value *string
			if msg.String() == "enter" {
				text := p.editor.Value()
				value = &text
			}
			if err := m.svc.FinishQueuedEdit(m.sessID, p.editing, value, m.model, m.viewID); err != nil {
				p.err = err.Error()
				// Escape must still let the owner leave a removed/stopped item.
				if msg.String() != "esc" {
					return m, nil
				}
			}
			p.editing, p.err = "", ""
			m.refreshQueue()
			return m, nil
		default:
			return m.updateQueueEditor(msg)
		}
	}
	switch msg.String() {
	case "esc":
		m.queuePicker = nil
	case "up", "down", "pgup", "pgdown", "home", "end":
		delta := 1
		if msg.String() == "pgup" || msg.String() == "pgdown" {
			delta = max(1, m.height-10)
		}
		switch msg.String() {
		case "up", "pgup":
			p.index -= delta
		case "down", "pgdown":
			p.index += delta
		case "home":
			p.index = 0
		case "end":
			p.index = len(m.queueItems) - 1
		}
		p.index = clampInt(p.index, 0, max(0, len(m.queueItems)-1))
		if len(m.queueItems) > 0 {
			p.selected = m.queueItems[p.index].ID
		}
		p.err = ""
	case "s":
		if p.selected != "" {
			p.err = ""
			if err := m.svc.ToggleQueuedSteering(m.sessID, p.selected); err != nil {
				p.err = err.Error()
			}
			m.refreshQueue()
		}
	case "delete":
		if p.selected != "" {
			if err := m.svc.DropQueued(m.sessID, p.selected); err != nil {
				p.err = err.Error()
			} else {
				p.err = ""
				m.setTransient("Queued message canceled")
			}
			m.refreshQueue()
		}
	case "enter":
		if p.selected == "" {
			return m, nil
		}
		item, err := m.svc.BeginQueuedEdit(m.sessID, p.selected)
		if err != nil {
			p.err = err.Error()
			m.refreshQueue()
			return m, nil
		}
		p.editor = newPromptEditor(false)
		if !p.editor.SetValue(item.Text) {
			_ = m.svc.FinishQueuedEdit(m.sessID, item.ID, nil)
			p.err = promptLineLimitNotice
			return m, nil
		}
		p.editing, p.images, p.err = item.ID, item.ImageCount, ""
		m.sizeQueueEditor()
		return m, p.editor.cursor.Focus()
	}
	return m, nil
}

func (m mainScreen) updateQueueEditor(msg tea.Msg) (mainScreen, tea.Cmd) {
	if m.queuePicker == nil || m.queuePicker.editing == "" {
		return m, nil
	}
	p := m.queuePicker
	before := p.editor.Value()
	cmd, warning := p.editor.edit(msg)
	if warning != "" || p.editor.Value() != before {
		p.err = warning
	}
	return m, cmd
}

func (m mainScreen) queuePickerWidth() int { return max(1, min(72, m.width-8)) }

func (m *mainScreen) sizeQueueEditor() {
	p := m.queuePicker
	p.editor.SetWidth(m.queuePickerWidth())
	p.editor.height = max(1, min(8, m.height-10-len(m.queueWarning(m.queuePickerWidth()))))
}

// The popup covers both the footer and the normal model-change notice.
// Keep the destination visible through Enter, including on a second refusal.
func (m mainScreen) queueWarning(width int) []string {
	p := m.queuePicker
	for _, item := range m.queueItems {
		if p.editing != "" && item.ID != p.editing {
			continue
		}
		if p.editing == "" && item.ID != p.selected && !item.Held {
			continue
		}
		if item.SubmittedModel == "" || item.SubmittedModel == m.model {
			if item.SubmittedView != "" && item.SubmittedView != m.viewID {
				return []string{amber.Render(ansi.Truncate("Conversation changed · review before retrying", width, "…"))}
			}
			continue
		}
		trust := "yolo off"
		if m.yolo {
			trust = "yolo on"
		}
		rows := []string{amber.Render("Model changed · " + trust)}
		for _, line := range strings.Split(ansi.Hardwrap(pickerPathText(m.model), width, true), "\n") {
			rows = append(rows, amber.Render(line))
		}
		return rows
	}
	return nil
}

func (m mainScreen) renderQueuePicker() string {
	p := m.queuePicker
	w := m.queuePickerWidth()
	clip := func(s string) string { return ansi.Truncate(s, w, "…") }
	warning := m.queueWarning(w)
	var rows []string
	if p.editing != "" {
		rows = append([]string{popupHeader("Edit queued message")}, warning...)
		rows = append(rows, "", p.editor.View())
		if p.images > 0 {
			rows = append(rows, dim.Render(imageAttachmentLabel(p.images)))
		}
		rows = append(rows, "", amber.Render(clip(p.err)),
			clip(renderHint("enter save · shift+enter newline", "enter", "shift+enter")),
			clip(renderHint("esc back · keeps the original message", "esc")))
	} else {
		rows = append([]string{popupHeader(fmt.Sprintf("Queue · %d waiting", m.queue))}, warning...)
		rows = append(rows, "")
		start, end := modelWindow(p.index, len(m.queueItems), max(1, m.height-10-len(warning)))
		if m.queue == 0 {
			rows = append(rows, text.Render("No queued messages."))
		}
		for i := start; i < end; i++ {
			item := m.queueItems[i]
			suffix := ""
			if item.ImageCount > 0 {
				suffix = " · " + imageAttachmentLabel(item.ImageCount)
			}
			if item.Held {
				suffix += " · held"
			}
			if item.Steering {
				suffix += " · after tools"
			}
			label := singleLinePaste(permissionText(item.Text))
			if label == "" {
				label = "(images only)"
			}
			prefix := fmt.Sprintf("%d  ", i+1)
			label = ansi.Truncate(label, max(1, w-2-lipgloss.Width(prefix+suffix)), "…")
			line := clip(prefix + label + suffix)
			if item.ID == p.selected {
				rows = append(rows, accent.Render("› "+line))
			} else {
				rows = append(rows, text.Render("  "+line))
			}
		}
		rows = append(rows, "", amber.Render(clip(p.err)),
			clip(renderHint("↑↓ choose · enter edit · delete cancel", "↑↓", "enter", "delete")),
			renderHint("s steer next after tools · esc close", "s", "esc"))
	}
	return lipgloss.NewStyle().Width(w).Render(strings.Join(rows, "\n"))
}
