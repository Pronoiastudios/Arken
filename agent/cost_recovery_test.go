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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/session"
)

func TestGenerationCostUsesOpenRouterRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       time.Duration
	}{
		{name: "rate-limit reset", status: 429, want: 12 * time.Second},
		{name: "temporary 402", status: 402, want: 2 * time.Second, body: `{"error":{"metadata":{"limit_source":"openrouter_in_flight_budget"}}}`},
		{name: "permanent 402", status: 402, body: `{"error":{"metadata":{"limit_source":"openrouter_credits"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "2")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(12*time.Second).UnixMilli(), 10))
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			a, _, _ := testAgent(t, srv)
			_, retry, err := a.sys.generationCost(context.Background(), "gen-fixture")
			if err == nil || retry != (tc.want > 0) {
				t.Fatalf("retry=%t, error=%v, expected delay %s", retry, err, tc.want)
			}
			var temporary *transientProviderError
			if retry && (!errors.As(err, &temporary) || temporary.retryAfter.Round(time.Second) != tc.want) {
				t.Fatalf("incorrect provider wait, want %s: %#v", tc.want, temporary)
			}
		})
	}
}

func waitCostCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("accounting condition did not settle")
}

func TestCostRecoverySurvivesCancelQueuePermissionAndStorageFailure(t *testing.T) {
	var posts, gets atomic.Int32
	releaseCost, releaseStorage := make(chan struct{}), make(chan struct{})
	storageLookup := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/generation" {
			if r.Header.Get("Authorization") != "Bearer test-key" {
				t.Error("accounting request lost authentication")
			}
			id := r.URL.Query().Get("id")
			if id == "gen-storage" {
				storageLookup <- struct{}{}
				select {
				case <-releaseStorage:
				case <-r.Context().Done():
					return
				}
			} else {
				if id != "gen-canceled" {
					t.Errorf("unexpected generation lookup %q", id)
				}
				if gets.Add(1) == 1 {
					http.NotFound(w, r) // Accounting is not finalized yet.
					return
				}
				select {
				case <-releaseCost:
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprintf(w, `{"data":{"id":%q,"cancelled":true,"total_cost":0.02}}`, id)
			return
		}
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if posts.Add(1) == 1 {
			fmt.Fprint(w, "data: {\"id\":\"gen-canceled\",\"choices\":[{\"delta\":{\"content\":\"saved partial reply\"}}]}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, strings.Replace(toolCallSSE("waiting-tool", "bash", `{"command":"exit 99"}`), `"prompt_tokens":5`, `"cost":0,"prompt_tokens":5`, 1))
	}))
	t.Cleanup(srv.Close)
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "accounting lifecycle")
	s := NewService(a)
	t.Cleanup(func() { _ = s.Shutdown() })
	ch := s.Events(meta.ID)
	if err := s.Send(meta.ID, "first"); err != nil {
		t.Fatal(err)
	}
	chunk := waitForEvent(t, ch, EventChunk, 3*time.Second)
	if err := s.Send(meta.ID, "queued tool request"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	s.CancelTurn(meta.ID, chunk.TurnID)
	done := waitForEvent(t, ch, EventTurnDone, time.Second)
	if !done.Canceled || time.Since(start) >= time.Second {
		t.Fatal("cost lookup delayed cancellation")
	}
	permission := waitForEvent(t, ch, EventPermission, 3*time.Second)
	before, _ := st.Load(meta.ID)
	if accounting := session.TranscriptCost(before); len(accounting.Missing) != 1 {
		t.Fatalf("missing charge was hidden: %+v", accounting)
	}
	close(releaseCost)
	waitCostCondition(t, func() bool {
		tr, err := st.Load(meta.ID)
		return err == nil && session.TranscriptCost(tr).Total == 0.02 && len(session.TranscriptCost(tr).Missing) == 0
	})
	after, _ := st.Load(meta.ID)
	if after.TipID() != before.TipID() || !s.TurnActive(meta.ID, permission.TurnID) {
		t.Fatal("recovery moved the leaf or disturbed the queued permission wait")
	}
	if gets.Load() != 2 || posts.Load() != 2 || after.Entries[1].Message.Text != "saved partial reply" {
		t.Fatal("recovery lost partial output, repeated model work, or skipped delayed accounting")
	}
	cache, _ := SessionCacheEvidence(st, meta.ID)
	if cache.Unknown != 2 { // The partial call and the tool call, not the recovery record.
		t.Fatalf("cost lookup invented a cache measurement: %+v", cache)
	}
	s.CancelTurn(meta.ID, permission.TurnID)
	if s.ApprovePermission(meta.ID, permission.TurnID, "bash", EnableYolo, permission.Reply) {
		t.Fatal("recovery let a canceled permission grant authority")
	}
	waitForEvent(t, ch, EventTurnDone, 3*time.Second)
	waitCostCondition(t, func() bool { active, _, _ := s.CostRecoveryStatus(meta.ID); return !active })

	// A recovered-cost write failure must keep queued work behind the same
	// durable-storage barrier as an ordinary turn failure.
	if err := st.Append(meta.ID, session.Entry{Type: session.EntryProviderUsage, ID: "storage-cost", RawResponse: json.RawMessage(`{"generation_id":"gen-storage","partial":true}`)}); err != nil {
		t.Fatal(err)
	}
	op := s.BeginMaintenance(meta.ID)
	if op == nil {
		t.Fatal("maintenance did not reserve the idle lane")
	}
	t.Cleanup(func() { op.Finish(context.Canceled, "") })
	if err := s.Send(meta.ID, "retained behind storage failure"); err != nil {
		t.Fatal(err)
	}
	s.ReconcileCosts(meta.ID)
	select {
	case <-storageLookup:
	case <-time.After(3 * time.Second):
		t.Fatal("storage fixture was not looked up")
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(path+".saved", path) })
	close(releaseStorage)
	waitCostCondition(t, func() bool { _, _, err := s.CostRecoveryStatus(meta.ID); return errors.Is(err, ErrUnsaved) })
	if op.Context.Err() == nil {
		t.Fatal("uncertain accounting write did not cancel maintenance")
	}
	op.Finish(context.Canceled, "")
	if s.QueueDepth(meta.ID) != 1 || posts.Load() != 2 || s.Send(meta.ID, "must refuse") == nil {
		t.Fatal("accounting storage failure promoted or accepted new work")
	}
	if !errors.Is(s.Shutdown(), ErrUnsaved) {
		t.Fatal("shutdown hid the accounting storage failure")
	}
}

func TestGenerationCostRequiresMatchingReportedCharge(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		known      bool
		retry      bool
	}{
		{"free", `{"data":{"id":"gen-test","total_cost":0}}`, 200, true, false},
		{"not-ready", `{"data":{"id":"gen-test","total_cost":null}}`, 200, false, true},
		{"wrong-id", `{"data":{"id":"gen-other","total_cost":1}}`, 200, false, true},
		{"negative", `{"data":{"id":"gen-test","total_cost":-1}}`, 200, false, false},
		{"not-found", `{}`, 404, false, true},
		{"unauthorized", `{}`, 401, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			s := &streamer{baseURL: srv.URL, apiKey: "test-key", client: srv.Client()}
			cost, retry, err := s.generationCost(context.Background(), "gen-test")
			if (err == nil) != tc.known || retry != tc.retry || (tc.known && cost != 0) {
				t.Fatalf("cost=%v retry=%v err=%v", cost, retry, err)
			}
		})
	}
}

func TestCostRecoveryRetriesOnResumeAndDoesNotDelayShutdown(t *testing.T) {
	var ready atomic.Bool
	var gets atomic.Int32
	lookup := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if !ready.Load() {
			lookup <- struct{}{}
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"data":{"id":"gen-summary","cancelled":true,"total_cost":0}}`)
	}))
	t.Cleanup(srv.Close)
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "resume accounting")
	if err := st.AppendToBranch(meta.ID, session.Entry{Type: session.EntryMessage, ID: "user", Message: &session.MessagePayload{Role: "user", Text: "saved question"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.recordProviderUsage(meta.ID, "user", json.RawMessage(`{"generation_id":"gen-summary","partial":true,"usage":{"input":10}}`), "summary-hash"); err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	t.Cleanup(func() { _ = s.Shutdown() })
	s.ReconcileCosts(meta.ID)
	select {
	case <-lookup:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup did not start")
	}
	ended := make(chan error, 1)
	go func() { ended <- s.Shutdown() }()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown waited for unfinished accounting")
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ready.Store(true)
	reopened := NewService(a)
	defer reopened.Shutdown()
	reopened.ReconcileCosts(meta.ID)
	waitCostCondition(t, func() bool {
		tr, err := st.Load(meta.ID)
		return err == nil && len(session.TranscriptCost(tr).Missing) == 0
	})
	after, _ := os.ReadFile(path)
	tr, _ := st.Load(meta.ID)
	if !strings.HasPrefix(string(after), string(original)) || tr.TipID() != "user" || gets.Load() != 2 {
		t.Fatal("resume rewrote history, selected accounting, or repeated lookup")
	}
	usage, _ := SessionUsage(st, meta.ID)
	if usage.FreshInput != 10 {
		t.Fatalf("cost-only recovery changed token accounting: %+v", usage)
	}
	if err := reopened.Shutdown(); err != nil {
		t.Fatal(err)
	}
	third := NewService(a)
	third.ReconcileCosts(meta.ID)
	waitCostCondition(t, func() bool { active, _, _ := third.CostRecoveryStatus(meta.ID); return !active })
	if err := third.Shutdown(); err != nil || gets.Load() != 2 {
		t.Fatal("known zero charge was looked up again after resume")
	}
}
