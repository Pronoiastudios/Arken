package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/session"
)

func TestBackendAuditContextWindowRecoversAndExpires(t *testing.T) {
	var available atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !available.Load() {
			http.Error(w, "offline", 503)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"test/model","context_length":1000000}]}`)
	}))
	defer srv.Close()
	ag, _, _ := testAgent(t, srv)
	if got := ag.contextWindow(context.Background()); got != fallbackContextWindow {
		t.Fatalf("fallback=%d", got)
	}
	available.Store(true)
	if got := ag.contextWindow(context.Background()); got != fallbackContextWindow {
		t.Fatal("retried the unavailable catalog within backoff")
	}
	ag.windowRetry["test/model"] = windowFallback{fallbackContextWindow, time.Now().Add(-time.Second)}
	if got := ag.contextWindow(context.Background()); got != 1000000 {
		t.Fatalf("temporary failure permanently shrank context to %d", got)
	}
	ag.catalog.Models["test/model"] = windowCache{ContextLength: 100, FetchedAt: time.Now().Add(-2 * modelsCacheTTL)}
	if got := ag.contextWindow(context.Background()); got != 1000000 {
		t.Fatalf("expired in-memory window remained %d", got)
	}
}

func TestBackendAuditMultilineStreamAndErrorAccounting(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed=%v", failed), func(t *testing.T) {
			sse := ": heartbeat\n\ndata: {\n: heartbeat\ndata: \"choices\":[{\"delta\":{\"content\":\"received\"}}]}\n\n"
			if failed {
				sse += "data: {\"error\":{\"code\":\"provider_error\",\"message\":\"fixture failure\"},\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"cost\":0.01}}\n\n"
			} else {
				sse += "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
			}
			ag, st, _ := testAgent(t, fakeOpenRouter(t, 200, sse))
			meta, _ := st.Create("", "stream")
			err := ag.RunTurn(context.Background(), meta.ID, "test")
			if failed != (err != nil) {
				t.Fatalf("failed=%v err=%v", failed, err)
			}
			tr, _ := st.Load(meta.ID)
			if tr.Entries[1].Message.Text != "received" {
				t.Fatal("multiline stream text lost")
			}
			if failed {
				if !strings.Contains(err.Error(), "fixture failure") {
					t.Fatal(err)
				}
				if cost, err := ag.SessionCost(meta.ID); cost != 0.01 || err != nil {
					t.Fatalf("error accounting lost: %v %v", cost, err)
				}
			}
		})
	}
}

func TestResponseLimitSavesAcceptedTextAndAllowsNextTurn(t *testing.T) {
	var requests atomic.Int32
	fragment := strings.Repeat("ZQ", 256<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if requests.Add(1) == 1 {
			// Every event fits on its own. Together they exceed the response
			// budget, after some text has already been shown to the user.
			for i := 0; i < 10; i++ {
				if _, err := fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", fragment); err != nil {
					return
				}
			}
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"continued"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	a, st, _ := testAgent(t, srv)
	var streamed strings.Builder
	a.SetEventHandler(func(ev Event) {
		if ev.Kind == EventChunk {
			streamed.WriteString(ev.Text)
		}
	})
	seedContextWindow(a, "test/model", 2000000)
	meta, err := st.Create(t.TempDir(), "output limit")
	if err != nil {
		t.Fatal(err)
	}
	err = a.RunTurn(context.Background(), meta.ID, "long reply")
	if !errors.Is(err, errResponseLimit) || requests.Load() != 1 {
		t.Fatalf("expected a local stop without retry: %v, %d requests", err, requests.Load())
	}
	if err := st.Unsaved(meta.ID); err != nil {
		t.Fatalf("output limit blocked a healthy session: %v", err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	path, err := tr.PathToLeaf()
	if err != nil {
		t.Fatal(err)
	}
	if len(path) != 3 || path[1].Message == nil || path[2].CustomType != "turn_outcome" {
		t.Fatal("partial turn was not saved with its outcome")
	}
	saved := path[1].Message.Text
	if len(saved) == 0 || saved != streamed.String() {
		t.Fatal("streamed and saved text differ")
	}
	if !strings.Contains(path[2].Content, "output limit") || !strings.Contains(string(path[1].RawResponse), `"partial":true`) {
		t.Fatal("saved outcome does not identify a partial reply and its cause")
	}
	if err := a.RunTurn(context.Background(), meta.ID, "short follow-up"); err != nil {
		t.Fatalf("follow-up after limit: %v", err)
	}
	if requests.Load() != 2 || !strings.HasSuffix(streamed.String(), "continued") {
		t.Fatal("follow-up did not complete")
	}
}

func TestBackendAuditSummariesDeliverImagesAndBoundEveryStage(t *testing.T) {
	for _, branch := range []bool{false, true} {
		for _, staged := range []bool{false, true} {
			t.Run(fmt.Sprintf("branch=%v/staged=%v", branch, staged), func(t *testing.T) {
				budget := int64(2000)
				if staged {
					// Small enough to force staging with the image fixture, with
					// room for the summarizer instructions (system + scope +
					// staged suffix + allowance ≈ 690 tokens).
					budget = 900
				}
				var reqs []chatRequest
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req chatRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
						return
					}
					reqs = append(reqs, req)
					fmt.Fprint(w, textSSE("brief"))
				}))
				defer srv.Close()
				ag, st, _ := compactTestAgent(t, srv, budget)
				seed := seedHistory(t, st, 100)
				seed.Entries[0].Message.Images = []string{writeTestPNG(t, t.TempDir()), filepath.Join(t.TempDir(), "missing.png")}
				meta, err := st.Create("", "images")
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range seed.Entries {
					if err := st.AppendToBranch(meta.ID, e); err != nil {
						t.Fatal(err)
					}
				}
				if branch {
					_, err = ag.BranchTo(context.Background(), meta.ID, seed.Entries[0].ID, true)
				} else {
					_, err = ag.CompactNow(context.Background(), meta.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				images, unavailable := 0, false
				for _, req := range reqs {
					var tokens int64
					for _, m := range req.Messages {
						tokens += int64(len(m.Content)+3)/4 + 8
						for _, url := range m.Images {
							tokens += int64(len(url)+3) / 4
						}
						images += len(m.Images)
						if len(m.Images) > 0 && !strings.Contains(m.Content, "[attached image: pic.png]") {
							t.Fatal("image separated from its caption")
						}
						unavailable = unavailable || strings.Contains(m.Content, "[image attachment unavailable: missing.png]")
					}
					if tokens > budget {
						t.Fatalf("request exceeds budget: %d > %d", tokens, budget)
					}
				}
				if images != 1 || !unavailable {
					t.Fatalf("images=%d unavailable=%v", images, unavailable)
				}
				if staged != (len(reqs) > 1) {
					t.Fatalf("staged=%v calls=%d", staged, len(reqs))
				}
				after, _ := st.Load(meta.ID)
				last := after.Entries[len(after.Entries)-1]
				if last.Model == "" || len(last.SummaryPromptHash) != 64 {
					t.Fatalf("missing provenance: %+v", last)
				}
			})
		}
	}
}

func TestBackendAuditBranchSummaryProvenanceDoesNotSwitchModel(t *testing.T) {
	tr := &session.Transcript{Header: session.SessionHeader{Model: "original"}, Entries: []session.Entry{{Type: session.EntryBranchSummary, ID: "summary", Model: "summarizer"}}, LeafID: "summary"}
	state, err := readSessionState(tr, "fallback")
	if err != nil || state.model != "original" {
		t.Fatalf("summary provenance changed routing: %+v %v", state, err)
	}
}

func TestBackendAuditCompactionDoesNotCutBeforeLateRecoveryResult(t *testing.T) {
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "old", Message: &session.MessagePayload{Role: "user", Text: "old"}},
		{Type: session.EntryMessage, ID: "user", Message: &session.MessagePayload{Role: "user", Text: "task"}},
		assistantEntryWithCall("assistant", "call", "read"),
		{Type: session.EntryCustomMessage, ID: "note", CustomType: "turn_outcome", Content: "interrupted"},
		{Type: session.EntryMessage, ID: "result", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "call", Text: orphanResultText}},
	}
	for i := 0; i < 4; i++ {
		entries = append(entries, session.Entry{Type: session.EntryLabel, ID: fmt.Sprint(i)})
	}
	_, kept := splitForCompaction(entries, 1, allImages)
	if len(kept) == 0 || kept[0].ID != "user" {
		t.Fatalf("split interrupted a tool exchange: %+v", kept)
	}
	if _, err := renderContext(kept); err != nil {
		t.Fatal(err)
	}
}

func TestBackendAuditStableRequestPrefixAcrossToolAndUserTurns(t *testing.T) {
	var reqs []chatRequest
	const arguments = "{\n  \"path\": \"missing\"\n}"
	srv := scriptedServer(t, []string{toolCallSSE("call", "read", arguments), textSSE("answer"), textSSE("next")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	ag.systemPrompt += "\n\nConfigured system instructions."
	meta, _ := st.Create("", "prefix")
	for _, prompt := range []string{"first", "second"} {
		if err := ag.RunTurn(context.Background(), meta.ID, prompt); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(reqs); i++ {
		before, after := reqs[i-1], reqs[i]
		if len(after.Messages) <= len(before.Messages) {
			t.Fatal("history did not grow")
		}
		a, _ := json.Marshal(before.Messages)
		b, _ := json.Marshal(after.Messages[:len(before.Messages)])
		if string(a) != string(b) || !reflect.DeepEqual(before.Tools, after.Tools) || before.SessionID != after.SessionID {
			t.Fatal("unchanged prefix, tool schema, or routing ID changed")
		}
		body, _ := json.Marshal(after)
		if strings.Contains(string(body), "cache_control") {
			t.Fatal("implicit-cache policy changed")
		}
	}
	for _, m := range reqs[1].Messages {
		for _, call := range m.ToolCalls {
			if call.Function.Arguments != arguments {
				t.Fatalf("tool replay rewrote provider arguments: %q", call.Function.Arguments)
			}
		}
	}
}

func TestBackendAuditCatalogCacheDoesNotFollowTemporarySymlink(t *testing.T) {
	dir := t.TempDir()
	path, victim := filepath.Join(dir, "models.json"), filepath.Join(dir, "fixture.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	cache := newCatalog([]ModelInfo{{ID: "test/model", ContextLength: 100000}})
	if err := writeWindowCacheFile(path, &cache); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "keep" {
		t.Fatalf("cache write changed unrelated file: %q %v", b, err)
	}
}

func TestBackendAuditNullEffortsRemainSelectableAfterCacheRoundTrip(t *testing.T) {
	var reasoning ReasoningInfo
	if err := json.Unmarshal([]byte(`{"supported_efforts":null,"default_enabled":true,"mandatory":true}`), &reasoning); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "models.json")
	cache := newCatalog([]ModelInfo{{ID: "test/model", SupportedParameters: []string{"reasoning"}, Reasoning: &reasoning}})
	if err := writeWindowCacheFile(path, &cache); err != nil {
		t.Fatal(err)
	}
	info := readWindowCacheFile(path).Models["test/model"].publicInfo()
	if !info.HasActionableReasoning() || !info.EffortAllowed("max") || !info.EffortAllowed("xhigh") || info.EffortAllowed("none") {
		t.Fatalf("null efforts incorrectly treated as no supported effort: %+v", info.Reasoning)
	}
	var omitted ReasoningInfo
	if err := json.Unmarshal([]byte(`{"mandatory":true}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if len(omitted.SupportedEfforts) != 0 {
		t.Fatal("invented efforts for absent metadata")
	}
}

