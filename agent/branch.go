package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"harness/session"
)

const branchSummaryPromptText = "Summarize ONLY the work on the branch being left. This handoff will be placed on the destination branch: describe what was tried, learned, rejected and left unfinished without treating it as decisions made on the destination. Environment details belong only when they explain a task decision."

// BranchTo implements the blueprint §15.8.2 navigation. It hops the leaf to
// targetID and, when summarize is true, appends a branch_summary child of the
// new leaf describing the branch that was just left.
func (a *Agent) BranchTo(ctx context.Context, sessID, targetID string, summarize bool) (string, error) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return "", err
	}
	defer unlock()
	if err := a.store.Unsaved(sessID); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	tr, err := a.store.Load(sessID)
	if err != nil {
		return "", err
	}
	oldLeaf := tr.TipID()
	if oldLeaf == "" && len(tr.Entries) == 0 {
		return "", fmt.Errorf("session has no leaf yet")
	}
	newLeaf := targetID
	byID := map[string]session.Entry{}
	for _, e := range tr.Entries {
		byID[e.ID] = e
	}
	target, ok := byID[targetID]
	if !ok {
		return "", fmt.Errorf("no entry %s", targetID)
	}
	// A saved conversation leaf remains a no-op. A cancellation with no saved
	// reply is itself the selectable boundary, including when it is the leaf.
	if !isCanceledTurnOutcome(target) && (oldLeaf == targetID || CurrentBranchTarget(tr) == targetID) {
		return "", nil
	}
	// Blueprint §15.8.2 deliberately forks before a selected conversation
	// message, regardless of whether that message came from the user or model.
	if isCanceledTurnOutcome(target) || (target.Type == session.EntryMessage && target.Message != nil &&
		(target.Message.Role == "user" || target.Message.Role == "assistant")) {
		newLeaf = target.ParentID
	}
	if oldLeaf == newLeaf {
		return "", nil
	}

	var summary string
	var branchRaw []byte
	var promptHash string
	summaryModel := a.modelForTranscript(tr)
	if summarize && oldLeaf != newLeaf {
		left, err := a.divergentEntries(tr, newLeaf, oldLeaf)
		if err != nil {
			return "", fmt.Errorf("could not identify the branch being left: %w", err)
		}
		if len(left) > 0 {
			destination := *tr
			destination.LeafID = newLeaf
			destination.HasLeaf = true
			kept, contextErr := session.ContextEntries(&destination)
			if contextErr != nil {
				return "", contextErr
			}
			// The source model summarizes, but its brief must also leave room
			// for work on the destination branch and model.
			if _, err := a.sessionPrompt(destination.Header); err != nil {
				return "", err
			}
			room := a.summaryRoom(ctx, a.modelForTranscript(&destination), destination.Header, kept)
			summary, branchRaw, promptHash, err = a.summarizeHistory(ctx, sessID, oldLeaf, summaryModel, branchSummaryPromptText, left, room)
			if err == nil && summary == "" {
				err = errors.New("summarizer returned an empty brief")
			}
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				return "", errors.Join(fmt.Errorf("branch summary failed: %w", err), a.recordProviderUsage(sessID, oldLeaf, branchRaw, promptHash))
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return "", errors.Join(err, a.recordProviderUsage(sessID, oldLeaf, branchRaw, promptHash))
	}
	// The summary and new leaf become visible together. Never move the leaf
	// first and then report a summary-write failure on an already changed branch.
	if summary != "" {
		e := session.Entry{
			Type:              session.EntryBranchSummary,
			Summary:           summary,
			FromID:            newLeaf,
			RawResponse:       branchRaw,
			Model:             summaryModel,
			SummaryPromptHash: promptHash,
		}
		if err := a.appendEntry(sessID, newLeaf, &e); err != nil {
			return "", err
		}
	} else if err := a.store.SetLeaf(sessID, newLeaf); err != nil {
		return "", err
	}
	a.reg.ExpireWebRefs(sessID)
	on, found := a.RecordedResearchState(sessID)
	if !found {
		on = true
	}
	a.setSessionResearch(sessID, on)
	return summary, nil
}

