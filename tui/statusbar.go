package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"harness/agent"
	"harness/session"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const footerDirFloor = 6

type footerTarget uint8

const (
	footerNone footerTarget = iota
	footerBottom
	footerQueue
	footerJobs
)

type footerLayout struct {
	row                    string
	arrow, queue, queueEnd int
	jobs, jobsEnd          int
}

var (
	spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	gapZone       = "   "
	footerDot     = dim.Render(" · ")
)

// footer is the one-line status bar: dir · *model [effort] on the left,
// the busy cluster and discuss after a gap, the spend right-aligned. The
// [effort] suffix appears only when the model has actionable reasoning
// config; otherwise it is hidden entirely (the wire sends nothing).
// yolo badge rides the model name and vanishes with it; off states leave no
// trace. When the line cannot fit, degradation sheds folder/effort/model
// detail, then spend. The spinner, discuss, scroll hint, yolo badge, and a
// meaningful model identity never leave.
func (m mainScreen) footer() string {
	return m.layoutFooter().row
}

func (m mainScreen) layoutFooter() footerLayout {
	usable := max(1, m.vp.Width())
	spend := m.spendText()
	spendW := lipgloss.Width(spend)

	name := footerLabel(modelLabelFor(m.svc.A, m.model))
	badge := ""
	if m.yolo {
		// The badge fronts the name footnote-style, attached without a
		// space: the asterisk flags the model's trust standing without
		// splitting the model from its effort.
		badge = starBadge.Render("*")
	}
	effort := m.reasoningEffort
	if effort == "" {
		effort = "auto"
	}
	// effortHidden (Audit F1/D3) withholds the suffix when the model has no
	// actionable reasoning config — the wire sends nothing, so nothing is
	// claimed. The stored pin survives; only the display is gated.
	wantEffort := !m.effortHidden
	effortSuffix := " [" + effort + "]"
	// Shown effort wears Chewllama's status-thinking purple; the hidden
	// variant stays dimmed so shown and hidden still read apart.
	effortStyle := thinkingPurple
	if !m.showReason {
		effortSuffix = " [" + effort + "—]"
		effortStyle = dimmer
	}

	scrolled := !m.vp.AtBottom()
	jobs := m.svc.A.Jobs().Active()
	controls := scrolled || m.queue > 0 || jobs > 0
	state := m.stateCluster(controls)
	gap := len(gapZone)
	layout := footerActivity(state, scrolled, m.queue, jobs, footerDot)
	room := usable - lipgloss.Width(badge+layout.row)
	nameWidth := lipgloss.Width(name)
	if room < nameWidth+gap+spendW {
		// Tighten the gaps before sacrificing model identity or cost.
		gap = 1
		layout = footerActivity(state, scrolled, m.queue, jobs, " ")
		room = usable - lipgloss.Width(badge+layout.row)
	}
	if room >= min(2, nameWidth)+gap+spendW {
		room -= gap + spendW
	} else {
		spend = ""
	}
	name = clipFooterRight(name, max(2, room))
	room -= lipgloss.Width(name)
	suffix := ""
	if wantEffort && lipgloss.Width(effortSuffix) <= room {
		suffix = effortStyle.Render(effortSuffix)
		room -= lipgloss.Width(effortSuffix)
	}

	// Hover can shorten the folder but never displace effort, model, or
	// spend. Reserve space independently of which target the pointer is on.
	dotWidth := lipgloss.Width(footerDot)
	if controls {
		target := footerBottom
		if m.queue > 0 {
			target = footerQueue
		} else if jobs > 0 {
			target = footerJobs
		}
		long, short := target.hints()
		if room >= dotWidth+len(long)+dotWidth+footerDirFloor {
			room -= dotWidth + len(long)
		} else if room >= dotWidth+len(short) {
			room -= dotWidth + len(short)
		}
	}
	left := ""
	if room >= footerDirFloor+dotWidth {
		left = dim.Render(visibleTail(m.dirWord(), room-dotWidth)) + footerDot
	}
	left += badge + identityPink.Render(name) + suffix
	offset := lipgloss.Width(left)
	if layout.arrow >= 0 {
		layout.arrow += offset
	}
	if layout.queue >= 0 {
		layout.queue += offset
		layout.queueEnd += offset
	}
	if layout.jobs >= 0 {
		layout.jobs += offset
		layout.jobsEnd += offset
	}

	row := left + layout.row
	// Use spare space only. Never move a control or displace session details
	// to advertise the shortcut, and hide it where Tab cannot toggle Discuss.
	if !controls && !m.streaming && m.editorAvailable() && m.svc.SessionResearch(m.sessID) && !m.svc.IsAnyBusy() {
		hint := footerDot + dim.Render("Tab")
		if lipgloss.Width(row+hint)+gap+spendW <= usable {
			row += hint
		}
	}
	if target := layout.targetAt(m.footerHoverX); target != footerNone {
		space := usable - lipgloss.Width(row)
		if spend != "" {
			space -= spendW + min(2, gap)
		}
		long, short := target.hints()
		switch {
		case space >= dotWidth+len(long):
			row += footerDot + notice.Render(long)
		case space >= dotWidth+len(short):
			row += footerDot + notice.Render(short)
		case space >= 1+len(short):
			row += " " + notice.Render(short)
		}
	}
	if spend != "" {
		row += strings.Repeat(" ", usable-lipgloss.Width(row)-spendW) + spend
	}
	layout.row = row
	return layout
}

