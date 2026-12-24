package agent

import (
	"encoding/json"
	"strings"
)

func reasoningContextFromRaw(raw json.RawMessage) (string, []json.RawMessage) {
	if len(raw) == 0 {
		return "", nil
	}
	var envelope struct {
		Reasoning        string            `json:"reasoning"`
		ReasoningDetails []json.RawMessage `json:"reasoning_details"`
		Choices          []struct {
			Message struct {
				Reasoning        string            `json:"reasoning"`
				ReasoningDetails []json.RawMessage `json:"reasoning_details"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return "", nil
	}
	if envelope.Reasoning != "" || len(envelope.ReasoningDetails) > 0 {
		return envelope.Reasoning, envelope.ReasoningDetails
	}
	for _, choice := range envelope.Choices {
		if choice.Message.Reasoning != "" || len(choice.Message.ReasoningDetails) > 0 {
			return choice.Message.Reasoning, choice.Message.ReasoningDetails
		}
	}
	return "", nil
}

// dedupeReasoningText drops the scalar reasoning field only when it repeats
// the readable structured blocks. Details stay complete and storage keeps
// both forms; this affects only the outgoing wire message.
func dedupeReasoningText(reasoning string, details []json.RawMessage) string {
	if reasoning == "" || len(details) == 0 {
		return reasoning
	}
	// Details-only text: empty scalar forces readableReasoning to report
	// what the structured blocks actually contribute. Opaque-only details
	// yield "" and never trigger a drop.
	if fromDetails := readableReasoning("", details); fromDetails != "" &&
		reasoning == fromDetails {
		return ""
	}
	return reasoning
}

// Prefer structured readable details to their often-duplicated scalar form.
// Opaque data and signatures are never interpreted as text.
func readableReasoning(reasoning string, details []json.RawMessage) string {
	var texts []string
	for _, raw := range details {
		var d struct{ Type, Text, Summary string }
		if json.Unmarshal(raw, &d) != nil {
			continue
		}
		switch d.Type {
		case "reasoning.text":
			if d.Text != "" {
				texts = append(texts, d.Text)
			}
		case "reasoning.summary":
			if d.Summary != "" {
				texts = append(texts, d.Summary)
			}
		}
	}
	if len(texts) > 0 {
		return strings.Join(texts, "\n")
	}
	return reasoning
}
