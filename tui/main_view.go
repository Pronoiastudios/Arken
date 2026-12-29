package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"harness/agent"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func (m *mainScreen) resize(width, height int) {
	anchor := m.readingAnchor()
	oldWidth := m.vp.Width()
	m.width, m.height = width, height
	m.footerHoverX = 0
	m.clearSelection()
	m.input.SetWidth(max(1, width-4))
	m.vp.SetWidth(max(1, width-4))
	if m.draftPopup != nil {
		m.sizeDraftPopup()
	}
	if m.queuePicker != nil && m.queuePicker.editing != "" {
		m.sizeQueueEditor()
	}
	if m.keyMode {
		m.keyInput.SetWidth(max(12, width-28))
	}
	m.fitViewport()
	if m.md == nil || m.mdThk == nil || m.vp.Width() != oldWidth {
		m.md, _ = arkenMarkdownRenderer(m.vp.Width())
		m.mdThk, _ = arkenThinkingRenderer(max(1, m.vp.Width()-2))
		m.stream = newStreamMD(m.md)
	}
	m.renders()
	m.restoreAnchor(anchor)
	m.syncGeometry()
}

func (m *mainScreen) retryLine(now time.Time) string {
	r := m.retry
	width := max(1, m.vp.Width())
	attempt := fmt.Sprintf("%d/%d", r.Attempt, r.Limit)
	cancel := renderHint(" · esc cancel", "esc")
	var line string
	if r.Phase == agent.RetryWaiting && now.Before(r.RetryAt) {
		countdown := amber.Bold(true).Render(r.Countdown(now))
		line = amber.Render(string(r.Cause)+" · retry "+attempt+" in ") + countdown
		if lipgloss.Width(line+cancel) > width {
			line = amber.Render(string(r.Cause)+" · "+attempt+" in ") + countdown
		}
		if lipgloss.Width(line) > width {
			line = amber.Render("Retry "+attempt+" in ") + countdown
		}
	} else {
		frame := spinnerFrames[m.animFrame%len(spinnerFrames)]
		line = amber.Render(frame + " " + r.Action() + " · " + attempt)
	}
	if lipgloss.Width(line+cancel) <= width {
		line += cancel
	}
	return ansi.Truncate(line, width, "…")
}

// The selection keys use the permanent spacer above the editor. They
// never change the transcript height, even alongside a wrapped warning.
func (m *mainScreen) hintLine() string {
	if m.notice == "" {
		if m.retry != nil {
			return m.retryLine(time.Now())
		}
		if usage := m.commandUsage(); usage != "" {
			return dim.Render(ansi.Truncate(usage, max(1, m.vp.Width()), "…"))
		}
		return ""
	}
	if m.noticeInline || m.selActive && m.noticeTransient {
		return ""
	}
	if m.noticeProvider && m.noticeTransient {
		return green.Render(ansi.Truncate(m.notice, max(1, m.vp.Width()), "…"))
	}
	return notice.Width(max(1, m.vp.Width())).Render(styleHint(m.notice, notice, m.noticeKeys...))
}

func (m *mainScreen) chromeExtra() int {
	extra := 0
	if panel := m.commandPanel(); panel != "" {
		extra += 1 + lipgloss.Height(panel)
	}
	if len(m.pending) > 0 {
		extra += len(m.pending)
	}
	if hint := m.hintLine(); hint != "" {
		extra += 1 + max(1, lipgloss.Height(hint))
	}
	return extra
}

func (m *mainScreen) refreshQueue() {
	m.queueItems = m.svc.QueuedMessages(m.sessID)
	m.queue = len(m.queueItems)
	if m.queuePicker != nil {
		m.queuePicker.sync(m.queueItems)
	}
}

// inputHeight is the stacked height of the input row in View. The normal
// editor draws Height rows. Modal prompts (search/key/export/attach/...)
// each occupy a single line. This mirrors inputLine
// without rendering it, so it stays safe on zero-value screens in tests and
// exact when a modal sits over a multi-line draft.
func (m mainScreen) inputHeight() int {
	switch {
	case m.keyMode,
		m.searchMode,
		m.exportMode,
		m.attachMode,
		m.clipNameMode,
		m.labelMode,
		m.rename != nil:
		return 1
	default:
		return max(1, m.input.Height())
	}
}

func (m *mainScreen) fitViewport() {
	if m.height == 0 {
		if m.vp.Height() == 0 {
			m.vp.SetHeight(1)
		}
		return
	}
	// The frame is: top margin (viewportMarginY) + viewport + chromeExtra +
	// blank + input + blank + footer(1). The viewport therefore gets exactly
	// what is left; anything else leaves blank padding below the footer
	// (outer Place top-aligns) or truncates the transcript. The bubbles
	// viewport pads short content to its height, so the footer stays pinned
	// in both the long- and short-transcript cases.
	m.vp.SetHeight(max(0, m.height-viewportMarginY-3-m.inputHeight()-m.chromeExtra()))
}

