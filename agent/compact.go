package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"harness/session"
	"harness/tools"
)

const summaryPromptText = "Summarize the older conversation so work can continue alongside the recent messages kept verbatim. Build one consolidated handoff using the system sections. Source blocks labeled EARLIER CONVERSATION SUMMARY are prior checkpoints: preserve still-true facts and apply the system rules for corrections and changed decisions. Preserve unresolved work and conversation-specific preferences. For '[attached image: name]' inputs describe relevant visible contents; never invent content for unavailable images. Environment details belong only when they explain a task decision."

// Use chronological active-path entries, never the compaction-spliced view.
// Earlier input usage stops describing the current context after a compaction
// or model switch; it remains valid spend accounting, not a size measurement.
func lastMeasuredTokens(entries []session.Entry) (int64, bool) {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Type == session.EntryCompaction || e.Type == session.EntryModelChange {
			return 0, false
		}
		if e.Type != session.EntryMessage || e.Message == nil || e.Message.Role != "assistant" || len(e.RawResponse) == 0 {
			continue
		}
		var probe struct {
			Usage *struct {
				Input int64 `json:"input"`
			} `json:"usage"`
		}
		if json.Unmarshal(e.RawResponse, &probe) == nil && probe.Usage != nil && probe.Usage.Input > 0 {
			// OpenRouter prompt_tokens already includes cache reads and writes.
			return probe.Usage.Input, true
		}
	}
	return 0, false
}

func measuredContextTokens(tr *session.Transcript) (int64, bool) {
	path, err := tr.PathToLeaf()
	if err != nil {
		return 0, false
	}
	return lastMeasuredTokens(path)
}

func splitForCompaction(entries []session.Entry, keepTokens int64, policy imagePolicy) (old, kept []session.Entry) {
	if len(entries) <= minKeptEntries {
		return nil, nil
	}
	var acc int64
	i := len(entries) - 1
	for ; i >= 0; i-- {
		if keepTokens > 0 {
			acc += estimateTokens(entries[i:i+1], policy)
		}
		if acc >= keepTokens && len(entries)-1-i >= minKeptEntries-1 {
			break
		}
	}
	cut := i
	// A compacted context must start at a new user turn. Cutting immediately
	// before a tool result or an assistant continuation creates an invalid chat
	// sequence that providers may reject (or, worse, interpret incorrectly).
	for cut > 0 && !validCompactionCut(entries, cut) {
		cut--
	}
	if cut <= 0 {
		return nil, nil
	}
	return entries[:cut], entries[cut:]
}

// validCompactionCut preserves a complete user/tool turn on both sides.
// Recovery has additional size/room constraints, but shares this safety rule.
func validCompactionCut(entries []session.Entry, cut int) bool {
	return cut > 0 && cut < len(entries) && startsConversationTurn(entries[cut]) &&
		len(collectOrphanedCalls(entries[:cut])) == 0
}

func startsConversationTurn(e session.Entry) bool {
	// Steering and recovery messages belong to the original execution turn.
	if e.Type != session.EntryCompaction && e.TurnID != "" && e.TurnID != e.ID {
		return false
	}
	switch e.Type {
	case session.EntryMessage:
		return e.Message != nil && e.Message.Role == "user"
	case session.EntryCustomMessage, session.EntryBranchSummary, session.EntryCompaction:
		// These entry types are rendered to the provider as user messages.
		return true
	default:
		return false
	}
}

type compactionMode int

const (
	compactAutomatic compactionMode = iota
	compactManual
	compactRecovery
)

func (a *Agent) compactHistory(ctx context.Context, sessID string, tr *session.Transcript, mode compactionMode) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, err := a.sessionPrompt(tr.Header); err != nil {
		return false, err
	}
	ents, err := session.ContextEntries(tr)
	if err != nil {
		return false, err
	}
	state, err := readSessionState(tr, a.cfg.DefaultModel)
	if err != nil {
		return false, err
	}
	model := state.model
	var old, kept []session.Entry
	var room int64
	if mode != compactRecovery {
		policy := a.imagePolicy(model)
		old, kept = splitForCompaction(ents, keepTokensForThreshold(a.compactThreshold(ctx, model)), policy)
		// An explicit request can compact a conversation that fits entirely
		// inside the normal tail target. Keep the six-entry minimum and
		// whole turns, and don't just re-summarize an earlier checkpoint.
		if mode == compactManual && !slices.ContainsFunc(old, isUserTurn) {
			old, kept = splitForCompaction(ents, 0, policy)
			if !slices.ContainsFunc(old, isUserTurn) {
				old, kept = nil, nil
			}
		}
		retained := kept
		if len(retained) == 0 {
			retained = ents
		}
		room = a.summaryRoom(ctx, model, tr.Header, retained)
	}
	// A small destination window or an explicit provider rejection can
	// require fewer than six entries, but never split the current turn.
	if mode == compactRecovery || room < 128 {
		old, kept = a.splitForRecovery(ctx, model, tr.Header, ents)
		if len(kept) == 0 && mode != compactAutomatic {
			return false, errors.New("no older complete turns can be summarized while fitting the current turn and a summary in this context window. Use :model to select a larger context window, or branch before this turn and narrow its input. Original history remains saved.")
		}
		if len(kept) != 0 {
			room = a.summaryRoom(ctx, model, tr.Header, kept)
		}
	}
	if len(old) == 0 || len(kept) == 0 {
		if mode == compactManual {
			return false, fmt.Errorf("not enough history to compact while keeping %d recent entries and complete user/tool turns", minKeptEntries)
		}
		return false, nil
	}

	tip := tr.TipID()
	summary, raw, promptHash, err := a.summarizeHistory(ctx, sessID, tip, model, summaryPromptText, old, room)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if recordErr := a.recordProviderUsage(sessID, tip, raw, promptHash); recordErr != nil {
			return false, errors.Join(err, recordErr)
		}
		return false, err
	}

	measured, _ := measuredContextTokens(tr)
	entry := session.Entry{
		Type:              session.EntryCompaction,
		TurnID:            turnIDFromContext(ctx),
		Summary:           summary,
		FirstKeptEntryID:  kept[0].ID,
		TokensBefore:      measured,
		Model:             model,
		SummaryPromptHash: promptHash,
		RawResponse:       raw,
	}
	// An explicit local compaction can have prompts waiting behind it.
	// Keep its identity separate from turn ownership for accounting.
	if mode == compactManual {
		entry.ID, _ = ctx.Value(maintenanceIDKey{}).(string)
	}
	if state.researchKnown {
		if state.research {
			entry.ToolsOff = tools.ResearchBlockedTools
		} else {
			entry.ToolsOn = tools.ResearchBlockedTools
		}
	}
	if err := a.appendEntry(sessID, tip, &entry); err != nil {
		// A failed flush may already have written this raw response. Do not
		// append it again and risk double accounting; stop on uncertain storage.
		return false, err
	}
	return true, nil
}

