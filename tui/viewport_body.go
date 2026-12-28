package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	glamansi "charm.land/glamour/v2/ansi"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// blockRef locates one rendered transcript block inside the viewport content.
// live selects m.live over m.items; start/end are content line numbers.
type blockRef struct {
	id         string
	text       string // immutable rendered block, shared with its layout/cache
	live       bool
	idx        int
	kind       itemKind
	start, end int
}

func (m *mainScreen) renders() tea.Cmd {
	if m.batching {
		m.layoutDirty = true
		return nil
	}
	// This leaves geometry valid for the new content: direct callers (and
	// tests) rely on it. Update's trailing syncGeometry separately covers
	// updates that never rebuild content (wheel, motion, ticks, and the
	// deferred-render path below), so seeing both run per message is
	// expected — the second pass is an idempotent clamp, not a rebuild.
	if m.held != nil {
		m.layoutDirty = true
		body := m.decorateViewport(m.held.body)
		if body != m.painted {
			m.vp.SetContent(body)
			m.painted = body
		}
		m.syncGeometry()
		return nil
	}
	if m.renderJob != nil || (m.inUpdate && m.expensiveLayout()) {
		m.renderPending = true
		return nil
	}
	anchor := m.readingAnchor()
	body := m.viewportContent()
	if body != m.painted {
		m.vp.SetContent(body)
		m.painted = body
		m.restoreAnchor(anchor)
	}
	m.layoutDirty = false
	m.renderPending = false
	m.syncGeometry()
	return nil
}

func (m *mainScreen) renderBody() string {
	if m.held != nil {
		return m.held.body
	}
	var rows []string
	var soft []bool
	var joins []string
	var code []bool
	var insets, ends []int
	cache := map[string]cachedBlock{}
	seen := map[string]bool{}
	m.blocks = nil
	line := 0
	// Air between blocks is uniform: exactly one blank line separates any two
	// blocks, none leads, none dangles. Each block surrenders its own edge
	// padding here; the single separator re-adds it. The user bubble keeps
	// its padding: it is the bubble, not air.
	appendBlock := func(live bool, idx int, it item) {
		kind, id := it.kind, it.id
		if id == "" {
			id = fmt.Sprintf("%t/%d", live, idx)
		}
		if seen[id] {
			return
		}
		seen[id] = true
		c := m.cachedItem(it, id)
		cache[id] = c
		rendered := c.text
		// cachedItem has already trimmed before wrapping. Every visual
		// row, including wrapped spaces, owns a row of selection metadata.
		if kind != kindUser && rendered == "" {
			return
		}
		height := lipgloss.Height(rendered)
		if height < 1 {
			height = 1
		}
		m.blocks = append(m.blocks, blockRef{id: id, text: rendered, live: live, idx: idx, kind: kind, start: line, end: line + height})
		rows = append(rows, rendered)
		soft = append(soft, c.soft...)
		joins = append(joins, c.joins...)
		code = append(code, c.code...)
		insets = append(insets, c.insets...)
		for i := 0; i < height; i++ {
			end := -1
			if i < len(c.ends) {
				end = c.ends[i]
			}
			ends = append(ends, end)
		}
		line += height
	}
	closeBlock := func() {
		// With per-block edge normalization on append, only whole-row
		// separators (or emptied blocks) can dangle here. A user bubble is
		// never whitespace-only as a whole, so its padding survives.
		for len(rows) > 0 && isBlankVisualLine(rows[len(rows)-1]) {
			rows = rows[:len(rows)-1]
			if len(soft) > 0 {
				soft = soft[:len(soft)-1]
				joins = joins[:len(joins)-1]
				code = code[:len(code)-1]
				insets = insets[:len(insets)-1]
				ends = ends[:len(ends)-1]
			}
			line--
		}
	}
	separator := func() {
		closeBlock()
		if len(rows) > 0 {
			rows = append(rows, "")
			soft = append(soft, false)
			joins = append(joins, "")
			code = append(code, false)
			insets = append(insets, 0)
			ends = append(ends, -1)
			line++
		}
	}
	for i := range m.items {
		it := m.items[i]
		if it.kind == kindReason && !m.showReason {
			continue
		}
		separator()
		appendBlock(false, i, it)
	}
	if (m.localUser != "" || m.localUserImages > 0) && (m.localUserID == "" || !seen[m.localUserID]) {
		separator()
		appendBlock(true, -1, item{id: m.localUserID, kind: kindUser, text: m.localUser, imageCount: m.localUserImages})
	}
	for i := range m.live {
		it := m.live[i]
		if it.id != "" && seen[it.id] {
			continue
		}
		if it.kind == kindReason && !m.showReason {
			continue
		}
		// Stable IDs let completed live blocks reuse their saved-block cache.
		separator()
		appendBlock(true, i, it)
	}
	closeBlock()
	if m.perTurn != "" {
		rows = append(rows, "", "  "+dim.Render(m.perTurn))
		soft = append(soft, false, false)
		joins = append(joins, "", "")
		code = append(code, false, false)
		insets = append(insets, 0, 0)
		ends = append(ends, -1, -1)
	}
	body := strings.Join(rows, "\n")
	lines := strings.Split(body, "\n")
	plain := make([]string, len(lines))
	for i, line := range lines {
		plain[i] = ansi.Strip(line)
	}
	m.layout = &transcriptLayout{body: body, lines: lines, plain: plain, soft: soft, joins: joins, code: code, insets: insets, ends: ends, links: transcriptLinks(lines), blocks: m.blocks}
	m.renderCache = cache
	return body
}

