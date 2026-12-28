package tui

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/cursor"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Only value contains prompt text. rows indexes visual row starts in bytes,
// so wrapping, moving the cursor and drawing the marker never insert text.
type longPrompt struct {
	value             string
	pos, chars, lines int
	rows              []int
	width, top        int
	goal              int // preferred cell during consecutive vertical moves, or -1
}

func newLongPrompt(value string, pos, width int) *longPrompt {
	p := &longPrompt{value: value, pos: pos, chars: utf8.RuneCountInString(value), lines: 1 + strings.Count(value, "\n")}
	p.wrap(width)
	return p
}

func (p *longPrompt) wrap(width int) {
	p.width, p.goal = width, -1
	p.rows = []int{0}
	p.indexRows(0, len(p.value))
}

// A plain ASCII character followed by ASCII is a single cell. Check the
// next byte as well so a combining mark stays with its base.
func promptCell(s string) (int, int) {
	if s[0] == '\t' {
		return 1, len(promptTab)
	}
	if s[0] < utf8.RuneSelf && (len(s) == 1 || s[1] < utf8.RuneSelf) {
		return 1, 1
	}
	cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
	return len(cluster), w
}

// Only expand tabs when measuring and displaying text.
const promptTab = "    "

func promptDisplay(s string) string { return strings.ReplaceAll(s, "\t", promptTab) }

func (p *longPrompt) indexRows(start, end int) {
	col, word, wordWidth := 0, start, 0
	for i := start; i < end; {
		if p.value[i] == '\n' {
			i++
			p.rows = append(p.rows, i)
			col, word, wordWidth = 0, i, 0
			continue
		}
		n, w := promptCell(p.value[i:])
		// Prefer a break after whitespace. Split an overlong word only
		// between graphemes, leaving room for the insertion cursor.
		r, _ := utf8.DecodeRuneInString(p.value[i:])
		space := unicode.IsSpace(r)
		if col > 0 && col+w >= p.width {
			if space || word == p.rows[len(p.rows)-1] || wordWidth+w >= p.width {
				word, wordWidth = i, 0
			}
			p.rows = append(p.rows, word)
			col = wordWidth
		}
		col += w
		wordWidth += w
		i += n
		if space {
			word, wordWidth = i, 0
		}
	}
}

func (p *longPrompt) rowAt(pos int) int {
	return sort.SearchInts(p.rows, pos+1) - 1
}

func (p *longPrompt) end(row int) int {
	if row+1 == len(p.rows) {
		return len(p.value)
	}
	end := p.rows[row+1]
	if p.value[end-1] == '\n' {
		end--
	}
	return end
}

func (p *longPrompt) replace(from, to int, insert string) {
	if from == to && insert == "" {
		return
	}
	old := p.value[from:to]
	p.chars += utf8.RuneCountInString(insert) - utf8.RuneCountInString(old)
	p.lines += strings.Count(insert, "\n") - strings.Count(old, "\n")
	// A shortened word can now fit in the preceding row. Include its
	// predecessor too in case the change joins graphemes at the wrap.
	// Rows after the next hard break only shift by the byte delta.
	start := max(0, p.rowAt(from)-2)
	end := len(p.value)
	if n := strings.IndexByte(p.value[to:], '\n'); n >= 0 {
		end = to + n
	}
	tail := p.rows[p.rowAt(end)+1:]
	p.value = p.value[:from] + insert + p.value[to:]
	p.pos = from + len(insert)
	delta := len(insert) - len(old)
	p.rows = p.rows[: start+1 : start+1]
	p.indexRows(p.rows[start], end+delta)
	for _, off := range tail {
		p.rows = append(p.rows, off+delta)
	}
	p.pos = p.clusterBoundary(p.pos)
}

// Edits can join graphemes across the seam, and a word boundary can
// fall between whitespace and a combining mark. Keep the cursor outside.
func (p *longPrompt) clusterBoundary(pos int) int {
	if pos == 0 || pos == len(p.value) || (p.value[pos] < utf8.RuneSelf && p.value[pos-1] < utf8.RuneSelf) {
		return pos
	}
	i := p.rows[p.rowAt(pos)]
	for i < pos {
		i = p.next(i)
	}
	return i
}

func (p *longPrompt) prev(pos int) int {
	if pos == 0 {
		return 0
	}
	i := p.rows[p.rowAt(pos-1)]
	for {
		n, _ := promptCell(p.value[i:])
		if i+n >= pos {
			return i
		}
		i += n
	}
}

func (p *longPrompt) next(pos int) int {
	if pos == len(p.value) {
		return pos
	}
	n, _ := promptCell(p.value[pos:])
	return pos + n
}

func (p *longPrompt) place(row, cell int) {
	p.goal = -1
	row = clampInt(row, 0, len(p.rows)-1)
	p.pos = p.rows[row]
	end := p.end(row)
	for p.pos < end {
		n, w := promptCell(p.value[p.pos:])
		if w > cell || (row+1 < len(p.rows) && p.pos+n == p.rows[row+1]) {
			break
		}
		p.pos += n
		cell -= w
	}
}

func (p *longPrompt) move(delta int) {
	row := p.rowAt(p.pos)
	goal := p.goal
	if goal < 0 {
		goal = ansi.StringWidth(promptDisplay(p.value[p.rows[row]:p.pos]))
	}
	p.place(row+delta, goal)
	p.goal = goal
}

func (p *longPrompt) scroll(delta, height int) {
	p.top = p.first(height) + delta
	p.move(delta)
}

