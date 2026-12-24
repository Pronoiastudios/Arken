package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/clipperhouse/uax29/v2/words"
)

// Mouse-drag text selection is a pure overlay over the transcript, built on
// same immutable layout as viewport search. Only visible rows receive the
// highlight overlay; pointer motion never re-renders Markdown or history.

// The transcript column sits two cells from the left window edge with one
// top margin row (see mainScreen.View's frame margins). All pointer mapping
// — hit testing, content coordinates, clamping, fold targeting — must use
// these, never literals, or clicks land on the wrong row.
const (
	viewportMarginX = 2
	viewportMarginY = 1
)

// selPoint is one end of a selection: a content line plus a visible cell in
// it. Lines are absolute renderBody lines (screen row plus viewport offset).
type selPoint struct {
	line, cell int
}

// screenToContent maps a viewport screen cell to content coordinates.
func (m *mainScreen) screenToContent(x, y int) selPoint {
	return selPoint{line: y - viewportMarginY + m.vp.YOffset(), cell: x - viewportMarginX}
}

// clampToViewport pins a drag that leaves the viewport to its edge.
func (m *mainScreen) clampToViewport(x, y int) selPoint {
	if y < viewportMarginY {
		return m.selectionEdge(-1)
	}
	if y >= viewportMarginY+m.vp.Height() {
		return m.selectionEdge(1)
	}
	p := m.screenToContent(x, y)
	p.cell = min(max(p.cell, 0), m.vp.Width())
	return p
}

func (m *mainScreen) selectionEdge(step int) selPoint {
	if step < 0 {
		return selPoint{m.vp.YOffset(), 0}
	}
	return selPoint{m.vp.YOffset() + max(0, m.vp.Height()-1), m.vp.Width()}
}

// A tick belongs to one uninterrupted excursion past an edge. Returning
// inside, reversing or releasing invalidates even a tick already in flight.
type selectionScroll struct{ step int }

func (m *mainScreen) scheduleScroll(step int) tea.Cmd {
	m.edgeScroll = nil
	if step < 0 && m.vp.AtTop() || step > 0 && m.vp.AtBottom() {
		return nil
	}
	tick := &selectionScroll{step}
	m.edgeScroll = tick
	return tea.Tick(75*time.Millisecond, func(time.Time) tea.Msg { return tick })
}

func (m *mainScreen) dragTo(x, y int) tea.Cmd {
	m.selCursor = m.clampToViewport(x, y)
	step := 0
	if y < viewportMarginY {
		step = -1
	} else if y >= viewportMarginY+m.vp.Height() {
		step = 1
	}
	if step != 0 || !nearPoint(m.selAnchor, m.selCursor) {
		m.foldArmed = false
	}
	if step == 0 {
		m.edgeScroll = nil
	} else if m.edgeScroll == nil || m.edgeScroll.step != step {
		return m.scheduleScroll(step)
	}
	return nil
}

type selectionClicks struct {
	at    time.Time
	point selPoint
	count int
}

// Count completed clicks only. Links and fold controls already consumed
// their releases, and a drag must never count as a click.
func (m *mainScreen) selectClick(now time.Time) {
	p, l := m.selAnchor, m.held
	if l == nil || p.line < 0 || p.line >= len(l.insets) || l.insets[p.line] < 0 {
		m.clicks = selectionClicks{}
		return
	}
	count := 1
	if p == m.clicks.point && now.Sub(m.clicks.at) <= 400*time.Millisecond {
		count += m.clicks.count
	}
	m.clicks = selectionClicks{now, p, count}
	switch count {
	case 2:
		m.selAnchor, m.selCursor = l.wordAt(p)
	case 3:
		first, last := p.line, p.line
		for first > 0 && l.soft[first] {
			first--
		}
		for last+1 < len(l.soft) && l.soft[last+1] {
			last++
		}
		m.selAnchor = selPoint{first, max(0, l.insets[first])}
		m.selCursor = selPoint{last, l.rowEnd(last)}
		m.clicks = selectionClicks{}
	}
}

func (l *transcriptLayout) rowEnd(row int) int {
	if l.ends[row] >= 0 {
		return l.ends[row]
	}
	if row+1 < len(l.soft) && l.soft[row+1] && l.joins[row+1] == "" {
		return ansi.StringWidth(l.plain[row])
	}
	return max(l.insets[row], ansi.StringWidth(strings.TrimRight(l.plain[row], " ")))
}

