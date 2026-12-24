package agent

import (
	"context"
	"encoding/json"
	"os"

	"harness/session"
)

const minKeptEntries = 6

// maxKeptVerbatimTokens bounds the verbatim tail kept on every compaction.
// Without a ceiling the proportional keep (40% of threshold) retains 400k+
// at 1M+ windows, re-paid every turn and re-cached after each compaction.
// 60k covers the active working set (~15-30 substantial turns) while keeping
// post-compaction re-cache cheap; steady append-only turns still hit prefix
// cache because system prefix + summary + tail stay stable.
const maxKeptVerbatimTokens = 60000

// fallbackImageTokens keeps a vanished snapshot from estimating zero, which
// would make the splitter keep too much verbatim exactly where images hurt.
// The wire cost of a missing snapshot is only the unavailable-caption text,
// so this errs toward summarizing slightly more rather than keeping too much.
const fallbackImageTokens = 1500

// keepTokensForThreshold is the single formula for verbatim-tail sizing so
// production splits and tests cannot drift apart.
func keepTokensForThreshold(threshold int64) int64 {
	keep := threshold * 2 / 5
	if keep > maxKeptVerbatimTokens {
		return maxKeptVerbatimTokens
	}
	return keep
}

func estimateTokens(entries []session.Entry, policy imagePolicy) int64 {
	var chars int
	for _, e := range entries {
		switch e.Type {
		case session.EntryMessage:
			if e.Message == nil {
				continue
			}
			chars += len(e.Message.Text)
			for _, tc := range e.Message.ToolCalls {
				chars += len(tc.ID) + len(tc.Name) + len(tc.ArgumentString())
			}
			chars += len(e.Message.ToolCallID)
			reason := policy.omissionReason(e.Message.Role)
			if reason != "" && len(e.Message.Images) > 0 && e.Message.Role == "toolResult" {
				chars += len(toolImageCaption(e.Message.ToolCallID)) + 16
			}
			for _, img := range e.Message.Images {
				if reason != "" {
					label, _ := contextImage(img, reason)
					chars += len(label) + 1
					continue
				}
				if info, err := os.Stat(img); err == nil {
					size := info.Size()
					if size > maxImageBytes {
						size = maxImageBytes
					}
					chars += int(size)
				} else {
					chars += fallbackImageTokens * 4
				}
			}
			if reasoning, details := reasoningContextFromRaw(e.RawResponse); reasoning != "" || len(details) > 0 {
				chars += len(reasoning)
				for _, d := range details {
					chars += len(d)
				}
			}
		case session.EntryCustomMessage:
			chars += len(customMessageText(e))
		case session.EntryBranchSummary, session.EntryCompaction:
			chars += len(e.Summary)
		}
		chars += 16
	}
	return int64(chars)/4 + 8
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
