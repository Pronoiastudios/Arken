package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"harness/session"
	"harness/tools"
)

var errExiting = errors.New("arken is exiting")

type queuedMsg struct {
	id             string
	ctx            context.Context
	cancel         context.CancelFunc
	sessID         string
	text           string
	images         []string
	editing        bool
	steeringTurn   string
	injecting      bool
	viewID         string
	displayedModel string // model shown when submitted or explicitly retried
	held           bool   // preflight failed; edit or drop explicitly before retrying
}

type sessionContextKey struct{}
type turnContextKey struct{}

// PermissionScope distinguishes approval of one tool from turning off all
// prompts. A bare positive reply can only authorize the pending call.
type PermissionScope uint8

const (
	AllowOnce PermissionScope = iota
	AllowToolForSession
	EnableYolo
)

type permissionWait struct {
	session, turn, tool string
	ctx                 context.Context
	model               string
	done                chan struct{}
	scope               PermissionScope // guarded by Service.mu; committed by the waiting gate
}

func turnIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(turnContextKey{}).(string)
	return id
}

func withSessionID(ctx context.Context, sessID string) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, sessID)
}

func sessionIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(sessionContextKey{}).(string)
	return id
}

type Service struct {
	A *Agent

	mu           sync.Mutex
	runningSess  string
	runningTurn  string
	runningView  string
	runningModel string // verified under the session lease before the turn starts
	turnCancel   context.CancelFunc
	turnDone     <-chan struct{}
	blocked      map[string]error
	permissions  map[chan bool]*permissionWait
	maintenance  *Maintenance
	localOps     map[string]bool
	queues       map[string][]queuedMsg
	order        []string
	events       map[string]chan Event
	stopping     bool
	settling     bool // terminal event must be published before idle work can start
	settlingSess string
	stopEvents   chan struct{}
	work         sync.WaitGroup

	costCtx      context.Context
	costCancel   context.CancelFunc
	costWorkers  map[string]*costRecovery
	costRevision map[string]uint64

	permMu       sync.Mutex
	models       map[string]string
	yolo         map[string]bool
	grants       map[string]map[string]bool
	reasoning    map[string]bool
	reasoningSet map[string]bool
}

func NewService(a *Agent) *Service {
	costCtx, costCancel := context.WithCancel(context.Background())
	s := &Service{
		A:            a,
		localOps:     map[string]bool{},
		queues:       map[string][]queuedMsg{},
		events:       map[string]chan Event{},
		blocked:      map[string]error{},
		permissions:  map[chan bool]*permissionWait{},
		stopEvents:   make(chan struct{}),
		costCtx:      costCtx,
		costCancel:   costCancel,
		costWorkers:  map[string]*costRecovery{},
		costRevision: map[string]uint64{},
		models:       map[string]string{},
		yolo:         map[string]bool{},
		grants:       map[string]map[string]bool{},
		reasoning:    map[string]bool{},
		reasoningSet: map[string]bool{},
	}
	a.reg.SetGate(s.checkGated)
	return s
}

func (s *Service) Events(sessID string) <-chan Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eventChannelLocked(sessID)
}

func (s *Service) eventChannelLocked(sessID string) chan Event {
	ch := s.events[sessID]
	if ch == nil {
		ch = make(chan Event, 1024)
		s.events[sessID] = ch
	}
	return ch
}

func (s *Service) emit(sessID string, ev Event) {
	s.mu.Lock()
	ch := s.eventChannelLocked(sessID)
	s.mu.Unlock()
	ev.SessionID = sessID
	select {
	case ch <- ev:
	case <-s.stopEvents:
		// After the TUI exits, persistence still settles normally, but there
		// is no display consumer to drain this presentation-only channel.
	}
}

