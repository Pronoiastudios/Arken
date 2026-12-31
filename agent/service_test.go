package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/session"

	"golang.org/x/sys/unix"
)

func TestRunTurnRespectsSessionCwd(t *testing.T) {
	work := t.TempDir()
	var reqs []chatRequest
	srv := scriptedServer(t, []string{toolCallSSE("cwd_1", "bash", `{"command":"pwd"}`), textSSE("done")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create(work, "cwd-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "where are we"); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range tr.Entries {
		if e.Message == nil || e.Message.Role != "toolResult" {
			continue
		}
		if strings.TrimSpace(e.Message.Text) == work {
			found = true
		}
	}
	if !found {
		t.Fatalf("bash did not run in session cwd %s", work)
	}
}

func waitForEvent(t *testing.T, ch <-chan Event, want EventKind, timeout time.Duration) Event {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-ch:
			if ev.Kind == want {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for event %d", want)
		}
	}
}

func TestServiceGatePrompts(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "gate-session")
	if err != nil {
		t.Fatal(err)
	}
	sessID := meta.ID
	svc := NewService(ag)

	go func() {
		ev := <-svc.Events(sessID)
		if ev.Kind != EventPermission {
			t.Errorf("expected permission prompt, got %d", ev.Kind)
		}
		if ev.Tool != "bash" || ev.Text == "" {
			t.Errorf("prompt missing tool/text: %+v", ev)
		}
		ev.Reply <- true
	}()
	ctx := withSessionID(context.Background(), sessID)
	if !svc.checkGated(ctx, "bash", json.RawMessage(`{"command":"echo hi"}`)) {
		t.Fatal("gate did not allow after the prompt answered yes")
	}

	svc.AllowSession(sessID, "edit")
	select {
	case ev := <-svc.Events(sessID):
		t.Fatalf("a granted tool must not prompt, got event %d", ev.Kind)
	case <-time.After(50 * time.Millisecond):
	}
	if !svc.checkGated(ctx, "edit", json.RawMessage(`{"path":"x"}`)) {
		t.Fatal("session grant did not allow")
	}

	go func() {
		ev := <-svc.Events(sessID)
		ev.Reply <- false
	}()
	if svc.checkGated(ctx, "write", json.RawMessage(`{"path":"y"}`)) {
		t.Fatal("deny reply did not block the call")
	}

	svc.SetYolo(sessID, true)
	if !svc.checkGated(ctx, "bash", json.RawMessage(`{"command":"rm -rf /"}`)) {
		t.Fatal("yolo must not prompt")
	}

	svc.SetYolo(sessID, false)
	svc.ClearGrants(sessID)
	go func() {
		ev := <-svc.Events(sessID)
		ev.Reply <- true
	}()
	if !svc.checkGated(ctx, "edit", json.RawMessage(`{"path":"x"}`)) {
		t.Fatal("cleared grants must prompt again")
	}
}

func TestServiceGrantsDoNotCrossSessions(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	first, err := st.Create(t.TempDir(), "trusted")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.Create(t.TempDir(), "untrusted")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(ag)
	svc.AllowSession(first.ID, "edit")

	trusted := withSessionID(context.Background(), first.ID)
	if !svc.checkGated(trusted, "edit", json.RawMessage(`{"path":"x"}`)) {
		t.Fatal("the granting session should be allowed")
	}

	untrusted := withSessionID(context.Background(), second.ID)
	go func() {
		ev := <-svc.Events(second.ID)
		if ev.SessionID != second.ID || ev.Kind != EventPermission {
			t.Errorf("permission event crossed sessions: %+v", ev)
		}
		ev.Reply <- false
	}()
	if svc.checkGated(untrusted, "edit", json.RawMessage(`{"path":"x"}`)) {
		t.Fatal("a grant from another session must not be inherited")
	}
}

