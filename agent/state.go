package agent

import (
	"harness/session"
)

// Session settings belong to the complete active branch. ContextEntries is a
// presentation/provider projection: compaction moves its summary before kept
// messages and omits older settings, so it cannot be used to replay state.
type sessionState struct {
	model         string
	effort        string
	effortKnown   bool
	research      bool
	researchKnown bool
}

func readSessionState(tr *session.Transcript, defaultModel string) (sessionState, error) {
	state := sessionState{model: tr.Header.Model}
	if state.model == "" {
		state.model = defaultModel
	}
	path, err := tr.PathToLeaf()
	if err != nil {
		return state, err
	}
	for _, e := range path {
		state.model = modelAfterEntry(state.model, e)
		switch e.Type {
		case session.EntryModelChange:
			state.effort = ""
			state.effortKnown = false
		case session.EntryReasoningChange:
			state.effort = e.Effort
			state.effortKnown = true
		}
		state.applyMode(e)
	}
	return state, nil
}

// Both explicit mode changes and compaction snapshots carry the tool policy.
func (state *sessionState) applyMode(e session.Entry) {
	switch {
	case len(e.ToolsOff) > 0:
		state.research, state.researchKnown = true, true
	case len(e.ToolsOn) > 0:
		state.research, state.researchKnown = false, true
	}
}

func (a *Agent) modelForTranscript(tr *session.Transcript) string {
	state, _ := readSessionState(tr, a.cfg.DefaultModel)
	return state.model
}

// An explicit session choice, including provider default (empty), takes
// precedence over TOML. Model changes start with the new model's preference.
func (a *Agent) preferredEffort(state sessionState) string {
	if state.effortKnown {
		return state.effort
	}
	return a.cfg.ReasoningEffortFor(state.model)
}

func (a *Agent) RecordedResearchState(sessID string) (on, found bool) {
	tr, err := a.store.Load(sessID)
	if err != nil {
		return false, false
	}
	state, err := readSessionState(tr, a.cfg.DefaultModel)
	if err != nil {
		return false, false
	}
	return state.research, state.researchKnown
}

func (a *Agent) effectiveReasoning(model, effort string) *wireReasoning {
	if info, ok := a.CachedModelInfo(model); ok && info.HasActionableReasoning() {
		if eff, allow := info.EffectiveEffort(effort); allow {
			return reasoningWire(eff)
		}
	}
	return nil
}

// Compaction may carry a legacy model snapshot; branch-summary provenance does
// not select a model. Callers choose their own initial fallback: replay must not
// invent provenance when the header has no recorded model.
func modelAfterEntry(model string, e session.Entry) string {
	if e.Model != "" && (e.Type == session.EntryModelChange || e.Type == session.EntryCompaction) {
		return e.Model
	}
	return model
}
