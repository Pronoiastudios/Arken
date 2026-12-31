package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

func (m mainScreen) editorAvailable() bool {
	return m.transcriptAvailable() &&
		!m.keyMode && !m.searchMode && !m.exportMode && !m.labelMode &&
		m.rename == nil && !m.attachMode && !m.clipNameMode
}

func (m mainScreen) updateEditor(msg tea.Msg, openAt bool) (mainScreen, tea.Cmd) {
	pressed, isKey := msg.(tea.KeyPressMsg)
	if openAt && isKey && pressed.String() == "@" && !strings.HasPrefix(m.input.Value(), ":") {
		pos := m.input.offset()
		prev, _ := utf8.DecodeLastRuneInString(m.input.Value()[:pos])
		if pos == 0 || unicode.IsSpace(prev) {
			return m.atOpen()
		}
	}
	before := m.input.Value()
	cmd, warning := m.input.edit(msg)
	if warning != "" {
		m.setNotice(warning)
		return m, nil
	}
	if m.input.Value() != before {
		m.histIdx = 0
		m.syncCommandPopup()
		m.clearEditorNotice()
	}
	m.fitViewport()
	return m, cmd
}

func (m *mainScreen) resetEditor() {
	m.cancelPaste()
	m.input.Reset()
	m.cp = nil
	m.histIdx = 0
	m.histDraft = ""
	m.clearTransientOnInput()
	m.fitViewport()
}

func (m *mainScreen) setEditorValue(value string) bool {
	if !m.input.SetValue(value) {
		m.setNotice(promptLineLimitNotice)
		return false
	}
	m.syncCommandPopup()
	m.clearEditorNotice()
	m.fitViewport()
	return true
}

func (m *mainScreen) clearEditorNotice() {
	m.clearTransientOnInput()
	if m.notice == promptLineLimitNotice || m.notice == promptClipboardNotice {
		m.clearNotice()
	}
}

func (m *mainScreen) clearPendingPrompt() {
	m.resetEditor()
	m.svc.A.ClearImages(m.sessID)
	m.pending = nil
	m.clearNotice()
}

func (m mainScreen) handleEnter() (mainScreen, tea.Cmd) {
	val := m.input.Value()
	if strings.HasPrefix(val, ":") {
		mm, cmd := m.runVerb(val)
		return mm, cmd
	}
	if strings.TrimSpace(val) == "" && len(m.svc.A.PendingImages(m.sessID)) == 0 {
		m.clearNotice()
		return m, nil
	}
	return m.send(val)
}

func singleLinePaste(value string) string {
	return strings.TrimSpace(flattenLines(value))
}

func flattenLines(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	return strings.ReplaceAll(value, "\n", " ")
}

func printableKey(msg tea.KeyPressMsg) string {
	if msg.Text != "" {
		return msg.Text
	}
	if msg.Mod == 0 && unicode.IsPrint(msg.Code) {
		return string(msg.Code)
	}
	return ""
}

func (m mainScreen) historyRecall(dir int) (mainScreen, tea.Cmd) {
	n := len(m.history)
	if n == 0 || (dir < 0 && m.histIdx == 0) {
		return m, nil
	}
	next := clampInt(m.histIdx+dir, 0, n)
	if next == 0 {
		m.setEditorValue(m.histDraft)
	} else {
		if m.histIdx == 0 {
			m.histDraft = m.input.Value()
		}
		if !m.setEditorValue(m.history[n-next]) {
			return m, nil
		}
	}
	m.histIdx = next
	return m, nil
}
