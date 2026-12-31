package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"harness/session"
)

type costRecovery struct {
	again bool // guarded by Service.mu
}

func (s *Service) CostRecoveryStatus(sessID string) (active bool, revision uint64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.costWorkers[sessID] != nil, s.costRevision[sessID], s.blockedErrorLocked(sessID)
}

// ReconcileCosts uses a service-owned context, independent of turn cancellation.
// It also runs when a session is opened, so quitting never loses pending work.
func (s *Service) ReconcileCosts(sessID string) {
	if sessID == "" || s.A.sys.baseURL == "" || (s.A.sys.currentAPIKey() == "" && s.A.cfg.CredentialSocket == "") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping || s.blockedErrorLocked(sessID) != nil {
		return
	}
	if worker := s.costWorkers[sessID]; worker != nil {
		worker.again = true
		return
	}
	worker := &costRecovery{}
	s.costWorkers[sessID] = worker
	s.work.Add(1)
	go func() {
		defer s.work.Done()
		for {
			s.recoverCosts(sessID)
			s.mu.Lock()
			if worker.again && !s.stopping && s.blockedErrorLocked(sessID) == nil {
				worker.again = false
				s.mu.Unlock()
				continue
			}
			delete(s.costWorkers, sessID)
			s.mu.Unlock()
			return
		}
	}()
}

func (s *Service) recoverCosts(sessID string) {
	// Generation records can appear after the stream disconnects. Retry a
	// bounded batch; unresolved records stay visibly incomplete and retry on
	// the next turn or resume. Shutdown interrupts both lookups and waits.
	delays := []time.Duration{0, time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}
	stopped := make(map[string]bool)
	var providerWait time.Duration
	for _, delay := range delays {
		if err := waitProviderRetry(s.costCtx, max(delay, providerWait)); err != nil {
			return
		}
		providerWait = 0
		s.mu.Lock()
		blocked := s.blockedErrorLocked(sessID) != nil
		s.mu.Unlock()
		if blocked {
			return
		}
		tr, err := s.A.store.Load(sessID)
		if err != nil {
			return
		}
		pending := session.TranscriptCost(tr).Missing
		retry := false
		for _, missing := range pending {
			if missing.GenerationID == "" || missing.EntryID == "" || stopped[missing.GenerationID] {
				continue
			}
			cost, later, err := s.A.sys.generationCost(s.costCtx, missing.GenerationID)
			if err != nil {
				if !later {
					stopped[missing.GenerationID] = true
				}
				retry = retry || later
				var temporary *transientProviderError
				if errors.As(err, &temporary) {
					providerWait = max(providerWait, temporary.retryAfter)
				}
				if providerWait > 0 {
					break
				}
				continue
			}
			if s.costCtx.Err() != nil {
				return
			}
			s.mu.Lock()
			blocked := s.blockedErrorLocked(sessID) != nil
			s.mu.Unlock()
			if blocked {
				return
			}
			raw, _ := json.Marshal(map[string]any{
				"provider": "openrouter", "generation_id": missing.GenerationID,
				"usage": map[string]any{"cost": cost},
			})
			// Accounting does not advance the leaf, enter model context, or
			// repeat token usage. TargetID makes duplicate recovery idempotent.
			err = s.A.store.Append(sessID, session.Entry{
				Type: session.EntryProviderUsage, ID: session.NewID(),
				TargetID: missing.EntryID, RawResponse: raw,
			})
			if err != nil {
				if !errors.Is(err, ErrUnsaved) {
					// No record was written. It remains eligible for reconciliation.
					return
				}
				s.mu.Lock()
				s.blocked[sessID] = fmt.Errorf("could not save recovered cost: %w", err)
				if s.runningSess == sessID && s.turnCancel != nil {
					s.turnCancel()
				}
				if s.maintenance != nil && s.maintenance.session == sessID {
					s.maintenance.cancel()
				}
				s.mu.Unlock()
				return
			}
			s.mu.Lock()
			s.costRevision[sessID]++
			s.mu.Unlock()
		}
		if !retry {
			return
		}
	}
}

func (s *streamer) generationCost(ctx context.Context, id string) (cost float64, retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u := strings.TrimRight(s.baseURL, "/") + "/generation?id=" + url.QueryEscape(id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, false, err
	}
	s.authorize(req)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		err := fmt.Errorf("generation accounting returned HTTP %d", resp.StatusCode)
		return 0, true, &transientProviderError{err: err, retryAfter: providerRetryAfter(resp.Header, false, time.Now())}
	}
	if resp.StatusCode != http.StatusOK {
		var result struct {
			Error *providerError `json:"error"`
		}
		prefix := fmt.Sprintf("generation accounting returned HTTP %d", resp.StatusCode)
		if decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&result); decodeErr == nil && result.Error != nil {
			err = result.Error.asError(prefix+": ", resp.StatusCode, resp.Header)
		} else {
			err = (providerError{}).asError(prefix, resp.StatusCode, resp.Header)
		}
		var temporary *transientProviderError
		return 0, errors.As(err, &temporary), err
	}
	var result struct {
		Data *struct {
			ID        string   `json:"id"`
			TotalCost *float64 `json:"total_cost"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&result); err != nil {
		return 0, true, err
	}
	if result.Data == nil || result.Data.ID != id || result.Data.TotalCost == nil {
		return 0, true, fmt.Errorf("generation accounting not available")
	}
	cost = *result.Data.TotalCost
	if cost < 0 || math.IsNaN(cost) || math.IsInf(cost, 0) {
		return 0, false, fmt.Errorf("invalid generation cost")
	}
	return cost, false, nil
}
