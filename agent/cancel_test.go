package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"harness/session"
)

func assistantEntryWithCall(id, callID, tool string) session.Entry {
	return session.Entry{
		Type: session.EntryMessage,
		ID:   id,
		Message: &session.MessagePayload{
			Role: "assistant",
			ToolCalls: []session.ToolCall{{
				ID: callID, Name: tool, Arguments: json.RawMessage(`{}`),
			}},
		},
	}
}

func TestRenderContextSynthesizesOrphanedToolResults(t *testing.T) {
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "u1", Message: &session.MessagePayload{Role: "user", Text: "hi"}},
		assistantEntryWithCall("a1", "call-1", "bash"),
		{Type: session.EntryMessage, ID: "u2", Message: &session.MessagePayload{Role: "user", Text: "again"}},
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	var synth int
	for _, m := range msgs {
		if m.Role == "tool" && m.ToolCallID == "call-1" {
			synth++
			if m.Content != orphanResultText {
				t.Fatalf("synthetic result text wrong: %q", m.Content)
			}
		}
	}
	if synth != 1 {
		t.Fatalf("orphaned call must yield exactly one synthetic result, got %d", synth)
	}
}

func TestRenderContextNoSynthesisWhenResolved(t *testing.T) {
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "u1", Message: &session.MessagePayload{Role: "user", Text: "hi"}},
		assistantEntryWithCall("a1", "call-1", "bash"),
		{Type: session.EntryMessage, ID: "r1", ParentID: "a1", Message: &session.MessagePayload{
			Role: "toolResult", Text: "ok", ToolCallID: "call-1",
		}},
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Role == "tool" && strings.Contains(m.Content, orphanResultText) {
			t.Fatalf("resolved calls must not get synthetic results: %+v", msgs)
		}
	}
}

func TestRunTurnRepairsPersistedOrphans(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","content":"recovered"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	var reqs []chatRequest
	srv := scriptedServer(t, []string{sse}, &reqs)
	ag, st, out := testAgent(t, srv)

	meta, _ := st.Create("", "orphan-repair")
	asst := assistantEntryWithCall("a1", "call-9", "read")
	asst.ParentID = ""
	if err := st.Append(meta.ID, asst); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, asst.ID); err != nil {
		t.Fatal(err)
	}

	if err := ag.RunTurn(context.Background(), meta.ID, "continue"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "repaired 1 interrupted tool call") {
		t.Fatalf("repair notice missing:\n%s", out.String())
	}
	tr, _ := st.Load(meta.ID)
	var synth int
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "toolResult" && e.Message.ToolCallID == "call-9" {
			synth++
			if !e.Message.IsError || e.Message.Text != orphanResultText {
				t.Fatalf("synthetic result shape wrong: %+v", e.Message)
			}
		}
	}
	if synth != 1 {
		t.Fatalf("orphan must be repaired exactly once on disk, got %d", synth)
	}
	var wireSynth int
	for _, m := range reqs[0].Messages {
		if m.Role == "tool" && m.ToolCallID == "call-9" {
			wireSynth++
		}
	}
	if wireSynth != 1 {
		t.Fatalf("wire must carry the repaired result, got %d", wireSynth)
	}
}

func TestRunTurnCancelDuringToolAppendsCanceledResults(t *testing.T) {
	first := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","content":"working"},"tool_calls":null}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-1","function":{"name":"bash","arguments":"{\"command\":\"sleep 5\"}"}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	var reqs []chatRequest
	srv := scriptedServer(t, []string{first}, &reqs)
	ag, st, out := testAgent(t, srv)

	meta, _ := st.Create("", "cancel")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	if err := ag.RunTurn(ctx, meta.ID, "do things"); err != nil {
		t.Fatalf("canceled turn must end cleanly, got %v", err)
	}
	if !strings.Contains(out.String(), "[turn canceled]") {
		t.Fatalf("cancel notice missing:\n%s", out.String())
	}
	tr, _ := st.Load(meta.ID)
	var canceledResults int
	var callID, targetID string
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "assistant" && len(e.Message.ToolCalls) > 0 {
			callID = e.ID
		}
		if e.CustomType == "turn_outcome" {
			targetID = e.TargetID
		}
		if e.Message != nil && e.Message.Role == "toolResult" {
			canceledResults++
		}
	}
	if canceledResults != 1 {
		t.Fatalf("the interrupted bash call must still get a persisted result, got %d", canceledResults)
	}
	if callID == "" || targetID != callID {
		t.Fatalf("tool cancellation target=%q, want assistant call %q", targetID, callID)
	}
	msgs, err := renderContext(mustContextEntries(t, st, meta.ID))
	if err != nil {
		t.Fatal(err)
	}
	var unresolved int
	for _, m := range msgs {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			unresolved++
		}
	}
	resolved := map[string]bool{}
	for _, m := range msgs {
		if m.Role == "tool" {
			resolved[m.ToolCallID] = true
		}
	}
	for _, m := range msgs {
		if m.Role == "assistant" {
			for _, tc := range m.ToolCalls {
				if !resolved[tc.ID] {
					t.Fatalf("tool call %s unresolved after cancel", tc.ID)
				}
			}
		}
	}
	if unresolved < 1 {
		t.Fatal("test setup error: no assistant tool call in context")
	}
}

func TestInterruptCancelsActiveTurn(t *testing.T) {
	first := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","content":"slow"},"tool_calls":null}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-1","function":{"name":"bash","arguments":"{\"command\":\"sleep 5\"}"}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	var reqs []chatRequest
	srv := scriptedServer(t, []string{first}, &reqs)
	ag, st, out := testAgent(t, srv)

	meta, _ := st.Create("", "interrupt")
	go func() {
		time.Sleep(300 * time.Millisecond)
		ag.Interrupt()
	}()
	if err := ag.RunTurn(context.Background(), meta.ID, "do things"); err != nil {
		t.Fatalf("interrupted turn must end cleanly, got %v", err)
	}
	if !strings.Contains(out.String(), "[turn canceled]") {
		t.Fatalf("interrupt notice missing:\n%s", out.String())
	}
}

func mustContextEntries(t *testing.T, st *session.Store, id string) []session.Entry {
	t.Helper()
	tr, err := st.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := session.ContextEntries(tr)
	if err != nil {
		t.Fatal(err)
	}
	return ents
}

func TestCompletedAnswerSurvivesLateCancellation(t *testing.T) {
	a, st, _ := testAgent(t, fakeOpenRouter(t, 200, textSSE("complete")))
	meta, _ := st.Create("", "late cancel")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.SetEventHandler(func(e Event) {
		if e.Kind == EventResponseCost {
			cancel()
		}
	})
	if err := a.RunTurn(ctx, meta.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	if ctx.Err() == nil || len(tr.Entries) != 2 || tr.Entries[1].Message.Text != "complete" || len(BranchCancellations(tr)) != 0 {
		t.Fatal("late cancel marked saved reply as interrupted")
	}
}
