package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"harness/session"
	"harness/tools"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

type labelDoneMsg struct {
	session string
	label   string
	err     error
}

type exportDoneMsg struct {
	session string
	path    string
	err     error
}

func (m *mainScreen) openKeyInput() {
	in := textinput.New()
	in.Prompt = "OpenRouter API key: "
	in.Placeholder = "sk-or-…"
	in.CharLimit = 512
	in.EchoMode = textinput.EchoPassword
	in.EchoCharacter = '•'
	in.SetWidth(max(12, m.width-28))
	in.Focus()
	m.keyInput = in
	m.keyMode = true
	m.setNotice("paste key · enter save · esc cancel", "enter", "esc")
}

func (m mainScreen) keyInputKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.keyMode = false
		m.keyInput = textinput.Model{}
		m.setTransient("(key unchanged)")
		return m, nil
	case "enter":
		key := strings.TrimSpace(m.keyInput.Value())
		if key == "" {
			m.setTransient("(empty key)")
			return m, nil
		}
		if err := m.cfg.UpdateAPIKey(key); err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		m.svc.A.SetAPIKey(key)
		m.keyMode = false
		m.keyInput = textinput.Model{}
		m.setTransient("(key saved · " + m.cfg.MaskedKey() + ")")
		return m, nil
	}
	var cmd tea.Cmd
	m.keyInput, cmd = m.keyInput.Update(msg)
	return m, cmd
}

func (m mainScreen) labelKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.labelMode = false
		m.label = ""
		m.clearNotice()
	case "backspace":
		if r := []rune(m.label); len(r) > 0 {
			m.label = string(r[:len(r)-1])
		}
	case "enter":
		lab := strings.TrimSpace(m.label)
		m.labelMode = false
		m.label = ""
		return m.saveLabel(lab)
	default:
		if value := printableKey(msg); value != "" {
			m.label += value
		}
	}
	return m, nil
}

func (m mainScreen) exportKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.exportMode = false
		m.exportPath = ""
		m.clearNotice()
	case "backspace":
		if r := []rune(m.exportPath); len(r) > 0 {
			m.exportPath = string(r[:len(r)-1])
		}
	case "enter":
		path := strings.TrimSpace(m.exportPath)
		m.exportMode = false
		m.exportPath = ""
		return m.saveExport(path)
	default:
		if value := printableKey(msg); value != "" {
			m.exportPath += value
		}
	}
	return m, nil
}

func (m mainScreen) saveExport(value string) (mainScreen, tea.Cmd) {
	if m.exportBusy {
		m.setTransient("(export busy)")
		return m, nil
	}
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	path, data, err := prepareExport(m.store, m.sessID, m.cwd, value)
	if err != nil {
		m.setNotice(err.Error())
		return m, nil
	}
	m.exportBusy = true
	m.setNotice("(exporting…)")
	return m, func() tea.Msg {
		return exportDoneMsg{session: m.sessID, path: path, err: writeExport(path, data)}
	}
}

func (m mainScreen) saveLabel(label string) (mainScreen, tea.Cmd) {
	if m.labelBusy {
		m.setTransient("(label pending)")
		return m, nil
	}
	turnID := m.turnID
	if turnID == "" {
		turnID = m.svc.ActiveTurnID(m.sessID)
	}
	if turnID == "" && !m.svc.IsBusy(m.sessID) {
		err := m.svc.A.LabelCurrent(m.sessID, label)
		return m.Update(labelDoneMsg{session: m.sessID, label: label, err: err})
	}
	m.labelBusy = true
	m.setNotice("(label saved when turn finishes)")
	sessID, ag := m.sessID, m.svc.A
	return m, func() tea.Msg {
		if turnID != "" {
			return labelDoneMsg{session: sessID, label: label, err: ag.LabelTurn(sessID, turnID, label)}
		}
		return labelDoneMsg{session: sessID, label: label, err: ag.LabelEntry(sessID, m.labelTarget, label)}
	}
}

func (m mainScreen) permKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	if m.perm == nil {
		return m, nil
	}
	expired := false
	select {
	case <-m.perm.done:
		expired = true
	default:
	}
	if m.perm.turnID != "" && !m.svc.TurnActive(m.sessID, m.perm.turnID) {
		expired = true
	}
	if expired {
		m.perm = nil
		return m, nil
	}
	switch msg.String() {
	case "pgdown", "pgup", "home", "end":
		rows, page := m.permissionRows()
		m.perm.offset = movePickerCursor(msg.String(), m.perm.offset, len(rows)-page+1, page)
	case "up":
		m.perm.cursor = (m.perm.cursor + len(m.perm.options()) - 1) % len(m.perm.options())
	case "down":
		m.perm.cursor = (m.perm.cursor + 1) % len(m.perm.options())
	case "enter", "esc", "q":
		if msg.String() == "enter" && m.perm.cursor != 0 {
			option := m.perm.options()[m.perm.cursor]
			m.svc.ApprovePermission(m.sessID, m.perm.turnID, m.perm.tool, option.scope, m.perm.reply)
		} else {
			select {
			case m.perm.reply <- false:
			default:
			}
		}
		m.perm = nil
	}
	return m, nil
}