func TestServiceQueueBasics(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, _, _ := testAgent(t, srv)
	svc := NewService(ag)
	if svc.IsBusy("s1") {
		t.Fatal("fresh service must be idle")
	}
	op := svc.BeginMaintenance("s1")
	if op == nil {
		t.Fatal("could not reserve queue fixture")
	}
	defer op.Finish(nil, "")
	if err := svc.Send("s1", "first"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send("s1", "second"); err != nil {
		t.Fatal(err)
	}
	if svc.QueueDepth("s1") != 2 {
		t.Fatalf("queue depth = %d, want 2", svc.QueueDepth("s1"))
	}
	if head, ok := svc.QueuedHead("s1"); !ok || head != "first" {
		t.Fatalf("head = %q/%v, want first/true", head, ok)
	}
	if head, images, ok := svc.QueuedHeadImages("s1"); !ok || head != "first" || images != 0 {
		t.Fatalf("head images = %q/%d/%v, want first/0/true", head, images, ok)
	}
	if head, images, depth := svc.QueuedPreview("s1"); head != "first" || images != 0 || depth != 2 {
		t.Fatalf("queue preview = %q/%d/%d, want first/0/2", head, images, depth)
	}
	svc.DropHead("s1")
	if svc.QueueDepth("s1") != 1 {
		t.Fatalf("after drop, depth = %d, want 1", svc.QueueDepth("s1"))
	}
	if head, _ := svc.QueuedHead("s1"); head != "second" {
		t.Fatalf("head after drop = %q, want second", head)
	}
	svc.ClearQueue("s1")
	if svc.QueueDepth("s1") != 0 {
		t.Fatalf("after clear, depth = %d, want 0", svc.QueueDepth("s1"))
	}
	if head, images, depth := svc.QueuedPreview("s1"); head != "" || images != 0 || depth != 0 {
		t.Fatalf("empty queue retained a preview: %q/%d/%d", head, images, depth)
	}
}

func TestQueuedHeadImagesReportsAttachments(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create("", "queue-images")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(ag)
	defer func() {
		if err := svc.Shutdown(); err != nil {
			t.Error(err)
		}
	}()
	op := svc.BeginMaintenance(meta.ID)
	if op == nil {
		t.Fatal("maintenance did not reserve the lane")
	}
	defer op.Finish(nil, "")
	image := writeTestPNG(t, t.TempDir())
	if err := ag.AttachImage(meta.ID, image); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(meta.ID, "queued with image"); err != nil {
		t.Fatal(err)
	}
	head, count, ok := svc.QueuedHeadImages(meta.ID)
	if !ok || head != "queued with image" || count != 1 {
		t.Fatalf("head images = %q/%d/%v, want queued with image/1/true", head, count, ok)
	}
}

func TestQueuedEditHoldsHeadAndResumesWithExactTextAndImages(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("done"))
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "queue edit")
	svc := NewService(ag)
	t.Cleanup(func() { _ = svc.Shutdown() })
	op := svc.BeginMaintenance(meta.ID)
	if err := ag.AttachImage(meta.ID, writeTestPNG(t, t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(meta.ID, "original"); err != nil {
		t.Fatal(err)
	}
	svc.Send(meta.ID, "second")
	items := svc.QueuedMessages(meta.ID)
	item, err := svc.BeginQueuedEdit(meta.ID, items[0].ID)
	if err != nil || item.ImageCount != 1 {
		t.Fatalf("begin edit: %+v, %v", item, err)
	}
	op.Finish(nil, "")
	if svc.IsAnyBusy() || svc.QueueDepth(meta.ID) != 2 {
		t.Fatal("held head executed, or completion retained the busy lane")
	}
	svc.Send(meta.ID, "third")
	if svc.IsAnyBusy() || svc.QueueDepth(meta.ID) != 3 {
		t.Fatal("new send bypassed the held head")
	}
	text := "edited café 日本語\nsecond line"
	if err := svc.FinishQueuedEdit(meta.ID, item.ID, &text); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "user" {
			users = append(users, e.Message.Text)
			if e.Message.Text == text && len(e.Message.Images) != 1 {
				t.Fatal("editing lost the queued image")
			}
		}
	}
	if len(users) != 3 || users[0] != text || users[1] != "second" || users[2] != "third" {
		t.Fatalf("edited queue replayed out of order: %#v", users)
	}
	if err := svc.DropQueued(meta.ID, item.ID); err == nil {
		t.Fatal("a stale identity was accepted after execution")
	}
}

