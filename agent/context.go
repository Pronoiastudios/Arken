package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"harness/session"
)

func collectOrphanedCalls(entries []session.Entry) []string {
	var pending []string
	seen := map[string]int{}
	for _, e := range entries {
		if e.Type != session.EntryMessage || e.Message == nil {
			continue
		}
		switch e.Message.Role {
		case "assistant":
			for _, tc := range e.Message.ToolCalls {
				if _, exists := seen[tc.ID]; tc.ID != "" && !exists {
					seen[tc.ID] = len(pending)
					pending = append(pending, tc.ID)
				}
			}
		case "toolResult":
			if index, ok := seen[e.Message.ToolCallID]; ok {
				pending[index] = ""
			}
			delete(seen, e.Message.ToolCallID)
		}
	}
	var orphans []string
	for _, id := range pending {
		if id != "" {
			orphans = append(orphans, id)
		}
	}
	return orphans
}

func renderContext(entries []session.Entry, targetModel ...string) ([]chatMessage, error) {
	model := ""
	if len(targetModel) > 0 {
		model = targetModel[0]
	}
	return renderModelContext(entries, model, allImages)
}

// Custom messages enter ordinary requests under the user role. Keep display
// advice out of those requests, their token estimates and summary inputs.
func customMessageText(e session.Entry) string {
	if e.ModelContent != "" {
		return e.ModelContent
	}
	if e.CustomType == "turn_outcome" {
		// Older outcomes store the event on one line and advice below it.
		event, _, _ := strings.Cut(e.Content, "\n")
		return event
	}
	return e.Content
}

func renderModelContext(entries []session.Entry, model string, policy imagePolicy) ([]chatMessage, error) {
	msgs := make([]chatMessage, 0, len(entries)+1)
	for _, e := range entries {
		switch e.Type {
		case session.EntryMessage:
			m := e.Message
			if m == nil {
				continue
			}
			switch m.Role {
			case "user":
				cm := chatMessage{Role: "user", Content: m.Text}
				if len(m.Images) > 0 {
					cm.Content = strings.TrimLeftFunc(cm.Content, unicode.IsSpace)
					addContextImages(&cm, m.Images, policy.omissionReason(m.Role))
				}
				msgs = append(msgs, cm)
			case "assistant":
				reasoning, details := reasoningContextFromRaw(e.RawResponse)
				var state struct {
					Partial bool `json:"partial"`
				}
				_ = json.Unmarshal(e.RawResponse, &state)
				if state.Partial {
					reasoning, details = "", nil
				}
				content := m.Text
				if model != "" && e.Model != "" && e.Model != model {
					if readable := readableReasoning(reasoning, details); readable != "" {
						content = fmt.Sprintf("[Prior assistant reasoning from %s; tentative historical context]\n%s\n\n%s", e.Model, readable, content)
					}
					reasoning, details = "", nil
				} else {
					// OpenRouter replays either `reasoning` or `reasoning_details`;
					// sending both when they carry the same text is redundant
					// outgoing data. Keep the complete structured blocks and drop
					// the scalar only when exact comparison shows it adds
					// nothing beyond the readable details. Storage keeps both.
					reasoning = dedupeReasoningText(reasoning, details)
				}
				cm := chatMessage{
					Role: "assistant", Content: content,
					Reasoning: reasoning, ReasoningDetails: details,
				}
				for _, tc := range m.ToolCalls {
					cm.ToolCalls = append(cm.ToolCalls, wireToolCall{
						ID:   tc.ID,
						Type: "function",
						Function: wireFunction{
							Name:      tc.Name,
							Arguments: tc.ArgumentString(),
						},
					})
				}
				if cm.Content == "" && len(cm.ToolCalls) == 0 && cm.Reasoning == "" && len(cm.ReasoningDetails) == 0 {
					continue
				}
				msgs = append(msgs, cm)
			case "toolResult":
				msgs = append(msgs, chatMessage{
					Role:       "tool",
					Content:    m.Text,
					ToolCallID: m.ToolCallID,
					Images:     m.Images,
				})
			}
		case session.EntryCustomMessage:
			msgs = append(msgs, chatMessage{Role: "user", Content: customMessageText(e)})
		case session.EntryBranchSummary:
			msgs = append(msgs, chatMessage{Role: "user", Content: "[Summary of work from a branch left behind; historical context]\n" + e.Summary})
		case session.EntryCompaction:
			msgs = append(msgs, chatMessage{Role: "user", Content: "[Summary of earlier conversation; historical context]\n" + e.Summary})
		default:
		}
	}
	paired, err := pairToolResults(msgs)
	if err != nil {
		return nil, err
	}
	return expandToolImages(paired, policy), nil
}

