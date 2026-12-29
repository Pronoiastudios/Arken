package agent

import (
	"encoding/json"
	"fmt"
	"time"

	"harness/session"
)

type EventKind int

const (
	EventChunk EventKind = iota
	EventReasoning
	EventToolCall
	EventToolResult
	EventTurnDone
	EventNotice
	EventError
	EventPermission
	EventTurnStarted
	EventHistoryChanged
	EventMaintenanceDone
	// Recovery progress. An empty event clears only provider progress.
	EventProviderStatus
	// Advisory only; the active turn continues until completion or user cancel.
	EventLoopSuspected
	// Published after a Bash approval has enabled session-wide YOLO.
	EventYoloEnabled
	// A provider response has been saved, before tool execution or retry.
	EventResponseCost
)

type Event struct {
	SessionID   string
	TurnID      string
	OperationID string
	Canceled    bool
	MessageID   string
	ImageCount  int
	Part        int
	Done        <-chan struct{}
	Unsaved     bool
	Retained    bool // prompt still queued after a preflight failure
	Kind        EventKind
	Text        string
	Tool        string
	CallID      string
	Arguments   json.RawMessage
	Summary     string
	IsError     bool
	Usage       TurnUsage
	Cost        *session.ResponseCost
	Retry       *RetryStatus
	Reply       chan bool
}

func (a *Agent) SetEventHandler(fn func(Event)) {
	a.events = fn
}

func (a *Agent) emit(ev Event) {
	if a.events != nil {
		a.events(ev)
	}
}

func (a *Agent) emitResponseCost(e session.Entry) {
	if len(e.RawResponse) != 0 && a.events != nil {
		cost := e.ResponseCost()
		a.emit(Event{Kind: EventResponseCost, Cost: &cost})
	}
}

func (a *Agent) emitText(delta string) {
	if a.events != nil {
		a.emit(Event{Kind: EventChunk, Text: delta})
		return
	}
	_, _ = a.out.Write([]byte(delta))
}

func (a *Agent) emitReasoning(delta string) {
	if a.events != nil {
		a.emit(Event{Kind: EventReasoning, Text: delta})
	}
}

func (a *Agent) emitNotice(line string) {
	a.emitNoticeLevel(line, false)
}

func (a *Agent) emitWarning(line string) {
	a.emitNoticeLevel(line, true)
}

func (a *Agent) emitRetry(r RetryStatus) {
	if a.events != nil {
		a.emit(Event{Kind: EventProviderStatus, Retry: &r})
		return
	}
	// Piped output gets one line per transition, never animation frames.
	switch r.Phase {
	case RetryWaiting:
		fmt.Fprintf(a.out, "[%s · retry %d/%d in %s]\n", r.Cause, r.Attempt, r.Limit, r.Countdown(time.Now()))
	case RetryAttempting:
		fmt.Fprintf(a.out, "[%s · %d/%d]\n", r.Action(), r.Attempt, r.Limit)
	case RetryRecovered:
		fmt.Fprintf(a.out, "[%s]\n", r.Confirmation())
	}
}

func (a *Agent) emitProviderStatus(line string) {
	if a.events != nil {
		a.emit(Event{Kind: EventProviderStatus, Text: line})
	} else if line != "" {
		_, _ = fmt.Fprintln(a.out, line)
	}
}

func (a *Agent) emitNoticeLevel(line string, warning bool) {
	if a.events != nil {
		a.emit(Event{Kind: EventNotice, Text: line, IsError: warning})
		return
	}
	_, _ = fmt.Fprintln(a.out, line)
}

func (a *Agent) endTurn(notice string, usage TurnUsage) {
	if a.events != nil {
		a.emit(Event{Kind: EventTurnDone, Text: notice, Usage: usage})
		return
	}
	_, _ = fmt.Fprintln(a.out, notice)
}
