package tui

import (
	"strings"
	"unicode"

	"charm.land/bubbles/v2/cursor"
	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
)

const (
	promptPreviewThreshold = 4096
	promptMarker           = "[...]"
	promptPrefix           = "› "
	promptRows             = 6
	promptLineLimit        = 10_000
	promptLineLimitNotice  = "Prompt editor holds up to 10,000 lines. Draft unchanged."
	promptClipboardNotice  = "Could not read text from the clipboard."
)

type promptClipboardMsg struct {
	target *byte
	text   string
	err    error
}

// All three editors use the same buffer. The preview changes only how many
// rows we draw, never how keys edit the text.
type promptEditor struct {
	draft       longPrompt
	inline      bool
	height      int
	CharLimit   int
	pasteTarget *byte
	cursor      cursor.Model
}

func newPromptEditor(inline bool) promptEditor {
	e := promptEditor{inline: inline, height: 1, cursor: cursor.New()}
	e.cursor.Style = promptCursor
	e.SetWidth(60)
	e.Reset()
	return e
}

func normalizePrompt(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func (e *promptEditor) Reset() {
	e.SetValue("")
}

// SetValue also guards whole drafts restored from history or the queue.
func (e *promptEditor) SetValue(value string) bool {
	value = normalizePrompt(value)
	if strings.Count(value, "\n") >= promptLineLimit {
		return false
	}
	e.pasteTarget = new(byte)
	e.draft = *newLongPrompt(value, len(value), e.Width())
	e.cursor.IsBlinked = false
	return true
}

func (e *promptEditor) SetWidth(width int) {
	// Leave two cells for the prompt prefix.
	if w := max(1, width-2); w != e.Width() {
		e.draft.wrap(w)
	}
}

func (e promptEditor) Width() int    { return e.draft.width }
func (e promptEditor) Value() string { return e.draft.value }
func (e promptEditor) Length() int   { return e.draft.chars }
func (e promptEditor) offset() int   { return e.draft.pos }

func (e promptEditor) preview() bool {
	return e.inline && e.Length() > promptPreviewThreshold
}

func (e promptEditor) Height() int {
	if !e.inline {
		return max(1, e.height)
	}
	if e.preview() {
		return promptRows
	}
	return min(promptRows, len(e.draft.rows))
}

func (e promptEditor) View() string {
	if e.Length() > promptPreviewThreshold {
		e.cursor.Style, e.cursor.IsBlinked = text, false
	}
	if e.preview() {
		marker := accent.Render(promptPrefix+promptMarker) + renderHint("  f2 edit", "f2")
		return marker + "\n" + e.draft.view(e.Height()-1, e.cursor)
	}
	return e.draft.view(e.Height(), e.cursor)
}

func (e promptEditor) canMove(dir int) bool {
	row := e.draft.rowAt(e.offset()) + dir
	return row >= 0 && row < len(e.draft.rows)
}

// A clipboard result belongs to one editor instance. Never redirect a late
// read into another popup, queued message or freshly cleared prompt.
func (e *promptEditor) edit(msg tea.Msg) (tea.Cmd, string) {
	var insert string
	switch ev := msg.(type) {
	case promptClipboardMsg:
		if e.pasteTarget != ev.target {
			return nil, ""
		}
		if ev.err != nil {
			return nil, promptClipboardNotice
		}
		insert = normalizePrompt(ev.text)
		msg = tea.PasteMsg{Content: insert}
	case tea.PasteMsg:
		insert = normalizePrompt(ev.Content)
	case tea.KeyPressMsg:
		switch ev.String() {
		case "ctrl+v":
			target := e.pasteTarget
			return func() tea.Msg {
				s, err := clipboard.ReadAll()
				return promptClipboardMsg{target: target, text: s, err: err}
			}, ""
		case "shift+enter", "ctrl+j":
			insert = "\n"
		default:
			insert = normalizePrompt(printableKey(ev))
		}
	case tea.MouseWheelMsg:
	default:
		var cmd tea.Cmd
		e.cursor, cmd = e.cursor.Update(msg)
		return cmd, ""
	}
	if e.draft.lines+strings.Count(insert, "\n") > promptLineLimit {
		return nil, promptLineLimitNotice
	}
	before, pos := e.Value(), e.offset()
	e.draft.edit(msg, insert, e.Height())
	if e.Length() > promptPreviewThreshold {
		e.cursor.IsBlinked = false
	} else if pos != e.offset() || before != e.Value() {
		return e.cursor.Focus(), ""
	}
	return nil, ""
}
