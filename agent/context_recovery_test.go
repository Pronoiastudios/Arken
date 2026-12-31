package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"harness/session"
	"harness/tools"
)

func TestContextRecoveryRetriesOnceWithoutDuplicatingWork(t *testing.T) {
	for _, mode := range []string{"model-switch", "tool-result", "rejected-again", "tool-after-recovery", "sse-accounting", "code-only"} {
		t.Run(mode, func(t *testing.T) {
			var ordinary []chatRequest
			summaries, executions := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req chatRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				if len(req.Tools) == 0 {
					summaries++
					fmt.Fprint(w, textSSE("Earlier decisions preserved."))
					return
				}
				ordinary = append(ordinary, req)
				n := len(ordinary)
				if (mode == "tool-result" && n == 1) || (mode == "tool-after-recovery" && n == 2) {
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"once\",\"function\":{\"name\":\"read\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
					return
				}
				rejectAt := 1
				if mode == "tool-result" {
					rejectAt = 2
				}
				if n == rejectAt || mode == "rejected-again" || (mode == "tool-after-recovery" && n == 3) {
					if mode == "sse-accounting" {
						fmt.Fprint(w, "data: {\"error\":{\"message\":\"input rejected\",\"metadata\":{\"error_type\":\"context_length_exceeded\"}},\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":0,\"cost\":0.001}}\n\n")
					} else if mode == "code-only" {
						w.WriteHeader(400)
						fmt.Fprint(w, `{"error":{"code":"context_length_exceeded"}}`)
					} else {
						w.WriteHeader(400)
						fmt.Fprint(w, `{"error":{"message":"input rejected","metadata":{"error_type":"context_length_exceeded"}}}`)
					}
					return
				}
				fmt.Fprint(w, textSSE("Recovered."))
			}))
			defer srv.Close()
			a, st, _ := compactTestAgent(t, srv, 60000)
			a.reg = tools.NewRegistry()
			_ = a.reg.Register(tools.Tool{Name: "read", Parameters: json.RawMessage(`{"type":"object"}`), Run: func(context.Context, json.RawMessage) (string, error) {
				executions++
				if mode == "tool-after-recovery" {
					return strings.Repeat("data", 20000), nil
				}
				return "original tool result", nil
			}})
			tr := seedHistory(t, st, 4)
			if mode == "model-switch" {
				seedContextWindow(a, "test/smaller", 20000)
				if _, err := a.SwitchModel(tr.Header.ID, "test/smaller"); err != nil {
					t.Fatal(err)
				}
			}
			var statuses []string
			status := ""
			a.SetEventHandler(func(ev Event) {
				if ev.Kind == EventProviderStatus {
					status = ev.Text
					statuses = append(statuses, status)
				}
				if ev.Kind == EventChunk && status != "" {
					t.Errorf("context recovery notice survived resumed output: %q", status)
				}
			})
			err := a.RunTurn(context.Background(), tr.Header.ID, "continue this task exactly once")
			wantStatuses := []string{"[context limit reached; summarizing older turns before one retry]", "[context summarized; retrying provider request]", ""}
			if !reflect.DeepEqual(statuses, wantStatuses) {
				t.Fatalf("context recovery states = %q", statuses)
			}
			if mode == "tool-after-recovery" {
				var tokens int
				_, estimate, _ := strings.Cut(fmt.Sprint(err), "estimated at about ")
				if _, scanErr := fmt.Sscan(estimate, &tokens); scanErr != nil || tokens < 20000 || executions != 1 {
					t.Fatalf("rejection omitted the tool result after recovery: %v", err)
				}
			} else if mode == "rejected-again" {
				var limit *contextLimitError
				if !errors.As(err, &limit) {
					t.Fatalf("lost rejection: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			want := 2
			if mode == "tool-result" || mode == "tool-after-recovery" {
				want = 3
			}
			if len(ordinary) != want || summaries != 1 {
				t.Fatalf("ordinary=%d summaries=%d", len(ordinary), summaries)
			}
			after, _ := st.Load(tr.Header.ID)
			if !reflect.DeepEqual(after.Entries[:len(tr.Entries)], tr.Entries) {
				t.Fatal("original history changed")
			}
			if mode == "rejected-again" {
				outcome := after.Entries[len(after.Entries)-1].Content
				if !strings.Contains(outcome, "Use :model") || !strings.Contains(outcome, "Original history remains saved.") {
					t.Fatalf("durable failure lost recovery advice: %q", outcome)
				}
				if !strings.Contains(outcome, "no output received") || strings.Contains(outcome, "partial") {
					t.Fatalf("compaction falsely counted as answer output: %q", outcome)
				}
				replay, err := a.buildRequest(tr.Header.ID)
				if err != nil {
					t.Fatal(err)
				}
				event := replay.Messages[len(replay.Messages)-1].Content
				for _, text := range []string{event, transcriptText(after.Entries)} {
					if !strings.Contains(text, "context limit") || !strings.Contains(text, "no output received") || strings.Contains(text, ":model") {
						t.Fatalf("lost failure facts or replayed interface advice: %q", text)
					}
				}
			}
			users, cuts := 0, 0
			for _, e := range after.Entries {
				if e.Message != nil && e.Message.Role == "user" && e.Message.Text == "continue this task exactly once" {
					users++
				}
				if e.Type == session.EntryCompaction {
					cuts++
				}
			}
			if users != 1 || cuts != 1 {
				t.Fatalf("users=%d cuts=%d", users, cuts)
			}
			last := ordinary[len(ordinary)-1]
			if mode == "tool-result" {
				if executions != 1 {
					t.Fatalf("tool executed %d times", executions)
				}
				paired := false
				for i, m := range last.Messages {
					if len(m.ToolCalls) > 0 {
						paired = i+1 < len(last.Messages) && last.Messages[i+1].ToolCallID == "once" && last.Messages[i+1].Content == "original tool result"
					}
				}
				if !paired {
					t.Fatal("recovery split or changed the tool exchange")
				}
			}
			if mode == "model-switch" && last.Model != "test/smaller" {
				t.Fatal("recovery changed selected model")
			}
			if mode == "sse-accounting" {
				cost, _ := a.SessionCost(tr.Header.ID)
				if cost != 0.001 {
					t.Fatalf("lost or duplicated failed-call cost: %g", cost)
				}
			}
		})
	}
}

