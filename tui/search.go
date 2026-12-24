package tui

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Viewport search is local, literal, and case-insensitive over exactly what
// the active-branch viewport renders (live replies included, hidden reasoning
// and parked branches excluded — renderBody already filters those).
//
// The Bubbles viewport highlight API assumes plain-text content, but the
// transcript is styled, so byte matches against it misland. Search therefore
// keeps its own spans: matches are found on the ANSI-stripped body, mapped to
// (line, visible-cell) ranges, and applied with lipgloss.StyleRanges, which is
// ANSI-aware. Highlights are baked into the viewport content on top of a fresh
// renderBody each time, so they never stack.

// searchSpan is one match: a content line plus a visible-cell range in it.
type searchSpan struct {
	line       int
	start, end int
	match      int
	key        string
}

func (m mainScreen) openSearch(query string) (mainScreen, tea.Cmd) {
	m.searchMode = true
	m.searchReady = false
	m.searchQuery = strings.TrimSpace(query)
	m.searchIndex = 0
	m.searchCount = 0
	m.follow = false
	if m.searchQuery == "" {
		m.setNotice("search the viewport:")
		return m, m.renders()
	}
	m.applySearch(true)
	return m, nil
}

func (m mainScreen) searchKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc":
		m.searchMode = false
		m.searchReveal = false
		m.searchReady = false
		m.searchQuery = ""
		m.searchCount = 0
		m.searchIndex = 0
		m.clearNotice()
		m.renders()
		return m, nil
	case "end":
		m.clearSelection()
		m.renders()
		m.vp.GotoBottom()
		m.follow = true
		return m, nil
	case "down":
		if strings.TrimSpace(m.searchQuery) == "" {
			return m, nil
		}
		if !m.searchReady {
			m.applySearch(true)
			return m, nil
		}
		m.stepSearch(1)
		return m, nil
	case "up":
		if strings.TrimSpace(m.searchQuery) == "" {
			return m, nil
		}
		if !m.searchReady {
			m.applySearch(true)
			return m, nil
		}
		m.stepSearch(-1)
		return m, nil
	case "backspace":
		if r := []rune(m.searchQuery); len(r) > 0 {
			m.searchQuery = string(r[:len(r)-1])
		}
		if strings.TrimSpace(m.searchQuery) == "" {
			m.searchReady = false
			m.searchCount = 0
			m.searchIndex = 0
			m.setNotice("search the viewport:")
			m.renders()
			return m, nil
		}
		m.applySearch(false)
		return m, nil
	}
	if value := printableKey(msg); value != "" {
		m.searchQuery += value
		m.applySearch(false)
	}
	return m, nil
}

// applySearch recomputes matches for the current query against a fresh render
// and shows them. When show is true the viewport jumps to the selected match;
// while typing it stays put so the transcript does not jump under the query.
func (m *mainScreen) applySearch(show bool) {
	m.searchIndex = 0
	m.follow = false
	m.searchCachedQuery = ""
	m.renders()
	if m.held == nil && (m.renderJob != nil || m.renderPending) {
		m.searchReveal = show
		return
	}
	m.searchReveal = false
	if show {
		m.ensureSearchVisible(m.searchSpans, 0)
	}
}

func (m *mainScreen) stepSearch(dir int) {
	if m.searchCount == 0 {
		m.renders()
		return
	}
	m.searchIndex = (m.searchIndex + dir + m.searchCount) % m.searchCount
	m.follow = false
	m.renders()
	m.ensureSearchVisible(m.searchSpans, m.searchIndex)
}

func (m *mainScreen) ensureSearchVisible(spans []searchSpan, idx int) {
	for _, sp := range spans {
		if sp.match != idx {
			continue
		}
		if sp.line < m.vp.YOffset() || sp.line >= m.vp.YOffset()+m.vp.Height() {
			m.vp.SetYOffset(sp.line)
		}
		m.vp.SetXOffset(0)
		break
	}
}

// viewportContent builds what the viewport should show now: a fresh render,
// with search highlights baked in when a search is active and the selection
// highlight on top of that.
func (m *mainScreen) viewportContent() string {
	return m.decorateViewport(m.renderBody())
}

func (m *mainScreen) decorateViewport(base string) string {
	if !m.searchMode {
		return base
	}
	query := strings.TrimSpace(m.searchQuery)
	if base != m.searchBase || query != m.searchCachedQuery {
		selectedKey := ""
		if query == m.searchCachedQuery {
			for _, sp := range m.searchSpans {
				if sp.match == m.searchIndex {
					selectedKey = sp.key
					break
				}
			}
		}
		var soft, code []bool
		var joins []string
		var insets, ends []int
		if m.layout != nil {
			soft = m.layout.soft
			joins, code = m.layout.joins, m.layout.code
			insets = m.layout.insets
			ends = m.layout.ends
		}
		m.searchSpans = findMappedSpans(base, query, soft, joins, code, insets, ends)
		identifyMatches(m.layout, m.searchSpans)
		if selectedKey != "" {
			for _, sp := range m.searchSpans {
				if sp.key == selectedKey {
					m.searchIndex = sp.match
					break
				}
			}
		}
		m.searchBase, m.searchCachedQuery = base, query
	}
	m.searchCount = 0
	for _, sp := range m.searchSpans {
		m.searchCount = max(m.searchCount, sp.match+1)
	}
	m.searchReady = m.searchCount > 0
	m.searchIndex = min(m.searchIndex, max(0, m.searchCount-1))
	if query == "" {
		m.setNotice("search the viewport:")
	} else if !m.searchReady {
		m.setNotice("(no matches for '"+query+"' — keep typing or esc)", "esc")
	} else {
		m.searchNotice()
	}
	return applySearchSpans(base, m.searchSpans, m.searchIndex)
}