// Include an unbroken word split across display rows. Whitespace omitted
// at a normal wrap is recorded in joins and separates the two words.
func (l *transcriptLayout) wordAt(p selPoint) (selPoint, selPoint) {
	first, last := p.line, p.line
	for first > 0 && l.soft[first] && l.joins[first] == "" {
		first--
	}
	for last+1 < len(l.soft) && l.soft[last+1] && l.joins[last+1] == "" {
		last++
	}
	var text strings.Builder
	starts := make([]int, last-first+1)
	cell, hit := 0, -1
	for row := first; row <= last; row++ {
		starts[row-first] = cell
		left, right := l.insets[row], l.rowEnd(row)
		if row == p.line && p.cell >= left && p.cell < right {
			hit = cell + p.cell - left
		}
		text.WriteString(sliceCells(l.plain[row], left, right))
		cell += right - left
	}
	if hit < 0 {
		return p, p
	}
	point := func(offset int) selPoint {
		row := first
		for row < last && starts[row+1-first] <= offset {
			row++
		}
		return selPoint{row, l.insets[row] + offset - starts[row-first]}
	}
	start := 0
	for it := words.FromString(text.String()); it.Next(); {
		end := start + ansi.StringWidth(it.Value())
		if hit < end {
			if strings.TrimSpace(it.Value()) == "" {
				break
			}
			lastCell := point(end - 1)
			lastCell.cell++
			return point(start), lastCell
		}
		start = end
	}
	return p, p
}

func (m *mainScreen) clearSelection() {
	m.edgeScroll = nil
	m.held = nil
	m.selArmed = false
	m.selActive = false
	m.foldArmed = false
	m.pressFollow = false
}

// mayFollow reports whether live updates may reclaim the live edge. A press
// on the transcript is an examination gesture: while a selection is being
// drawn or held, chunks must leave the reading position alone.
func (m mainScreen) mayFollow() bool {
	return !m.searchMode && !m.selArmed && !m.selActive
}

// nearPoint reports whether b is at most one cell away from a in either
// axis. Pointer jitter around the press point must not turn a fold click
// into a drag: the fold stays armed until the cursor genuinely leaves.
func nearPoint(a, b selPoint) bool {
	dLine := a.line - b.line
	if dLine < 0 {
		dLine = -dLine
	}
	dCell := a.cell - b.cell
	if dCell < 0 {
		dCell = -dCell
	}
	return dLine <= 1 && dCell <= 1
}

// normalizeRange orders a selection so lo precedes hi.
func normalizeRange(a, b selPoint) (lo, hi selPoint) {
	if b.line < a.line || (b.line == a.line && b.cell < a.cell) {
		return b, a
	}
	return a, b
}

// selectionSpansFor converts an anchor/cursor pair into per-line highlight
// spans over base, reusing searchSpan. Out-of-range ends clamp to the body;
// an empty or fully out-of-range selection yields nothing.
func selectionSpansFor(base string, a, b selPoint) []searchSpan {
	lines := strings.Split(ansi.Strip(base), "\n")
	lo, hi := normalizeRange(a, b)
	if lo.line >= len(lines) || hi.line < 0 {
		return nil
	}
	if lo.line < 0 {
		lo.line, lo.cell = 0, 0
	}
	if hi.line >= len(lines) {
		hi.line = len(lines) - 1
		hi.cell = ansi.StringWidth(lines[hi.line])
	}
	var spans []searchSpan
	for l := lo.line; l <= hi.line; l++ {
		width := ansi.StringWidth(lines[l])
		from, to := 0, width
		if l == lo.line {
			from = lo.cell
		}
		if l == hi.line {
			to = hi.cell
		}
		if from < 0 {
			from = 0
		}
		if to > width {
			to = width
		}
		if to <= from {
			continue
		}
		from, to = snapCells(lines[l], from, to)
		spans = append(spans, searchSpan{line: l, start: from, end: to})
	}
	return spans
}

func snapCells(s string, from, to int) (int, int) {
	if to <= from {
		return from, to
	}
	col := 0
	for len(s) > 0 {
		cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		if from > col && from < col+w {
			from = col
		}
		if to > col && to < col+w {
			to = col + w
		}
		col += w
		s = s[len(cluster):]
	}
	return from, to
}

func cellsForBytes(s string, from, to int) (int, int) {
	col, pos, start, end := 0, 0, 0, 0
	for len(s) > 0 {
		cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		if pos <= from {
			start = col
		}
		if pos < to {
			end = col + w
		} else {
			break
		}
		col += w
		pos += len(cluster)
		s = s[len(cluster):]
	}
	return start, end
}

