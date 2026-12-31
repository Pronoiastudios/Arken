package tui

import (
	"fmt"
	"strings"
	"time"

	"harness/session"

	tea "charm.land/bubbletea/v2"
)

func commandParts(value string) (verb, argument string) {
	value = strings.TrimSpace(value)
	if split := strings.IndexAny(value, " \t\r\n"); split >= 0 {
		return value[:split], strings.TrimSpace(value[split:])
	}
	return value, ""
}

func (m mainScreen) runVerb(value string) (mainScreen, tea.Cmd) {
	verb, argument := commandParts(value)

	switch verb {
	case ":jobs":
		m.resetEditor()
		if argument == "" {
			return runJobs(m)
		}
		if argument == "all" {
			next, cmd := runJobs(m)
			next.jobs.confirmStopAll(next.jobRows())
			return next, cmd
		}
		parts := strings.Fields(argument)
		if len(parts) == 2 && parts[0] == "stop" {
			if err := m.svc.A.Jobs().Stop(parts[1]); err != nil {
				m.setNotice(err.Error())
			} else {
				m.setTransient("(stopping " + parts[1] + ")")
			}
			return m, nil
		}
		m.setNotice("usage: :jobs [stop <id>|all]")
		return m, nil
	case ":title":
		if argument == "" {
			break
		}
		if m.streaming || m.svc.IsAnyBusy() {
			m.setTransient(busyNotice)
			return m, nil
		}
		m.resetEditor()
		if err := m.svc.A.RenameSession(m.sessID, argument); err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		m.title = session.TruncateTitle(argument)
		return m, nil
	case ":label":
		if argument == "" {
			break
		}
		m.resetEditor()
		return m.saveLabel(argument)
	case ":export":
		if argument == "" {
			break
		}
		m.resetEditor()
		return m.saveExport(argument)
	case ":search":
		if argument == "" {
			break
		}
		m.resetEditor()
		return m.openSearch(argument)
	case ":open":
		if argument == "" {
			break
		}
		if m.streaming || m.svc.IsAnyBusy() {
			m.setTransient(busyNotice)
			return m, nil
		}
		m.resetEditor()
		if _, err := m.store.Load(argument); err != nil {
			m.setNotice("no session " + argument)
			return m, nil
		}
		return m, func() tea.Msg {
			return navMsg{to: screenMain, sess: argument}
		}
	case ":effort":
		if argument == "" {
			break
		}
		m.resetEditor()
		return m.setEffort(argument)
	case ":copy":
		if argument == "" {
			break
		}
		m.resetEditor()
		if argument != "turn" {
			m.setNotice("usage: :copy [turn]")
			return m, nil
		}
		return m.copyTranscript(true)
	case ":img":
		if argument == "" {
			break
		}
		m.resetEditor()
		if err := m.svc.A.AttachImage(m.sessID, argument); err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		m.pending = pendingFrom(m.svc.A, m.sessID, false)
		m.setTransient("(attached " + argument + ")")
		return m, nil
	case ":imgs":
		m.resetEditor()
		switch argument {
		case "", "list":
			return runImages(m)
		case "clear":
			m.svc.A.ClearImages(m.sessID)
			m.pending = nil
			m.setTransient("(pending images cleared)")
			return m, nil
		default:
			m.setNotice("usage: :imgs [clear]")
			return m, nil
		}
	}

	if argument != "" {
		m.resetEditor()
		m.setNotice("unknown command · type : to browse", ":")
		return m, nil
	}
	for _, c := range cmdTable {
		if c.accepts(verb) {
			m.resetEditor()
			return c.run(m)
		}
	}
	m.resetEditor()
	m.setNotice("unknown command · type : to browse", ":")
	return m, nil
}

func (m mainScreen) send(val string) (mainScreen, tea.Cmd) {
	// A settled worker may still have its terminal event in transit.
	// Keep that turn's identity until the reader delivers it.
	queued := m.streaming || m.reader != nil || m.svc.IsAnyBusy() || m.svc.NeedsEventPump(m.sessID)
	// An image-only opener has no title. Naming must never wait on the
	// session lock held by an active turn: queue acceptance keeps the UI live.
	if m.title == "" && !queued && strings.TrimSpace(val) != "" {
		title := session.TruncateTitle(val)
		if err := m.svc.A.RenameSession(m.sessID, title); err != nil {
			m.setNotice(err.Error())
			return m, nil
		}
		m.title = title
	}
	imageCount := len(m.svc.A.PendingImages(m.sessID))
	m.clearNotice()
	if err := m.svc.Send(m.sessID, val, m.model, m.viewID); err != nil {
		m.pending = pendingFrom(m.svc.A, m.sessID, false)
		m.setNotice(err.Error())
		return m, nil
	}
	m.resetEditor()
	m.pending = nil
	m.history = append(m.history, val)
	m.refreshQueue()
	// A held queue can have no running turn. Only show a local
	// streaming prompt for an actual immediate activation.
	active := m.svc.ActiveTurnID(m.sessID)
	if queued || m.queue > 0 || active == "" {
		if m.queue > 0 {
			m.setTransient(fmt.Sprintf("Message queued · %d waiting", m.queue))
		}
		return m, nil
	}
	m.localUser = val
	m.localUserImages = imageCount
	m.turnID = active
	m.localUserID = m.turnID
	m.live = nil
	m.perTurn = ""
	m.streaming = true
	m.turnStart = time.Now()
	return m, nil
}
