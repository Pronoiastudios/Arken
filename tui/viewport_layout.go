package tui

import (
	"strings"

	"charm.land/glamour/v2"
	"github.com/charmbracelet/x/ansi"
)

type cachedBlock struct {
	item     item
	width    int
	renderer *glamour.TermRenderer
	thinking *glamour.TermRenderer
	text     string
	soft     []bool
	joins    []string
	code     []bool
	insets   []int
	ends     []int
}

func (c cachedBlock) matches(it item, m *mainScreen) bool {
	if c.width != m.vp.Width() || c.renderer != m.md || c.thinking != m.mdThk {
		return false
	}
	// A folded thinking block displays only a fixed label. New reasoning
	// changes its source, but cannot change that label's layout.
	return c.item == it || (it.kind == kindReason && !it.open && c.item.kind == kindReason && !c.item.open)
}

type transcriptLayout struct {
	body   string
	lines  []string
	plain  []string
	soft   []bool // row continues the preceding row, without a source newline
	joins  []string
	code   []bool
	ends   []int // last selectable cell, or -1 for the full row
	insets []int // display-only prefix cells; -1 for decorative rows
	links  [][]linkSpan
	blocks []blockRef
}

type readingAnchor struct {
	id            string
	row, fallback int
	textOffset    int
	rendered      string
}

func (m *mainScreen) readingAnchor() readingAnchor {
	a := readingAnchor{fallback: m.vp.YOffset()}
	if m.follow && m.mayFollow() {
		return a
	}
	for _, b := range m.blocks {
		if a.fallback >= b.start && a.fallback < b.end {
			a.id, a.row = b.id, a.fallback-b.start
			if m.layout != nil {
				if b.start >= 0 && b.end <= len(m.layout.lines) {
					a.rendered = b.text
				}
				for row := b.start; row < a.fallback && row < len(m.layout.plain); row++ {
					a.textOffset += textUnits(m.layout.plain[row])
				}
			}
			break
		}
	}
	return a
}

func (m *mainScreen) restoreAnchor(a readingAnchor) {
	if m.follow && m.mayFollow() {
		return
	}
	for _, b := range m.blocks {
		if a.id != "" && b.id == a.id {
			if a.rendered != "" && m.renderCache[b.id].text == a.rendered {
				m.vp.SetYOffset(b.start + min(a.row, b.end-b.start-1))
				return
			}
			row, offset := b.start, 0
			if m.layout != nil {
				for row < b.end-1 && row < len(m.layout.plain) {
					n := textUnits(m.layout.plain[row])
					if offset >= a.textOffset || offset+n > a.textOffset {
						break
					}
					offset += n
					row++
				}
			} else {
				row += min(a.row, b.end-b.start-1)
			}
			m.vp.SetYOffset(row)
			return
		}
	}
	m.vp.SetYOffset(a.fallback)
}

func textUnits(s string) int { return len(strings.Join(strings.Fields(s), "")) }

func (m *mainScreen) cachedItem(it item, id string) cachedBlock {
	if c, ok := m.renderCache[id]; ok && c.matches(it, m) {
		return c
	}
	if it.kind == kindTool {
		return m.toolBlock(it)
	}
	var raw string
	if it.kind == kindAsst {
		raw = m.renderTaggedMarkdown(it.text)
	} else if it.kind == kindReason && it.open {
		raw = m.renderTaggedThinking(it.text)
	} else if it.kind == kindUser {
		raw = m.renderTaggedPrompt(it)
	} else {
		raw = m.renderItem(it)
	}
	if it.kind != kindUser {
		raw = trimBlockEdges(raw)
	}
	rows, soft, joins, code, insets, ends := markdownRowsMapped(raw, m.vp.Width())
	if it.kind == kindUser {
		for i, row := range rows {
			if strings.TrimSpace(ansi.Strip(row)) == "" && ends[i] < 0 {
				insets[i] = -1
			}
		}
	}
	return cachedBlock{item: it, width: m.vp.Width(), renderer: m.md, thinking: m.mdThk, text: strings.Join(rows, "\n"), soft: soft, joins: joins, code: code, insets: insets, ends: ends}
}

func (m *mainScreen) syncGeometry() {
	// Horizontal panning is never wanted: wrapped rows already fit the band.
	m.vp.SetXOffset(0)
	// One pass suffices: the single hintLine row depends only on notice and
	// selection state plus viewport width, never on viewport height, so the
	// fitted height converges immediately. Clamp the offset into it (and
	// reclaim the live edge when following).
	m.fitViewport()
	m.vp.SetYOffset(m.vp.YOffset())
	if m.follow && m.mayFollow() {
		m.vp.GotoBottom()
	}
}

func (m mainScreen) transcriptAvailable() bool {
	return !m.popupAboveFinder() && !m.at.active
}

func (m mainScreen) popupAboveFinder() bool {
	return m.perm != nil || m.yoloAsk || m.jobs != nil || m.draftPopup != nil || m.queuePicker != nil || m.ip != nil || m.mp != nil || m.ep != nil || m.bp != nil
}

func (m mainScreen) viewportView() string {
	view := m.vp.View()
	if !m.selActive && !m.selArmed {
		return view
	}
	// Search highlights are baked into the content; the selection overlays
	// them here, so it wins any overlap cell while matches survive outside
	// it. lipgloss.StyleRanges takes existing styles into account, and cell
	// positions on both layers are visible cells (see selectionSpansFor).
	a, b := m.selAnchor, m.selCursor
	a.line -= m.vp.YOffset()
	b.line -= m.vp.YOffset()
	return applySelectionSpans(view, selectionSpansFor(view, a, b))
}