// Shutdown settles the active turn after the TUI releases its terminal. It
// reserves the stop under the scheduling lock so no queued/new work can start
// between cancellation and waiting. Calling it repeatedly is safe. Queued prompts
// and snapshots remain inspectable until explicitly dropped; blocked followers
// are likewise retained rather than silently losing user input.
func (s *Service) Shutdown() error {
	s.mu.Lock()
	if !s.stopping {
		s.stopping = true
		close(s.stopEvents)
		s.costCancel()
		if s.turnCancel != nil {
			s.turnCancel()
		}
		if s.maintenance != nil {
			s.maintenance.cancel()
		}
	}
	s.mu.Unlock()
	s.work.Wait()
	s.A.discardStagedImages()
	s.A.Jobs().Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for id, err := range s.blocked {
		if s.A.store.Unsaved(id) == nil {
			errs = append(errs, fmt.Errorf("session %s: %w", id, err))
		}
	}
	errs = append(errs, s.A.store.UnsavedErrors())
	return errors.Join(errs...)
}

func (s *Service) IsBusy(sessID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runningSess == sessID
}

// NeedsEventPump includes buffered events and the interval between settlement
// and terminal publication. A fast queued turn can be idle before the UI has
// received its start, chunks and completion; those events still need a reader.
func (s *Service) NeedsEventPump(sessID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runningSess == sessID || s.settlingSess == sessID || len(s.events[sessID]) > 0
}

func (s *Service) IsAnyBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runningSess != "" || s.settling
}

func (s *Service) QueueDepth(sessID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queues[sessID])
}

func (s *Service) QueuedHead(sessID string) (string, bool) {
	text, _, ok := s.QueuedHeadImages(sessID)
	return text, ok
}

func (s *Service) QueuedHeadImages(sessID string) (string, int, bool) {
	text, images, depth := s.QueuedPreview(sessID)
	return text, images, depth > 0
}

// QueuedPreview returns the next prompt and waiting count under one lock, so
// display code cannot pair a newly promoted head with the old queue depth.
func (s *Service) QueuedPreview(sessID string) (text string, images, depth int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue := s.queues[sessID]
	if len(queue) == 0 {
		return "", 0, 0
	}
	return queue[0].text, len(queue[0].images), len(queue)
}

func (s *Service) DropHead(sessID string) {
	s.mu.Lock()
	queue := s.queues[sessID]
	if len(queue) == 0 || queue[0].injecting {
		s.mu.Unlock()
		return
	}
	dropped := s.dropQueuedLocked(sessID, 0)
	s.mu.Unlock()
	s.A.discardSnapshots(sessID, dropped.images)
	s.startWaiting(false)
}

func (s *Service) ClearQueue(sessID string) {
	s.mu.Lock()
	var dropped []queuedMsg
	for i := len(s.queues[sessID]) - 1; i >= 0; i-- {
		if !s.queues[sessID][i].injecting {
			dropped = append(dropped, s.dropQueuedLocked(sessID, i))
		}
	}
	s.mu.Unlock()
	for _, msg := range dropped {
		s.A.discardSnapshots(sessID, msg.images)
	}
	s.startWaiting(false)
}

// CancelActive reaches the scheduled turn or maintenance operation. CancelTurn
// only reaches its exact turn identity; DropHead/ClearQueue own unscheduled work.
func (s *Service) CancelActive(sessID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runningSess != sessID {
		return
	}
	if s.maintenance != nil {
		s.maintenance.cancel()
	} else if s.turnCancel != nil {
		s.turnCancel()
	}
}

func (s *Service) ActiveTurnID(sessID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runningSess == sessID {
		return s.runningTurn
	}
	return ""
}

func (s *Service) TurnActive(sessID, turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runningSess != sessID || s.runningTurn != turnID {
		return false
	}
	select {
	case <-s.turnDone:
		return false
	default:
		return true
	}
}

func (s *Service) CancelTurn(sessID, turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runningSess != sessID || s.maintenance != nil || turnID == "" || s.runningTurn != turnID || s.turnCancel == nil {
		return false
	}
	select {
	case <-s.turnDone:
		return false
	default:
	}
	s.turnCancel()
	return true
}

