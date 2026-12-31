package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"harness/session"
)

// Catches early injection between calls, duplicate consumption, lost attachments,
// normalized replay and accidentally starting a fresh accounting/compaction turn.
func TestSteeringAfterWholeBatch(t *testing.T) {
	requests := make(chan chatRequest, 4)
	release := make(chan struct{})
	n := 0
	args := `{ "path" : "missing-steering-fixture" }`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req chatRequest
		json.NewDecoder(r.Body).Decode(&req)
		requests <- req
		n++
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			<-release
			delta := map[string]any{"reasoning_details": []any{map[string]any{"type": "reasoning.encrypted", "data": "opaque-fixture", "index": 0}}, "tool_calls": []any{
				map[string]any{"index": 0, "id": "one", "function": map[string]any{"name": "read", "arguments": args}},
				map[string]any{"index": 1, "id": "two", "function": map[string]any{"name": "read", "arguments": args}},
			}}
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta}}})
			w.Write([]byte("data: " + string(b) + "\n" + `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\ndata: [DONE]\n"))
		} else {
			w.Write([]byte(textSSE("done")))
		}
	}))
	defer srv.Close()
	defer close(release) // unblock the handler before closing the server on assertion failure
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "steering")
	svc := NewService(ag)
	defer svc.Shutdown()
	svc.Send(meta.ID, "original task")
	first := <-requests
	turn := svc.ActiveTurnID(meta.ID)
	if err := ag.AttachImage(meta.ID, writeTestPNG(t, t.TempDir())); err != nil {
		t.Fatal(err)
	}
	svc.Send(meta.ID, "steer café\n  exactly", "other/model")
	item := svc.QueuedMessages(meta.ID)[0]
	if err := svc.ToggleQueuedSteering(meta.ID, item.ID); err == nil || svc.QueuedMessages(meta.ID)[0].Steering {
		t.Fatal("steering accepted a message submitted for a different model")
	}
	if _, err := svc.BeginQueuedEdit(meta.ID, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishQueuedEdit(meta.ID, item.ID, &item.Text, first.Model); err != nil {
		t.Fatal(err)
	}
	if err := svc.ToggleQueuedSteering(meta.ID, item.ID); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
	next := <-requests
	if next.SessionID != first.SessionID || !reflect.DeepEqual(next.Tools, first.Tools) || !reflect.DeepEqual(next.Messages[:len(first.Messages)], first.Messages) {
		t.Fatal("steering changed request prefix")
	}
	roles := []string{}
	for _, m := range next.Messages[len(first.Messages):] {
		roles = append(roles, m.Role)
	}
	if !reflect.DeepEqual(roles, []string{"assistant", "tool", "tool", "user"}) {
		t.Fatalf("batch order: %v", roles)
	}
	replay := next.Messages[len(first.Messages)]
	raw, _ := json.Marshal(replay)
	if replay.ToolCalls[0].Function.Arguments != args || !strings.Contains(string(raw), "opaque-fixture") {
		t.Fatalf("replay changed: %s", raw)
	}
	if svc.QueueDepth(meta.ID) != 0 {
		t.Fatal("steering remained queued")
	}
	tr, _ := st.Load(meta.ID)
	count := 0
	for _, e := range tr.Entries {
		if e.ID == item.ID {
			count++
			if e.TurnID != turn || e.Message.Text != item.Text || len(e.Message.Images) != 1 {
				t.Fatalf("lost steering identity or image: %+v", e)
			}
			if _, err := os.Stat(e.Message.Images[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if count != 1 {
		t.Fatalf("steering saved %d times", count)
	}
}

func TestSteeringHoldCancelAndStorageFailure(t *testing.T) {
	ag, st, _ := testAgent(t, &httptest.Server{URL: "http://unused.invalid"})
	meta, _ := st.Create(t.TempDir(), "held steering")
	svc := NewService(ag)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.runningSess, svc.runningTurn, svc.turnDone = meta.ID, "original", ctx.Done()
	image := writeTestPNG(t, t.TempDir())
	svc.enqueueLocked(queuedMsg{id: "steer", sessID: meta.ID, text: "original text", images: []string{image}})
	svc.ToggleQueuedSteering(meta.ID, "steer")
	svc.BeginQueuedEdit(meta.ID, "steer")
	if parent, err := svc.injectQueued(ctx, meta.ID, "original", "missing"); err != nil || parent != "missing" {
		t.Fatal("editing hold bypassed")
	}
	edited := "edited text"
	svc.runningModel = "active"
	svc.FinishQueuedEdit(meta.ID, "steer", &edited, "different")
	if parent, err := svc.injectQueued(ctx, meta.ID, "original", "missing"); err != nil || parent != "missing" || svc.QueueDepth(meta.ID) != 1 {
		t.Fatal("an edit after arming bypassed the steering model check")
	}
	if _, err := svc.BeginQueuedEdit(meta.ID, "steer"); err != nil {
		t.Fatal(err)
	}
	svc.FinishQueuedEdit(meta.ID, "steer", &edited, "active")
	if err := svc.ToggleQueuedSteering(meta.ID, "steer"); err != nil {
		t.Fatal(err)
	}
	// Cancellation must leave armed input queued, even at the batch boundary.
	canceled, stop := context.WithCancel(ctx)
	stop()
	if _, err := svc.injectQueued(canceled, meta.ID, "original", "missing"); err != nil || svc.QueueDepth(meta.ID) != 1 {
		t.Fatal("cancellation consumed steering")
	}
	// A regular file in place of the storage directory forces an append error.
	dir := st.Dir
	st.Dir = image
	if _, err := svc.injectQueued(ctx, meta.ID, "original", "missing"); err == nil {
		t.Fatal("expected storage failure")
	}
	if svc.QueueDepth(meta.ID) != 1 || !svc.QueuedMessages(meta.ID)[0].Held || svc.blocked[meta.ID] != nil {
		t.Fatal("pre-write failure must hold only the steering prompt")
	}
	if _, err := os.Stat(image); err != nil {
		t.Fatal("failed save deleted attachment")
	}
	st.Dir = dir
	cancel()
	if _, err := svc.injectQueued(ctx, meta.ID, "original", "missing"); err != nil {
		t.Fatal("canceled turn attempted injection")
	}
	if svc.QueuedMessages(meta.ID)[0].Text != edited {
		t.Fatal("lost edited text")
	}
	if err := svc.Shutdown(); err != nil {
		t.Fatalf("recoverable failure poisoned shutdown: %v", err)
	}
}

func TestCompactionCannotCutAtSteering(t *testing.T) {
	entries := []session.Entry{
		{ID: "old", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user"}},
		{ID: "task", TurnID: "task", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user"}},
		{ID: "steer", TurnID: "task", Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user"}},
		{ID: "recovery", TurnID: "task", Type: session.EntryCustomMessage, CustomType: "provider_recovery"},
	}
	if !validCompactionCut(entries, 1) || validCompactionCut(entries, 2) || validCompactionCut(entries, 3) {
		t.Fatal("compaction can discard original task")
	}
	ag, _, _ := testAgent(t, &httptest.Server{URL: "http://unused.invalid"})
	_, kept := ag.splitForRecovery(context.Background(), "test/model", session.SessionHeader{}, entries)
	if len(kept) == 0 || kept[0].ID != "task" {
		t.Fatalf("recovery lost task: %+v", kept)
	}
}