func TestQueuedEditsAndCancellationKeepSelectedIdentity(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("done"))
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "queue identity")
	svc := NewService(ag)
	op := svc.BeginMaintenance(meta.ID)
	defer op.Finish(nil, "")
	defer svc.ClearQueue(meta.ID)
	defer svc.ClearQueue("other")
	svc.Send(meta.ID, "same")
	svc.Send("other", "between")
	svc.Send(meta.ID, "same")
	items := svc.QueuedMessages(meta.ID)
	if _, err := svc.BeginQueuedEdit(meta.ID, items[1].ID); err != nil {
		t.Fatal(err)
	}
	empty := "  \n"
	if err := svc.FinishQueuedEdit(meta.ID, items[1].ID, &empty); err == nil {
		t.Fatal("empty edit should remain held for correction")
	}
	if err := svc.FinishQueuedEdit(meta.ID, items[1].ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := svc.QueuedMessages(meta.ID); got[1].Text != "same" {
		t.Fatal("abandoned edit changed the original text")
	}
	if err := svc.DropQueued(meta.ID, items[1].ID); err != nil {
		t.Fatal(err)
	}
	if len(svc.order) != 2 || svc.order[0] != meta.ID || svc.order[1] != "other" {
		t.Fatal("canceling a later item changed global queue order")
	}
	if err := svc.DropQueued(meta.ID, items[1].ID); err == nil || svc.QueueDepth(meta.ID) != 1 {
		t.Fatal("stale cancellation removed the surviving identical prompt")
	}
}

func TestQueuedEditReleaseWaitsForTerminalPublicationAndShutdown(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("done"))
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "queue settlement")
	svc := NewService(ag)
	// Hold the scheduler between finishing a turn and publishing its terminal
	// event. An editor release in this gap must not start a newer turn first.
	svc.runningSess = meta.ID
	svc.queues[meta.ID] = []queuedMsg{{id: "held", sessID: meta.ID, text: "original", editing: true}}
	svc.order = []string{meta.ID}
	if _, ok := svc.finish(meta.ID); ok {
		t.Fatal("held message promoted before editor release")
	}
	if err := svc.FinishQueuedEdit(meta.ID, "held", nil); err != nil {
		t.Fatal(err)
	}
	if svc.IsBusy(meta.ID) || svc.QueueDepth(meta.ID) != 1 {
		t.Fatal("release started work before terminal publication")
	}
	if err := svc.Shutdown(); err != nil {
		t.Fatal(err)
	}
	svc.startWaiting(true)
	if svc.IsBusy(meta.ID) || svc.QueueDepth(meta.ID) != 1 {
		t.Fatal("shutdown promoted an edited queued message")
	}
}

func TestReasoningVisibilityIsSessionScoped(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, _, _ := testAgent(t, srv)
	svc := NewService(ag)
	if !svc.ReasoningShown("one") || !svc.ReasoningShown("two") {
		t.Fatal("reasoning must default to shown")
	}
	svc.SetReasoningShown("one", false)
	if svc.ReasoningShown("one") || !svc.ReasoningShown("two") {
		t.Fatal("reasoning visibility leaked between sessions")
	}
}

func TestMaintenanceUsesTheTurnLaneAndPromotesQueuedPrompt(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("after maintenance"))
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "maintenance")
	svc := NewService(ag)

	op := svc.BeginMaintenance(meta.ID)
	if op == nil || !svc.IsBusy(meta.ID) {
		t.Fatal("maintenance did not reserve the service lane")
	}
	svc.Send(meta.ID, "wait for maintenance")
	if got := svc.QueueDepth(meta.ID); got != 1 {
		t.Fatalf("prompt was not queued behind maintenance: depth=%d", got)
	}
	op.Finish(nil, "")
	waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
	if svc.IsBusy(meta.ID) || svc.QueueDepth(meta.ID) != 0 {
		t.Fatal("queued turn did not settle after maintenance released the lane")
	}
}

