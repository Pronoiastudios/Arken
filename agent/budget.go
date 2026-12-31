package agent

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"harness/session"
	"harness/tools"
)

const minKeptEntries = 6

// maxKeptVerbatimTokens bounds the verbatim tail kept on every compaction.
// Without a ceiling the proportional keep (40% of threshold) retains 400k+
// at 1M+ windows, re-paid every turn and re-cached after each compaction.
// 60k covers the active working set (~15-30 substantial turns) while keeping
// post-compaction re-cache cheap; steady append-only turns still hit prefix
// cache because system prefix + summary + tail stay stable.
const maxKeptVerbatimTokens = 60000

// Models resize and tokenize images differently. Approximate a 32-pixel
// patch grid with fixed overhead and a ceiling for large images. File
// compression and base64 expansion affect transport, not visual detail.
func estimateImageTokens(path string) int64 {
	width, height, err := tools.ImageDimensions(path)
	if err != nil || width <= 0 || height <= 0 {
		return 1500
	}
	cols, rows := (int64(width)+31)/32, (int64(height)+31)/32
	return min(4096, 64+cols*rows)
}

// keepTokensForThreshold is the single formula for verbatim-tail sizing so
// production splits and tests cannot drift apart.
func keepTokensForThreshold(threshold int64) int64 {
	keep := threshold * 2 / 5
	if keep > maxKeptVerbatimTokens {
		return maxKeptVerbatimTokens
	}
	return keep
}

// Units are quarter tokens. Ordinary text keeps its byte-based estimate.
// Escaped controls and replacement characters are unusually expensive.
func runeUnits(r rune) int {
	switch {
	case r == utf8.RuneError:
		return 4
	case r < 32 && r != '\n' && r != '\t' && r != '\r', r == 127:
		return 6
	default:
		return utf8.RuneLen(r)
	}
}

func textUnits(s string) int {
	units := 0
	for _, r := range s {
		units += runeUnits(r)
	}
	return units
}

func estimateTokens(entries []session.Entry, policy imagePolicy) int64 {
	return estimateUnits(entries, policy)/4 + 8
}

// Keep quarter-token precision when combining entry sizes for recovery.
func estimateUnits(entries []session.Entry, policy imagePolicy) int64 {
	var chars int
	var imageTokens int64
	for _, e := range entries {
		switch e.Type {
		case session.EntryMessage:
			if e.Message == nil {
				continue
			}
			chars += textUnits(e.Message.Text)
			for _, tc := range e.Message.ToolCalls {
				chars += len(tc.ID) + len(tc.Name) + textUnits(tc.ArgumentString())
			}
			chars += len(e.Message.ToolCallID)
			reason := policy.omissionReason(e.Message.Role)
			if len(e.Message.Images) > 0 && e.Message.Role == "toolResult" {
				chars += len(toolImageCaption(e.Message.ToolCallID)) + 16
			}
			for _, img := range e.Message.Images {
				if reason != "" {
					label, _ := contextImage(img, reason)
					chars += len(label) + 1
					continue
				}
				chars += len("[attached image: ]") + len(originalImageName(img)) + 1
				imageTokens += estimateImageTokens(img)
			}
			if reasoning, details := reasoningContextFromRaw(e.RawResponse); reasoning != "" || len(details) > 0 {
				chars += textUnits(reasoning)
				for _, d := range details {
					chars += len(d)
				}
			}
		case session.EntryCustomMessage:
			chars += textUnits(customMessageText(e))
		case session.EntryBranchSummary, session.EntryCompaction:
			chars += textUnits(e.Summary)
		}
		chars += 16
	}
	return int64(chars) + 4*imageTokens
}

// This is a source-scaled target, not an additional model call or a tokenizer
// claim. The hard ceiling also reserves room in the destination conversation.
func summaryOutputBudget(sourceTokens, room int64) (target, ceiling int64) {
	ceiling = min(4096, room, max(128, sourceTokens/4))
	target = min(ceiling, 256+sourceTokens/16)
	return
}

// summaryInstructionTokens is the fixed per-request overhead shared by every
// summary call: the system instruction plus its allowance footer. Kept as a
// single function so the input budget and the staged-merge floor stay derived
// from the same constants (and tests stay attached to real prompt sizes).
func summaryInstructionTokens() int64 {
	return int64(len(summarySystemPromptText)+3)/4 +
		8 + int64(len(summaryAllowance(4096))+3)/4
}

func (a *Agent) summaryInputBudget(ctx context.Context, model string) int64 {
	return a.compactThreshold(ctx, model) - summaryInstructionTokens()
}

func (a *Agent) summaryRoom(ctx context.Context, model string, header session.SessionHeader, kept []session.Entry) int64 {
	prefix, defs, err := a.requestPrefix(header, model)
	if err != nil {
		return 0
	} // No safe destination budget.
	req := chatRequest{Model: model, Messages: prefix, Tools: defs}
	window := a.contextWindow(ctx, model)
	room := window - reserveFor(window) - requestTokenEstimate(req) - estimateTokens(kept, a.imagePolicy(model)) - 32
	if !a.piped {
		// The first retained user needs a fresh notice even when the cut
		// drops the mode setting. Several toggles can precede one submission.
		pending, piped := true, false
		for _, e := range kept {
			if e.Type == session.EntryActiveTools {
				pending = true
			}
			if e.Type == session.EntryMessage && e.Message != nil && e.Message.Role == "user" {
				// Crossing a piped boundary can change the effective mode
				// without an explicit toggle on the branch.
				if pending || piped != e.Message.Piped {
					room -= int64(max(len(discussNotice), len(fullToolsNotice))+3)/4 + 8
				}
				pending, piped = false, e.Message.Piped
			}
		}
	}
	return room
}

func requestTokenEstimate(req chatRequest) int64 {
	b, _ := json.Marshal(req)
	return int64(len(b)+3)/4 + 8
}

// Estimate the rendered request when no provider baseline is available.
// Count image patches, never the base64 transport bytes or JSON escapes.
func ordinaryRequestTokens(req chatRequest) int64 {
	messages := req.Messages
	req.Messages = nil
	n := requestTokenEstimate(req)
	for _, m := range messages {
		units := textUnits(m.Content) + textUnits(m.Reasoning) + len(m.ToolCallID)
		for _, d := range m.ReasoningDetails {
			units += len(d)
		}
		for _, call := range m.ToolCalls {
			units += len(call.ID) + len(call.Function.Name) + textUnits(call.Function.Arguments)
		}
		n += int64(units+3)/4 + 4 + m.imageTokens
	}
	return n
}

func (a *Agent) compactThreshold(ctx context.Context, model ...string) int64 {
	w := a.contextWindow(ctx, model...)
	if w <= 0 {
		w = fallbackContextWindow
	}
	threshold := w - reserveFor(w)
	if a.cfg.CompactAtTokens > 0 {
		threshold = min(threshold, a.cfg.CompactAtTokens)
	}
	return threshold
}

func reserveFor(window int64) int64 {
	if window > 200000 {
		return 20000
	}
	return window * 2 / 10
}
