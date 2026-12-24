package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"harness/session"
)

type itemKind int

const (
	kindUser itemKind = iota
	kindAsst
	kindReason
	kindTool
	kindCompact
	kindOutcome
	kindChange
)

type item struct {
	id         string
	messageID  string
	pending    bool
	kind       itemKind
	text       string
	liveText   *strings.Builder // owned by the UI; text is its immutable snapshot
	imageCount int
	summary    string
	detail     string // full display arguments; never used for provider replay
	result     string
	callID     string
	open       bool
	err        bool
}

func buildItems(tr *session.Transcript) []item {
	// Viewport uses the compaction-spliced ContextEntries: after compaction old
	// reasoning rows vanish here while still driving footer + wire via the full
	// PathToLeaf branch (agent/state.go). The footer pin is the signal.
	ents, err := session.ContextEntries(tr)
	if err != nil {
		return []item{{kind: kindAsst, text: err.Error()}}
	}
	var out []item
	for _, e := range ents {
		switch e.Type {
		case session.EntryMessage:
			m := e.Message
			if m == nil {
				continue
			}
			switch m.Role {
			case "user":
				out = append(out, item{id: e.ID, messageID: e.ID, kind: kindUser, text: m.Text, imageCount: len(m.Images)})
			case "assistant":
				out = append(out, assistantItems(e)...)
				// Tool items stay last so the following toolResult entry can
				// attach its outcome to the correct visible row.
				for _, tc := range m.ToolCalls {
					out = append(out, item{id: toolBlockID(e.ID, tc.ID), messageID: e.ID, pending: true, kind: kindTool, text: tc.Name, summary: callArgs(tc), detail: callDetail(tc), callID: tc.ID})
				}
			case "toolResult":
				out = appendToolResult(out, m)
			}
		case session.EntryCompaction:
			out = append(out, item{id: e.ID, kind: kindCompact, summary: firstLine(e.Summary)})
		case session.EntryBranchSummary:
			out = append(out, item{id: e.ID, kind: kindChange, text: "branch · " + firstLine(e.Summary)})
		case session.EntryCustomMessage:
			if e.Display {
				kind := kindAsst
				text := firstLine(e.Content)
				if e.CustomType == "turn_outcome" {
					kind = kindOutcome
					text = e.Content
				}
				out = append(out, item{id: e.ID, messageID: e.ID, kind: kind, text: text})
			}
		case session.EntryModelChange:
			out = append(out, item{id: e.ID, kind: kindChange, text: "model → " + e.Model})
		case session.EntryReasoningChange:
			label := e.Effort
			if label == "" {
				label = "default"
			}
			out = append(out, item{id: e.ID, kind: kindChange, text: "reasoning → " + label})
		}
	}
	return out
}

func toolBlockID(messageID, callID string) string { return "tool/" + messageID + "/" + callID }

func partID(messageID string, index int) string { return fmt.Sprintf("%s/%d", messageID, index) }

func assistantItems(e session.Entry) []item {
	reasoning := reasoningFromRaw(e.RawResponse)
	var out []item
	textEnd, reasonEnd := 0, 0
	valid := len(e.Parts) > 0
	for i, p := range e.Parts {
		src, kind, end := e.Message.Text, kindAsst, &textEnd
		if p.Kind == "reasoning" {
			src, kind, end = reasoning, kindReason, &reasonEnd
		} else if p.Kind != "text" {
			valid = false
			break
		}
		if p.Start != *end || p.End <= p.Start || p.End > len(src) {
			valid = false
			break
		}
		if !utf8.ValidString(src[p.Start:p.End]) {
			valid = false
			break
		}
		out = append(out, item{id: partID(e.ID, i), messageID: e.ID, kind: kind, text: src[p.Start:p.End], open: true})
		*end = p.End
	}
	if valid && textEnd == len(e.Message.Text) && reasonEnd == len(reasoning) {
		return out
	}
	out = nil
	if reasoning != "" {
		out = append(out, item{id: e.ID + "/reason", messageID: e.ID, kind: kindReason, text: reasoning, open: true})
	}
	if e.Message.Text != "" {
		out = append(out, item{id: e.ID + "/answer", messageID: e.ID, kind: kindAsst, text: e.Message.Text})
	}
	return out
}

