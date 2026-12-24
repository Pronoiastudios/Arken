package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/session"
)

func TestViewportEmptyFailedStreamPreservesAccountingWithoutFakeAnswer(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "data: {\"id\":\"connected-empty\",\"choices\":[{\"delta\":{}}]}\n\n")
	a, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "empty stream")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	if err := s.Send(meta.ID, "empty provider failure"); err != nil {
		t.Fatal(err)
	}
	waitForEvent(t, s.Events(meta.ID), EventError, 5*time.Second)
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := tr.Entries[len(tr.Entries)-1]
	if len(tr.Entries) != 4 || last.CustomType != "turn_outcome" || last.Message != nil ||
		tr.Entries[1].Type != session.EntryProviderUsage || tr.Entries[2].Type != session.EntryProviderUsage {
		t.Fatalf("invented an answer or lost outcome: %+v", tr.Entries)
	}
	var raw struct {
		Partial bool `json:"partial"`
	}
	if json.Unmarshal(last.RawResponse, &raw) != nil || !raw.Partial {
		t.Fatal("connected empty stream lost unknown-usage metadata")
	}
}

func TestViewportCancelPreservesPartialBeforeQueuedPromotion(t *testing.T) {
	var calls atomic.Int32
	requests := make(chan string, 2)
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"partial thought\",\"content\":\"partial answer\"}}]}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-stop:
			}
			return
		}
		fmt.Fprint(w, textSSE("second complete"))
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "cancel fixture")
	s := NewService(a)
	ch := s.Events(meta.ID)
	if err := s.Send(meta.ID, "first prompt"); err != nil {
		t.Fatal(err)
	}
	started := waitForEvent(t, ch, EventTurnStarted, 5*time.Second)
	waitForEvent(t, ch, EventChunk, 5*time.Second)
	if err := s.Send(meta.ID, "queued prompt"); err != nil {
		t.Fatal(err)
	}
	s.CancelTurn(meta.ID, started.TurnID)
	firstDone := waitForEvent(t, ch, EventTurnDone, 5*time.Second)
	secondDone := waitForEvent(t, ch, EventTurnDone, 5*time.Second)
	if firstDone.TurnID != started.TurnID || secondDone.TurnID == firstDone.TurnID {
		t.Fatal("completion lost owning turn")
	}
	if !firstDone.Canceled || secondDone.Canceled {
		t.Fatal("completion lost cancellation status across queued turns")
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := session.ContextEntries(tr)
	if err != nil {
		t.Fatal(err)
	}
	partial, outcome, next := -1, -1, -1
	for i, e := range entries {
		if e.Message != nil && e.Message.Text == "partial answer" {
			partial = i
			if len(e.Parts) != 2 {
				t.Fatalf("missing ordered parts %+v", e.Parts)
			}
		}
		if e.CustomType == "turn_outcome" {
			outcome = i
		}
		if e.Message != nil && e.Message.Text == "queued prompt" {
			next = i
		}
	}
	if partial < 0 || outcome <= partial || next <= outcome {
		t.Fatalf("unsafe settlement order: partial=%d outcome=%d next=%d", partial, outcome, next)
	}
	if entries[outcome].TargetID != entries[partial].ID {
		t.Fatal("cancellation lost the exact interrupted reply")
	}
	<-requests
	secondRequest := <-requests
	if !strings.Contains(secondRequest, "partial answer") || !strings.Contains(secondRequest, "interrupted by user") {
		t.Fatalf("next context lost interruption: %s", secondRequest)
	}
	if strings.Contains(secondRequest, `"reasoning":"partial thought"`) {
		t.Fatal("partial provider reasoning replayed as complete metadata")
	}
}

func TestViewportStartupCancellationIsOwnedBeforeGoroutine(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, textSSE("unexpected")) }))
	defer srv.Close()
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "startup cancel")
	s := NewService(a)
	msg := queuedMsg{sessID: meta.ID, text: "cancel before startup"}
	s.mu.Lock()
	s.activateLocked(&msg)
	s.mu.Unlock()
	s.CancelTurn(meta.ID, msg.id)
	s.start(msg)
	waitForEvent(t, s.Events(meta.ID), EventTurnDone, 5*time.Second)
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || len(tr.Entries) != 2 || tr.Entries[1].CustomType != "turn_outcome" {
		t.Fatalf("startup cancellation lost: calls=%d entries=%+v", calls.Load(), tr.Entries)
	}
}