func (s *Service) Yolo(sessID string) bool {
	research := s.SessionResearch(sessID)
	s.permMu.Lock()
	defer s.permMu.Unlock()
	if research {
		s.yolo[sessID] = false
	}
	return s.yolo[sessID]
}

func (s *Service) SetYolo(sessID string, on bool) error {
	if _, _, err := s.syncModelTrust(sessID); err != nil {
		return err
	}
	if on && s.SessionResearch(sessID) {
		return errors.New("turn discuss mode off before enabling yolo")
	}
	s.permMu.Lock()
	s.yolo[sessID] = on
	s.permMu.Unlock()
	return nil
}

// SessionResearch returns the session's policy, not whichever session last activated the registry.
func (s *Service) SessionResearch(sessID string) bool {
	s.A.researchMu.Lock()
	on, known := s.A.researchBySess[sessID]
	s.A.researchMu.Unlock()
	if !known {
		on, _ = s.A.RecordedResearchState(sessID)
	}
	return on
}

// SyncModelTrust preserves deliberate session choices until the active model
// changes. A different model always starts with fresh grants and its own trust.
func (s *Service) SyncModelTrust(sessID string) (string, bool) {
	model, trusted, _ := s.syncModelTrust(sessID)
	return model, trusted
}

// SyncModelTrustErr is SyncModelTrust with the load error surfaced so callers
// can notice instead of rendering an empty model with a blanket refusal
// (Audit F2). The trust bookkeeping is identical; only the error is kept.
func (s *Service) SyncModelTrustErr(sessID string) (string, bool, error) {
	return s.syncModelTrust(sessID)
}

func (s *Service) syncModelTrust(sessID string) (string, bool, error) {
	// Display fallbacks are not permission authority. An unreadable active
	// branch must invalidate grants, never inherit the configured default.
	tr, err := s.A.store.Load(sessID)
	return s.applyModelTrust(sessID, tr, err)
}

func (s *Service) applyModelTrust(sessID string, tr *session.Transcript, err error) (string, bool, error) {
	var state sessionState
	if err == nil {
		state, err = readSessionState(tr, s.A.cfg.DefaultModel)
	}
	s.A.researchMu.Lock()
	research, known := s.A.researchBySess[sessID]
	s.A.researchMu.Unlock()
	if state.researchKnown || !known {
		research = state.research
	}
	s.permMu.Lock()
	defer s.permMu.Unlock()
	if err != nil {
		delete(s.models, sessID)
		delete(s.grants, sessID)
		s.yolo[sessID] = false
		return "", false, err
	}
	model := state.model
	if previous, found := s.models[sessID]; !found || previous != model {
		s.models[sessID] = model
		delete(s.grants, sessID)
		s.yolo[sessID] = false
		for _, trusted := range s.A.cfg.TrustedModels {
			if trusted == model {
				s.yolo[sessID] = true
				break
			}
		}
	}
	if research {
		s.yolo[sessID] = false
	}
	return model, s.yolo[sessID], nil
}

func (s *Service) ReasoningShown(sessID string) bool {
	s.permMu.Lock()
	defer s.permMu.Unlock()
	if !s.reasoningSet[sessID] {
		return s.A.cfg.ThinkingShown()
	}
	return s.reasoning[sessID]
}

func (s *Service) SetReasoningShown(sessID string, shown bool) {
	s.permMu.Lock()
	s.reasoning[sessID] = shown
	s.reasoningSet[sessID] = true
	s.permMu.Unlock()
}

func (s *Service) AllowSession(sessID, tool string) {
	if tool == "bash" {
		return // Bash has no standing grant independent of YOLO.
	}
	if _, _, err := s.syncModelTrust(sessID); err != nil {
		return
	}
	s.permMu.Lock()
	if s.grants[sessID] == nil {
		s.grants[sessID] = map[string]bool{}
	}
	s.grants[sessID][tool] = true
	s.permMu.Unlock()
}