func isUserTurn(e session.Entry) bool {
	return e.Message != nil && e.Message.Role == "user" && startsConversationTurn(e)
}

func (a *Agent) splitForRecovery(ctx context.Context, model string, header session.SessionHeader, ents []session.Entry) (old, kept []session.Entry) {
	// Compute suffix sizes once. Reopening every image for each possible
	// cut would make recovery quadratic in the number of image turns.
	policy := a.imagePolicy(model)
	lastUser := -1
	suffix := make([]int64, len(ents)+1)
	for i := len(ents) - 1; i >= 0; i-- {
		if lastUser < 0 && isUserTurn(ents[i]) {
			lastUser = i
		}
		suffix[i] = suffix[i+1] + estimateUnits(ents[i:i+1], policy)
	}
	// Cut at least half the estimated history if the current turn permits.
	target := min(keepTokensForThreshold(a.compactThreshold(ctx, model)), (suffix[0]/4+8)/2)
	for cut := 1; cut <= lastUser; cut++ {
		if cut != lastUser && suffix[cut]/4+8 > target {
			continue
		}
		if !validCompactionCut(ents, cut) {
			continue
		}
		if a.summaryRoom(ctx, model, header, ents[cut:]) < 128 {
			continue
		}
		return ents[:cut], ents[cut:]
	}
	return nil, nil
}

// Provider input measures the request before its assistant output. Account for
// that output and all subsequent tools/new input before the next request. A
// compaction or model switch invalidates this baseline, as before.
func (a *Agent) pendingContextTokens(tr *session.Transcript, policy imagePolicy) (int64, bool) {
	if _, ok := measuredContextTokens(tr); !ok {
		return 0, false
	}
	entries, err := session.ContextEntries(tr)
	if err != nil {
		return 0, false
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if measured, ok := lastMeasuredTokens(entries[i : i+1]); ok {
			// Provider input already includes the system message. Adjust only
			// its size difference, keeping the actual usage record intact.
			previous := entries[i].SystemPromptBytes
			if previous == 0 && tr.Header.Instructions != nil {
				previous = tr.Header.Instructions.LegacyPromptBytes
				if previous < 0 {
					return 0, false
				}
			}
			if previous > 0 {
				prompt, err := a.sessionPrompt(tr.Header)
				if err != nil {
					return 0, false
				}
				measured = max(0, measured+int64(len(prompt)-previous)/4)
			}
			return measured + estimateTokens(entries[i:], policy), true
		}
	}
	return 0, false
}

func (a *Agent) maybeAutoCompact(ctx context.Context, sessID string, tr *session.Transcript) (*session.Transcript, error) {
	did, err := a.compactHistory(ctx, sessID, tr, compactAutomatic)
	if err != nil {
		if errors.Is(err, ErrUnsaved) || ctx.Err() != nil {
			return tr, err
		}
		a.emitWarning(fmt.Sprintf("[compaction skipped: %v — will retry next turn]", err))
		return tr, nil
	}
	if !did {
		return tr, nil
	}
	a.emitNotice("[compacted]")
	a.emit(Event{Kind: EventHistoryChanged})
	return a.store.Load(sessID)
}

func (a *Agent) CompactNow(ctx context.Context, sessID string) (bool, error) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	if err := a.store.Unsaved(sessID); err != nil {
		return false, err
	}
	ctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.activeCancel = cancel
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.activeCancel = nil
		a.mu.Unlock()
	}()
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return false, err
	}
	defer unlock()
	tr, err := a.store.Load(sessID)
	if err != nil {
		return false, err
	}
	return a.compactHistory(ctx, sessID, tr, compactManual)
}
