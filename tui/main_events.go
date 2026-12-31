package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"harness/agent"
	"harness/session"

	tea "charm.land/bubbletea/v2"
)

type eventMsg struct{ ev agent.Event }

type eventBatchMsg []agent.Event

type animationTickMsg struct{ started time.Time }

// Only an outstanding command owns the receive. Retiring a screen must
// stop even a command that Bubble Tea has scheduled but hasn't started.
type eventReader struct {
	stop chan struct{}
	once sync.Once
}

type readerBatch struct {
	reader *eventReader
	events eventBatchMsg
}

func (m *mainScreen) stopReader() {
	if r := m.reader; r != nil {
		close(r.stop)
		// Join an active receive or preempt a command still waiting to run.
		r.once.Do(func() {})
		m.reader = nil
	}
}

func (m *mainScreen) pump() tea.Cmd {
	if m.reader != nil {
		return nil
	}
	r := &eventReader{stop: make(chan struct{})}
	m.reader = r
	ch := m.svc.Events(m.sessID)
	return func() tea.Msg {
		var events eventBatchMsg
		r.once.Do(func() {
			select {
			case <-r.stop:
				return
			case ev := <-ch:
				events = append(events, ev)
			}
			for len(events) < 128 {
				select {
				case ev := <-ch:
					events = append(events, ev)
				default:
					return
				}
			}
		})
		if len(events) == 0 {
			return nil
		}
		return readerBatch{r, events}
	}
}

