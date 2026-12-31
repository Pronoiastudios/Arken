package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type draftPopup struct {
	editor promptEditor
	err    string
}

func (m mainScreen) hitPromptMarker(x, y int) bool {
	if !m.editorAvailable() || !m.input.preview() || m.cp != nil {
		return false
	}
	left := viewportMarginX + lipgloss.Width(promptPrefix)
	return y == m.height-2-m.input.Height() && x >= left && x < left+len(promptMarker)
}

func (m mainScreen) openDraft() (mainScreen, tea.Cmd) {
	m.clearSelection()
	m.cp = nil
	m.draftPopup = &draftPopup{editor: newPromptEditor(false)}
	// Start at the top for reading. Escape retains the original cursor too.
	draft := m.input.draft
	draft.pos, draft.top, draft.goal = 0, 0, -1
	m.draftPopup.editor.draft = draft
	m.sizeDraftPopup()
	return m, nil
}

func (m *mainScreen) sizeDraftPopup() {
	e := &m.draftPopup.editor
	e.SetWidth(max(1, m.width-4))
	e.height = max(1, m.height-8)
}

func (m mainScreen) updateDraftPopup(msg tea.Msg) (mainScreen, tea.Cmd) {
	p := m.draftPopup
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc":
			m.draftPopup = nil
			return m, nil
		case "enter":
			if p.editor.Value() != m.input.Value() {
				m.input.draft = p.editor.draft
				m.input.pasteTarget = new(byte)
				m.input.cursor.IsBlinked = false
				m.histIdx = 0
				m.syncCommandPopup()
				m.clearEditorNotice()
			}
			m.draftPopup = nil
			return m, nil
		}
	}
	before := p.editor.Value()
	cmd, warning := p.editor.edit(msg)
	if warning != "" || before != p.editor.Value() {
		p.err = warning
	}
	return m, cmd
}

// The two-cell inset and four rows above the text match renderDraftPopup.
func (m *mainScreen) clickDraft(x, y int) {
	e := &m.draftPopup.editor
	if x < 4 || x >= m.width-2 || y < 4 || y >= 4+e.Height() {
		return
	}
	e.cursor.IsBlinked = false
	e.draft.top = e.draft.first(e.Height())
	e.draft.place(e.draft.top+y-4, x-4)
}

func (m mainScreen) renderDraftPopup() string {
	p := m.draftPopup
	e := p.editor
	d := e.draft
	w := max(1, m.width-4)
	clip := func(s string) string { return ansi.Truncate(s, w, "…") }
	title := fmt.Sprintf("Edit prompt · %d characters · row %d/%d", d.chars, d.rowAt(d.pos)+1, len(d.rows))
	rows := []string{popupHeader(clip(title)), "", e.View(), amber.Render(clip(p.err)),
		clip(renderHint("enter apply · esc discard · shift+enter newline", "enter", "esc", "shift+enter")),
		clip(renderHint("pgup/pgdown scroll · ctrl+home start · ctrl+end end", "pgup/pgdown", "ctrl+home", "ctrl+end"))}
	return popupFrame.Render(lipgloss.PlaceHorizontal(w, lipgloss.Left, strings.Join(rows, "\n")))
}