func TestContextLimitClassificationReadsTheWholeErrorBody(t *testing.T) {
	ordinary, summaries := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Tools) == 0 {
			summaries++
			fmt.Fprint(w, textSSE("Earlier decisions preserved."))
			return
		}
		ordinary++
		if ordinary == 1 {
			w.WriteHeader(http.StatusBadRequest)
			// A gateway can put the useful text well past the old 2 KiB excerpt;
			// losing it silently downgrades the rejection to a plain HTTP error
			// and skips the one allowed recovery attempt.
			fmt.Fprintf(w, `{"error":{"code":400,"message":%s}}`,
				strconvQuote(strings.Repeat("detail ", 600)+"maximum context length is 128000 tokens"))
			return
		}
		fmt.Fprint(w, textSSE("Recovered."))
	}))
	defer srv.Close()
	a, st, _ := compactTestAgent(t, srv, 60000)
	tr := seedHistory(t, st, 4)
	if err := a.RunTurn(context.Background(), tr.Header.ID, "continue this task"); err != nil {
		t.Fatal(err)
	}
	if ordinary != 2 || summaries != 1 {
		t.Fatalf("long rejection body not classified: ordinary=%d summaries=%d", ordinary, summaries)
	}
}

func TestContextRecoveryRejectsUnsafeRetries(t *testing.T) {
	// These subtests only need the rate-limit reconnect to happen, not to wait
	// out the real backoff; the waits themselves are pinned in retry_test.go.
	restoreWaits := rateLimitWaits
	rateLimitWaits = [providerRetryLimit]time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { rateLimitWaits = restoreWaits })
	for _, mode := range []string{"body-size", "rate-limit", "typed-rate-code", "partial-text", "partial-tool", "opaque-reasoning", "active-turn-too-large"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if mode == "body-size" {
					w.WriteHeader(413)
					fmt.Fprint(w, `{"error":{"message":"body too large"}}`)
					return
				}
				if mode == "rate-limit" {
					w.WriteHeader(429)
					fmt.Fprint(w, `{"error":{"message":"prompt is too long","metadata":{"error_type":"rate_limit_exceeded"}}}`)
					return
				}
				if mode == "typed-rate-code" {
					w.WriteHeader(429)
					fmt.Fprint(w, `{"error":{"message":"prompt is too long","code":"rate_limit_exceeded"}}`)
					return
				}
				delta := map[string]any{}
				switch mode {
				case "partial-text":
					delta["content"] = "received answer"
				case "partial-tool":
					delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "partial", "function": map[string]any{"name": "read", "arguments": "{"}}}
				case "opaque-reasoning":
					delta["reasoning_details"] = []any{map[string]any{"type": "reasoning.encrypted", "data": "opaque"}}
				}
				data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta}}, "error": map[string]any{"message": "context length exceeded"}})
				fmt.Fprintf(w, "data: %s\n\n", data)
			}))
			defer srv.Close()
			a, st, _ := compactTestAgent(t, srv, 60000)
			seedContextWindow(a, "test/model", 10000)
			tr := seedHistory(t, st, 4)
			prompt := "continue"
			if mode == "active-turn-too-large" {
				prompt = strings.Repeat("large input ", 10000)
			}
			err := a.RunTurn(context.Background(), tr.Header.ID, prompt)
			wantCalls := 1
			if mode == "active-turn-too-large" {
				wantCalls = 0
			}
			if mode == "rate-limit" || mode == "typed-rate-code" {
				wantCalls = 3
			}
			if err == nil || calls != wantCalls {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
			after, _ := st.Load(tr.Header.ID)
			for _, e := range after.Entries {
				if e.Type == session.EntryCompaction {
					t.Fatal("unsafe automatic compaction")
				}
			}
		})
	}
}