func (p *longPrompt) word(dir int) int {
	i := p.pos
	for _, space := range []bool{true, false} {
		for (dir < 0 && i > 0) || (dir > 0 && i < len(p.value)) {
			var r rune
			var n int
			if dir < 0 {
				r, n = utf8.DecodeLastRuneInString(p.value[:i])
			} else {
				r, n = utf8.DecodeRuneInString(p.value[i:])
			}
			if unicode.IsSpace(r) != space {
				break
			}
			i += dir * n
		}
	}
	return p.clusterBoundary(i)
}

// Word motion may cross lines. Word deletion stops at the line boundary,
// and at the boundary itself deletes just the newline.
func (p *longPrompt) deleteWord(dir int) {
	if dir < 0 {
		start := strings.LastIndexByte(p.value[:p.pos], '\n') + 1
		if start == p.pos {
			start = p.prev(p.pos)
		} else {
			start = max(start, p.word(-1))
		}
		p.replace(start, p.pos, "")
		return
	}
	end := p.word(1)
	if i := strings.IndexByte(p.value[p.pos:end], '\n'); i >= 0 {
		end = p.pos + max(1, i)
	}
	p.replace(p.pos, end, "")
}

func (p *longPrompt) edit(msg tea.Msg, insert string, height int) {
	switch ev := msg.(type) {
	case tea.MouseWheelMsg:
		if ev.Button == tea.MouseWheelUp {
			p.scroll(-3, height)
		}
		if ev.Button == tea.MouseWheelDown {
			p.scroll(3, height)
		}
	case tea.KeyPressMsg:
		switch ev.String() {
		case "up", "ctrl+p", "down", "ctrl+n", "pgup", "pgdown":
		default:
			p.goal = -1
		}
		switch ev.String() {
		case "left", "ctrl+b":
			p.pos = p.prev(p.pos)
		case "right", "ctrl+f":
			p.pos = p.next(p.pos)
		case "up", "ctrl+p":
			p.move(-1)
		case "down", "ctrl+n":
			p.move(1)
		case "pgup":
			p.scroll(-max(1, height-1), height)
		case "pgdown":
			p.scroll(max(1, height-1), height)
		case "ctrl+home", "alt+<":
			p.pos = 0
		case "ctrl+end", "alt+>":
			p.pos = len(p.value)
		case "home", "ctrl+a":
			p.pos = strings.LastIndexByte(p.value[:p.pos], '\n') + 1
		case "end", "ctrl+e":
			p.pos += len(strings.SplitN(p.value[p.pos:], "\n", 2)[0])
		case "alt+left", "alt+b":
			p.pos = p.word(-1)
		case "alt+right", "alt+f":
			p.pos = p.word(1)
		case "backspace", "ctrl+h":
			p.replace(p.prev(p.pos), p.pos, "")
		case "delete", "ctrl+d":
			p.replace(p.pos, p.next(p.pos), "")
		case "ctrl+w", "alt+backspace":
			p.deleteWord(-1)
		case "alt+delete", "alt+d":
			p.deleteWord(1)
		case "alt+l", "alt+u", "alt+c":
			end := p.word(1)
			word := p.value[p.pos:end]
			switch ev.String() {
			case "alt+l":
				word = strings.ToLower(word)
			case "alt+u":
				word = strings.ToUpper(word)
			case "alt+c":
				if i := strings.IndexFunc(word, func(r rune) bool { return !unicode.IsSpace(r) }); i >= 0 {
					r, n := utf8.DecodeRuneInString(word[i:])
					word = word[:i] + string(unicode.ToTitle(r)) + word[i+n:]
				}
			}
			p.replace(p.pos, end, word)
		case "ctrl+t":
			mid := p.pos
			if mid == len(p.value) || p.value[mid] == '\n' {
				mid = p.prev(mid)
			}
			left, right := p.prev(mid), p.next(mid)
			if mid > left && p.value[left] != '\n' && p.value[mid] != '\n' {
				p.replace(left, right, p.value[mid:right]+p.value[left:mid])
			}
		case "ctrl+u":
			start := strings.LastIndexByte(p.value[:p.pos], '\n') + 1
			p.replace(min(start, max(0, p.pos-1)), p.pos, "")
		case "ctrl+k":
			end := p.pos + len(strings.SplitN(p.value[p.pos:], "\n", 2)[0])
			p.replace(p.pos, max(end, min(len(p.value), p.pos+1)), "")
		default:
			p.replace(p.pos, p.pos, insert)
		}
	case tea.PasteMsg:
		p.goal = -1
		p.replace(p.pos, p.pos, insert)
	}
	p.top = p.first(height)
}

func (p *longPrompt) first(height int) int {
	row := p.rowAt(p.pos)
	return clampInt(p.top, max(0, row-height+1), min(row, max(0, len(p.rows)-height)))
}

func (p *longPrompt) view(height int, caret cursor.Model) string {
	rows := make([]string, height)
	top := p.first(height)
	for i := range rows {
		row := top + i
		rows[i] = accent.Render(promptPrefix)
		if row >= len(p.rows) {
			continue
		}
		start, end := p.rows[row], p.end(row)
		if row != p.rowAt(p.pos) {
			rows[i] += promptDisplay(p.value[start:end])
			continue
		}
		cursor, after := " ", p.pos
		if p.pos < end {
			after = p.next(p.pos)
			cursor = p.value[p.pos:after]
		}
		caret.SetChar(promptDisplay(cursor))
		rows[i] += promptDisplay(p.value[start:p.pos]) + caret.View() + promptDisplay(p.value[after:end])
	}
	return strings.Join(rows, "\n")
}