func TestViewportOrderlyExitSettlesPartialWithoutStartingQueue(t *testing.T) {
	var calls atomic.Int32
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"saved on exit\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "exit fixture")
	s := NewService(a)
	if err := s.Send(meta.ID, "first"); err != nil {
		t.Fatal(err)
	}
	waitForEvent(t, s.Events(meta.ID), EventChunk, 5*time.Second)
	if err := s.Send(meta.ID, "not executed on exit"); err != nil {
		t.Fatal(err)
	}
	// Saturate the presentation channel to prove exit does not depend on an
	// already-closed UI draining it. These are not conversation facts.
	s.mu.Lock()
	ch := s.eventChannelLocked(meta.ID)
	s.mu.Unlock()
	for len(ch) < cap(ch) {
		ch <- Event{Kind: EventNotice}
	}
	ended := make(chan error, 1)
	go func() { ended <- s.Shutdown() }()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("exit blocked on presentation events")
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries) != 3 || tr.Entries[1].Message.Text != "saved on exit" || tr.Entries[2].CustomType != "turn_outcome" {
		t.Fatalf("exit lost partial: %+v", tr.Entries)
	}
	if calls.Load() != 1 || s.QueueDepth(meta.ID) != 1 || s.IsAnyBusy() {
		t.Fatal("exit promoted queued work or did not settle")
	}
	if s.Send(meta.ID, "late") == nil || s.Shutdown() != nil {
		t.Fatal("shutdown not closed/idempotent")
	}
}

func TestViewportExpiredPermissionCannotGrantToNextTurn(t *testing.T) {
	srv := fakeOpenRouter(t, 200, toolCallSSE("gated", "bash", `{"command":"exit 99"}`))
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "permission cancel")
	s := NewService(a)
	ch := s.Events(meta.ID)
	if err := s.Send(meta.ID, "ask for a tool"); err != nil {
		t.Fatal(err)
	}
	permission := waitForEvent(t, ch, EventPermission, 5*time.Second)
	s.CancelTurn(meta.ID, permission.TurnID)
	if s.ApprovePermission(meta.ID, permission.TurnID, "bash", EnableYolo, permission.Reply) {
		t.Fatal("expired request approved")
	}
	waitForEvent(t, ch, EventTurnDone, 5*time.Second)
	s.permMu.Lock()
	granted := s.grants[meta.ID]["bash"]
	s.permMu.Unlock()
	if granted || s.Yolo(meta.ID) {
		t.Fatal("canceled permission granted authority to future work")
	}
	select {
	case <-permission.Done:
	default:
		t.Fatal("permission wait remained active")
	}
}

func TestViewportStorageFailureKeepsQueueAndBlocksNextExecution(t *testing.T) {
	finish := make(chan struct{})
	stop := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"received but not saved\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-stop:
			return
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "storage failure")
	s := NewService(a)
	ch := s.Events(meta.ID)
	if err := s.Send(meta.ID, "first"); err != nil {
		t.Fatal(err)
	}
	waitForEvent(t, ch, EventChunk, 5*time.Second)
	if err := s.Send(meta.ID, "queued"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	if err := os.Rename(path, path+".preserved"); err != nil {
		t.Fatal(err)
	}
	close(finish)
	ev := waitForEvent(t, ch, EventError, 5*time.Second)
	if !ev.Unsaved || s.QueueDepth(meta.ID) != 1 || s.IsBusy(meta.ID) {
		t.Fatalf("unsafe storage failure: %+v depth=%d", ev, s.QueueDepth(meta.ID))
	}
	if err := s.Send(meta.ID, "must not start"); err == nil {
		t.Fatal("new send bypassed unsaved-state block")
	}
	if calls.Load() != 1 {
		t.Fatalf("started %d provider requests", calls.Load())
	}
	if err := os.Rename(path+".preserved", path); err != nil {
		t.Fatal(err)
	}
}

func TestViewportInterleavingPartsRoundTrip(t *testing.T) {
	sse := ""
	for _, delta := range []string{`{"content":"A1"}`, `{"reasoning":"R1"}`, `{"content":"A2"}`, `{"reasoning":"R2"}`} {
		sse += "data: {\"choices\":[{\"delta\":" + delta + "}]}\n\n"
	}
	sse += "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	srv := fakeOpenRouter(t, 200, sse)
	a, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "ordered")
	var ids []string
	a.SetEventHandler(func(ev Event) {
		if ev.Kind == EventChunk || ev.Kind == EventReasoning {
			ids = append(ids, fmt.Sprintf("%s/%d", ev.MessageID, ev.Part))
		}
	})
	if err := a.RunTurn(context.Background(), meta.ID, "test order"); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	e := tr.Entries[1]
	if len(e.Parts) != 4 || e.Message.Text != "A1A2" {
		t.Fatalf("lost ordered segments %+v", e)
	}
	for i, p := range e.Parts {
		if ids[i] != fmt.Sprintf("%s/%d", e.ID, i) || p.End-p.Start != 2 {
			t.Fatalf("segment identity drift %+v %v", e.Parts, ids)
		}
	}
}