func (m mainScreen) View() string {
	content := lipglossJoinVertical(
		m.viewportView(),
	)
	if len(m.pending) > 0 {
		var ps []string
		for i, p := range m.pending {
			tag := ""
			style := dim
			if p.clipboard {
				tag = " (clipboard)"
				style = amber
			}
			row := fmt.Sprintf("  ⧉ %d  %s%s", i+1, permissionText(filepath.Base(p.path)), tag)
			ps = append(ps, style.Render(ansi.Truncate(row, max(1, m.vp.Width()), "…")))
		}
		content = lipglossJoinVertical(append([]string{content}, ps...)...)
	}
	if hint := m.hintLine(); hint != "" {
		content = lipglossJoinVertical(content, "", hint)
	}
	gap := m.selectionHint()
	if gap == "" && m.noticeInline {
		gap = ansi.Truncate(styleHint(m.notice, notice, m.noticeKeys...), max(1, m.vp.Width()), "…")
	}
	content = lipglossJoinVertical(content, gap, m.inputLine())
	if panel := m.commandPanel(); panel != "" {
		content = lipglossJoinVertical(content, "", panel)
	}
	content = lipglossJoinVertical(content, "", m.footer())

	// Match key routing: an arriving permission must be visible above any
	// interaction that was open while the model was working.
	var popup string
	switch {
	case m.perm != nil:
		popup = m.renderPermDialog()
		// Keep spend in its usual corner without displacing approval details.
		if m.lastTurnEntries != nil && lipgloss.Height(popup)+2 <= m.height {
			spend := m.spendText()
			if lipgloss.Width(spend) <= m.width-4 {
				dialog := lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, popup)
				return dialog + "\n" + lipgloss.PlaceHorizontal(m.width-2, lipgloss.Right, spend)
			}
		}
	case m.yoloAsk:
		question, keys := "Enable YOLO for this session?", "enter enable YOLO · esc cancel"
		if m.svc.SessionResearch(m.sessID) {
			question = "Leave Discuss and enable YOLO for this session?"
			keys = "enter enable YOLO · esc stay in Discuss"
		}
		popup = lipglossJoinVertical(
			accent.Render(question),
			"",
			dim.Render("All tools skip prompts. Protected paths stay blocked."),
			"",
			renderHint(keys, "enter", "esc"),
		)
	case m.jobs != nil:
		popup = m.renderJobs()
	case m.draftPopup != nil:
		return m.renderDraftPopup()
	case m.queuePicker != nil:
		popup = m.renderQueuePicker()
	case m.ip != nil:
		popup = m.ip.view(m.width, m.height)
	case m.mp != nil:
		popup = m.renderModelPopup()
	case m.ep != nil:
		popup = m.renderEffortPopup()
	case m.bp != nil:
		popup = m.bp.View(max(1, m.width-4), max(1, m.height-1))
	case m.at.active:
		popup = m.renderAt()
	}
	if popup != "" {
		// Place already fills the terminal; transcript margins would add
		// extra rows/columns and push the dialog beyond its bounds.
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, popup)
	}
	frame := lipgloss.NewStyle().MarginLeft(viewportMarginX).MarginRight(2).MarginTop(viewportMarginY).Render(content)
	if m.height > 0 && m.transcriptAvailable() {
		rows := strings.Split(frame, "\n")
		if len(rows) > m.height {
			frame = strings.Join(rows[len(rows)-m.height:], "\n")
		}
	}
	return frame
}

func (m mainScreen) inputLine() string {
	switch {
	case m.keyMode:
		return m.keyInput.View()
	case m.searchMode:
		return m.modalInputLine("search: ", m.searchQuery)
	case m.exportMode:
		return m.modalInputLine("export to: ", m.exportPath)
	case m.attachMode:
		return m.modalInputLine("attach path: ", m.attach)
	case m.clipNameMode:
		return m.modalInputLine("image name: ", m.clipName)
	case m.labelMode:
		return m.modalInputLine("label: ", m.label)
	case m.rename != nil:
		return m.modalInputAt("rename to: ", m.rename.value, m.rename.pos)
	}
	return m.input.View()
}

func (m mainScreen) modalInputLine(prompt, value string) string {
	return m.modalInputAt(prompt, value, len(value))
}

func (m mainScreen) modalInputAt(prompt, value string, pos int) string {
	width := max(1, m.vp.Width())
	prompt = ansi.Truncate(prompt, max(0, width-1), "")
	// Split before escaping or measuring. The cursor is a byte offset, while
	// the available space on either side is measured in terminal cells.
	room := width - lipgloss.Width(prompt)
	left := flattenLines(permissionText(value[:pos])) + "▌"
	right := flattenLines(permissionText(value[pos:]))
	left = visibleTail(left, room-min(room/2, lipgloss.Width(right)))
	right = ansi.Truncate(right, room-lipgloss.Width(left), "…")
	return text.Render(prompt) + accent.Render(left+right)
}

func (m mainScreen) titleOrSession() string {
	if m.title == "" {
		return "Session"
	}
	return m.title
}
