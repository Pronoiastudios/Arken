package agent

import (
	"fmt"

	"harness/session"
	"harness/tools"
)

func (a *Agent) ResearchMode() bool {
	a.researchMu.Lock()
	defer a.researchMu.Unlock()
	return a.research
}

func (a *Agent) SetResearch(on bool) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	a.researchMu.Lock()
	a.setResearchLocked(on)
	a.researchMu.Unlock()
}

func (a *Agent) setResearchLocked(on bool) {
	a.research = on
	if on {
		for _, n := range tools.ResearchBlockedTools {
			a.reg.Block(n, tools.ResearchBlockedReason)
		}
	} else {
		for _, n := range tools.ResearchBlockedTools {
			a.reg.Unblock(n)
		}
	}
}

// SetSessionResearch makes a session's durable mode the active registry
// policy. The map prevents a queued or resumed session from inheriting the
// previous session's in-memory tool blocks.
func (a *Agent) SetSessionResearch(sessID string, on bool) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	a.setSessionResearch(sessID, on)
}

func (a *Agent) setSessionResearch(sessID string, on bool) {
	a.researchMu.Lock()
	if sessID != "" {
		a.researchBySess[sessID] = on
	}
	a.setResearchLocked(on)
	a.researchMu.Unlock()
}

// SetPipedMode applies a process-only restriction before reading CLI input.
// In particular, resuming a build branch cannot lift these dispatch blocks.
func (a *Agent) SetPipedMode() {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	a.piped = true
	a.researchDebt = false
	a.setSessionResearch("", true)
}

func (a *Agent) activateSessionResearch(sessID string, tr *session.Transcript) {
	if a.piped {
		return
	}
	state, err := readSessionState(tr, a.cfg.DefaultModel)
	if err == nil && state.researchKnown {
		a.setSessionResearch(sessID, state.research)
		return
	}
	// A branch with no saved preference uses the resumed-session default.
	// An agent with no session policy can still set its own initial mode.
	a.researchMu.Lock()
	_, resumed := a.researchBySess[sessID]
	a.researchMu.Unlock()
	if resumed && !a.researchDebt {
		a.setSessionResearch(sessID, true)
	}
}

func researchEntry(on bool) session.Entry {
	e := session.Entry{Type: session.EntryActiveTools}
	if on {
		e.ToolsOff = tools.ResearchBlockedTools
	} else {
		e.ToolsOn = tools.ResearchBlockedTools
	}
	return e
}

// InitFreshResearch records the starting mode, including an explicit build mode.
func (a *Agent) InitFreshResearch(sessID string, on bool) error {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return err
	}
	defer unlock()
	if sessID != "" {
		tr, err := a.store.Load(sessID)
		if err != nil {
			return err
		}
		e := researchEntry(on)
		if err := a.appendEntry(sessID, tr.TipID(), &e); err != nil {
			return err
		}
	}
	a.setSessionResearch(sessID, on)
	a.researchDebt = false
	return nil
}

// ResetPendingResearch sets the pre-session default mode for the legacy CLI,
// where the next user message lazily creates the session via EnsureSession.
// The next RunTurn starts from here and records the selected mode, so every
// fresh session follows the same start_in_discuss rule instead of inheriting
// whatever mode the previous session left behind.
func (a *Agent) ResetPendingResearch(on bool) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	a.setSessionResearch("", on)
	a.researchDebt = true
}

func (a *Agent) ToggleResearch(sessionID string) (bool, error) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	unlock, err := a.lockSession(sessionID)
	if err != nil {
		return a.ResearchMode(), err
	}
	defer unlock()
	if a.piped {
		return true, fmt.Errorf("piped runs stay in discuss mode")
	}
	if sessionID == "" {
		on := !a.ResearchMode()
		a.setSessionResearch("", on)
		a.researchDebt = true
		return on, nil
	}
	tr, err := a.store.Load(sessionID)
	if err != nil {
		return a.ResearchMode(), err
	}
	a.activateSessionResearch(sessionID, tr)
	previous := a.ResearchMode()
	on := !previous
	e := researchEntry(on)
	if err := a.appendEntry(sessionID, tr.TipID(), &e); err != nil {
		return previous, err
	}
	a.setSessionResearch(sessionID, on)
	a.researchDebt = false
	return on, nil
}