func (m mainScreen) handleEvent(ev agent.Event) (mainScreen, tea.Cmd) {
	if ev.SessionID != "" && ev.SessionID != m.sessID {
		return m, nil
	}
	if ev.OperationID != "" && (m.maintenance == nil || m.maintenance.ID != ev.OperationID) {
		return m, nil
	}
	if m.finishedTurns == nil {
		m.finishedTurns = map[string]bool{}
	}
	if ev.TurnID != "" && (m.finishedTurns[ev.TurnID] ||
		(ev.Kind != agent.EventTurnStarted && ev.Kind != agent.EventHistoryChanged && m.turnID != "" && ev.TurnID != m.turnID)) {
		return m, nil
	}
	var notification tea.Cmd
	switch ev.Kind {
	case agent.EventMaintenanceDone:
		kind := m.maintenanceKind
		m.maintenance, m.maintenanceKind, m.maintenanceStart = nil, "", time.Time{}
		m.refreshQueue()
		// Failed/canceled summaries can still have returned billable usage.
		// Refresh accounting without resetting a newly promoted live turn.
		if tr, loadErr := m.store.Load(m.sessID); loadErr == nil {
			m.refreshCost(tr)
			m.costRefreshNeeded = m.costMissing > 0
		}
		var err error
		if ev.IsError {
			err = errors.New(ev.Text)
		}
		if ev.Canceled && !ev.Unsaved {
			err = context.Canceled
		}
		if kind == "branch" {
			// A later turn may already be on screen if it was submitted just
			// as maintenance released the service lane. Never reset that turn.
			if !m.streaming {
				m, _ = m.handleBranchDone(branchDoneMsg{sessID: m.sessID, summary: ev.Summary, err: err})
			} else {
				m.bp = nil
			}
		} else if !m.streaming {
			switch {
			case ev.Unsaved:
				m.setNotice(ev.Text)
			case ev.Canceled:
				m.setTransient("(compaction canceled)")
			case ev.IsError:
				m.setNotice(ev.Text)
			default:
				m.load()
				m.refreshEffortPicker()
				m.refreshReasoningEffort()
				m.setTransient("(compacted)")
			}
		}
	case agent.EventTurnStarted:
		m.retry = nil
		m.yolo = m.svc.Yolo(m.sessID)
		m.clearTurnCost()
		m.turnID, m.localUserID = ev.TurnID, ev.MessageID
		m.localUser = ev.Text
		m.localUserImages = ev.ImageCount
		m.live = nil
		m.perTurn = ""
		m.clearNotice()
		m.streaming = true
		m.turnStart = time.Now()
		m.follow = m.mayFollow()
		m.stream = newStreamMD(m.md)
		m.refreshQueue()
	case agent.EventResponseCost:
		if m.streaming && ev.TurnID == m.turnID && ev.Cost != nil {
			m.recordTurnCost(*ev.Cost)
		}
		return m, nil
	case agent.EventChunk:
		m.appendEventPart(ev, kindAsst)
		if m.follow || (m.vp.AtBottom() && m.mayFollow()) {
			m.follow = true
		}
	case agent.EventReasoning:
		m.appendEventPart(ev, kindReason)
		m.follow = m.follow || (m.vp.AtBottom() && m.mayFollow())
	case agent.EventToolCall:
		call := session.ToolCall{Name: ev.Tool, Arguments: ev.Arguments}
		m.live = append(m.live, item{
			id: toolBlockID(ev.MessageID, ev.CallID), messageID: ev.MessageID, pending: true,
			kind:    kindTool,
			text:    ev.Tool,
			summary: callArgs(call),
			detail:  callDetail(call),
			callID:  ev.CallID,
			open:    m.defaultBlockOpen(kindTool),
		})
		m.follow = m.follow || (m.vp.AtBottom() && m.mayFollow())
	case agent.EventToolResult:
		for i := len(m.live) - 1; i >= 0; i-- {
			if m.live[i].id == toolBlockID(ev.MessageID, ev.CallID) {
				m.live[i].result = ev.Text
				if ev.Text == "" {
					m.live[i].result = ev.Summary
				}
				m.live[i].err = ev.IsError
				m.live[i].pending = false
				break
			}
		}
		m.follow = m.follow || (m.vp.AtBottom() && m.mayFollow())
	case agent.EventProviderStatus:
		m.providerProgress(ev)
	case agent.EventLoopSuspected:
		if ev.TurnID != "" && m.loopAlertTurn != ev.TurnID {
			m.loopAlertTurn = ev.TurnID
			m.setTurnNotice(ev.Text)
			notification = m.turnNotification(ev)
		}
	case agent.EventNotice:
		if ev.IsError {
			m.setNotice(ev.Text)
		} else {
			m.setTurnNotice(ev.Text)
		}
	case agent.EventYoloEnabled:
		m.yolo = m.svc.Yolo(m.sessID)
		if m.yolo && (m.notice == "" || m.noticeTransient) {
			m.setTransient("(yolo on · ctrl+y to turn off)", "ctrl+y")
		}
	case agent.EventPermission:
		valid := true
		select {
		case <-ev.Done:
			valid = false
		default:
		}
		if ev.TurnID != "" && !m.svc.TurnActive(m.sessID, ev.TurnID) {
			valid = false
		}
		if valid {
			m.perm = &permDialog{tool: ev.Tool, text: ev.Text, args: ev.Arguments, reply: ev.Reply, cursor: 0, turnID: ev.TurnID, done: ev.Done}
		}
	case agent.EventHistoryChanged:
		m.load()
		m.refreshQueue()
		if ev.Text != "" && !m.streaming {
			m.setNotice(ev.Text)
		}
	case agent.EventError:
		m.clearProviderProgress()
		if !ev.Retained {
			m.finishTurnCost(ev.TurnID, ev.Unsaved)
		}
		notification = m.turnNotification(ev)
		notice := ev.Text
		if ev.Unsaved {
			if ev.Retained {
				// No durable turn start. Keep its only copy in the held queue.
				m.localUser, m.localUserID, m.turnID = "", "", ""
				m.localUserImages = 0
				m.turnStart = time.Time{}
				m.refreshQueue()
			}
			m.streaming = false
			m.perm = nil
		} else {
			m.finalize()
		}
		// A preflight refusal keeps the queue item's identity. Its
		// eventual retry still needs start, approval and terminal events.
		if ev.Retained {
			model, yolo, err := m.svc.SyncModelTrustErr(m.sessID)
			m.yolo = yolo
			if err == nil {
				m.model = model
				m.refreshReasoningEffort()
			}
		} else if ev.TurnID != "" {
			m.finishedTurns[ev.TurnID] = true
		}
		// Rule: whatever is appended to the transcript as a golden outcome
		// needs no grey hint. The durable amber turn_outcome is the sole
		// failure signal for its turn; the ephemeral notice stays only when
		// no outcome was persisted (unsaved, unattributed, or missing).
		if !ev.Unsaved && ev.TurnID != "" && hasTurnOutcome(m.store, m.sessID, ev.TurnID) {
			break
		}
		m.setNotice(notice)
	case agent.EventTurnDone:
		m.retry = nil
		if ev.Canceled && m.noticeProvider {
			m.clearNotice()
		}
		m.finishTurnCost(ev.TurnID, ev.Unsaved)
		notification = m.turnNotification(ev)
		m.perTurn = perTurnTokens(ev.Usage)
		m.finalize()
		if ev.TurnID != "" {
			m.finishedTurns[ev.TurnID] = true
		}
	}
	m.renders()
	return m, notification
}