func identifyMatches(layout *transcriptLayout, spans []searchSpan) {
	if layout == nil || len(spans) == 0 {
		return
	}
	type location struct {
		id     string
		offset int
	}
	locations := make([]location, len(layout.plain))
	for _, block := range layout.blocks {
		offset := 0
		for row := block.start; row < block.end && row < len(locations); row++ {
			locations[row] = location{block.id, offset}
			offset += textUnits(layout.plain[row])
		}
	}
	for i := range spans {
		sp := &spans[i]
		if sp.line < 0 || sp.line >= len(locations) {
			continue
		}
		loc := locations[sp.line]
		sp.key = loc.id + "/" + strconv.Itoa(loc.offset+textUnits(sliceCells(layout.plain[sp.line], 0, sp.start)))
	}
}

// findSearchSpans locates every literal case-insensitive match of query in the
// visible text of base, as (line, cell) ranges. Cell offsets are measured in
// visible cells so styled and wide characters do not shift them.
func findSearchSpans(base, query string) []searchSpan {
	return findLayoutSpans(base, query, nil)
}

func findLayoutSpans(base, query string, soft []bool) []searchSpan {
	return findMappedSpans(base, query, soft, nil, nil)
}

func findMappedSpans(base, query string, soft []bool, joins []string, code []bool, rowInsets ...[]int) []searchSpan {
	if strings.TrimSpace(query) == "" {
		return nil
	}
	lines := strings.Split(ansi.Strip(base), "\n")
	lineStarts := make([]int, len(lines))
	cellOffsets := make([]int, len(lines))
	var flat strings.Builder
	for i, line := range lines {
		if len(rowInsets) > 1 && i < len(rowInsets[1]) && rowInsets[1][i] >= 0 {
			line = sliceCells(line, 0, rowInsets[1][i])
		}
		inset := 0
		if len(rowInsets) > 0 && i < len(rowInsets[0]) {
			inset = rowInsets[0][i]
		}
		if inset < 0 {
			line = ""
		} else if inset > 0 {
			line = sliceCells(line, inset, ansi.StringWidth(line))
			cellOffsets[i] = inset
		} else if i < len(code) && code[i] {
			line = strings.TrimRight(line, " ")
			if i < len(soft) && soft[i] {
				trimmed := strings.TrimLeft(line, " ")
				cellOffsets[i] = len(line) - len(trimmed)
				line = trimmed
			}
		}
		lines[i] = line
		if i > 0 && (i >= len(soft) || !soft[i]) {
			flat.WriteByte('\n')
		} else if i > 0 && i < len(joins) {
			flat.WriteString(joins[i])
		}
		lineStarts[i] = flat.Len()
		flat.WriteString(line)
	}
	plain := flat.String()
	re := regexp.MustCompile("(?i:" + regexp.QuoteMeta(query) + ")")
	matches := re.FindAllStringIndex(plain, -1)
	if len(matches) == 0 {
		return nil
	}
	var spans []searchSpan
	for match, mt := range matches {
		start, end := mt[0], mt[1]
		first := max(0, sort.Search(len(lineStarts), func(i int) bool { return lineStarts[i] > start })-1)
		for i := first; i < len(lines) && lineStarts[i] < end; i++ {
			lineStart := lineStarts[i]
			lineEnd := lineStart + len(lines[i])
			if end <= lineStart || start >= lineEnd {
				continue
			}
			from := max(start, lineStart)
			to := min(end, lineEnd)
			if to <= from {
				continue
			}
			cellStart, cellEnd := cellsForBytes(lines[i], from-lineStart, to-lineStart)
			spans = append(spans, searchSpan{
				match: match,
				line:  i,
				start: cellStart + cellOffsets[i],
				end:   cellEnd + cellOffsets[i],
			})
		}
	}
	return spans
}

// applySearchSpans bakes highlight styles into base. Every match gets the
// quiet style; the selected one gets the loud style.
func applySearchSpans(base string, spans []searchSpan, selected int) string {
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
			style := searchMatch
			if sp.match == selected {
				style = searchSelected
			}
			ranges = append(ranges, lipgloss.NewRange(sp.start, sp.end, style))
		}
		lines[i] = lipgloss.StyleRanges(lines[i], ranges...)
	}
	return strings.Join(lines, "\n")
}

func (m *mainScreen) searchNotice() {
	m.setNotice("("+fmtInt(m.searchIndex+1)+"/"+fmtInt(m.searchCount)+
		" · up/down · esc close)", "up/down", "esc")
}

func fmtInt(value int) string {
	// Search counts are tiny in normal sessions; avoiding formatting state in
	// the main screen keeps navigation independent of the transcript renderer.
	return strconv.Itoa(value)
}