func (m mainScreen) yoloConfirmKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	switch msg.String() {
	case "enter", "y":
		var err error
		if m.svc.SessionResearch(m.sessID) {
			if m.streaming || m.svc.IsAnyBusy() {
				m.setTransient(busyNotice)
				m.yoloAsk = false
				return m, nil
			}
			_, err = m.svc.A.ToggleResearch(m.sessID)
			if err == nil {
				m.load()
			}
		}
		if err == nil {
			err = m.svc.SetYolo(m.sessID, true)
		}
		m.yolo = m.svc.Yolo(m.sessID)
		if err != nil {
			m.setNotice("(yolo off: " + err.Error() + ")")
		} else {
			m.setTransient("(yolo on)")
		}
		m.yoloAsk = false
		return m, nil
	case "esc", "q", "n":
		m.setTransient("(yolo off)")
		m.yoloAsk = false
	}
	return m, nil
}

func (m mainScreen) attachKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.attachMode = false
		m.attach = ""
		m.clearNotice()
	case "backspace":
		if r := []rune(m.attach); len(r) > 0 {
			m.attach = string(r[:len(r)-1])
		}
	case "enter":
		path := strings.TrimSpace(m.attach)
		m.attachMode = false
		m.attach = ""
		if path == "" {
			m.setTransient("(empty path)")
			return m, nil
		}
		if err := m.svc.A.AttachImage(m.sessID, path); err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		m.pending = pendingFrom(m.svc.A, m.sessID, false)
		m.setTransient("(attached " + path + ")")
	default:
		if value := printableKey(msg); value != "" {
			m.attach += value
		}
	}
	return m, nil
}

func (m mainScreen) clipNameKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.clipNameMode = false
		m.clipName = ""
		m.clipBytes = nil
		m.setTransient("(canceled)")
	case "backspace":
		if r := []rune(m.clipName); len(r) > 0 {
			m.clipName = string(r[:len(r)-1])
		}
	case "enter":
		data := m.clipBytes
		name := m.clipName
		m.clipNameMode = false
		m.clipName = ""
		m.clipBytes = nil
		if len(data) == 0 {
			m.setTransient("(nothing to attach)")
			return m, nil
		}
		path, staged, err := writeClipFile(os.TempDir(), name, data)
		if err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		if err := m.svc.A.AttachStagedImage(m.sessID, path, staged); err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		m.pending = pendingFrom(m.svc.A, m.sessID, true)
		m.setTransient("(attached " + filepath.Base(path) + ")")
	default:
		if value := printableKey(msg); value != "" {
			m.clipName += value
		}
	}
	return m, nil
}

func (m mainScreen) renameKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.rename = nil
		m.clearNotice()
	case "enter":
		name := strings.TrimSpace(m.rename.value)
		m.rename = nil
		if name == "" {
			m.setTransient("(name unchanged)")
			return m, nil
		}
		if err := m.svc.A.RenameSession(m.sessID, name); err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		m.title = session.TruncateTitle(name)
		m.clearNotice()
	default:
		m.rename.edit(msg, printableKey(msg), 1)
	}
	return m, nil
}

func (m mainScreen) finishPaste(msg clipboardResult) (mainScreen, tea.Cmd) {
	if m.paste == nil || m.paste != msg.read {
		return m, nil
	}
	m.paste = nil
	if msg.err != nil {
		err := msg.err
		if msg.path != "" {
			err = m.svc.A.AttachImage(m.sessID, msg.path)
		}
		// An attachment error can quote arbitrary clipboard text. Only
		// show the shared, path-free size warning for either input.
		switch {
		case err == nil:
			m.pending = pendingFrom(m.svc.A, m.sessID, true)
			m.setClipboardFeedback("(attached image from clipboard)")
		case errors.Is(err, tools.ErrImageTooLarge):
			m.setClipboardFeedback(tools.ErrImageTooLarge.Error())
		default:
			m.setClipboardFeedback("(no image in clipboard · ctrl+v pastes text)", "ctrl+v")
		}
		return m, nil
	}
	// Raw pixels carry no filename. Ask now — while the user knows what they
	// just copied — so the confirmed name is what the model reads in its
	// [attached image: name] caption. Enter accepts the default.
	m.clipNameMode = true
	m.clipBytes = msg.data
	m.clipName = defaultClipName()
	m.setNotice("name this image · enter attach · esc cancel", "enter", "esc")
	return m, nil
}