// Reserve result positions beside each assistant call. Recovery records are
// appended on disk, sometimes after a branch summary or an interruption note;
// the provider still requires them before the following conversation message.
// Normal, complete exchanges retain exactly the same request prefix.
func pairToolResults(msgs []chatMessage) ([]chatMessage, error) {
	out := make([]chatMessage, 0, len(msgs))
	pending := map[string]int{}
	for _, m := range msgs {
		if m.Role == "tool" {
			index, ok := pending[m.ToolCallID]
			if !ok {
				return nil, fmt.Errorf("tool result %q has no pending call in active context", m.ToolCallID)
			}
			out[index] = m
			delete(pending, m.ToolCallID)
			continue
		}
		out = append(out, m)
		for _, call := range m.ToolCalls {
			if _, exists := pending[call.ID]; exists || call.ID == "" {
				return nil, fmt.Errorf("missing or duplicate pending tool call ID %q", call.ID)
			}
			pending[call.ID] = len(out)
			out = append(out, chatMessage{Role: "tool", Content: orphanResultText, ToolCallID: call.ID})
		}
	}
	return out, nil
}

const (
	discussNotice   = "[Arken: Discuss mode enabled.]"
	fullToolsNotice = "[Arken: Full tools enabled.]"
)

// Resolve each message's settings on the chronological branch before a cut
// hides earlier changes or moves a newer compaction snapshot ahead of it.
// PathToLeaf returns entry copies, so these changes never reach the log.
func requestEntries(tr *session.Transcript, piped, initialDiscuss bool) ([]session.Entry, error) {
	path, err := tr.PathToLeaf()
	if err != nil {
		return nil, err
	}
	state := sessionState{model: tr.Header.Model, research: initialDiscuss}
	modes := make(map[string]bool)
	for i := range path {
		e := &path[i]
		state.model = modelAfterEntry(state.model, *e)
		state.applyMode(*e)
		if e.Type != session.EntryMessage || e.Message == nil {
			continue
		}
		switch e.Message.Role {
		case "assistant":
			// Resolve missing legacy provenance only when the source model is known.
			if e.Model == "" {
				e.Model = state.model
			}
		case "user":
			if !piped {
				modes[e.ID] = state.research || e.Message.Piped
			}
		}
	}
	active, err := session.Splice(path)
	if err != nil || piped {
		return active, err
	}

	// Announce the first retained mode and only effective changes. A toggle
	// without a submission must never rewrite an earlier request.
	out := make([]session.Entry, 0, len(active)+1)
	last := ""
	for _, e := range active {
		if discuss, ok := modes[e.ID]; ok {
			notice := fullToolsNotice
			if discuss {
				notice = discussNotice
			}
			if notice != last {
				out = append(out, session.Entry{Type: session.EntryCustomMessage, Content: notice})
				last = notice
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (a *Agent) buildRequest(sessID string) (chatRequest, error) {
	tr, err := a.store.Load(sessID)
	if err != nil {
		return chatRequest{}, err
	}
	return a.requestFromTranscript(sessID, tr)
}

func (a *Agent) requestFromTranscript(sessID string, tr *session.Transcript) (chatRequest, error) {
	state, err := readSessionState(tr, a.cfg.DefaultModel)
	if err != nil {
		return chatRequest{}, err
	}
	// Older interactive sessions start restricted. Direct callers without
	// any saved preference can instead supply an initial in-memory mode.
	initialDiscuss := true
	if !state.researchKnown {
		initialDiscuss = a.ResearchMode()
	}
	ents, err := requestEntries(tr, a.piped, initialDiscuss)
	if err != nil {
		return chatRequest{}, err
	}
	history, err := renderModelContext(ents, state.model, a.imagePolicy(state.model))
	if err != nil {
		return chatRequest{}, err
	}
	full, reqTools, err := a.requestPrefix(tr.Header, state.model)
	if err != nil {
		return chatRequest{}, err
	}
	full = append(full, history...)
	model := state.model
	req := chatRequest{
		Model:       model,
		Messages:    full,
		Temperature: a.cfg.TemperatureFor(model),
		SessionID:   sessID,
		Tools:       reqTools,
		baseline:    previousRequest(tr),
	}
	req.Reasoning = a.effectiveReasoning(model, a.preferredEffort(state))
	return req, nil
}

// Reuse the exact stable prefix when budgeting summaries, without loading or
// rendering the entire conversation (especially native images) a second time.
func (a *Agent) requestPrefix(header session.SessionHeader, targetModel ...string) ([]chatMessage, []wireTool, error) {
	prompt, err := a.sessionPrompt(header)
	if err != nil {
		return nil, nil, err
	}
	full := make([]chatMessage, 0, 2)
	full = append(full, chatMessage{Role: "system", Content: prompt})
	// Keep session orientation outside compacted history. Summary requests
	// use a separate prompt; this prefix budgets their destination context.
	cwd := header.CWD
	if cwd == "" {
		cwd = a.launchDir
	}
	var orientation []string
	if cwd != "" {
		orientation = append(orientation, "Working directory: "+cwd)
	}
	// Use only the persisted creation time, never the current clock or local
	// timezone: resuming a session must reproduce the same prefix. Legacy
	// headers without a valid timestamp get no invented start date.
	if started, err := time.Parse(time.RFC3339Nano, header.Timestamp); err == nil && !started.IsZero() {
		orientation = append(orientation, "Session started: "+started.UTC().Format("2006-01-02 15:04:05 UTC (Monday)"))
	}
	if len(orientation) > 0 {
		full = append(full, chatMessage{Role: "user", Content: "[" + strings.Join(orientation, " · ") + "]"})
	}

	model := a.cfg.DefaultModel
	if len(targetModel) > 0 {
		model = targetModel[0]
	}
	definitions := a.reg.InteractiveDefinitions
	if a.piped {
		definitions = a.reg.Available
	}
	defs := definitions()
	reqTools := make([]wireTool, 0, len(defs))
	for _, d := range defs {
		if d.Name == "vision" && !a.supportsVision(model) {
			continue
		}
		reqTools = append(reqTools, wireTool{
			Type: "function",
			Function: wireToolSpec{
				Name:        d.Name,
				Description: d.Description,
				Parameters:  d.Parameters,
			},
		})
	}
	if len(reqTools) == 0 {
		reqTools = nil
	}
	return full, reqTools, nil
}

func reasoningWire(effort string) *wireReasoning {
	if effort == "off" || effort == "on" {
		enabled := effort == "on"
		return &wireReasoning{Enabled: &enabled}
	}
	return &wireReasoning{Effort: effort}
}

// OpenRouter's tool content is a string. Send native images in a companion
// user-role message after the entire tool-result group, preserving call pairing
// and the exact tool text. These are tool observations, not user instructions.
func expandToolImages(msgs []chatMessage, policy imagePolicy) []chatMessage {
	var out, pending []chatMessage
	flush := func() { out = append(out, pending...); pending = nil }
	for _, m := range msgs {
		if m.Role != "tool" {
			flush()
		}
		if m.Role == "tool" && len(m.Images) > 0 {
			companion := chatMessage{Role: "user", Content: toolImageCaption(m.ToolCallID)}
			addContextImages(&companion, m.Images, policy.omissionReason(m.Role))
			pending = append(pending, companion)
			m.Images = nil
		}
		out = append(out, m)
	}
	flush()
	return out
}

func toolImageCaption(callID string) string {
	return fmt.Sprintf("[Image from tool call %s]", callID)
}

func addContextImages(msg *chatMessage, paths []string, reason string) {
	for _, path := range paths {
		label, data := contextImage(path, reason)
		if msg.Content != "" {
			msg.Content += "\n"
		}
		msg.Content += label
		if data != "" {
			msg.Images = append(msg.Images, data)
			msg.imageTokens += estimateImageTokens(path)
		}
	}
}

// Omitted snapshots get captions without reading the image.
func contextImage(path, reason string) (label, data string) {
	name := originalImageName(path)
	if reason != "" {
		return fmt.Sprintf("[image omitted %s: %s]", reason, name), ""
	}
	data, err := imageDataURL(path)
	if err != nil {
		return fmt.Sprintf("[image attachment unavailable: %s]", name), ""
	}
	return fmt.Sprintf("[attached image: %s]", name), data
}