// Measure the rendered activity and controls together. Their hit areas
// are relative to the start of this group until the identity is fitted.
func footerActivity(state string, scrolled bool, queue, jobs int, dot string) footerLayout {
	f := footerLayout{row: state, arrow: -1, queue: -1, jobs: -1}
	if !scrolled && queue == 0 && jobs == 0 {
		return f
	}
	if queue > 0 || jobs > 0 {
		f.row += " "
	} else {
		f.row += gapZone
	}
	sep := dot
	if scrolled {
		f.arrow = lipgloss.Width(f.row)
		f.row += scrollArrow.Render("↓")
	} else {
		// Keep the counts stationary at the bottom. Blank the arrow's
		// separator as well so it never points at an empty slot.
		f.row += " "
		sep = strings.Repeat(" ", lipgloss.Width(dot))
	}
	if queue > 0 {
		f.row += sep
		f.queue = lipgloss.Width(f.row)
		f.row += amber.Render(fmt.Sprintf("+%dq", queue))
		f.queueEnd = lipgloss.Width(f.row)
		sep = dot
	}
	if jobs > 0 {
		f.row += sep
		f.jobs = lipgloss.Width(f.row)
		f.row += jobCount.Render(fmt.Sprintf("&%d", jobs))
		f.jobsEnd = lipgloss.Width(f.row)
	}
	return f
}

func (target footerTarget) hints() (long, short string) {
	switch target {
	case footerBottom:
		return "End scroll to bottom", "End"
	case footerQueue:
		return "click to manage queue", ":queue"
	case footerJobs:
		return ":jobs", ":jobs"
	}
	return "", ""
}

// stateCluster groups activity and discuss mode, before the fixed controls.
func (m mainScreen) stateCluster(controls bool) string {
	var parts []string
	gap := gapZone
	if m.streaming || m.svc.IsBusy(m.sessID) {
		elapsed := m.busyElapsed()
		if controls {
			// Let the gap shrink as 9s becomes 10s, 1m00s, then 10m00s.
			// Otherwise a wider timer can move every clickable count.
			gap = strings.Repeat(" ", max(1, len("  1m00s")-len(elapsed)))
		}
		cluster := amber.Render(spinnerFrames[m.animFrame%len(spinnerFrames)]) +
			" " + dim.Render(elapsed)
		parts = append(parts, cluster)
	}
	if m.svc.SessionResearch(m.sessID) {
		parts = append(parts, amber.Render("[discuss]"))
	}
	if len(parts) == 0 {
		return ""
	}
	return gap + strings.Join(parts, footerDot)
}

func (m mainScreen) onFooter(y int) bool {
	return m.height > 0 && y == m.height-1 && m.editorAvailable()
}

func (m mainScreen) footerTargetAt(x, y int) footerTarget {
	if !m.onFooter(y) {
		return footerNone
	}
	return m.layoutFooter().targetAt(x)
}

func (layout footerLayout) targetAt(x int) footerTarget {
	x -= viewportMarginX
	if layout.arrow >= 0 && x == layout.arrow {
		return footerBottom
	}
	if layout.queue >= 0 && x >= layout.queue && x < layout.queueEnd {
		return footerQueue
	}
	if layout.jobs >= 0 && x >= layout.jobs && x < layout.jobsEnd {
		return footerJobs
	}
	return footerNone
}

// Keep paths and catalogue labels in one terminal row, including when a
// folder name contains a literal newline or tab.
func footerLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func (m mainScreen) dirWord() string {
	if m.cwd != "" {
		return footerLabel(m.cwd)
	}
	return "harness"
}

