package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/session"
	"harness/tools"
)

func TestProviderRetriesTwiceWithStableRequest(t *testing.T) {
	var requests []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests = append(requests, req)
		if len(requests) < 3 {
			// The second failure carries usage despite producing no text.
			if len(requests) == 2 {
				fmt.Fprint(w, "data: {\"error\":{\"code\":\"server_error\",\"message\":\"disconnected\"},\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":0,\"cost\":0.01}}\n\n")
			} else {
				w.WriteHeader(503)
				fmt.Fprint(w, `{"error":{"code":503,"message":"unavailable"}}`)
			}
			return
		}
		fmt.Fprint(w, textSSE("recovered"))
	}))
	defer srv.Close()
	a, st, out := testAgent(t, srv)
	seedContextWindow(a, "test/model", 100000)
	meta, _ := st.Create(t.TempDir(), "retry", "test/model")
	if err := a.RunTurn(context.Background(), meta.ID, "one prompt"); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "Provider unavailable · retry ") != 2 || strings.Count(out.String(), "[Reconnecting · ") != 2 || !strings.Contains(out.String(), "[Reconnected]\nrecovered") {
		t.Fatalf("unexpected piped recovery output: %q", out.String())
	}
	if len(requests) != 3 || !reflect.DeepEqual(requests[0], requests[1]) || !reflect.DeepEqual(requests[1], requests[2]) {
		t.Fatalf("reconnect changed request: %+v", requests)
	}
	tr, _ := st.Load(meta.ID)
	users, replies, usage := 0, 0, 0
	var attemptID string
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "user" {
			users++
		}
		if e.Message != nil && e.Message.Role == "assistant" {
			replies++
			var saved cacheBaseline
			if json.Unmarshal(e.RawResponse, &saved) != nil || saved.Trace == nil || saved.Trace.PreviousID != attemptID || saved.Trace.Prefix != "same" {
				t.Fatal("retry skipped the previous attempt saved with provider usage")
			}
		}
		if e.Type == session.EntryProviderUsage {
			attemptID = e.ID
			usage++
		}
		if e.CustomType == "turn_outcome" {
			t.Fatal("successful recovery marked failed")
		}
	}
	if users != 1 || replies != 1 || usage != 1 {
		t.Fatalf("users=%d replies=%d usage=%d", users, replies, usage)
	}
	if cost, err := a.SessionCost(meta.ID); err != nil || cost < 0.01 {
		t.Fatalf("lost failed-attempt accounting: %f %v", cost, err)
	}
}

func TestEarlyRetryWithoutUsagePreservesCacheEvidence(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			// A connection failure before any generation or usage.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"prompt_tokens_details\":{\"cached_tokens\":0}}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	a, st, _ := testAgent(t, srv)
	seedContextWindow(a, "test/model", 100000)
	var usage TurnUsage
	a.SetEventHandler(func(ev Event) {
		if ev.Kind == EventTurnDone {
			usage = ev.Usage
		}
	})
	meta, _ := st.Create(t.TempDir(), "cache retry", "test/model")
	if err := a.RunTurn(context.Background(), meta.ID, "one prompt"); err != nil {
		t.Fatal(err)
	}
	// The provider explicitly reported zero cache hits. An earlier attempt that
	// carried no usage at all must not turn that explicit zero into "unknown".
	if !usage.CacheReadKnown || usage.CacheRead != 0 {
		t.Fatalf("early retry erased the provider's explicit zero cache hits: %+v", usage)
	}
}