func TestServiceSendAndPromote(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("hello from the harness"))
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create("", "service-test")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(ag)

	svc.Send(meta.ID, "first message")
	svc.Send(meta.ID, "second message")
	if svc.QueueDepth(meta.ID) != 1 {
		t.Fatalf("second send while busy must queue; depth = %d", svc.QueueDepth(meta.ID))
	}

	done1 := waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
	if done1.Text == "" {
		t.Fatal("first turn done event missing its summary")
	}
	done2 := waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
	if done2.Text == "" {
		t.Fatal("second (promoted) turn done event missing its summary")
	}
	if svc.QueueDepth(meta.ID) != 0 {
		t.Fatalf("queue must be empty after promote; depth = %d", svc.QueueDepth(meta.ID))
	}
	if svc.IsBusy(meta.ID) {
		t.Fatal("service must be idle after both turns settle")
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var userCount int
	for _, e := range tr.Entries {
		if e.Type == session.EntryMessage && e.Message != nil && e.Message.Role == "user" {
			userCount++
		}
	}
	if userCount != 2 {
		t.Fatalf("expected 2 persisted user messages, got %d", userCount)
	}
}

func TestServiceCancelDoesNotDropQueue(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("cancel me"))
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "cancel-test")
	svc := NewService(ag)

	svc.Send(meta.ID, "first")
	svc.Send(meta.ID, "second")
	if svc.QueueDepth(meta.ID) != 1 {
		t.Fatalf("depth = %d, want 1", svc.QueueDepth(meta.ID))
	}
	svc.CancelActive(meta.ID)
	if svc.QueueDepth(meta.ID) != 1 {
		t.Fatalf("cancel must not drop queued messages; depth = %d", svc.QueueDepth(meta.ID))
	}
	waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
	waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
}

func TestServiceIsolatesEventsQueuesAndQueuedImages(t *testing.T) {
	releaseFirst := make(chan struct{})
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			<-releaseFirst
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textSSE("ok")))
	}))
	t.Cleanup(srv.Close)

	ag, st, _ := testAgent(t, srv)
	first, _ := st.Create("", "first")
	second, _ := st.Create("", "second")
	firstImage := writeTestPNG(t, t.TempDir())
	secondDir := t.TempDir()
	secondImage := writeTestPNG(t, secondDir)

	if err := ag.AttachImage(first.ID, firstImage); err != nil {
		t.Fatal(err)
	}
	svc := NewService(ag)
	svc.Send(first.ID, "first message")
	started := waitForEvent(t, svc.Events(first.ID), EventTurnStarted, 5*time.Second)
	if started.SessionID != first.ID {
		t.Fatalf("first start event was misaddressed: %+v", started)
	}

	if err := ag.AttachImage(second.ID, secondImage); err != nil {
		t.Fatal(err)
	}
	svc.Send(second.ID, "second message")
	if got := svc.QueueDepth(first.ID); got != 0 {
		t.Fatalf("first session queue = %d, want 0", got)
	}
	if got := svc.QueueDepth(second.ID); got != 1 {
		t.Fatalf("second session queue = %d, want 1", got)
	}
	close(releaseFirst)

	doneFirst := waitForEvent(t, svc.Events(first.ID), EventTurnDone, 5*time.Second)
	startedSecond := waitForEvent(t, svc.Events(second.ID), EventTurnStarted, 5*time.Second)
	doneSecond := waitForEvent(t, svc.Events(second.ID), EventTurnDone, 5*time.Second)
	if doneFirst.SessionID != first.ID || startedSecond.SessionID != second.ID || doneSecond.SessionID != second.ID {
		t.Fatalf("events crossed session channels: first=%+v start2=%+v done2=%+v", doneFirst, startedSecond, doneSecond)
	}

	assertFirstUserSnapshot := func(id, original string) {
		t.Helper()
		tr, err := st.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range tr.Entries {
			if e.Message != nil && e.Message.Role == "user" {
				if len(e.Message.Images) != 1 {
					t.Fatalf("session %s images = %v", id, e.Message.Images)
				}
				stored := e.Message.Images[0]
				dir := filepath.Join(st.Dir, id+".attachments")
				if !strings.HasPrefix(stored, dir+string(filepath.Separator)) {
					t.Fatalf("session %s must store its snapshot inside %s, got %q", id, dir, stored)
				}
				raw, err := os.ReadFile(stored)
				if err != nil {
					t.Fatalf("snapshot missing: %v", err)
				}
				orig, err := os.ReadFile(original)
				if err != nil {
					t.Fatal(err)
				}
				if string(raw) != string(orig) {
					t.Fatalf("snapshot bytes differ from the original attachment")
				}
				return
			}
		}
		t.Fatalf("session %s has no user message", id)
	}
	assertFirstUserSnapshot(first.ID, firstImage)
	assertFirstUserSnapshot(second.ID, secondImage)
}