// divergentEntries returns the entries between the common ancestor of
// newLeaf and oldLeaf and oldLeaf — the branch that is being left.
func (a *Agent) divergentEntries(tr *session.Transcript, newLeaf, oldLeaf string) ([]session.Entry, error) {
	anc := ""
	var err error
	if newLeaf != "" {
		anc, err = tr.CommonAncestor(newLeaf, oldLeaf)
		if err != nil {
			return nil, err
		}
	}
	oldPath, err := tr.PathTo(oldLeaf)
	if err != nil {
		return nil, err
	}
	var out []session.Entry
	pastAnc := anc == ""
	for _, e := range oldPath {
		if e.ID == anc {
			pastAnc = true
			continue
		}
		if pastAnc {
			out = append(out, e)
		}
	}
	// Summarize original divergent work once. A compaction summary may cover
	// shared ancestors outside this span; its original entries are already here.
	var kept []session.Entry
	for _, e := range out {
		switch e.Type {
		case session.EntryMessage, session.EntryCustomMessage, session.EntryBranchSummary:
			kept = append(kept, e)
		}
	}
	return kept, nil
}

// LabelEntry attaches a human label to an entry as metadata. An empty entry ID
// names the root before the first turn. Labels are never rendered into model
// context; navigation surfaces use them as human branch identity.
func (a *Agent) LabelEntry(sessID, entryID, label string) error {
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return err
	}
	defer unlock()
	tr, err := a.store.Load(sessID)
	if err != nil {
		return err
	}
	return a.labelEntryLoaded(sessID, tr, entryID, label)
}