func TestCredentialServiceRetryPreservesUnknownCost(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			// Use the original helper's response so existing installs are covered.
			http.Error(w, "credential service could not complete the OpenRouter request", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, "data: {\"id\":\"retry\",\"choices\":[{\"delta\":{\"content\":\"recovered\"},\"finish_reason\":\"stop\"}],\"usage\":{\"cost\":0.01}}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	a, st, _ := testAgent(t, srv)
	a.sys.credentialService = true
	seedContextWindow(a, "test/model", 100000)
	meta, err := st.Create(t.TempDir(), "retry through credential service", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RunTurn(context.Background(), meta.ID, "one prompt"); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	cost := session.TranscriptCost(tr)
	if requests.Load() != 2 || cost.Total != 0.01 || len(cost.Missing) != 1 || cost.Missing[0].GenerationID != "" {
		t.Fatalf("expected one reported and one unresolved charge after retry, got %+v", cost)
	}
}

func TestProviderContinuationPreservesPartialAndDoesNotReplayTools(t *testing.T) {
	var requests []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests = append(requests, req)
		switch len(requests) {
		case 1:
			fmt.Fprint(w, toolCallSSE("completed", "write", `{}`))
		case 2:
			// The incomplete second tool call must never be executed or replayed.
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Saved partial.\",\"reasoning\":\"unfinished thought\",\"tool_calls\":[{\"index\":0,\"id\":\"incomplete\",\"function\":{\"name\":\"write\",\"arguments\":\"{\"}}]}}]}\n\n")
		default:
			fmt.Fprint(w, textSSE("Remaining answer."))
		}
	}))
	defer srv.Close()
	a, st, _ := testAgent(t, srv)
	seedContextWindow(a, "test/model", 100000)
	a.reg = tools.NewRegistry()
	executions := 0
	if err := a.reg.Register(tools.Tool{Name: "write", Run: func(context.Context, json.RawMessage) (string, error) { executions++; return "COMPLETED_ONCE", nil }}); err != nil {
		t.Fatal(err)
	}
	meta, _ := st.Create(t.TempDir(), "continuation", "test/model")
	if err := a.RunTurn(context.Background(), meta.ID, "complete this"); err != nil {
		t.Fatal(err)
	}
	if executions != 1 || len(requests) != 3 {
		t.Fatalf("executions=%d requests=%d", executions, len(requests))
	}
	last := requests[2]
	encoded, _ := json.Marshal(last)
	for _, want := range []string{"Saved partial.", "COMPLETED_ONCE", providerContinuation} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("continuation missing %q: %s", want, encoded)
		}
	}
	if strings.Contains(string(encoded), "unfinished thought") || strings.Contains(string(encoded), "incomplete") {
		t.Fatalf("unfinished metadata replayed: %s", encoded)
	}
	if last.Model != "test/model" || last.SessionID != meta.ID {
		t.Fatal("recovery changed model/session")
	}
	tr, _ := st.Load(meta.ID)
	for _, e := range tr.Entries {
		if e.CustomType == "turn_outcome" {
			t.Fatal("recovered turn marked failed")
		}
	}
}

func TestProviderBackoffCancellationStopsWithoutReconnect(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(503)
	}))
	defer srv.Close()
	a, st, _ := testAgent(t, srv)
	seedContextWindow(a, "test/model", 100000)
	meta, _ := st.Create(t.TempDir(), "cancel retry")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.SetEventHandler(func(ev Event) {
		if ev.Retry != nil && ev.Retry.Phase == RetryWaiting {
			cancel()
		}
	})
	started := time.Now()
	if err := a.RunTurn(ctx, meta.ID, "cancel wait"); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || time.Since(started) > time.Second {
		t.Fatalf("cancellation failed: requests=%d elapsed=%s", requests, time.Since(started))
	}
	tr, _ := st.Load(meta.ID)
	last := tr.Entries[len(tr.Entries)-1]
	if !strings.Contains(last.Content, "interrupted by user") || !strings.Contains(last.Content, "no output received") {
		t.Fatalf("wrong cancellation outcome: %s", last.Content)
	}
	if last.TargetID != last.ID {
		t.Fatal("cancellation before output must identify its own branch boundary")
	}
}

func TestProviderRetryClassificationAndLimit(t *testing.T) {
	for _, code := range []string{`401`, `402`, `403`, `413`, `"context_length_exceeded"`, `"invalid_request_error"`} {
		err := (providerError{Code: json.RawMessage(code), Message: "failed"}).asError("", 0, nil)
		if _, ok := providerRetryDelay(err, 0); ok {
			t.Fatalf("permanent error retried: %s", code)
		}
	}
	for _, code := range []string{`502`, `503`, `"server_error"`} {
		err := (providerError{Code: json.RawMessage(code), Message: "failed"}).asError("", 0, nil)
		if delay, ok := providerRetryDelay(err, 0); !ok || delay != time.Second {
			t.Fatalf("temporary error not retried: %s", code)
		}
		if _, ok := providerRetryDelay(err, 2); ok {
			t.Fatal("third reconnect allowed")
		}
	}
	// A rate limit waits longer than a dropped connection: the window has to
	// reset before a reconnect can succeed.
	for _, code := range []string{`429`, `"rate_limit_exceeded"`} {
		err := (providerError{Code: json.RawMessage(code), Message: "failed"}).asError("", 0, nil)
		if delay, ok := providerRetryDelay(err, 0); !ok || delay != 5*time.Second {
			t.Fatalf("rate limit not retried with its longer wait: %s", code)
		}
		if delay, ok := providerRetryDelay(err, 1); !ok || delay != time.Minute {
			t.Fatalf("rate limit second wait wrong: %s", code)
		}
		if _, ok := providerRetryDelay(err, 2); ok {
			t.Fatal("third reconnect allowed")
		}
	}
	if _, ok := providerRetryDelay(errors.New("invalid stream"), 0); ok {
		t.Fatal("unclassified error retried")
	}
	now := time.Now().UTC().Truncate(time.Second)
	if got := retryAfter(now.Add(5*time.Second).Format(http.TimeFormat), now); got != 5*time.Second {
		t.Fatalf("Retry-After date=%s", got)
	}
}

