package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"harness/config"
	"harness/session"
	"harness/tools"
)

func fakeOpenRouter(t *testing.T, status int, sse string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if req.SessionID == "" {
			http.Error(w, "session_id missing", http.StatusBadRequest)
			return
		}
		if !req.Stream || req.StreamOptions == nil || !req.StreamOptions.IncludeUsage {
			http.Error(w, "streaming+usage required", http.StatusBadRequest)
			return
		}
		foundSystem := false
		for _, m := range req.Messages {
			if m.Role == "system" && (strings.Contains(m.Content, "non-programmer") || m.Content == summarySystemPromptText) {
				foundSystem = true
			}
		}
		if !foundSystem {
			http.Error(w, "system prompt missing", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(sse))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testAgent(t *testing.T, srv *httptest.Server) (*Agent, *session.Store, *strings.Builder) {
	t.Helper()
	temp := 0.7
	cfg := &config.Config{
		APIKey:       "test-key",
		DefaultModel: "test/model",
		Temperature:  &temp,
		BaseURL:      srv.URL,
	}
	st, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	reg.SetFloor(tools.PathFloor([]string{t.TempDir()}))
	t.Cleanup(func() { tools.PathFloor(nil) })
	var out strings.Builder
	return New(cfg, st, "You work with a non-programmer.", reg, &out), st, &out
}

func TestRunTurnStreamsTextToWriter(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","content":"Hel"}}]}`,
		`data: {"choices":[{"delta":{"content":"lo there"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":3}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	srv := fakeOpenRouter(t, http.StatusOK, sse)
	temp := 0.5
	cfg := &config.Config{
		APIKey: "test-key", DefaultModel: "test/model",
		Temperature: &temp, BaseURL: srv.URL,
	}
	st, _ := session.NewStore(t.TempDir())
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	ag := New(cfg, st, "You work with a non-programmer.", reg, &out)
	meta, _ := st.Create("", "stream-test")

	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	written := out.String()
	if !strings.Contains(written, "Hello there") {
		t.Fatalf("assistant text never reached the writer:\n%q", written)
	}
	if !strings.Contains(written, "tokens in 10") || !strings.Contains(written, "out 3") {
		t.Fatalf("usage summary missing:\n%q", written)
	}
	if strings.Count(written, "\n") < 2 {
		t.Fatalf("text and usage should end on separate lines:\n%q", written)
	}
}

func TestRunTurnHappyPath(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","content":"Hel"}}]}`,
		`data: {"choices":[{"delta":{"content":"lo there"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":64}}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	srv := fakeOpenRouter(t, http.StatusOK, sse)
	ag, st, _ := testAgent(t, srv)

	meta, err := st.Create("", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}

	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries) != 2 {
		t.Fatalf("want user+assistant entries, got %d", len(tr.Entries))
	}
	ue, ae := tr.Entries[0], tr.Entries[1]
	if ue.Message.Role != "user" || ue.Message.Text != "hi" {
		t.Fatalf("bad user entry: %+v", ue.Message)
	}
	if ae.Message.Role != "assistant" || ae.Message.Text != "Hello there" {
		t.Fatalf("bad assistant text: %q", ae.Message.Text)
	}
	if ae.ParentID != ue.ID {
		t.Fatal("assistant not linked to user entry")
	}
	var raw map[string]any
	if err := json.Unmarshal(ae.RawResponse, &raw); err != nil {
		t.Fatalf("rawResponse invalid: %v", err)
	}
	if raw["finish_reason"] != "stop" || raw["model"] != "test/model" {
		t.Fatalf("raw incomplete: %v", raw)
	}
	usage := raw["usage"].(map[string]any)
	if usage["cache_read"].(float64) != 64 {
		t.Fatalf("cache_read lost: %v", usage)
	}
	path, _ := tr.PathToLeaf()
	eqIDs(t, path, []string{ue.ID, ae.ID})
}

func TestSessionModelControlsProviderRequest(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("chosen")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create("", "model session", "provider/session-model")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 || reqs[0].Model != "provider/session-model" {
		t.Fatalf("provider request used %q, want session model", reqs[0].Model)
	}
	if got := ag.SessionModel(meta.ID); got != "provider/session-model" {
		t.Fatalf("resumed session model = %q", got)
	}
}

func TestSwitchModelAppendsModelChangeAtTip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create("", "switch me", "provider/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if got := ag.SessionModel(meta.ID); got != "provider/alpha" {
		t.Fatalf("initial session model = %q", got)
	}
	switched, err := ag.SwitchModel(meta.ID, "provider/beta")
	if err != nil || !switched {
		t.Fatalf("SwitchModel = %v, %v; want true, nil", switched, err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := tr.Entries[len(tr.Entries)-1]
	if last.Type != session.EntryModelChange || last.Model != "provider/beta" {
		t.Fatalf("tip entry = %+v, want model_change to provider/beta", last)
	}
	if tr.LeafID != last.ID {
		t.Fatal("model_change did not advance the leaf")
	}
	if got := ag.SessionModel(meta.ID); got != "provider/beta" {
		t.Fatalf("session model after switch = %q", got)
	}
	before := len(tr.Entries)
	switched, err = ag.SwitchModel(meta.ID, "provider/beta")
	if err != nil || switched {
		t.Fatalf("same-model SwitchModel = %v, %v; want false, nil", switched, err)
	}
	tr, err = st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries) != before {
		t.Fatal("same-model switch wrote a junk entry")
	}
	if _, err := ag.SwitchModel("no-such-session", "provider/beta"); err == nil {
		t.Fatal("SwitchModel on an unknown session did not error")
	}
}

func TestDirectTurnsCannotRaceTheSharedToolRegistry(t *testing.T) {
	var active atomic.Int32
	var requests atomic.Int32
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	var closeOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if got := active.Add(1); got != 1 {
			t.Errorf("%d provider requests overlapped one shared agent", got)
		}
		defer active.Add(-1)
		if n == 1 {
			closeOnce.Do(func() { close(firstEntered) })
			<-release
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textSSE("done")))
	}))
	t.Cleanup(srv.Close)
	ag, st, _ := testAgent(t, srv)
	one, _ := st.Create(t.TempDir(), "one")
	two, _ := st.Create(t.TempDir(), "two")
	errs := make(chan error, 2)
	go func() { errs <- ag.RunTurn(context.Background(), one.ID, "first") }()
	<-firstEntered
	go func() { errs <- ag.RunTurn(context.Background(), two.ID, "second") }()
	time.Sleep(50 * time.Millisecond)
	if got := requests.Load(); got != 1 {
		t.Fatalf("second direct turn entered provider early: requests=%d", got)
	}
	close(release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("serialized direct turns = %d requests, want 2", got)
	}
}

func TestReasoningDetailsSurviveStreamingStorageAndToolReplay(t *testing.T) {
	first := strings.Join([]string{
		`data: {"choices":[{"delta":{"reasoning":"visible ","reasoning_details":[{"type":"reasoning.text","text":"think ","id":"r1","format":"anthropic-claude-v1","index":0}]}}]}`,
		`data: {"choices":[{"delta":{"reasoning":"trace","reasoning_details":[{"type":"reasoning.text","text":"carefully","id":"r1","format":"anthropic-claude-v1","index":0},{"type":"reasoning.encrypted","data":"opaque","id":"r2","format":"anthropic-claude-v1","index":0}],"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"missing\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":5}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	var reqs []chatRequest
	srv := scriptedServer(t, []string{first, textSSE("finished")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create("", "reasoning replay", "anthropic/claude-sonnet-4")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "inspect"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want tool round plus final round", len(reqs))
	}
	requestBody, _ := json.Marshal(reqs[0])
	if bytes.Contains(requestBody, []byte(`"cache_control"`)) {
		t.Fatalf("OpenRouter request contradicted blueprint §8.1 with an explicit cache marker: %s", requestBody)
	}
	var replay *chatMessage
	for i := range reqs[1].Messages {
		m := &reqs[1].Messages[i]
		if m.Role == "assistant" && len(m.ToolCalls) == 1 {
			replay = m
			break
		}
	}
	if replay == nil {
		t.Fatal("second request did not replay the tool-calling assistant message")
	}
	if replay.Reasoning != "visible trace" || len(replay.ReasoningDetails) != 2 {
		t.Fatalf("reasoning replay incomplete: %+v", replay)
	}
	var textDetail struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(replay.ReasoningDetails[0], &textDetail); err != nil {
		t.Fatal(err)
	}
	if textDetail.Type != "reasoning.text" || textDetail.Text != "think carefully" {
		t.Fatalf("streamed reasoning text was not reconstructed: %+v", textDetail)
	}
	var encrypted map[string]any
	if err := json.Unmarshal(replay.ReasoningDetails[1], &encrypted); err != nil || encrypted["data"] != "opaque" {
		t.Fatalf("opaque reasoning block was not preserved: %s err=%v", replay.ReasoningDetails[1], err)
	}

	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries) < 2 || !bytes.Contains(tr.Entries[1].RawResponse, []byte(`"reasoning_details"`)) {
		t.Fatal("reasoning details were not stored in the assistant raw response")
	}
}

func TestReasoningDetailsCanDriveLiveDisplayWithoutLegacyField(t *testing.T) {
	details := []json.RawMessage{
		json.RawMessage(`{"type":"reasoning.text","text":"look "}`),
		json.RawMessage(`{"type":"reasoning.summary","summary":"closer"}`),
		json.RawMessage(`{"type":"reasoning.encrypted","data":"opaque"}`),
	}
	if got := reasoningDetailsDelta(details); got != "look closer" {
		t.Fatalf("visible reasoning delta = %q", got)
	}
}

func eqIDs(t *testing.T, es []session.Entry, want []string) {
	t.Helper()
	got := make([]string, len(es))
	for i, e := range es {
		got[i] = e.ID
	}
	if len(got) != len(want) {
		t.Fatalf("ids mismatch: got %v want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("ids mismatch: got %v want %v", got, want)
		}
	}
}

func TestRunTurnProviderError(t *testing.T) {
	srv := fakeOpenRouter(t, http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`)
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "err")
	err := ag.RunTurn(context.Background(), meta.ID, "hi")
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid api key") {
		t.Fatalf("want plain-language provider error, got: %v", err)
	}
	tr, _ := st.Load(meta.ID)
	if len(tr.Entries) != 2 || tr.Entries[1].CustomType != "turn_outcome" {
		t.Fatalf("failed turn must retain its user entry and durable outcome: %+v", tr.Entries)
	}
	outcome := tr.Entries[1].Content
	if !strings.Contains(outcome, "invalid api key") {
		t.Fatalf("durable outcome must carry the provider reason, got %q", outcome)
	}
	if strings.Contains(outcome, "partial") {
		t.Fatalf("empty failure must not claim partial output, got %q", outcome)
	}
	if !strings.Contains(outcome, "no output received") {
		t.Fatalf("empty failure must say no output was received, got %q", outcome)
	}
}

func TestRunTurnRetriesIncompleteStreamBeforeFailing(t *testing.T) {
	partial := `data: {"choices":[{"delta":{"content":"only part"},"finish_reason":"stop"}]}` + "\n"
	srv := fakeOpenRouter(t, http.StatusOK, partial)
	ag, st, out := testAgent(t, srv)
	meta, _ := st.Create("", "partial")

	err := ag.RunTurn(context.Background(), meta.ID, "hi")
	if err == nil || !strings.Contains(err.Error(), "before [DONE]") {
		t.Fatalf("incomplete stream must fail explicitly, got %v", err)
	}
	tr, _ := st.Load(meta.ID)
	partials, recoveries := 0, 0
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Text == "only part" {
			partials++
		}
		if e.CustomType == "provider_recovery" {
			recoveries++
		}
	}
	last := tr.Entries[len(tr.Entries)-1]
	if partials != 3 || recoveries != 2 || last.CustomType != "turn_outcome" || !strings.Contains(last.Content, "partial") {
		t.Fatalf("exhausted retries must preserve all partials and a failure outcome: %+v", tr.Entries)
	}
	if !strings.Contains(last.Content, "automatic retries exhausted") {
		t.Fatalf("outcome did not explain exhausted recovery: %q", last.Content)
	}
	if !strings.Contains(out.String(), "only part") {
		t.Fatalf("already received text should remain visible to the user: %q", out.String())
	}
}

func TestRunTurnRejectsDoneWithoutFinishReason(t *testing.T) {
	sse := `data: {"choices":[{"delta":{"content":"unfinished"}}]}` + "\n" + `data: [DONE]`
	srv := fakeOpenRouter(t, http.StatusOK, sse)
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "no-finish")
	err := ag.RunTurn(context.Background(), meta.ID, "hi")
	if err == nil || !strings.Contains(err.Error(), "without a finish reason") {
		t.Fatalf("missing finish reason must fail explicitly, got %v", err)
	}
}

func TestRenderContextRoles(t *testing.T) {
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "a", Message: &session.MessagePayload{Role: "user", Text: "q"}},
		{Type: session.EntryMessage, ID: "b", ParentID: "a", Message: &session.MessagePayload{
			Role: "assistant", Text: "",
			ToolCalls: []session.ToolCall{{ID: "t1", Name: "read", Arguments: json.RawMessage(`{"path":"x"}`)}},
		}},
		{Type: session.EntryMessage, ID: "c", ParentID: "b", Message: &session.MessagePayload{
			Role: "toolResult", Text: "file contents", ToolCallID: "t1",
		}},
		{Type: session.EntryCustomMessage, ID: "d", CustomType: "notice", Content: "memory tool exists"},
		{Type: session.EntryLabel, ID: "e", Label: "checkpoint", TargetID: "c"},
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 4 {
		t.Fatalf("want 4 rendered messages (label skipped), got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Content != "q" {
		t.Fatal("user msg broken")
	}
	if msgs[1].Role != "assistant" || len(msgs[1].ToolCalls) != 1 || msgs[1].ToolCalls[0].Function.Name != "read" {
		t.Fatal("assistant tool_calls broken")
	}
	if msgs[2].Role != "tool" || msgs[2].ToolCallID != "t1" {
		t.Fatal("tool result rendering broken")
	}
	if msgs[3].Role != "user" || msgs[3].Content != "memory tool exists" {
		t.Fatal("custom message rendering broken")
	}
}

func TestClampTitle(t *testing.T) {
	long := strings.Repeat("x", 80)
	if got := session.TruncateTitle(long); len(got) != 50 {
		t.Fatalf("clamp failed: %d", len(got))
	}
	if got := session.TruncateTitle("hello\nworld"); got != "hello world" {
		t.Fatalf("newline not collapsed: %q", got)
	}
}

func scriptedServer(t *testing.T, sseSteps []string, reqs *[]chatRequest) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if req.SessionID == "" || !req.Stream || req.StreamOptions == nil || !req.StreamOptions.IncludeUsage {
			http.Error(w, "protocol violation", http.StatusBadRequest)
			return
		}
		foundSystem := false
		for _, m := range req.Messages {
			if m.Role == "system" && (strings.Contains(m.Content, "non-programmer") || m.Content == summarySystemPromptText) {
				foundSystem = true
			}
		}
		if !foundSystem {
			http.Error(w, "system prompt missing", http.StatusBadRequest)
			return
		}
		*reqs = append(*reqs, req)
		if len(*reqs) > len(sseSteps) {
			http.Error(w, "script exhausted: unexpected extra request", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseSteps[len(*reqs)-1]))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func toolCallSSE(id, name, argsJSON string) string {
	return `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"` + id +
		`","function":{"name":"` + name + `","arguments":` + strconvQuote(argsJSON) + `}}]}}]}` + "\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}` + "\n" +
		`data: [DONE]`
}

func textSSE(text string) string {
	return `data: {"choices":[{"delta":{"content":"` + text + `"}}]}` + "\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}` + "\n" +
		`data: [DONE]`
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestToolRoundTripRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "note.txt")
	os.WriteFile(file, []byte("hello from disk"), 0o644)

	args := `{"path":"` + file + `"}`
	var reqs []chatRequest
	srv := scriptedServer(t, []string{toolCallSSE("call_1", "read", args), textSSE("All done.")}, &reqs)

	ag, st, out := testAgent(t, srv)
	meta, _ := st.Create("", "tool-roundtrip")

	if err := ag.RunTurn(context.Background(), meta.ID, "read the note"); err != nil {
		t.Fatal(err)
	}

	if len(reqs) != 2 {
		t.Fatalf("want 2 requests (tool round + final), got %d", len(reqs))
	}
	if len(reqs[0].Tools) < 2 {
		t.Fatalf("first request must advertise tools, got %+v", reqs[0].Tools)
	}
	found := map[string]bool{}
	for _, tl := range reqs[0].Tools {
		found[tl.Function.Name] = true
		if tl.Function.Name == "read" && !strings.Contains(string(tl.Function.Parameters), "\"path\"") {
			t.Fatalf("read schema missing: %s", tl.Function.Parameters)
		}
	}
	if !found["read"] || !found["bash"] {
		t.Fatalf("tools not advertised: %v", found)
	}

	var toolMsg *chatMessage
	for i := range reqs[1].Messages {
		if reqs[1].Messages[i].Role == "tool" {
			toolMsg = &reqs[1].Messages[i]
		}
	}
	if toolMsg == nil {
		t.Fatal("second request carries no tool result message")
	}
	if toolMsg.ToolCallID != "call_1" || !strings.HasPrefix(toolMsg.Content, "hello from disk\n[") ||
		!strings.Contains(toolMsg.Content, "truncated=false") || !strings.Contains(toolMsg.Content, "total=1") {
		t.Fatalf("bad tool result on wire: %+v", toolMsg)
	}

	tr, _ := st.Load(meta.ID)
	if len(tr.Entries) != 4 {
		t.Fatalf("want user+assistant+result+assistant entries, got %d", len(tr.Entries))
	}
	asstEntry := tr.Entries[1]
	if asstEntry.Message.Role != "assistant" || len(asstEntry.Message.ToolCalls) != 1 ||
		string(asstEntry.Message.ToolCalls[0].Arguments) != args {
		t.Fatalf("assistant tool call not persisted: %+v", asstEntry.Message)
	}
	resEntry := tr.Entries[2]
	if resEntry.Message.Role != "toolResult" || resEntry.Message.IsError ||
		resEntry.Message.ToolCallID != "call_1" || resEntry.Message.Text != toolMsg.Content ||
		!strings.HasPrefix(resEntry.Message.Text, "hello from disk\n[") {
		t.Fatalf("tool result not persisted: %+v", resEntry.Message)
	}
	path, _ := tr.PathToLeaf()
	eqIDs(t, path, []string{tr.Entries[0].ID, asstEntry.ID, resEntry.ID, tr.Entries[3].ID})
	if out.String() == "" {
		t.Fatal("no output produced")
	}
}

func TestToolRoundTripReadKeepsBoundedResult(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "large-note.txt")
	line := strings.Repeat("界", 2100) + "\n"
	if err := os.WriteFile(file, []byte(strings.Repeat(line, 80)), 0o644); err != nil {
		t.Fatal(err)
	}

	args := `{"path":"` + file + `"}`
	var reqs []chatRequest
	srv := scriptedServer(t, []string{toolCallSSE("bounded_read", "read", args), textSSE("Received bounded result.")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "bounded-tool-roundtrip")
	if err := ag.RunTurn(context.Background(), meta.ID, "read the large note"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("want tool request and final request, got %d", len(reqs))
	}
	var result string
	for _, msg := range reqs[1].Messages {
		if msg.Role == "tool" && msg.ToolCallID == "bounded_read" {
			result = msg.Content
		}
	}
	if result == "" || len(result) > (256<<10)+512 || !strings.Contains(result, "truncated=true") || !strings.Contains(result, "total=80") || !utf8.ValidString(result) {
		t.Fatalf("provider saw an invalid or unbounded tool result: bytes=%d", len(result))
	}
}

func TestToolErrorBecomesRecordedResult(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{
		toolCallSSE("call_x", "read", `{"path":"/definitely/not/here.txt"}`),
		textSSE("Understood."),
	}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "tool-error")

	if err := ag.RunTurn(context.Background(), meta.ID, "try reading"); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	res := tr.Entries[2]
	if res.Message.Role != "toolResult" || !res.Message.IsError || !strings.Contains(res.Message.Text, "no such file") {
		t.Fatalf("failure must be a recorded error result: %+v", res.Message)
	}
	if len(reqs) != 2 {
		t.Fatalf("loop must continue after tool error, requests=%d", len(reqs))
	}
}

func TestBlockedToolRefusedAtDispatch(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{
		toolCallSSE("c9", "bash", `{"command":"echo hi"}`),
		textSSE("ok"),
	}, &reqs)
	ag, st, _ := testAgent(t, srv)
	ag.reg.Block("bash", "test mode")
	meta, _ := st.Create("", "blocked")

	if err := ag.RunTurn(context.Background(), meta.ID, "go"); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	res := tr.Entries[2]
	if !res.Message.IsError || !strings.Contains(res.Message.Text, "blocked") {
		t.Fatalf("blocked tool must refuse with error result: %+v", res.Message)
	}
	advertised := map[string]bool{}
	for _, tl := range reqs[0].Tools {
		advertised[tl.Function.Name] = true
	}
	if advertised["bash"] {
		t.Fatalf("blocked tool must vanish from advertised tools: %v", advertised)
	}
	if !advertised["read"] {
		t.Fatal("unblocked tools must stay advertised")
	}
}

func TestUnknownToolRefused(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{
		toolCallSSE("c7", "teleport", `{}`),
		textSSE("fine"),
	}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "unknown")

	if err := ag.RunTurn(context.Background(), meta.ID, "hm"); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	res := tr.Entries[2]
	if !res.Message.IsError || !strings.Contains(res.Message.Text, "unknown tool") {
		t.Fatalf("unknown tool must yield error result: %+v", res.Message)
	}
}

func TestUsageAggregatesAcrossRounds(t *testing.T) {
	args := `{"command":"true"}`
	var reqs []chatRequest
	srv := scriptedServer(t, []string{
		toolCallSSE("ca", "bash", args),
		textSSE("done"),
	}, &reqs)
	ag, st, out := testAgent(t, srv)
	meta, _ := st.Create("", "usage")

	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "tokens in 12") || !strings.Contains(s, "out 5") {
		t.Fatalf("usage must sum across rounds (5+7 in, 2+3 out):\n%s", s)
	}
}

func TestRecordedResearchStateFollowsActivePath(t *testing.T) {
	st, _ := session.NewStore(t.TempDir())
	reg, _ := tools.Default()
	ag := New(&config.Config{}, st, "", reg, &strings.Builder{})

	meta, _ := st.Create("", "state")
	if on, found := ag.RecordedResearchState(meta.ID); found {
		t.Fatalf("no recorded state yet, got on=%v found=%v", on, found)
	}

	off := session.Entry{Type: session.EntryActiveTools, ID: "e1", ParentID: "", ToolsOff: []string{"bash"}}
	if err := st.Append(meta.ID, off); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, off.ID); err != nil {
		t.Fatal(err)
	}
	if on, found := ag.RecordedResearchState(meta.ID); !on || !found {
		t.Fatalf("toolsOff entry must record research on, got on=%v found=%v", on, found)
	}

	on2 := session.Entry{Type: session.EntryActiveTools, ID: "e2", ParentID: off.ID, ToolsOn: []string{"bash"}}
	if err := st.Append(meta.ID, on2); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, on2.ID); err != nil {
		t.Fatal(err)
	}
	if on, found := ag.RecordedResearchState(meta.ID); on || !found {
		t.Fatalf("last entry wins: toolsOn must record research off, got on=%v found=%v", on, found)
	}
}

