package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"harness/tools"
)

type jobsPopup struct {
	selected string
	detail   bool
	offset   int // -1 follows the end of output
	stopIDs  []string
}

func runJobs(m mainScreen) (mainScreen, tea.Cmd) {
	m.clearSelection()
	m.cp = nil
	m.footerHoverX = 0
	m.jobs = &jobsPopup{offset: -1}
	jobs := m.jobRows()
	if len(jobs) > 0 {
		m.jobs.selected = jobs[0].ID
	}
	return m, m.startAnimation()
}

func (m mainScreen) jobRows() []tools.JobInfo {
	jobs := m.svc.A.Jobs().List()
	active := func(j tools.JobInfo) bool { return j.Status == "running" || j.Status == "stopping" }
	slices.SortStableFunc(jobs, func(a, b tools.JobInfo) int {
		if active(a) == active(b) {
			return 0
		}
		if active(a) {
			return -1
		}
		return 1
	})
	return jobs
}

func (p *jobsPopup) confirmStopAll(jobs []tools.JobInfo) {
	for _, job := range jobs {
		if job.Status == "running" {
			p.stopIDs = append(p.stopIDs, job.ID)
		}
	}
}

func (m mainScreen) jobsKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	if len(m.jobs.stopIDs) > 0 {
		switch msg.String() {
		case "enter":
			for _, id := range m.jobs.stopIDs {
				_ = m.svc.A.Jobs().Stop(id)
			}
			m.jobs.stopIDs = nil
		case "esc", "q":
			m.jobs.stopIDs = nil
		}
		return m, nil
	}
	jobs := m.jobRows()
	selected := -1
	for i, j := range jobs {
		if j.ID == m.jobs.selected {
			selected = i
		}
	}
	switch msg.String() {
	case "esc", "q":
		if m.jobs.detail {
			m.jobs.detail = false
		} else {
			m.jobs = nil
		}
	case "s":
		if selected >= 0 && jobs[selected].Status == "running" {
			_ = m.svc.A.Jobs().Stop(m.jobs.selected)
		}
	case "A", "shift+a":
		m.jobs.confirmStopAll(jobs)
	case "enter":
		if selected >= 0 {
			m.jobs.detail = !m.jobs.detail
			m.jobs.offset = -1
		}
	case "up", "down", "pgup", "pgdown", "home", "end":
		if m.jobs.detail {
			_, lines := m.jobOutput()
			page := max(1, m.height-12)
			offset := m.jobs.offset
			if offset < 0 {
				offset = max(0, len(lines)-page)
			}
			switch msg.String() {
			case "up":
				offset--
			case "down":
				offset++
			case "pgup":
				offset -= page
			case "pgdown":
				offset += page
			case "home":
				offset = 0
			case "end":
				offset = -1
			}
			if msg.String() != "end" {
				offset = max(0, min(offset, max(0, len(lines)-page)))
			}
			m.jobs.offset = offset
		} else if len(jobs) > 0 {
			switch msg.String() {
			case "up", "pgup":
				selected--
			case "down", "pgdown":
				selected++
			case "home":
				selected = 0
			case "end":
				selected = len(jobs) - 1
			}
			selected = max(0, min(selected, len(jobs)-1))
			m.jobs.selected = jobs[selected].ID
		}
	}
	return m, nil
}

func (m mainScreen) jobOutput() (tools.JobInfo, []string) {
	job, output, err := m.svc.A.Jobs().Inspect(m.jobs.selected)
	if err != nil {
		output = err.Error()
	}
	return job, strings.Split(ansi.Hardwrap(permissionText(output), max(1, m.width-6), true), "\n")
}

