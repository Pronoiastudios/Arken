package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"harness/agent"
	"harness/session"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// branchPicker lists turns from the complete append-only tree; enter jumps the
// session's leaf there and optionally summarizes the thread just left.

type branchPicker struct {
	svc      *agent.Service
	sessID   string
	entries  []session.Entry
	labels   map[string]string
	canceled map[string]bool
	cursor   int
	current  string
	summ     bool
	busy     bool
	frame    int
	err      string
}

type branchDoneMsg struct {
	sessID  string
	summary string
	err     error
}

func newBranchPicker(svc *agent.Service, sessID string) branchPicker {
	b := branchPicker{svc: svc, sessID: sessID, labels: map[string]string{}}
	tr, err := svc.A.Load(sessID)
	if err != nil {
		b.err = "could not load branch history: " + err.Error()
		return b
	}
	b.entries = svc.A.BranchTargets(tr)
	b.canceled = agent.BranchCancellations(tr)
	b.cursor = max(0, len(b.entries)-1)
	b.current = agent.CurrentBranchTarget(tr)
	for i, e := range b.entries {
		if e.ID == b.current {
			b.cursor = i
			break
		}
	}
	for _, entry := range tr.Entries {
		if entry.Type == session.EntryLabel {
			b.labels[entry.TargetID] = entry.Label
		}
	}
	return b
}

func (b branchPicker) View(size ...int) string {
	width, height := 80, 24
	if len(size) > 0 {
		width = size[0]
	}
	if len(size) > 1 {
		height = size[1]
	}
	// Picker prose: match the family cap (~72) so wide terminals do not
	// produce unreadable full-width rows.
	innerWidth := min(max(1, width-6), 72)
	innerHeight := max(1, height-4)
	clipRow := func(row string) string { return ansi.Truncate(row, innerWidth, "…") }
	position := "message 0 of 0"
	if len(b.entries) > 0 {
		position = fmt.Sprintf("message %d of %d", b.cursor+1, len(b.entries))
	}
	rows := []string{popupHeader("Branch"), clipRow(notice.Render(position)), ""}
	if len(b.entries) == 0 {
		rows = append(rows, clipRow(dim.Render("(no past turns to jump to)")))
	}
	fixedRows := 8
	if b.err != "" {
		fixedRows++
	}
	capacity := min(14, max(1, innerHeight-fixedRows))
	start, end := branchWindow(len(b.entries), b.cursor, capacity)
	for i := start; i < end; i++ {
		e := b.entries[i]
		canceled := b.canceled[e.ID]
		if e.Message == nil && !canceled {
			continue
		}
		clip := "(canceled before output)"
		if e.Message != nil {
			clip = singleLineSummary(strings.TrimSpace(e.Message.Text))
			if clip == "" && len(e.Message.Images) > 0 {
				clip = imageAttachmentLabel(len(e.Message.Images))
			}
		}
		role := branchRole(e)
		toolRow := role == "tool"
		if toolRow {
			clip = strings.TrimPrefix(branchToolLabel(e), "⚙ ")
			if clip == "" {
				continue
			}
		}
		if clip == "" && canceled {
			clip = "(canceled before reply text)"
		}
		if label := singleLineSummary(strings.TrimSpace(b.labels[e.ID])); label != "" {
			clip = label + " — " + clip
		}
		roleStyle := branchReply
		style := branchReplyText
		if role == "query" {
			roleStyle = branchQuery
			style = text.Bold(true)
		}
		if toolRow {
			roleStyle = branchTool.Italic(true)
			style = branchTool
		}
		indent := "    "
		if role == "query" {
			indent = ""
		}
		label := role
		// Repeat the role at the window edge so scrolling never leaves an
		// unidentified group. The next target decides whether the twig ends.
		if role == "reply" && i > start && branchRole(b.entries[i-1]) == "reply" {
			label = "└─"
			if i+1 < len(b.entries) && branchRole(b.entries[i+1]) == "reply" {
				label = "├─"
			}
		}
		if canceled {
			roleStyle = roleStyle.Foreground(dimmer.GetForeground()).Strikethrough(label == role)
			style = style.Foreground(dimmer.GetForeground())
		}
		mark := "  "
		if i == b.cursor {
			mark = branchArrow.Render("› ")
		}
		prefix := indent + mark + roleStyle.Render(label) + strings.Repeat(" ", 7-lipgloss.Width(label))
		clip = ansi.Truncate(clip, max(1, innerWidth-lipgloss.Width(prefix)), "…")
		rows = append(rows, clipRow(prefix+style.Render(clip)))
	}
	summary := notice.Render("summary [off]")
	if b.summ {
		summary = amber.Render("summary [on]")
	}
	rows = append(rows, "", lipgloss.NewStyle().Width(innerWidth).Align(lipgloss.Center).Render(clipRow(summary)), "")
	if b.busy {
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		rows = append(rows, clipRow(amber.Render(frames[b.frame%len(frames)]+" jumping")))
	} else {
		controls := "↑↓ move · enter jump · s toggle summary · esc close"
		if lipgloss.Width(controls) > innerWidth {
			controls = "↑↓ move · enter jump · s summary · esc close"
		}
		rows = append(rows, clipRow(renderHint(controls, "↑↓", "enter", "s", "esc")))
	}
	if b.err != "" {
		rows = append(rows, clipRow(amber.Render(b.err)))
	}
	// Keep the left edge stable as short and long previews enter the window.
	return lipgloss.NewStyle().Width(innerWidth).Render(lipglossJoinVertical(rows...))
}