func TestRecordedResearchStateIgnoresOffPathEntries(t *testing.T) {
	st, _ := session.NewStore(t.TempDir())
	reg, _ := tools.Default()
	ag := New(&config.Config{}, st, "", reg, &strings.Builder{})

	meta, _ := st.Create("", "state")
	root := session.Entry{Type: session.EntryMessage, ID: "u1", ParentID: "",
		Message: &session.MessagePayload{Role: "user", Text: "hi"}}
	if err := st.Append(meta.ID, root); err != nil {
		t.Fatal(err)
	}
	stray := session.Entry{Type: session.EntryActiveTools, ID: "e1", ParentID: root.ID,
		ToolsOff: []string{"bash"}}
	if err := st.Append(meta.ID, stray); err != nil {
		t.Fatal(err)
	}
	sibling := session.Entry{Type: session.EntryMessage, ID: "u2", ParentID: root.ID,
		Message: &session.MessagePayload{Role: "user", Text: "other branch"}}
	if err := st.Append(meta.ID, sibling); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, sibling.ID); err != nil {
		t.Fatal(err)
	}
	if _, found := ag.RecordedResearchState(meta.ID); found {
		t.Fatal("entry on a different branch must not count as recorded state")
	}
}

func TestSetResearchAppliesBlocksWithoutRecording(t *testing.T) {
	st, _ := session.NewStore(t.TempDir())
	reg, _ := tools.Default()
	ag := New(&config.Config{}, st, "", reg, &strings.Builder{})
	meta, _ := st.Create("", "setresearch")

	ag.SetResearch(true)
	if !ag.ResearchMode() {
		t.Fatal("SetResearch(true) must switch the mode on")
	}
	for _, d := range reg.Available() {
		if d.Name == "bash" || d.Name == "edit" || d.Name == "write" {
			t.Fatalf("blocked tool %s must vanish from advertised tools", d.Name)
		}
	}
	tr, _ := st.Load(meta.ID)
	if len(tr.Entries) != 0 {
		t.Fatalf("SetResearch must not write session entries, got %d", len(tr.Entries))
	}

	ag.SetResearch(false)
	found := false
	for _, d := range reg.Available() {
		if d.Name == "bash" {
			found = true
		}
	}
	if !found {
		t.Fatal("SetResearch(false) must unblock the tools")
	}
}