func (m *mainScreen) clickInViewport(x, y int) bool {
	// View wraps the transcript with the viewport margins.
	if x < viewportMarginX || x >= viewportMarginX+m.vp.Width() {
		return false
	}
	if y < viewportMarginY || y >= viewportMarginY+m.vp.Height() {
		return false
	}
	return true
}

// toggleReasonAt folds a reasoning or tool block under the cursor. The target line
// is resolved through the block map recorded by the last renderBody, so the
// fold always lands on the block the screen actually shows — including live
// reasoning — rather than on a re-derived height guess. An open block folds
// only from its arrow (content columns 0-1: the ▾ glyph plus its trailing
// space), so clicks and drags on thinking prose never fold it out from under
// a mouse selection. A folded stub ("▸ thinking…", one row, nothing
// selectable) still unfolds from anywhere on its row.
func (m *mainScreen) toggleReasonAt(screenX, screenY int) bool {
	// Coordinates resolve through the viewport margins, matching
	// clickInViewport/screenToContent above.
	target := screenY - viewportMarginY + m.vp.YOffset()
	if target < 0 || target >= m.vp.Height()+m.vp.YOffset() {
		return false
	}
	col := screenX - viewportMarginX
	for _, b := range m.blocks {
		if (b.kind != kindReason && b.kind != kindTool) || target < b.start || target >= b.end {
			continue
		}
		it := m.blockItem(b)
		if it == nil {
			return false
		}
		if it.kind == kindTool && it.pending {
			return false
		}
		if (it.open || it.kind == kindTool) && (target != b.start || (col != 0 && col != 1)) {
			return false
		}
		it.open = !it.open
		m.layoutEpoch++
		if m.folds == nil {
			m.folds = map[string]bool{}
		}
		m.folds[b.id] = it.open
		return true
	}
	return false
}

func (m *mainScreen) blockItem(b blockRef) *item {
	for _, items := range [][]item{m.items, m.live} {
		for i := range items {
			if items[i].id != "" && items[i].id == b.id {
				return &items[i]
			}
		}
	}
	items := m.items
	if b.live {
		items = m.live
	}
	if b.idx >= 0 && b.idx < len(items) && items[b.idx].id == "" {
		return &items[b.idx]
	}
	return nil
}

func (m *mainScreen) renderThinking(src string) string {
	return stripLayoutMarks(m.renderTaggedThinking(src))
}

func (m *mainScreen) renderTaggedThinking(src string) string {
	// Thinking stays quieter than replies: goldmark formats the markdown
	// (headings bold grey, *italics* and **bold** as real SGR attributes),
	// then the block hangs off its arrow at the transcript edge — arrow at
	// column 0 where replies start, prose at column 2 on every row — instead
	// of floating four deep.
	// Outer blank source lines are dropped first: otherwise the first/last
	// visual row would be a bare prefix ("▾ "/"  ") that edge-trimming
	// cannot recognize as blank, stacking air around tool rows.
	src = trimSourceEdges(stripLayoutMarks(src))
	if m.mdThk == nil {
		return "▾ " + text.Render(src)
	}
	out, err := m.mdThk.Render(src)
	if err != nil {
		return "▾ " + text.Render(src)
	}
	// Goldmark word-wraps prose to the band, but fenced code and other
	// verbatim content can still exceed it. Hard-wrapping every row here is
	// inert for already-fit prose and lets each code continuation re-take
	// the band prefix instead of escaping to column 0.
	band := max(1, m.vp.Width()-2)
	var rows []string
	prefix := "▾ "
	for _, ln := range strings.Split(trimBlockEdges(out), "\n") {
		for i, piece := range strings.Split(ansi.Hardwrap(ln, band, true), "\n") {
			if i > 0 {
				piece = "\x1b]777;arken-prose-join=\a" + piece
			}
			rows = append(rows, prefix+contentStart+piece)
			prefix = "  "
		}
	}
	return strings.Join(rows, "\n")
}

func (m mainScreen) renderItem(it item) string {
	switch it.kind {
	case kindUser:
		return stripLayoutMarks(m.renderTaggedPrompt(it))
	case kindAsst:
		return m.renderMarkdown(it.text)
	case kindReason:
		if !it.open {
			return "▸ " + dim.Render("thinking…")
		}
		return m.renderThinking(it.text)
	case kindTool:
		return m.toolBlock(it).text
	case kindCompact:
		return "  " + dim.Render("─ compacted · "+it.text+it.summary)
	case kindOutcome:
		return "  " + amber.Render(it.text)
	case kindChange:
		return "  " + dim.Render("─ "+it.text)
	}
	return ""
}

func (m mainScreen) renderMarkdown(src string) string {
	return stripLayoutMarks(m.renderTaggedMarkdown(src))
}

func (m mainScreen) renderTaggedMarkdown(src string) string {
	// Reserved layout marks are internal metadata, never provider authority.
	src = stripLayoutMarks(src)
	if m.md == nil {
		return "  " + text.Render(src)
	}
	out, err := m.md.Render(src)
	if err != nil {
		return "  " + text.Render(src)
	}
	return trimBlockEdges(out)
}

func (m mainScreen) renderTaggedPrompt(it item) string {
	body := stripLayoutMarks(it.text)
	if it.imageCount > 0 {
		if body != "" {
			body += "\n\n"
		}
		body += "⧉ " + imageAttachmentLabel(it.imageCount)
	}
	w := max(1, m.vp.Width())
	body = glamansi.WrapWithProvenance(body, max(1, w-3), "")
	rows := strings.Split(body, "\n")
	for i := range rows {
		rows[i] = contentStart + rows[i] + contentEnd
	}
	return promptBubble.Width(w).Padding(1, 1, 1, 2).Render(strings.Join(rows, "\n"))
}