// Decide once after applying the entire update, including any queued
// promotions. A settled turn may still have events waiting for this screen.
// Background jobs can animate without needing a conversation reader.
func (m *mainScreen) watchActivity() tea.Cmd {
	var read tea.Cmd
	if m.reader == nil && (m.streaming || m.queue > 0 || m.maintenance != nil || m.svc.NeedsEventPump(m.sessID)) {
		read = m.pump()
	}
	return tea.Batch(read, m.startAnimation())
}

func animationTick(tick animationTickMsg) tea.Cmd {
	return tea.Tick(140*time.Millisecond, func(time.Time) tea.Msg { return tick })
}

func (m mainScreen) animationActive() bool {
	if m.bp != nil && m.bp.busy {
		return true
	}
	return m.streaming || m.maintenance != nil || m.svc.IsBusy(m.sessID) || m.svc.A.Jobs().Active() > 0
}

func (m *mainScreen) startAnimation() tea.Cmd {
	if !m.animation.started.IsZero() || !m.animationActive() {
		return nil
	}
	m.animation = animationTickMsg{started: time.Now()}
	return animationTick(m.animation)
}

func (m *mainScreen) finalize() {
	if m.noticeTurn {
		m.clearNotice()
	}
	m.perm = nil
	m.streaming = false
	m.turnID = ""
	m.turnStart = time.Time{}
	m.localUser = ""
	m.localUserImages = 0
	m.localUserID = ""
	m.live = nil
	m.stream = newStreamMD(m.md)
	m.load()
	m.refreshQueue()
	if !m.mayFollow() {
		m.follow = false
		return
	}
	if m.cfg.PreserveCompletionScroll() {
		return
	}
	m.follow = true
	m.vp.GotoBottom()
}

func (m *mainScreen) appendEventPart(ev agent.Event, kind itemKind) {
	if ev.MessageID == "" {
		if kind == kindAsst {
			m.appendLive(kindAsst, ev.Text)
		} else {
			m.appendLive(kindReason, ev.Text)
		}
		return
	}
	id := partID(ev.MessageID, ev.Part)
	if n := len(m.live); n > 0 && m.live[n-1].id == id {
		m.live[n-1].appendText(ev.Text)
		return
	}
	open := m.defaultBlockOpen(kind)
	if choice, ok := m.folds[id]; ok {
		open = choice
	}
	m.live = append(m.live, item{id: id, messageID: ev.MessageID, kind: kind, text: ev.Text, open: open})
}

// A tool call or result is a hard document edge: text and reasoning that
// arrive after it belong to a new block, never to the block before it.
// Starting a fresh block also drops the streaming Markdown cache, so a
// construct left open by the previous block cannot swallow the new one.
func (m *mainScreen) liveBlockEnded() {
	m.stream = newStreamMD(m.md)
}

func (m *mainScreen) appendLive(kind itemKind, delta string) {
	if n := len(m.live); n > 0 {
		if m.live[n-1].kind == kind {
			m.live[n-1].appendText(delta)
			return
		}
		m.liveBlockEnded()
	}
	m.live = append(m.live, item{kind: kind, text: delta, open: m.defaultBlockOpen(kind)})
}

func (it *item) appendText(delta string) {
	if it.liveText == nil {
		it.liveText = &strings.Builder{}
		it.liveText.WriteString(it.text)
	}
	it.liveText.WriteString(delta)
	it.text = it.liveText.String()
}

func (m *mainScreen) openLiveReasoning() {
	if n := len(m.live); n > 0 && m.live[n-1].kind == kindReason {
		m.live[n-1].open = true
	}
}
