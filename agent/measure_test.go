package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"harness/session"
)

func usageEntry(id, parentID string, input int64) session.Entry {
	raw, _ := json.Marshal(map[string]any{
		"usage": map[string]int64{"input": input, "output": 1, "cache_read": 0, "cache_write": 0},
	})
	return session.Entry{
		Type:        session.EntryMessage,
		ID:          id,
		ParentID:    parentID,
		Message:     &session.MessagePayload{Role: "assistant", Text: "x"},
		RawResponse: json.RawMessage(raw),
	}
}

func TestLastMeasuredTokensIgnoresOffPathEntries(t *testing.T) {
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "u1", Message: &session.MessagePayload{Role: "user", Text: "hi"}},
		usageEntry("big", "u1", 900000),
		{Type: session.EntryMessage, ID: "u2", ParentID: "big", Message: &session.MessagePayload{Role: "user", Text: "branch point"}},
		usageEntry("small", "u2", 100),
	}
	measured, ok := lastMeasuredTokens(entries)
	if !ok || measured != 100 {
		t.Fatalf("measurement must follow entry order (active path), got %d ok=%v", measured, ok)
	}

	reversed := []session.Entry{entries[3], entries[2], entries[1], entries[0]}
	measured, ok = lastMeasuredTokens(reversed)
	if !ok || measured != 900000 {
		t.Fatalf("last entry in the slice must win regardless of size, got %d ok=%v", measured, ok)
	}
}

func TestLastMeasuredTokensActivePathScenario(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","content":"ok"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":2}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	var reqs []chatRequest
	srv := scriptedServer(t, []string{sse, sse}, &reqs)
	ag, st, _ := testAgent(t, srv)
	seedContextWindow(ag, "test/model", 1000000)

	meta, _ := st.Create("", "measure")
	if err := ag.RunTurn(context.Background(), meta.ID, "first"); err != nil {
		t.Fatal(err)
	}

	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := session.ContextEntries(tr)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) == 0 {
		t.Fatal("expected entries on active path")
	}
	measured, ok := lastMeasuredTokens(ents)
	if !ok || measured != 50 {
		t.Fatalf("active path measurement wrong: %d ok=%v", measured, ok)
	}
}