func TestHTTPRateLimitUsesProviderTiming(t *testing.T) {
	for _, tc := range []struct {
		name       string
		retryAfter string
		reset      time.Duration
		want       time.Duration
	}{
		{name: "only reset", reset: 50 * time.Second, want: 50 * time.Second},
		{name: "short retry after on last attempt", retryAfter: "2", want: 2 * time.Second},
		{name: "later reset wins", retryAfter: "2", reset: 50 * time.Second, want: 50 * time.Second},
		{name: "later retry after wins", retryAfter: "70", reset: 50 * time.Second, want: 70 * time.Second},
		{name: "expired reset falls back", reset: -time.Minute, want: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				if tc.reset != 0 {
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(tc.reset).UnixMilli(), 10))
				}
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"code":429,"message":"Provider returned error"}}`)
			}))
			defer srv.Close()
			a, _, _ := testAgent(t, srv)
			_, err := a.sys.stream(context.Background(), chatRequest{Model: "test/model", SessionID: "fixture"}, nil, nil)
			if delay, ok := providerRetryDelay(err, 1); !ok || delay.Round(time.Second) != tc.want {
				t.Fatalf("wanted last retry in %s, got %s (retry=%t, provider error=%v)", tc.want, delay, ok, err)
			}
		})
	}
}

func TestProviderErrorTimingAcrossHTTPAndSSE(t *testing.T) {
	now := time.Now().UTC()
	shortReset := now.Add(12 * time.Second)
	longReset := now.Add(4 * time.Hour)
	bodyReset := fmt.Sprintf(`{"headers":{"x-ratelimit-reset":%q,"Retry-After":false}}`, strconv.FormatInt(shortReset.UnixMilli(), 10))
	for _, tc := range []struct {
		name, metadata, retryAfter, message string
		status                              int
		sse                                 bool
		reset                               time.Time
		want                                time.Duration
	}{
		{name: "HTTP body reset with malformed Retry-After", status: 429, metadata: bodyReset, retryAfter: "invalid", want: 12 * time.Second},
		{name: "SSE body reset", status: 429, sse: true, metadata: bodyReset, want: 12 * time.Second},
		{name: "HTTP header takes precedence", status: 429, metadata: bodyReset, retryAfter: "3", want: 3 * time.Second},
		{name: "SSE overload waits for Retry-After only", status: 503, sse: true, retryAfter: "120", reset: longReset, want: 120 * time.Second},
		{name: "SSE overload uses body fallback", status: 503, sse: true, metadata: `{"headers":{"retry-after":"7"}}`, retryAfter: "0", want: 7 * time.Second},
		{name: "503 retries at three minutes", status: 503, retryAfter: "180", want: 3 * time.Minute},
		{name: "503 stops above three minutes", status: 503, retryAfter: "181", message: "Retry after "},
		{name: "in-flight 402 stops at provider time", status: 402, sse: true, metadata: fmt.Sprintf(`{"limit_source":"openrouter_in_flight_budget","headers":{"Retry-After":%q}}`, longReset.Format(http.TimeFormat)), message: "Retry after " + longReset.Format("2006-01-02 15:04:05 UTC")},
		{name: "long HTTP reset ends the request", status: 429, reset: longReset, message: longReset.Format("2006-01-02 15:04:05 UTC")},
		{name: "long SSE body reset ends the request", status: 429, sse: true, metadata: fmt.Sprintf(`{"headers":{"x-ratelimit-reset":%q}}`, strconv.FormatInt(longReset.UnixMilli(), 10)), message: longReset.Format("2006-01-02 15:04:05 UTC")},
		{name: "daily source skips even a short wait", status: 429, metadata: `{"limit_source":"openrouter_free_tier_daily"}`, reset: shortReset, message: shortReset.Format("2006-01-02 15:04:05 UTC")},
		{name: "per-day reason skips fallback", status: 429, sse: true, metadata: `{"reason":"per_day"}`, message: "daily request limit"},
		{name: "temporary HTTP 402", status: 402, metadata: `{"limit_source":"openrouter_in_flight_budget","reason":"in_flight_budget_exhausted"}`, retryAfter: "4", want: 4 * time.Second, message: "request budget is temporarily full"},
		{name: "temporary SSE 402 uses body timing", status: 402, sse: true, metadata: `{"limit_source":"openrouter_in_flight_budget","headers":{"Retry-After":"4"}}`, want: 4 * time.Second, message: "request budget is temporarily full"},
		{name: "temporary HTTP 402 without timing", status: 402, metadata: `{"limit_source":"openrouter_in_flight_budget"}`, message: "request budget is temporarily full"},
		{name: "credits 402", status: 402, metadata: `{"limit_source":"openrouter_credits"}`, retryAfter: "4"},
		{name: "key-limit 402", status: 402, metadata: `{"limit_source":"openrouter_key_limit"}`, retryAfter: "4"},
		{name: "402 with only a reason", status: 402, metadata: `{"reason":"in_flight_budget_exhausted","error_type":"rate_limit_exceeded"}`, retryAfter: "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metadata := tc.metadata
			if metadata == "" {
				metadata = "{}"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", tc.retryAfter)
				if !tc.reset.IsZero() {
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(tc.reset.UnixMilli(), 10))
				}
				body := fmt.Sprintf(`{"error":{"code":%d,"message":"synthetic provider error","metadata":%s}}`, tc.status, metadata)
				if tc.sse {
					fmt.Fprintf(w, "data: %s\n\n", body)
				} else {
					w.WriteHeader(tc.status)
					fmt.Fprint(w, body)
				}
			}))
			defer srv.Close()
			a, _, _ := testAgent(t, srv)
			_, err := a.sys.stream(context.Background(), chatRequest{Model: "test/model", SessionID: "fixture"}, nil, nil)
			if err == nil || tc.message != "" && !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("provider error %v, want %q", err, tc.message)
			}
			delay, retry := providerRetryDelay(err, 0)
			if retry != (tc.want > 0) || delay.Round(time.Second) != tc.want {
				t.Fatalf("delay %s, retry=%t, want %s (provider error: %v)", delay, retry, tc.want, err)
			}
		})
	}
}

func TestRateLimitRetriesRenewAfterToolBatch(t *testing.T) {
	// Keep the same two-attempt allowance while avoiding wall-clock backoff.
	wait := rateLimitWaits
	rateLimitWaits = [providerRetryLimit]time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { rateLimitWaits = wait })

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch requests.Add(1) {
		case 1, 2, 4, 5:
			w.WriteHeader(http.StatusTooManyRequests)
		case 3:
			fmt.Fprint(w, toolCallSSE("record", "read", "{}"))
		case 6:
			fmt.Fprint(w, textSSE("recovered again"))
		default:
			t.Error("unexpected provider request")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	a, st, out := testAgent(t, srv)
	seedContextWindow(a, "test/model", 100000)
	a.reg = tools.NewRegistry()
	reads := 0
	if err := a.reg.Register(tools.Tool{Name: "read", Run: func(context.Context, json.RawMessage) (string, error) {
		reads++
		return "recorded once", nil
	}}); err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "retry across tool batches", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RunTurn(context.Background(), meta.ID, "check"); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 6 || reads != 1 || !strings.Contains(out.String(), "recovered again") {
		t.Fatalf("wanted six requests, one tool run and a recovered answer, got %d requests, %d tool runs, %q", requests.Load(), reads, out.String())
	}
}

func TestNumericBadRequestPreservesContextClassification(t *testing.T) {
	err := (providerError{Code: json.RawMessage(`400`), Message: "context length exceeded"}).asError("", 0, nil)
	var limit *contextLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("generic HTTP code hid context rejection: %v", err)
	}
	if _, retry := providerRetryDelay(err, 0); retry {
		t.Fatal("context limit treated as connection failure")
	}
}

func TestStreamCutInsideEvent(t *testing.T) {
	const prefix = "data: {\"choices\":[{\"delta\":{\"content\":\"saved\"}}]}\n\n"
	const cut = "data: {\"choices\":[{\"delta\":{\"content\":\"unfinished"
	for _, tc := range []struct {
		tail  string
		retry bool
	}{{cut, true}, {"data: [DO", true}, {cut + "\n\n", false}, {"data: {bad}", false}} {
		srv := fakeOpenRouter(t, 200, prefix+tc.tail)
		a, _, _ := testAgent(t, srv)
		turn, err := a.sys.stream(context.Background(), chatRequest{Model: "test/model", SessionID: "fixture", Messages: []chatMessage{{Role: "system", Content: "non-programmer"}}}, nil, nil)
		_, retry := providerRetryDelay(err, 0)
		if err == nil || turn == nil || turn.Text != "saved" || retry != tc.retry {
			t.Fatalf("tail %q: partial=%+v retry=%t err=%v", tc.tail, turn, retry, err)
		}
	}
}

func TestOutputLimitWithoutDoneDoesNotReconnect(t *testing.T) {
	for _, finish := range []string{"length", "content_filter"} {
		srv := fakeOpenRouter(t, 200, fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":%q}]}\n\n", finish))
		a, _, _ := testAgent(t, srv)
		_, err := a.sys.stream(context.Background(), chatRequest{Model: "test/model", SessionID: "fixture", Messages: []chatMessage{{Role: "system", Content: "non-programmer"}}}, nil, nil)
		if err == nil {
			t.Fatal("limited stream accepted")
		}
		if _, retry := providerRetryDelay(err, 0); retry {
			t.Fatalf("%s retried as a disconnect", finish)
		}
	}
}

func TestProviderStatusTracksRecovery(t *testing.T) {
	for _, mode := range []string{"text", "reasoning", "tool", "empty", "failure"} {
		t.Run(mode, func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if requests == 1 {
					w.WriteHeader(503)
					return
				}
				switch mode {
				case "reasoning":
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"resumed thought\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				case "tool":
					if requests == 2 {
						fmt.Fprint(w, toolCallSSE("once", "read", `{}`))
					} else {
						fmt.Fprint(w, textSSE("done"))
					}
				case "empty":
					fmt.Fprint(w, textSSE(""))
				case "failure":
					w.WriteHeader(401)
				default:
					fmt.Fprint(w, textSSE("resumed answer"))
				}
			}))
			defer srv.Close()
			a, st, _ := testAgent(t, srv)
			seedContextWindow(a, "test/model", 100000)
			a.reg = tools.NewRegistry()
			_ = a.reg.Register(tools.Tool{Name: "read", Run: func(context.Context, json.RawMessage) (string, error) { return "read result", nil }})
			var phases []RetryPhase
			a.SetEventHandler(func(ev Event) {
				if ev.Kind == EventProviderStatus {
					if ev.Retry == nil {
						phases = append(phases, 0) // Cleared without success.
						return
					}
					if ev.Retry.Cause != RetryProvider || ev.Retry.Attempt != 1 || ev.Retry.Limit != 2 || ev.Retry.RetryAt.IsZero() {
						t.Errorf("wrong recovery details: %+v", ev.Retry)
					}
					phases = append(phases, ev.Retry.Phase)
				}
				if ev.Kind == EventChunk || ev.Kind == EventReasoning || ev.Kind == EventToolCall || ev.Kind == EventTurnDone {
					if len(phases) == 0 || phases[len(phases)-1] != RetryRecovered {
						t.Errorf("missing confirmation before event %v: %v", ev.Kind, phases)
					}
				}
			})
			meta, _ := st.Create(t.TempDir(), "status", "test/model")
			err := a.RunTurn(context.Background(), meta.ID, "recover")
			if (err != nil) != (mode == "failure") {
				t.Fatalf("unexpected result: %v", err)
			}
			want := []RetryPhase{RetryWaiting, RetryAttempting, RetryRecovered}
			if mode == "failure" {
				want[2] = 0
			}
			if !reflect.DeepEqual(phases, want) {
				t.Fatalf("recovery states = %v, want %v", phases, want)
			}
		})
	}
}

func TestCacheComparisonIncludesFailedRequest(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("one"),
		`data: {"error":{"code":400,"message":"invalid"},"usage":{"prompt_tokens":42}}`,
		textSSE("three")}, &reqs)
	a, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "cache", "first")
	if err != nil {
		t.Fatal(err)
	}
	for i, model := range []string{"first", "second", "first"} {
		if _, err := a.SwitchModel(meta.ID, model); err != nil {
			t.Fatal(err)
		}
		if err := a.RunTurn(context.Background(), meta.ID, "next"); (err != nil) != (i == 1) {
			t.Fatalf("unexpected result on request %d: %v", i+1, err)
		}
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var failed string
	var saved cacheBaseline
	for _, e := range tr.Entries {
		if e.CustomType == "turn_outcome" {
			failed = e.ID
		}
		if e.ID == tr.TipID() {
			if err := json.Unmarshal(e.RawResponse, &saved); err != nil {
				t.Fatal(err)
			}
		}
	}
	if failed == "" || saved.Trace == nil || saved.Trace.PreviousID != failed || saved.Trace.Prefix != "settings" {
		t.Fatalf("comparison skipped model change on failed request: %+v", saved.Trace)
	}
}
