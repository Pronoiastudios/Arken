package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"harness/session"
)

// QueuedMessage is an owned display snapshot. ID, rather than list position or
// text, identifies edits and cancellations while the queue continues to run.
type QueuedMessage struct {
	ID             string
	Text           string
	ImageCount     int
	Steering       bool
	SubmittedModel string
	SubmittedView  string
	Held           bool
}

func (msg queuedMsg) snapshot() QueuedMessage {
	return QueuedMessage{
		ID: msg.id, Text: msg.text, ImageCount: len(msg.images),
		Steering: msg.steeringTurn != "", SubmittedModel: msg.displayedModel, SubmittedView: msg.viewID, Held: msg.held,
	}
}

// The interactive screen supplies its model and conversation revision
// together. Headless callers can omit either check.
func (msg *queuedMsg) setDestination(displayed []string) {
	if len(displayed) > 0 {
		msg.displayedModel = displayed[0]
	}
	if len(displayed) > 1 {
		msg.viewID = displayed[1]
	}
}

func (msg queuedMsg) checkModel(model string) error {
	if msg.displayedModel != "" && msg.displayedModel != model {
		return fmt.Errorf("model changed from %s to %s", msg.displayedModel, model)
	}
	return nil
}

var errQueueChanged = errors.New("message is no longer queued")

func (s *Service) QueuedMessages(sessID string) []QueuedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]QueuedMessage, 0, len(s.queues[sessID]))
	for _, msg := range s.queues[sessID] {
		items = append(items, msg.snapshot())
	}
	return items
}

func (s *Service) BeginQueuedEdit(sessID, id string) (QueuedMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return QueuedMessage{}, errExiting
	}
	for i := range s.queues[sessID] {
		msg := &s.queues[sessID][i]
		if msg.id == id {
			if msg.injecting {
				return QueuedMessage{}, errors.New("message is being saved after tools")
			}
			if msg.editing {
				return QueuedMessage{}, errors.New("message is already being edited")
			}
			msg.editing = true
			return msg.snapshot(), nil
		}
	}
	return QueuedMessage{}, errQueueChanged
}

// FinishQueuedEdit preserves the attachments and queue position. Saving
// explicitly retries a refused prompt under the displayed model. A nil edit
// abandons changes and leaves any preflight hold in place.
func (s *Service) FinishQueuedEdit(sessID, id string, text *string, displayed ...string) error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return errExiting
	}
	for i := range s.queues[sessID] {
		msg := &s.queues[sessID][i]
		if msg.id != id {
			continue
		}
		if !msg.editing {
			s.mu.Unlock()
			return errors.New("message is not being edited")
		}
		if text != nil {
			if strings.TrimSpace(*text) == "" && len(msg.images) == 0 {
				s.mu.Unlock()
				return errors.New("message is empty")
			}
			msg.text = *text
			msg.held = false
			msg.setDestination(displayed)
		}
		msg.editing = false
		s.mu.Unlock()
		s.startWaiting(false)
		return nil
	}
	s.mu.Unlock()
	return errQueueChanged
}

func (s *Service) DropQueued(sessID, id string) error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return errExiting
	}
	for i, msg := range s.queues[sessID] {
		if msg.id != id {
			continue
		}
		if msg.injecting {
			s.mu.Unlock()
			return errors.New("message is being saved after tools")
		}
		dropped := s.dropQueuedLocked(sessID, i)
		s.mu.Unlock()
		s.A.discardSnapshots(sessID, dropped.images)
		s.startWaiting(false)
		return nil
	}
	s.mu.Unlock()
	return errQueueChanged
}

func (s *Service) dropQueuedLocked(sessID string, index int) queuedMsg {
	queue := s.queues[sessID]
	dropped := queue[index]
	s.queues[sessID] = append(queue[:index], queue[index+1:]...)
	// The global order has one occurrence per queued message. Remove this
	// message's occurrence, keeping its neighbors' ordering across sessions.
	ordinal := 0
	for i, id := range s.order {
		if id == sessID {
			if ordinal == index {
				s.order = append(s.order[:i], s.order[i+1:]...)
				break
			}
			ordinal++
		}
	}
	return dropped
}

func (s *Service) startWaiting(settled bool) {
	s.mu.Lock()
	if settled {
		s.settling = false
		s.settlingSess = ""
	}
	var next queuedMsg
	var ok bool
	if s.runningSess == "" && !s.settling {
		next, ok = s.dequeueNextLocked()
		if ok {
			s.activateLocked(&next)
		}
	}
	s.mu.Unlock()
	if ok {
		s.start(next)
	}
}

// ToggleQueuedSteering arms the head for this active turn only. FIFO and editing
// holds still apply; an unused mark expires when this turn settles.
func (s *Service) ToggleQueuedSteering(sessID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return errExiting
	}
	q := s.queues[sessID]
	if len(q) == 0 || q[0].id != id {
		return errors.New("only the next queued message can steer")
	}
	msg := &q[0]
	if msg.injecting {
		return errors.New("message is being saved after tools")
	}
	if msg.steeringTurn != "" {
		msg.steeringTurn = ""
		return nil
	}
	if s.runningSess != sessID || s.runningTurn == "" || s.maintenance != nil || s.blockedErrorLocked(sessID) != nil {
		return errors.New("steering needs an active conversation turn")
	}
	select {
	case <-s.turnDone:
		return errors.New("turn is already ending")
	default:
	}
	if msg.held || (msg.displayedModel != "" && s.runningModel == "") {
		return errors.New("steering needs a verified active model")
	}
	if msg.viewID != "" && msg.viewID != s.runningView {
		return errors.New("conversation changed · review the queue before steering")
	}
	if err := msg.checkModel(s.runningModel); err != nil {
		return fmt.Errorf("%w · edit the queued message to retry", err)
	}
	msg.steeringTurn = s.runningTurn
	return nil
}

// Reserve under the scheduler lock, save without it, then transfer ownership.
// An uncertain save retains the queue item and snapshots; ErrUnsaved blocks replay.
func (s *Service) injectQueued(ctx context.Context, sessID, turnID, parent string) (string, error) {
	s.mu.Lock()
	q := s.queues[sessID]
	if s.stopping || s.blockedErrorLocked(sessID) != nil || ctx.Err() != nil || s.runningSess != sessID || s.runningTurn != turnID || len(q) == 0 || q[0].editing || q[0].steeringTurn != turnID {
		s.mu.Unlock()
		return parent, nil
	}
	// An edit can change the submitted model after steering was armed.
	// Leave mismatches in order for normal preflight when the turn ends.
	if q[0].held || (q[0].viewID != "" && q[0].viewID != s.runningView) || q[0].checkModel(s.runningModel) != nil {
		q[0].steeringTurn = ""
		s.mu.Unlock()
		return parent, nil
	}
	q[0].injecting = true
	msg := q[0]
	s.mu.Unlock()
	e := session.Entry{ID: msg.id, TurnID: turnID, Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: msg.text, Images: msg.images}}
	err := s.A.appendEntry(sessID, parent, &e)
	s.mu.Lock()
	if err == nil {
		s.dropQueuedLocked(sessID, 0)
	} else {
		s.queues[sessID][0].injecting = false
		s.queues[sessID][0].held = true
		if errors.Is(err, ErrUnsaved) {
			s.blocked[sessID] = err
		} else {
			err = fmt.Errorf("%w · steering prompt held in :queue · edit or drop it", err)
		}
	}
	s.mu.Unlock()
	if err != nil {
		return parent, err
	}
	s.A.emit(Event{Kind: EventHistoryChanged})
	return e.ID, nil
}