func (a *Agent) SwitchModel(sessionID, model string) (bool, error) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	unlock, err := a.lockSession(sessionID)
	if err != nil {
		return false, err
	}
	defer unlock()
	tr, err := a.store.Load(sessionID)
	if err != nil {
		return false, err
	}
	if a.modelForTranscript(tr) == model {
		return false, nil
	}
	e := session.Entry{Type: session.EntryModelChange, Model: model}
	if err := a.appendEntry(sessionID, tr.TipID(), &e); err != nil {
		return false, err
	}
	return true, nil
}

func (a *Agent) EnsureSession(sessionID, firstUserText string) (string, error) {
	if sessionID != "" {
		return sessionID, nil
	}
	meta, err := a.store.Create(a.launchDir, session.TruncateTitle(firstUserText), a.cfg.DefaultModel)
	if err != nil {
		return "", err
	}
	a.emitNotice(fmt.Sprintf("[session %s started: %q]", meta.ID[:8], meta.Title))
	return meta.ID, nil
}

func (a *Agent) SessionModel(sessID string) string {
	model, err := a.SessionModelErr(sessID)
	if err != nil {
		return a.cfg.DefaultModel
	}
	return model
}

// SessionModelErr reports the authoritative session model without hiding the
// load error (Audit F2). Callers that validate user picks must surface the
// error instead of validating against the DefaultModel fallback.
func (a *Agent) SessionModelErr(sessID string) (string, error) {
	tr, err := a.store.Load(sessID)
	if err != nil {
		return "", err
	}
	return a.modelForTranscript(tr), nil
}

func (a *Agent) SessionReasoningEffort(sessID string) string {
	tr, err := a.store.Load(sessID)
	if err != nil {
		return ""
	}
	state, err := readSessionState(tr, a.cfg.DefaultModel)
	if err != nil {
		return ""
	}
	return a.preferredEffort(state)
}

func (a *Agent) SetSessionReasoningEffort(sessID, effort string) (bool, error) {
	if effort == "default" {
		effort = ""
	}
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return false, err
	}
	defer unlock()
	tr, err := a.store.Load(sessID)
	if err != nil {
		return false, err
	}
	state, err := readSessionState(tr, a.cfg.DefaultModel)
	if err != nil {
		return false, err
	}
	if state.effortKnown && state.effort == effort {
		return false, nil
	}
	e := session.Entry{Type: session.EntryReasoningChange, Effort: effort}
	if err := a.appendEntry(sessID, tr.TipID(), &e); err != nil {
		return false, err
	}
	return true, nil
}

// EnsureSessionCWD performs the documented one-time migration for sessions
// created before cwd was stored in the header.
func (a *Agent) EnsureSessionCWD(sessID string) (string, error) {
	tr, err := a.store.Load(sessID)
	if err != nil {
		return "", err
	}
	if tr.Header.CWD != "" {
		return tr.Header.CWD, nil
	}
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return "", err
	}
	defer unlock()
	tr, err = a.store.Load(sessID)
	if err != nil {
		return "", err
	}
	if tr.Header.CWD != "" {
		return tr.Header.CWD, nil
	}
	if err := a.store.SetCWD(sessID, a.launchDir); err != nil {
		return "", err
	}
	return a.launchDir, nil
}

func (a *Agent) RenameSession(sessID, title string) error {
	unlock, err := a.lockSession(sessID)
	if err != nil {
		return err
	}
	defer unlock()
	return a.store.Rename(sessID, title)
}
