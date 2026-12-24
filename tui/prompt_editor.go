package tui

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"
)

// Keep Bubbles' normal editing behavior for short prompts. Beyond this size
// its Update and View both paint the entire buffer, even for a six-row box.
const promptPreviewThreshold = 4096
const promptMarker = "[...]"

// Bubbles v2.1.0 silently discards lines beyond this limit on insertion.
const (
	promptLineLimit       = 10_000
	promptLineLimitNotice = "Prompt editor holds up to 10,000 lines. Draft unchanged."
	promptClipboardNotice = "Could not read text from the clipboard."
)

type promptClipboardMsg struct {
	target *byte
	text   string
	err    error
}

type promptEditor struct {
	textarea.Model
	long        *longPrompt
	pasteTarget *byte
}

func newPromptEditor(inline bool) promptEditor {
	in := textarea.New()
	in.Prompt = "› "
	in.ShowLineNumbers = false
	in.DynamicHeight = inline
	in.MinHeight = 1
	in.MaxHeight = 0
	if inline {
		in.MaxHeight = 6
	}
	// Zero would make the display height limit Shift+Enter as well.
	in.MaxContentHeight = math.MaxInt
	in.SetHeight(1)
	in.SetWidth(60)
	in.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "ctrl+j"))
	styles := in.Styles()
	styles.Focused.CursorLine = lipgloss.NewStyle()
	styles.Focused.Prompt = accent
	styles.Blurred.CursorLine = lipgloss.NewStyle()
	styles.Blurred.Prompt = dim
	in.SetStyles(styles)
	in.Focus()
	return promptEditor{Model: in, pasteTarget: new(byte)}
}

func normalizePrompt(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	// Match the textarea's treatment of tabs and terminal control codes
	// before deciding whether the insertion switches to the long editor.
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsControl(r) || r == utf8.RuneError) {
			return -1
		}
		return r
	}, s)
}

func (e *promptEditor) Reset() {
	e.pasteTarget, e.long = new(byte), nil
	e.Model.Reset()
}

// SetValue also guards whole drafts restored from history or the queue.
func (e *promptEditor) SetValue(value string) bool {
	value = normalizePrompt(value)
	if strings.Count(value, "\n") >= promptLineLimit {
		return false
	}
	e.pasteTarget, e.long = new(byte), nil
	if utf8.RuneCountInString(value) > promptPreviewThreshold {
		e.Model.Reset()
		e.long = newLongPrompt(value, len(value), e.Width())
		return true
	}
	e.Model.SetValue(value)
	e.Model.MoveToEnd()
	return true
}

func (e *promptEditor) SetWidth(width int) {
	e.Model.SetWidth(width)
	if e.long != nil && e.long.width != e.Width() {
		e.long.wrap(e.Width())
	}
}

func (e promptEditor) Value() string {
	if e.long != nil {
		return e.long.value
	}
	return e.Model.Value()
}

func (e promptEditor) LineCount() int {
	if e.long != nil {
		return e.long.lines
	}
	return e.Model.LineCount()
}

func (e promptEditor) preview() bool {
	return e.DynamicHeight && e.long != nil && e.long.chars > promptPreviewThreshold
}

func (e promptEditor) Height() int {
	if e.long != nil && e.DynamicHeight {
		if e.preview() {
			return e.MaxHeight
		}
		return min(e.MaxHeight, len(e.long.rows))
	}
	return e.Model.Height()
}

func (e promptEditor) View() string {
	if e.long == nil {
		return e.Model.View()
	}
	if e.preview() {
		marker := accent.Render(e.Prompt+promptMarker) + renderHint("  f2 edit", "f2")
		return marker + "\n" + e.long.view(e.Height()-1)
	}
	return e.long.view(e.Height())
}

// offset converts the textarea's logical row and rune column to a byte
// position only when opening the finder or switching editors.
func (e promptEditor) offset() int {
	if e.long != nil {
		return e.long.pos
	}
	s, off := e.Value(), 0
	for range e.Line() {
		off += strings.IndexByte(s[off:], '\n') + 1
	}
	for range e.Column() {
		_, n := utf8.DecodeRuneInString(s[off:])
		off += n
	}
	return off
}

func (e promptEditor) canMove(dir int) bool {
	if e.long != nil {
		row := e.long.rowAt(e.long.pos) + dir
		return row >= 0 && row < len(e.long.rows)
	}
	info := e.LineInfo()
	if dir < 0 {
		return e.Line() > 0 || info.RowOffset > 0
	}
	return e.Line() < e.LineCount()-1 || info.RowOffset < info.Height-1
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
		msg = tea.PasteMsg{Content: insert}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(ev, e.KeyMap.Paste):
			target := e.pasteTarget
			return func() tea.Msg {
				s, err := clipboard.ReadAll()
				return promptClipboardMsg{target: target, text: s, err: err}
			}, ""
		case key.Matches(ev, e.KeyMap.InsertNewline):
			insert = "\n"
		default:
			insert = normalizePrompt(ev.Text)
			ev.Text = insert
			msg = ev
		}
	}
	if e.LineCount()+strings.Count(insert, "\n") > promptLineLimit {
		return nil, promptLineLimitNotice
	}
	if e.long == nil && insert != "" && utf8.RuneCountInString(e.Value())+utf8.RuneCountInString(insert) > promptPreviewThreshold {
		e.long = newLongPrompt(e.Value(), e.offset(), e.Width())
		e.Model.Reset()
	}
	if e.long != nil {
		e.long.edit(msg, insert, e.Height())
		return nil, ""
	}
	var cmd tea.Cmd
	e.Model, cmd = e.Model.Update(msg)
	return cmd, ""
}