// applySelectionSpans bakes the selection highlight into base. It mirrors
// applySearchSpans: highlights sit on top of a fresh render and never stack.
func applySelectionSpans(base string, spans []searchSpan) string {
	if len(spans) == 0 {
		return base
	}
	byLine := make(map[int][]searchSpan)
	for _, sp := range spans {
		byLine[sp.line] = append(byLine[sp.line], sp)
	}
	lines := strings.Split(base, "\n")
	for i, lineSpans := range byLine {
		if i < 0 || i >= len(lines) {
			continue
		}
		var ranges []lipgloss.Range
		for _, sp := range lineSpans {
			ranges = append(ranges, lipgloss.NewRange(sp.start, sp.end, selectionHighlight))
		}
		lines[i] = lipgloss.StyleRanges(lines[i], ranges...)
	}
	return strings.Join(lines, "\n")
}

// sliceCells returns the visible-cell range [from, to) of s. A wide rune
// overlapped by the range is included whole; zero-width runes ride with
// their cell.
func sliceCells(s string, from, to int) string {
	if to < from {
		from, to = to, from
	}
	if from < 0 {
		from = 0
	}
	var out strings.Builder
	col := 0
	for len(s) > 0 {
		cluster, w := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		s = s[len(cluster):]
		if col < to && col+w > from {
			out.WriteString(cluster)
		}
		col += w
		if col >= to {
			break
		}
	}
	return out.String()
}

func (m *mainScreen) selectionHint() string {
	if !m.selActive {
		return ""
	}
	keys := styleHint("ctrl+c copy · esc clear", notice, "ctrl+c", "esc")
	return ansi.Truncate(notice.Render(keys), max(1, m.vp.Width()), "…")
}

// copySelection copies the held selection to the clipboard. Unlike :copy it
// is allowed mid-turn: it copies exactly the visible text, so there is no
// half-written hazard.
func (m mainScreen) copySelection() (mainScreen, tea.Cmd) {
	layout := m.held
	if layout == nil {
		layout = m.layout
	}
	var value string
	var ok bool
	if layout != nil {
		value, ok = layout.selectedText(m.selAnchor, m.selCursor)
	}
	if !ok {
		m.setTransient("(nothing selected)")
		return m, m.renders()
	}
	write := clipboardWrite
	seq := m.selSeq
	return m, func() tea.Msg {
		return selectionCopiedMsg{session: m.sessID, seq: seq, err: write(value)}
	}
}

type selectionCopiedMsg struct {
	session string
	seq     uint64
	err     error
}

func (l *transcriptLayout) selectedText(a, b selPoint) (string, bool) {
	lo, hi := normalizeRange(a, b)
	if lo.line < 0 || lo.line >= len(l.plain) || hi.line < 0 {
		return "", false
	}
	if hi.line >= len(l.plain) {
		hi.line = len(l.plain) - 1
		hi.cell = ansi.StringWidth(l.plain[hi.line])
	}
	var out strings.Builder
	wroteRow := false
	for row := lo.line; row <= hi.line; row++ {
		inset := 0
		if row < len(l.insets) {
			inset = l.insets[row]
		}
		if inset < 0 {
			continue
		}
		from, to := 0, ansi.StringWidth(l.plain[row])
		if row == lo.line {
			from = lo.cell
		}
		if row == hi.line {
			to = hi.cell
		}
		if wroteRow && (row >= len(l.soft) || !l.soft[row]) {
			out.WriteByte('\n')
		}
		if wroteRow && row < len(l.soft) && l.soft[row] {
			if row < len(l.joins) {
				out.WriteString(l.joins[row])
			}
		}
		if row < len(l.ends) && l.ends[row] >= 0 {
			to = min(to, l.ends[row])
		}
		part := sliceCells(l.plain[row], max(from, inset), max(to, inset))
		isCode := row < len(l.code) && l.code[row]
		if isCode && row > lo.line && row < len(l.soft) && l.soft[row] {
			part = strings.TrimLeft(part, " ")
		}
		if inset == 0 && (isCode || row == hi.line || row+1 >= len(l.soft) || !l.soft[row+1]) {
			part = strings.TrimRight(part, " ")
		}
		out.WriteString(part)
		wroteRow = true
	}
	value := strings.Trim(out.String(), "\n")
	return value, strings.TrimSpace(value) != ""
}
