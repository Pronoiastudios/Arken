package agent

import (
	"context"
	"errors"
	"sync"

	"harness/session"
)

// Maintenance shares the turn lane and queue, but has its own cancellation
// identity. The worker must finish exactly once, after its durable work ends.
type Maintenance struct {
	ID      string
	Context context.Context
	session string
	service *Service
	cancel  context.CancelFunc
	once    sync.Once
}

type maintenanceIDKey struct{}

func (s *Service) BeginMaintenance(sessID string) *Maintenance {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sessID == "" || s.stopping || s.settling || s.runningSess != "" || s.blockedErrorLocked(sessID) != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(withSessionID(context.Background(), sessID))
	op := &Maintenance{ID: session.NewID(), Context: ctx, session: sessID, service: s, cancel: cancel}
	op.Context = context.WithValue(ctx, maintenanceIDKey{}, op.ID)
	s.localOps[op.ID] = true
	s.runningSess, s.maintenance = sessID, op
	s.work.Add(1)
	return op
}

func (op *Maintenance) Cancel() bool {
	s := op.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maintenance != op || op.Context.Err() != nil {
		return false
	}
	op.cancel()
	return true
}

func (op *Maintenance) Finish(err error, summary string) {
	op.once.Do(func() {
		s := op.service
		defer s.work.Done()
		defer op.cancel()
		unsaved := errors.Is(err, ErrUnsaved)
		if unsaved {
			s.mu.Lock()
			s.blocked[op.session] = err
			s.mu.Unlock()
		}
		// Completion is published before promoted work starts. Use the actual
		// outcome: a cancellation requested after a successful commit does not
		// turn that commit into a rollback or a reported failure.
		next, ok := s.finish(op.session)
		ev := Event{Kind: EventMaintenanceDone, OperationID: op.ID, Summary: summary,
			IsError: err != nil, Canceled: errors.Is(err, context.Canceled), Unsaved: unsaved}
		if err != nil {
			ev.Text = err.Error()
		}
		s.emit(op.session, ev)
		s.ReconcileCosts(op.session)
		if ok {
			s.start(next)
		} else {
			s.startWaiting(true)
		}
	})
}