func TestQueuedImageSurvivesOriginalDeletionAfterSend(t *testing.T) {
	releaseFirst := make(chan struct{})
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			<-releaseFirst
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textSSE("ok")))
	}))
	t.Cleanup(srv.Close)

	ag, st, _ := testAgent(t, srv)
	first, _ := st.Create("", "first")
	second, _ := st.Create("", "second")
	original := writeTestPNG(t, t.TempDir())
	want, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(ag)

	if err := svc.Send(first.ID, "hold the lane"); err != nil {
		t.Fatal(err)
	}
	waitForEvent(t, svc.Events(first.ID), EventTurnStarted, 5*time.Second)
	if err := ag.AttachImage(second.ID, original); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(second.ID, "queued with image"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	close(releaseFirst)

	waitForEvent(t, svc.Events(first.ID), EventTurnDone, 5*time.Second)
	waitForEvent(t, svc.Events(second.ID), EventTurnDone, 5*time.Second)
	tr, err := st.Load(second.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tr.Entries {
		if e.Message == nil || e.Message.Role != "user" || len(e.Message.Images) != 1 {
			continue
		}
		got, err := os.ReadFile(e.Message.Images[0])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("queued snapshot bytes changed")
		}
		return
	}
	t.Fatal("queued user image was not recorded")
}

func TestClearQueueRemovesUnreferencedSnapshots(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("unused"))
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "clear queue")
	svc := NewService(ag)
	op := svc.BeginMaintenance(meta.ID)
	if op == nil {
		t.Fatal("could not reserve maintenance lane")
	}
	defer op.Finish(nil, "")

	image := writeTestPNG(t, t.TempDir())
	if err := ag.AttachImage(meta.ID, image); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(meta.ID, "queued"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(st.Dir, meta.ID+".attachments")
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("queued snapshot missing: entries=%d err=%v", len(entries), err)
	}
	svc.ClearQueue(meta.ID)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("cleared queue left attachment directory: %v", err)
	}
}

// A read-only path fails at open, before storage is in doubt. A sealed
// copy allows open and boundary checks but rejects the actual append.
func failSessionWrite(t *testing.T, path string) func() {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.MemfdCreate("session", unix.MFD_ALLOW_SEALING|unix.MFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "session")
	t.Cleanup(func() { f.Close() })
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_WRITE); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fmt.Sprintf("/proc/self/fd/%d", fd), path); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
}