func reasoningFromRaw(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var envelope struct {
		DisplayReasoning *string           `json:"display_reasoning"`
		Reasoning        string            `json:"reasoning"`
		ReasoningDetails []json.RawMessage `json:"reasoning_details"`
		Choices          []struct {
			Message struct {
				Reasoning        string            `json:"reasoning"`
				ReasoningDetails []json.RawMessage `json:"reasoning_details"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return ""
	}
	if envelope.DisplayReasoning != nil {
		return *envelope.DisplayReasoning
	}
	if strings.TrimSpace(envelope.Reasoning) != "" {
		return envelope.Reasoning
	}
	if reasoning := reasoningDetailsText(envelope.ReasoningDetails); reasoning != "" {
		return reasoning
	}
	for _, choice := range envelope.Choices {
		if strings.TrimSpace(choice.Message.Reasoning) != "" {
			return choice.Message.Reasoning
		}
		if reasoning := reasoningDetailsText(choice.Message.ReasoningDetails); reasoning != "" {
			return reasoning
		}
	}
	return ""
}

func reasoningDetailsText(details []json.RawMessage) string {
	var parts []string
	for _, raw := range details {
		var detail struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Summary string `json:"summary"`
		}
		if json.Unmarshal(raw, &detail) != nil {
			continue
		}
		switch detail.Type {
		case "reasoning.text":
			parts = append(parts, detail.Text)
		case "reasoning.summary":
			parts = append(parts, detail.Summary)
		}
	}
	return strings.TrimSpace(strings.Join(parts, ""))
}

func appendToolResult(out []item, m *session.MessagePayload) []item {
	idx := -1
	for i := len(out) - 1; i >= 0; i-- {
		if out[i].kind == kindTool && out[i].pending && out[i].callID == m.ToolCallID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return out
	}
	last := &out[idx]
	last.pending = false
	last.result = m.Text
	if m.IsError {
		last.err = true
	}
	return out
}

func callArgs(tc session.ToolCall) string {
	raw := strings.TrimSpace(string(tc.Arguments))
	if raw == "null" || raw == "" || raw == "{}" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		// Tolerate a doubly-encoded object (a JSON string holding JSON):
		// unquote once and try again before falling back to raw text.
		var inner string
		if uerr := json.Unmarshal([]byte(raw), &inner); uerr == nil {
			if verr := json.Unmarshal([]byte(inner), &m); verr == nil {
				return callPreview(tc.Name, m)
			}
		}
		raw = strings.TrimRight(raw, "}")
		return clipSingleLine(raw, 60)
	}
	return callPreview(tc.Name, m)
}

func callPreview(name string, m map[string]any) string {
	if name == "web" {
		if m["discover"] == true {
			return "list search sources"
		}
		// A malformed call can contain multiple targets. Don't append a
		// stray URL or reference to the search phrase in the compact row.
		for _, k := range []string{"query", "url", "fetch_ref"} {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				if k != "query" && m["save"] == true {
					return clipSingleLine("save "+strings.TrimSpace(v), 120)
				}
				return clipSingleLine(strings.TrimSpace(v), 120)
			}
		}
		return ""
	}
	summary := joinArgParts(m)
	if name == "bash" && m["background"] == true {
		summary = "[background] " + summary
	}
	return summary
}

func callDetail(tc session.ToolCall) string {
	raw := tc.Arguments
	var inner string
	if json.Unmarshal(raw, &inner) == nil {
		raw = json.RawMessage(inner)
	}
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return ""
	}
	if tc.Name == "bash" {
		var args struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(raw, &args) == nil && args.Command != "" {
			return args.Command
		}
	}
	var out bytes.Buffer
	if json.Indent(&out, raw, "", "  ") == nil {
		return out.String()
	}
	return string(raw)
}

func joinArgParts(m map[string]any) string {
	var parts []string
	for _, k := range []string{"path", "file", "name", "command", "pattern", "query", "url", "action", "job_id"} {
		if v, ok := m[k]; ok {
			if s := singleLineSummary(fmt.Sprintf("%v", v)); s != "" {
				parts = append(parts, s)
			}
		}
	}
	return clipSingleLine(strings.Join(parts, " "), 120)
}

// singleLineSummary reduces a tool argument to its first display line. Tool
// rows are single-line headers: a raw newline would inject extra physical
// rows into the block (each re-wrapped by markdownRows), and any background
// style on those rows stripes the viewport and can leak SGR state onto
// unrelated blocks when a long line soft-wraps mid-span.
func singleLineSummary(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.Join(strings.Fields(s), " ")
}

// clipSingleLine single-lines s and truncates it to max runes with an
// ellipsis, so previews stay one row and never split UTF-8.
func clipSingleLine(s string, max int) string {
	s = singleLineSummary(s)
	if max <= 0 {
		return s
	}
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Attachment metadata belongs to the displayed message, not its prompt text.
func imageAttachmentLabel(count int) string {
	if count == 1 {
		return "1 image attached"
	}
	return fmt.Sprintf("%d images attached", count)
}