// branchRole classifies display rows, including tool-only assistant steps and
// the synthetic reply target used when cancellation precedes any output.
func branchRole(e session.Entry) string {
	if e.Message != nil {
		if e.Message.Role == "user" {
			return "query"
		}
		if singleLineSummary(strings.TrimSpace(e.Message.Text)) == "" && len(e.Message.ToolCalls) > 0 {
			return "tool"
		}
	}
	return "reply"
}

// branchToolLabel renders a one-line fallback for assistant steps that only
// ran tools (no visible text), so the picker never shows blank navigable
// rows. Multiple calls join with "·" and stay single-line via callArgs.
func branchToolLabel(e session.Entry) string {
	if e.Message == nil {
		return ""
	}
	parts := make([]string, 0, len(e.Message.ToolCalls))
	for _, tc := range e.Message.ToolCalls {
		name := singleLineSummary(tc.Name)
		if name == "" {
			continue
		}
		if args := callArgs(tc); args != "" {
			name += " " + args
		}
		parts = append(parts, name)
	}
	if len(parts) == 0 {
		return ""
	}
	label := "⚙ " + parts[0]
	for _, p := range parts[1:] {
		label += " · " + p
	}
	return singleLineSummary(label)
}

func branchWindow(total, cursor, capacity int) (int, int) {
	if total <= 0 {
		return 0, 0
	}
	cursor = min(max(cursor, 0), total-1)
	if total <= capacity {
		return 0, total
	}
	capacity = max(1, capacity)
	start := min(max(0, cursor-capacity/2), max(0, total-capacity))
	return start, min(total, start+capacity)
}

func (m mainScreen) branchKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	if m.bp == nil {
		return m, nil
	}
	if m.bp.busy {
		if msg.String() == "esc" && m.maintenance != nil && m.maintenance.Cancel() {
			m.setNotice("(canceling…)")
		}
		return m, nil
	}
	switch msg.String() {
	case "up":
		if m.bp.cursor > 0 {
			m.bp.cursor--
		}
	case "down":
		if m.bp.cursor < len(m.bp.entries)-1 {
			m.bp.cursor++
		}
	case "s":
		m.bp.summ = !m.bp.summ
		m.bp.err = ""
	case "esc", "q":
		m.bp = nil
	case "enter":
		if len(m.bp.entries) == 0 {
			m.bp = nil
			return m, nil
		}
		target := m.bp.entries[m.bp.cursor].ID
		if target == m.bp.current {
			m.bp = nil
			return m, nil
		}
		m.bp.busy = true
		m.bp.err = ""
		if m.bp.summ {
			m.setNotice("(summarizing branch…)")
		} else {
			m.setNotice("(jumping…)")
		}
		op := m.svc.BeginMaintenance(m.sessID)
		if op == nil {
			m.bp.busy = false
			m.bp.err = busyErr
			return m, nil
		}
		m.maintenance, m.maintenanceKind, m.maintenanceStart = op, "branch", time.Now()
		bp := *m.bp
		work := func() tea.Msg {
			summary, err := bp.svc.A.BranchTo(op.Context, bp.sessID, target, bp.summ)
			op.Finish(err, summary)
			return nil
		}
		return m, work
	}
	return m, nil
}

func (m mainScreen) handleBranchDone(msg branchDoneMsg) (mainScreen, tea.Cmd) {
	if msg.sessID != m.sessID {
		return m, nil
	}
	if msg.err != nil {
		if errors.Is(msg.err, context.Canceled) {
			m.bp = nil
			m.setTransient("(jump canceled)")
			return m, nil
		}
		if m.bp != nil {
			m.bp.busy = false
			m.bp.err = msg.err.Error()
		}
		m.setNotice("(jump failed: " + msg.err.Error() + ")")
		return m, nil
	}

	m.bp = nil
	m.clearNotice()
	m.perTurn = ""
	m.clearSelection()
	if model, yolo, err := m.svc.SyncModelTrustErr(m.sessID); err != nil {
		m.setNotice(err.Error())
	} else {
		m.model, m.yolo = model, yolo
	}
	m.refreshEffortPicker()
	m.refreshReasoningEffort()
	m.load()
	loadNotice := m.notice
	loadTransient := m.noticeTransient
	m.stream = newStreamMD(m.md)
	m.fitViewport()
	m.follow = true
	if loadNotice != "" {
		m.notice = loadNotice
		m.noticeTransient = loadTransient
	} else if msg.summary == "" {
		m.setTransient("(jumped)")
	} else {
		m.setTransient("(jumped · " + firstLine(msg.summary) + ")")
	}
	m.renders()
	return m, nil
}

// sessIDLeaf returns the current leaf id of the session.
func (m mainScreen) sessIDLeaf() string {
	if tr, err := m.store.Load(m.sessID); err == nil {
		return tr.TipID()
	}
	return ""
}

func newCtx() context.Context { return context.Background() }