// CurrentBranchTarget skips trailing metadata. Keep navigation available
// for recovering from a corrupt cut and for explicitly canceled steps.
func CurrentBranchTarget(tr *session.Transcript) string {
	path, err := tr.PathToLeaf()
	if err != nil {
		return ""
	}
	for i := len(path) - 1; i >= 0; i-- {
		e := path[i]
		switch e.Type {
		case session.EntryLabel, session.EntryModelChange, session.EntryReasoningChange, session.EntryActiveTools:
			continue
		case session.EntryCompaction:
			if _, err := session.Splice(path); err != nil {
				return ""
			}
		case session.EntryCustomMessage:
			if e.CustomType != "turn_outcome" || isCanceledTurnOutcome(e) {
				return ""
			}
		case session.EntryMessage:
			if e.Message != nil && (e.Message.Role == "user" || e.Message.Role == "assistant") {
				return e.ID
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

// LabelTurn resolves the final message of the captured turn, even if a
// queued successor has since acquired and released the lease.
func (a *Agent) LabelTurn(sessID, turnID, label string) error {
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return err
	}
	defer unlock()
	tr, err := a.store.Load(sessID)
	if err != nil {
		return err
	}
	for i := len(tr.Entries) - 1; i >= 0; i-- {
		e := tr.Entries[i]
		if e.TurnID == turnID && e.Message != nil && (e.Message.Role == "user" || e.Message.Role == "assistant") {
			return a.labelEntryLoaded(sessID, tr, e.ID, label)
		}
	}
	return errors.New("turn was not saved; label not applied")
}

// LabelCurrent labels the most recent navigable turn on the active path. If
// the session has no turn yet, it labels the root so a new branch can still be
// named before its first prompt.
func (a *Agent) LabelCurrent(sessID, label string) error {
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return err
	}
	defer unlock()
	tr, err := a.store.Load(sessID)
	if err != nil {
		return err
	}
	path, err := tr.PathToLeaf()
	if err != nil {
		return err
	}
	target := ""
	for i := len(path) - 1; i >= 0; i-- {
		e := path[i]
		if e.Message != nil && (e.Message.Role == "user" || e.Message.Role == "assistant") {
			target = e.ID
			break
		}
	}
	return a.labelEntryLoaded(sessID, tr, target, label)
}

func (a *Agent) labelEntryLoaded(sessID string, tr *session.Transcript, entryID, label string) error {
	if entryID != "" {
		found := false
		for _, e := range tr.Entries {
			if e.ID == entryID {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("no entry %s", entryID)
		}
	}
	e := session.Entry{Type: session.EntryLabel, Label: label, TargetID: entryID}
	return a.appendEntry(sessID, tr.TipID(), &e)
}

// EntryLabelAt returns the most recent label attached to the given entry.
func (a *Agent) EntryLabelAt(tr *session.Transcript, entryID string) string {
	var label string
	for _, e := range tr.Entries {
		if e.Type == session.EntryLabel && e.TargetID == entryID {
			label = e.Label
		}
	}
	return label
}

// BranchTargets lists navigable messages and canceled replies in append order.
// Reading the complete tree rather than only the active path keeps parked
// branches reachable after the leaf moves elsewhere. Assistant steps that
// only ran tools (empty text with tool calls) stay navigable — they mark
// before-tool branch points — while whitespace-only text with no tools is
// dropped unless they are the interrupted reply, which gets a visible fallback.
func (a *Agent) Load(sessID string) (*session.Transcript, error) {
	return a.store.Load(sessID)
}

func (a *Agent) BranchTargets(tr *session.Transcript) []session.Entry {
	canceled := BranchCancellations(tr)
	var out []session.Entry
	for i := range tr.Entries {
		e := tr.Entries[i]
		if canceled[e.ID] {
			out = append(out, e)
			continue
		}
		if e.Message == nil || (e.Message.Role != "user" && e.Message.Role != "assistant") {
			continue
		}
		if strings.TrimSpace(e.Message.Text) != "" || len(e.Message.Images) > 0 {
			out = append(out, e)
			continue
		}
		if e.Message.Role == "assistant" && len(e.Message.ToolCalls) > 0 {
			out = append(out, e)
		}
	}
	return out
}

func isCanceledTurnOutcome(e session.Entry) bool {
	return e.Type == session.EntryCustomMessage && e.CustomType == "turn_outcome" &&
		strings.HasPrefix(e.Content, "[turn interrupted by user — ")
}

// BranchCancellations identifies the interrupted assistant step, not every
// message in its turn. With no saved reply, the outcome supplies a selectable
// boundary after completed work. Older sessions use their parent links and
// explicit partial/canceled records; provider failures alone are not user cancels.
func BranchCancellations(tr *session.Transcript) map[string]bool {
	byID := make(map[string]session.Entry, len(tr.Entries))
	for _, e := range tr.Entries {
		byID[e.ID] = e
	}
	canceled := map[string]bool{}
	for _, outcome := range tr.Entries {
		if !isCanceledTurnOutcome(outcome) {
			continue
		}
		target := outcome.ID
		seen := map[string]bool{}
		legacyToolCancel := false
		for id := outcome.ParentID; id != "" && !seen[id]; {
			seen[id] = true
			e, ok := byID[id]
			if !ok {
				break
			}
			if e.Message != nil && e.Message.Role == "assistant" {
				var raw struct {
					Partial bool `json:"partial"`
				}
				_ = json.Unmarshal(e.RawResponse, &raw)
				if e.ID == outcome.TargetID || (outcome.TargetID == "" && (raw.Partial || legacyToolCancel)) {
					target = e.ID
				}
				break
			}
			if e.Message != nil {
				if e.Message.Role != "toolResult" {
					break
				}
				if len(outcome.RawResponse) == 0 && e.Message.IsError &&
					(e.Message.Text == canceledResultText || strings.HasPrefix(e.Message.Text, "error: canceled") ||
						strings.HasPrefix(e.Message.Text, "error: context canceled")) {
					legacyToolCancel = true
				}
			}
			id = e.ParentID
		}
		canceled[target] = true
	}
	return canceled
}