func TestBackendAuditReasoningBlockIdentity(t *testing.T) {
	var accumulator reasoningAccumulator
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"type":"reasoning.text","index":0,"text":"first"}`),
		json.RawMessage(`{"type":"reasoning.text","index":1,"text":"second"}`),
		json.RawMessage(`{"type":"reasoning.text","index":1,"text":" part","signature":"signed"}`),
	} {
		accumulator.add(raw)
	}
	details := accumulator.finish()
	if len(details) != 2 || !strings.Contains(string(details[1]), `"text":"second part"`) || !strings.Contains(string(details[1]), `"signature":"signed"`) {
		t.Fatalf("distinct blocks merged or continuation lost: %s", details)
	}
}

func TestBackendAuditRecoveredResultsPrecedeLaterMessages(t *testing.T) {
	entries := []session.Entry{
		assistantEntryWithCall("a1", "reused", "read"),
		{Type: session.EntryBranchSummary, Summary: "branch note"},
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "reused", Text: orphanResultText}},
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "continue"}},
		assistantEntryWithCall("a2", "reused", "read"),
	}
	if got := collectOrphanedCalls(entries); !reflect.DeepEqual(got, []string{"reused"}) {
		t.Fatalf("reused ID repaired more than once: %v", got)
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range msgs {
		roles = append(roles, m.Role)
	}
	if !reflect.DeepEqual(roles, []string{"assistant", "tool", "user", "user", "assistant", "tool"}) {
		t.Fatalf("tool exchange split by later messages: %v", roles)
	}
}

func TestBackendAuditCacheWritesDoNotDoubleContextSize(t *testing.T) {
	e := usageEntry("a", "", 1000)
	e.RawResponse = json.RawMessage(`{"usage":{"input":1000,"cache_read":200,"cache_write":800}}`)
	if got, ok := lastMeasuredTokens([]session.Entry{e}); !ok || got != 1000 {
		t.Fatalf("prompt total double-counted: %d, known=%v", got, ok)
	}
}

func TestBackendAuditMalformedToolCallsAreProviderFailures(t *testing.T) {
	for name, call := range map[string]string{
		"invalid arguments": `{"index":0,"id":"call","function":{"name":"read","arguments":"{broken"}}`,
		"missing ID":        `{"index":0,"function":{"name":"read","arguments":"{}"}}`,
		"negative index":    `{"index":-1,"id":"call","function":{"name":"read","arguments":"{}"}}`,
		"missing name":      `{"index":0,"id":"call","function":{"arguments":"{}"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			sse := `data: {"choices":[{"delta":{"content":"received answer","tool_calls":[` + call + `]},"finish_reason":"tool_calls"}]}` + "\ndata: [DONE]\n"
			ag, st, _ := testAgent(t, fakeOpenRouter(t, 200, sse))
			meta, _ := st.Create("", "malformed")
			err := ag.RunTurn(context.Background(), meta.ID, "test")
			if err == nil || errors.Is(err, ErrUnsaved) {
				t.Fatalf("want provider failure, not broken storage: %v", err)
			}
			tr, err := st.Load(meta.ID)
			if err != nil {
				t.Fatal(err)
			}
			var received bool
			for _, e := range tr.Entries {
				if e.Message != nil && e.Message.Role == "assistant" {
					received = e.Message.Text == "received answer"
					if len(e.Message.ToolCalls) != 0 {
						t.Fatal("invalid call persisted")
					}
				}
			}
			if !received {
				t.Fatal("received text was lost")
			}
		})
	}
}

func TestBackendAuditTruncatedSummaryDoesNotReplaceHistory(t *testing.T) {
	sse := "data: {\"choices\":[{\"delta\":{\"content\":\"cut off brief\"},\"finish_reason\":\"length\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10,\"cost\":0.02}}\ndata: [DONE]\n"
	var reqs []chatRequest
	ag, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{sse}, &reqs), viableStagingThreshold(summaryPromptText))
	assertStagingViable(t, ag, summaryPromptText)
	tr := seedHistory(t, st, 30)
	if did, err := ag.CompactNow(context.Background(), tr.Header.ID); err == nil || did {
		t.Fatalf("accepted truncated summary: did=%v err=%v", did, err)
	}
	after, err := st.Load(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.TipID() != tr.TipID() {
		t.Fatal("failed summary moved leaf")
	}
	if cost, err := ag.SessionCost(tr.Header.ID); err != nil || cost != 0.02 {
		t.Fatalf("lost accounting: %v %v", cost, err)
	}
}