func (s *Service) ClearGrants(sessID string) {
	s.permMu.Lock()
	delete(s.grants, sessID)
	s.permMu.Unlock()
}

func (s *Service) checkGated(ctx context.Context, tool string, args json.RawMessage) bool {
	if ctx.Err() != nil {
		return false
	}
	sessID := sessionIDFromContext(ctx)
	model, _, err := s.syncModelTrust(sessID)
	if err != nil {
		return false
	}
	s.permMu.Lock()
	allowed := s.yolo[sessID] || s.grants[sessID][tool]
	s.permMu.Unlock()
	if allowed {
		return ctx.Err() == nil && !s.researchBlocks(tool)
	}

	reply := make(chan bool, 1)
	done := make(chan struct{})
	s.mu.Lock()
	request := &permissionWait{session: sessID, turn: turnIDFromContext(ctx), tool: tool, ctx: ctx, model: model, done: done}
	s.permissions[reply] = request
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.expirePermissionLocked(reply); s.mu.Unlock() }()
	s.emit(sessID, Event{Kind: EventPermission, TurnID: turnIDFromContext(ctx), Done: done, Tool: tool, Text: tools.DescribeCall(tool, args), Arguments: args, Reply: reply})
	select {
	case ok := <-reply:
		if !ok || ctx.Err() != nil {
			return false
		}
		if !s.acceptPermission(request) {
			return false
		}
		if request.scope == EnableYolo {
			s.emit(sessID, Event{Kind: EventYoloEnabled, TurnID: request.turn})
		}
		return true
	case <-ctx.Done():
		return false
	}
}

// Registry rechecks paths and dispatch blocks. The gate separately rechecks
// model and turn authority after the wait, before remembering any session grant.
// Production turns retain operationMu, so settings cannot change during use.
func (s *Service) acceptPermission(request *permissionWait) bool {
	model, _, err := s.syncModelTrust(request.session)
	if err != nil || model != request.model || s.researchBlocks(request.tool) ||
		(request.tool == "bash" && s.SessionResearch(request.session)) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping || request.ctx.Err() != nil {
		return false
	}
	if request.turn != "" {
		if s.runningSess != request.session || s.runningTurn != request.turn {
			return false
		}
		select {
		case <-s.turnDone:
			return false
		default:
		}
	}
	s.permMu.Lock()
	defer s.permMu.Unlock()
	if s.models[request.session] != request.model || request.ctx.Err() != nil {
		return false
	}
	switch request.scope {
	case EnableYolo:
		s.yolo[request.session] = true
	case AllowToolForSession:
		if s.grants[request.session] == nil {
			s.grants[request.session] = map[string]bool{}
		}
		s.grants[request.session][request.tool] = true
	}
	return true
}

func (s *Service) researchBlocks(tool string) bool {
	for _, name := range tools.ResearchBlockedTools {
		if name == tool {
			return s.A.ResearchMode()
		}
	}
	return false
}

// Called under Service.mu. Storage is the authority even when a mutation
// happened outside the service worker (for example the model picker).
func (s *Service) blockedErrorLocked(sessID string) error {
	if err := s.blocked[sessID]; err != nil {
		return err
	}
	return s.A.store.Unsaved(sessID)
}