// A settings save used to bypass the worker's block, allowing the next turn
// to run after a failed model/mode/effort append. Restoring writable storage
// must not release the guard, since a flush failure can have written the leaf.
func TestDirectSettingsFailureBlocksEveryExecutionEntry(t *testing.T) {
	for _, setting := range []string{"model", "discuss", "effort"} {
		t.Run(setting, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				w.Write([]byte(textSSE("must not be requested")))
			}))
			defer srv.Close()
			ag, st, _ := testAgent(t, srv)
			meta, _ := st.Create(t.TempDir(), "settings save guard")
			svc := NewService(ag)
			path := filepath.Join(st.Dir, meta.ID+".jsonl")
			restore := failSessionWrite(t, path)
			var err error
			switch setting {
			case "model":
				_, err = ag.SwitchModel(meta.ID, "synthetic/other")
			case "discuss":
				_, err = ag.ToggleResearch(meta.ID)
			case "effort":
				_, err = ag.SetSessionReasoningEffort(meta.ID, "high")
			}
			restore()
			if !errors.Is(err, ErrUnsaved) {
				t.Fatalf("setting failure: %v", err)
			}
			if err := svc.Send(meta.ID, "blocked"); !errors.Is(err, ErrUnsaved) {
				t.Fatalf("send: %v", err)
			}
			if err := ag.RunTurn(context.Background(), meta.ID, "blocked direct"); !errors.Is(err, ErrUnsaved) {
				t.Fatalf("direct turn: %v", err)
			}
			if _, err := ag.CompactNow(context.Background(), meta.ID); !errors.Is(err, ErrUnsaved) {
				t.Fatalf("compaction: %v", err)
			}
			if svc.BeginMaintenance(meta.ID) != nil {
				t.Fatal("maintenance accepted unsafe session")
			}
			if requests.Load() != 0 {
				t.Fatal("unsafe history reached provider")
			}
			if !errors.Is(svc.Shutdown(), ErrUnsaved) {
				t.Fatal("shutdown lost the failure")
			}
		})
	}
}

// A load/context error before the user's append used to consume the queue and
// delete its image snapshots. Releasing an edit after recovery must keep the
// original identities, exact input, attachment and follower order.
func TestPreflightFailureRetainsQueuedInputUntilExplicitRetry(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(textSSE("saved answer")))
	}))
	defer srv.Close()
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create(t.TempDir(), "preflight ownership")
	bad := session.Entry{ID: session.NewID(), Type: session.EntryCompaction, FirstKeptEntryID: "missing", Summary: "broken context"}
	if err := st.AppendToBranch(meta.ID, bad); err != nil {
		t.Fatal(err)
	}
	svc := NewService(ag)
	defer svc.Shutdown()
	op := svc.BeginMaintenance(meta.ID)
	image := writeTestPNG(t, t.TempDir())
	if err := ag.AttachImage(meta.ID, image); err != nil {
		t.Fatal(err)
	}
	firstText := "keep café 日本語\n  exact whitespace"
	if err := svc.Send(meta.ID, firstText); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(meta.ID, "second"); err != nil {
		t.Fatal(err)
	}
	before := svc.QueuedMessages(meta.ID)
	os.Remove(image)
	op.Finish(nil, "")
	waitForEvent(t, svc.Events(meta.ID), EventError, 5*time.Second)
	if requests.Load() != 0 {
		t.Fatal("broken context reached provider")
	}
	after := svc.QueuedMessages(meta.ID)
	wantHead := before[0]
	wantHead.Held = true
	if len(after) != 2 || after[0] != wantHead || after[1] != before[1] {
		t.Fatalf("accepted input lost: before=%+v after=%+v", before, after)
	}
	svc.mu.Lock()
	snapshot := svc.queues[meta.ID][0].images[0]
	svc.mu.Unlock()
	if _, err := os.Stat(snapshot); err != nil {
		t.Fatalf("snapshot lost: %v", err)
	}
	if err := svc.Send(meta.ID, "third"); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || svc.QueueDepth(meta.ID) != 3 {
		t.Fatal("new submission bypassed held head")
	}
	// Repair this synthetic tree, then explicitly retry by accepting its edit.
	if err := st.SetLeaf(meta.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginQueuedEdit(meta.ID, before[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishQueuedEdit(meta.ID, before[0].ID, &firstText); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		waitForEvent(t, svc.Events(meta.ID), EventTurnDone, 5*time.Second)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var users []session.Entry
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "user" {
			users = append(users, e)
		}
	}
	if len(users) != 3 || users[0].ID != before[0].ID || users[0].Message.Text != firstText || len(users[0].Message.Images) != 1 || users[1].ID != before[1].ID || users[2].Message.Text != "third" {
		t.Fatalf("retry lost input/order: %+v", users)
	}
}