func (m mainScreen) busyElapsed() string {
	start := m.turnStart
	if start.IsZero() {
		start = m.maintenanceStart
	}
	if start.IsZero() {
		return "0s"
	}
	return fmtElapsed(int(time.Since(start).Round(time.Second).Seconds()))
}

func fmtElapsed(seconds int) string {
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	return fmt.Sprintf("%dm%02ds", seconds/60, seconds%60)
}

func clipFooterRight(value string, width int) string {
	if lipgloss.Width(value) <= width {
		return value
	}
	clipped := ansi.Truncate(value, max(1, width), "…")
	if clipped != "…" {
		return clipped
	}
	// A wide first grapheme may not fit beside an ellipsis. Preserve that
	// identity even if the caller's requested width is itself impossible.
	first := ansi.Truncate(value, 2, "")
	if first != "" {
		return first
	}
	return value
}

func (m mainScreen) spendText() string {
	total := dimmer.Render(formatCost(m.cost))
	if m.streaming || m.lastTurnEntries == nil {
		return total
	}
	turn := green.Render(formatCost(m.lastTurnCost.Total))
	if len(m.lastTurnCost.Missing) > 0 || m.lastTurnUnsaved {
		turn += amber.Render(" (incomplete)")
	}
	return turn + footerDot + total
}

func formatCost(cost float64) string {
	if cost <= 0 {
		return "$0.00"
	}
	if cost < 0.01 {
		return fmt.Sprintf("$%.4f", cost)
	}
	return fmt.Sprintf("$%.2f", cost)
}

func (m *mainScreen) refreshReasoningEffort() {
	m.reasoningEffort = "auto"
	m.effortHidden = false
	// Use the authoritative session model, not the cached footer copy
	// (Audit F2). On load error fall back to m.model so an unreadable
	// session keeps its constructor identity instead of the default.
	model := m.model
	if authoritative, err := m.svc.A.SessionModelErr(m.sessID); err == nil {
		model = authoritative
	}
	if pinned := m.svc.A.SessionReasoningEffort(m.sessID); pinned != "" {
		m.reasoningEffort = pinned
		info, ok := m.svc.A.CachedModelInfo(model)
		if !ok || !info.HasActionableReasoning() {
			m.effortHidden = true
			return
		}
		// Gate the displayed pin through the same EffectiveEffort check
		// the wire uses (agent/loop.go buildRequest). An illegal pin is
		// dropped from the wire, so showing it would lie; fall back to
		// the model's default, which is what an omitted field means.
		if _, allow := info.EffectiveEffort(pinned); !allow {
			m.reasoningEffort = info.ReasoningEffort()
		}
		return
	}
	info, ok := m.svc.A.CachedModelInfo(model)
	if !ok || !info.HasActionableReasoning() {
		m.effortHidden = true
		return
	}
	m.reasoningEffort = info.ReasoningEffort()
}

func perTurnTokens(u agent.TurnUsage) string {
	if u.Input == 0 && u.Output == 0 {
		return ""
	}
	reasoning := ""
	if u.Reasoning > 0 {
		reasoning = fmt.Sprintf(" · %d reasoning", u.Reasoning)
	}
	cache := "cache unreported"
	if u.CacheReadKnown {
		cache = "cache " + agent.CachePercentage(int64(u.CacheRead), int64(u.Input))
	} else if u.CacheRead > 0 {
		cache = "cache partly unreported"
	}
	return fmt.Sprintf("· %s in · %s out%s · %s",
		compactTokens(u.Input), compactTokens(u.Output), reasoning, cache)
}

func compactTokens(n int) string {
	if n < 1000 {
		return fmt.Sprintf("%d tok", n)
	}
	return fmt.Sprintf("%.1fk tok", float64(n)/1000)
}

func sessionUsageText(st *session.Store, id string) string {
	t, err := agent.SessionUsage(st, id)
	if err != nil {
		return err.Error()
	}
	reasoning := ""
	if t.Reasoning > 0 {
		reasoning = fmt.Sprintf(" (%d reasoning)", t.Reasoning)
	}
	cache, err := agent.SessionCacheEvidence(st, id)
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("tokens: %d in (reported cache hits %d) + %d writes | %d out%s | %s",
		t.FreshInput+t.CacheRead, t.CacheRead, t.CacheWrite, t.Output, reasoning, cache.String())
}