func (m mainScreen) renderJobs() string {
	width := max(1, m.width-6)
	clip := func(s string) string { return ansi.Truncate(s, width, "…") }
	if n := len(m.jobs.stopIDs); n > 0 {
		return lipglossJoinVertical(
			popupHeader(fmt.Sprintf("Stop %d background %s?", n, jobNoun(n))),
			"", dim.Render("Across all Arken sessions"), "",
			renderHint("enter stop · esc back", "enter", "esc"),
		)
	}
	rows := []string{popupHeader(fmt.Sprintf("Jobs · %d active", m.svc.A.Jobs().Active())), ""}
	if m.jobs.detail {
		job, lines := m.jobOutput()
		if job.ID != "" {
			rows = append(rows, clip(accent.Render(jobLabel(job))),
				clip(dim.Render(job.ID+" · "+jobLocation(job))), "")
		}
		page := max(1, m.height-12)
		offset := m.jobs.offset
		if offset < 0 {
			offset = max(0, len(lines)-page)
		}
		offset = min(offset, max(0, len(lines)-page))
		rows = append(rows, lines[offset:min(len(lines), offset+page)]...)
		const scroll = "↑↓ PgUp/PgDn scroll"
		actions := "esc back"
		if job.Status == "running" {
			actions = "s stop · " + actions
		}
		rows = append(rows, "")
		rows = append(rows, renderJobHints(width, scroll, actions, "↑↓", "PgUp/PgDn", "s", "esc")...)
	} else {
		jobs := m.jobRows()
		selected := 0
		for i, j := range jobs {
			if j.ID == m.jobs.selected {
				selected = i
			}
		}
		start, end := modelWindow(selected, len(jobs), max(1, m.height-10))
		if len(jobs) == 0 {
			rows = append(rows, text.Render("No background jobs."))
		}
		for _, j := range jobs[start:end] {
			line := jobLabel(j)
			if j.ID == m.jobs.selected {
				rows = append(rows, accent.Render("› "+ansi.Truncate(line, max(1, width-2), "…")))
			} else {
				rows = append(rows, text.Render("  "+ansi.Truncate(line, max(1, width-2), "…")))
			}
		}
		if len(jobs) > 0 {
			j := jobs[selected]
			rows = append(rows, "", dim.Render(clip(jobLocation(j))))
		}
		var actions []string
		if len(jobs) > 0 && jobs[selected].ID == m.jobs.selected && jobs[selected].Status == "running" {
			actions = append(actions, "s stop")
		}
		if slices.ContainsFunc(jobs, func(j tools.JobInfo) bool { return j.Status == "running" }) {
			actions = append(actions, "A stop all")
		}
		if len(jobs) > 0 {
			rows = append(rows, "")
			rows = append(rows, renderJobHints(width, "↑↓ move · enter output", strings.Join(actions, " · "), "↑↓", "enter", "s", "A")...)
		}
		rows = append(rows, renderJobHints(width, "esc close", "jobs stop when Arken exits", "esc")...)
	}
	return lipglossJoinVertical(rows...)
}

func renderJobHints(width int, first, second string, keys ...string) []string {
	if second == "" {
		return []string{ansi.Truncate(renderHint(first, keys...), width, "…")}
	}
	if combined := first + " · " + second; ansi.StringWidth(combined) <= width {
		return []string{renderHint(combined, keys...)}
	}
	return []string{ansi.Truncate(renderHint(first, keys...), width, "…"),
		ansi.Truncate(renderHint(second, keys...), width, "…")}
}

func jobLabel(j tools.JobInfo) string {
	return j.Status + " · " + singleLinePaste(permissionText(j.Command))
}

func jobLocation(j tools.JobInfo) string {
	return singleLinePaste(permissionText(j.Directory)) + " · session " + singleLinePaste(permissionText(j.Session))
}

func jobNoun(n int) string {
	if n == 1 {
		return "job"
	}
	return "jobs"
}

func (m *mainScreen) showJobIssues() {
	if m.svc == nil || m.notice != "" || m.retry != nil || m.selActive || !m.editorAvailable() {
		return
	}
	issues := m.svc.A.Jobs().TakeIssues()
	switch len(issues) {
	case 0:
	case 1:
		j := issues[0]
		summary := "Background job " + j.Status + " · " + singleLinePaste(permissionText(j.Command))
		summary = ansi.Truncate(summary, max(1, m.vp.Width()-8), "…")
		m.setTransient(summary+" · :jobs", ":jobs")
	default:
		m.setTransient(fmt.Sprintf("%d background jobs failed or timed out · :jobs", len(issues)), ":jobs")
	}
}