// ViewID follows local queue progress. A branch jump, external turn or
// policy change must be seen by the submitting screen before it can send.
func (s *Service) ViewID(tr *session.Transcript) string {
	path, err := tr.PathToLeaf()
	if err != nil {
		return "invalid"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(path) - 1; i >= 0; i-- {
		e := path[i]
		if e.Type != session.EntryLabel && !s.localOps[e.TurnID] && !s.localOps[e.ID] {
			return tr.BranchID + "/" + e.ID
		}
	}
	return tr.BranchID + "/"
}

func (s *Service) Send(sessID, text string, displayed ...string) error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return errExiting
	}
	if err := s.blockedErrorLocked(sessID); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("session has unsaved work; resolve storage failure before continuing: %w", err)
	}
	// Shutdown must wait for an in-flight send to return staged files
	// to the draft before sweeping them.
	s.work.Add(1)
	s.mu.Unlock()
	defer s.work.Done()
	images, err := s.A.preparePendingImages(sessID)
	if err != nil {
		return err
	}
	msg := queuedMsg{id: session.NewID(), sessID: sessID, text: text, images: images.snapshots}
	msg.setDestination(displayed)
	s.mu.Lock()
	if s.stopping {
		err = errExiting
	} else if blocked := s.blockedErrorLocked(sessID); blocked != nil {
		err = fmt.Errorf("session has unsaved work: %w", blocked)
	}
	if err != nil {
		s.mu.Unlock()
		s.A.discardSnapshots(sessID, images.snapshots)
		s.A.restoreImages(sessID, images)
		return err
	}
	defer images.accepted()
	if s.runningSess != "" || s.settling || len(s.order) > 0 {
		s.enqueueLocked(msg)
		s.mu.Unlock()
		s.startWaiting(false)
		return nil
	}
	s.activateLocked(&msg)
	s.mu.Unlock()
	s.start(msg)
	return nil
}

// Accept a permission decision under the same ownership lock as cancellation.
// An expired dialog must not grant session-wide authority to a future turn.
func (s *Service) ApprovePermission(sessID, turnID, tool string, scope PermissionScope, reply chan bool) bool {
	// Only the Bash dialog offers YOLO, in place of a remembered Bash grant.
	switch scope {
	case AllowOnce:
	case AllowToolForSession:
		if tool == "bash" {
			return false
		}
	case EnableYolo:
		if tool != "bash" {
			return false
		}
	default:
		return false
	}
	// Resolve durable model authority outside the scheduling lock. Recheck the
	// registered request, cancellation and turn ownership after the load.
	model, _, err := s.syncModelTrust(sessID)
	s.mu.Lock()
	defer s.mu.Unlock()
	request, found := s.permissions[reply]
	if !found || request.session != sessID || request.turn != turnID || request.tool != tool || request.ctx.Err() != nil {
		return false
	}
	// Approval belongs to the model that requested it, even after a long wait.
	if err != nil || model != request.model || s.researchBlocks(tool) {
		s.expirePermissionLocked(reply)
		select {
		case reply <- false:
		default:
		}
		return false
	}
	if len(reply) > 0 {
		return false
	}
	if turnID != "" {
		if s.runningSess != sessID || s.runningTurn != turnID {
			return false
		}
		select {
		case <-s.turnDone:
			return false
		default:
		}
	}
	select {
	case reply <- true:
		request.scope = scope
		s.expirePermissionLocked(reply)
		return true
	default:
		return false
	}
}

func (s *Service) expirePermissionLocked(reply chan bool) {
	if request, ok := s.permissions[reply]; ok {
		delete(s.permissions, reply)
		close(request.done)
	}
}

func (s *Service) enqueueLocked(msg queuedMsg) {
	s.queues[msg.sessID] = append(s.queues[msg.sessID], msg)
	s.order = append(s.order, msg.sessID)
}