func TestCompactionFitsSmallDestinationWithoutSplittingCurrentTurn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, textSSE("Preserved summary.")) }))
	defer srv.Close()
	a, st, _ := compactTestAgent(t, srv, 60000)
	a.reg = tools.NewRegistry()
	seedContextWindow(a, "test/model", 6000)
	tr := seedHistory(t, st, 1)
	parent := tr.TipID()
	for i := 0; i < 4; i++ {
		e := session.Entry{Type: session.EntryMessage, ID: session.NewID(), Message: &session.MessagePayload{Role: "user", Text: strings.Repeat("old data ", 800)}}
		if err := a.appendEntry(tr.Header.ID, parent, &e); err != nil {
			t.Fatal(err)
		}
		parent = e.ID
	}
	last := session.Entry{Type: session.EntryMessage, ID: session.NewID(), Message: &session.MessagePayload{Role: "user", Text: "current prompt must remain"}}
	if err := a.appendEntry(tr.Header.ID, parent, &last); err != nil {
		t.Fatal(err)
	}
	if did, err := a.CompactNow(context.Background(), tr.Header.ID); err != nil || !did {
		t.Fatalf("did=%v err=%v", did, err)
	}
	after, _ := st.Load(tr.Header.ID)
	context, _ := session.ContextEntries(after)
	if context[len(context)-1].ID != last.ID {
		t.Fatal("current prompt lost")
	}
}

func TestCacheEvidenceDistinguishesUnknownFromZero(t *testing.T) {
	st, _ := session.NewStore(t.TempDir())
	meta, _ := st.Create("", "cache evidence")
	parent := ""
	for _, usage := range []map[string]any{
		{"input": 100, "cache_read": 0}, // ambiguous legacy zero
		{"input": 100, "cache_read": 0, "cache_read_known": false},
		{"input": 100, "cache_read": 0, "cache_read_known": true},
		{"input": 100, "cache_read": 80, "cache_read_known": true},
		{"input": 100, "cache_read": 50}, // positive legacy evidence
	} {
		parent = seedUsage(t, st, meta.ID, parent, usage)
	}
	c, err := SessionCacheEvidence(st, meta.ID)
	if err != nil || c.Reported != 3 || c.Unknown != 2 || c.Input != 300 || c.Read != 130 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, body := range []string{`{"prompt_tokens":100}`, `{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":null}}`, `{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":0}}`} {
		var w wireUsage
		_ = json.Unmarshal([]byte(body), &w)
		got := w.turn()
		want := strings.Contains(body, `"cached_tokens":0`)
		if got.CacheReadKnown != want {
			t.Fatalf("%s: %+v", body, got)
		}
	}
}

func TestControlHeavyHistoryAndGenericRejection(t *testing.T) {
	for _, n := range []int{100, 5800, 9000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":{"message":"Provider returned error"}}`)
			}))
			defer srv.Close()
			a, st, _ := testAgent(t, srv)
			a.reg = tools.NewRegistry()
			seedContextWindow(a, "test/model", 10000)
			meta, _ := st.Create("", "sizing")
			if err := st.AppendToBranch(meta.ID, assistantEntryWithCall("a", "c", "read")); err != nil {
				t.Fatal(err)
			}
			if err := st.AppendToBranch(meta.ID, session.Entry{ID: "result", ParentID: "a", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "c", Text: strings.Repeat("\x00", n)}}); err != nil {
				t.Fatal(err)
			}
			err := a.RunTurn(context.Background(), meta.ID, "continue")
			if err == nil || (n == 9000 && requests != 0) || (n < 9000 && requests != 1) || strings.Contains(err.Error(), "branch before") != (n > 100) {
				t.Fatalf("calls=%d, err=%v", requests, err)
			}
		})
	}
}