func (s *Service) start(msg queuedMsg) {
	go func() {
		defer s.work.Done()
		defer msg.cancel()
		var terminal *Event
		submission := queuedSubmission{images: msg.images}
		submission.events = func(ev Event) {
			ev.TurnID = msg.id
			if ev.Kind == EventTurnDone {
				copy := ev
				terminal = &copy
				return
			}
			s.emit(msg.sessID, ev)
		}
		// The lease must cover both this check and the turn. Otherwise a
		// second window could switch to a trusted model between the two.
		submission.preflight = func(tr *session.Transcript, loadErr error) error {
			model, _, err := s.applyModelTrust(msg.sessID, tr, loadErr)
			if err != nil {
				return err
			}
			if err := msg.checkModel(model); err != nil {
				return err
			}
			if msg.viewID != "" && msg.viewID != s.ViewID(tr) {
				return errors.New("conversation changed in another window · review the updated branch before retrying")
			}
			s.mu.Lock()
			s.localOps[msg.id] = true
			s.runningModel = model
			s.runningView = msg.viewID
			s.mu.Unlock()
			return nil
		}
		submission.steer = func(parent, turnID string) (string, error) {
			return s.injectQueued(msg.ctx, msg.sessID, turnID, parent)
		}
		err := s.A.runTurn(msg.ctx, msg.sessID, msg.text, &submission)
		held := !submission.accepted && (msg.ctx.Err() == nil || errors.Is(err, ErrUnsaved))
		if held {
			// Keep identity, exact text, attachments and FIFO position. A held
			// head stops followers until the owner edits/retries or drops it.
			retained := msg
			retained.ctx, retained.cancel = nil, nil
			retained.held = true
			s.mu.Lock()
			s.queues[msg.sessID] = append([]queuedMsg{retained}, s.queues[msg.sessID]...)
			s.order = append([]string{msg.sessID}, s.order...)
			s.mu.Unlock()
			if err != nil && !errors.Is(err, ErrUnsaved) {
				err = fmt.Errorf("%w · prompt held in :queue · Enter twice to retry or Delete to drop", err)
			}
		} else if !submission.accepted {
			s.A.discardSnapshots(msg.sessID, msg.images)
		}
		canceled := msg.ctx.Err() != nil
		unsaved := errors.Is(err, ErrUnsaved)
		if unsaved {
			s.mu.Lock()
			s.blocked[msg.sessID] = err
			s.mu.Unlock()
		}
		next, ok := s.finish(msg.sessID)
		if err != nil {
			s.emit(msg.sessID, Event{Kind: EventError, TurnID: msg.id, Canceled: canceled, Unsaved: unsaved, Retained: held, Text: err.Error()})
		} else if terminal != nil {
			terminal.Canceled = canceled && !submission.completed
			s.emit(msg.sessID, *terminal)
		}
		s.ReconcileCosts(msg.sessID)
		if ok {
			s.start(next)
		} else {
			s.startWaiting(true)
		}
	}()
}

func (s *Service) activateLocked(msg *queuedMsg) {
	if msg.id == "" {
		msg.id = session.NewID()
	}
	ctx := context.WithValue(withSessionID(context.Background(), msg.sessID), turnContextKey{}, msg.id)
	msg.ctx, msg.cancel = context.WithCancel(ctx)
	s.runningSess, s.runningTurn = msg.sessID, msg.id
	s.turnCancel, s.turnDone = msg.cancel, msg.ctx.Done()
	s.work.Add(1)
}

func (s *Service) finish(sessID string) (queuedMsg, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runningSess != sessID {
		return queuedMsg{}, false
	}
	s.maintenance = nil
	for i := range s.queues[sessID] {
		s.queues[sessID][i].steeringTurn = ""
	}
	s.runningView = ""
	s.runningTurn, s.runningModel, s.turnCancel, s.turnDone = "", "", nil, nil
	next, ok := s.dequeueNextLocked()
	if ok {
		s.activateLocked(&next)
	} else {
		s.runningSess = ""
		s.settling = true
		s.settlingSess = sessID
	}
	return next, ok
}

func (s *Service) dequeueNextLocked() (queuedMsg, bool) {
	if s.stopping {
		return queuedMsg{}, false
	}
	for i := 0; i < len(s.order); {
		sessID := s.order[i]
		queue := s.queues[sessID]
		if s.blockedErrorLocked(sessID) != nil || (len(queue) > 0 && (queue[0].editing || queue[0].held)) {
			i++
			continue
		}
		s.order = append(s.order[:i], s.order[i+1:]...)
		if len(queue) == 0 {
			continue
		}
		next := queue[0]
		if len(queue) == 1 {
			delete(s.queues, sessID)
		} else {
			s.queues[sessID] = queue[1:]
		}
		return next, true
	}
	return queuedMsg{}, false
}
