package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/session"
)

func TestCancelDuringAutoCompactionRetainsSubmittedPrompt(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "Summarize") {
			http.Error(w, "expected the summarizer request", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	thresholdAt := viableStagingThreshold(summaryPromptText)
	a, st, _ := compactTestAgent(t, srv, thresholdAt)
	assertStagingViable(t, a, summaryPromptText)
	tr := seedHistory(t, st, 15)
	injectUsageTail(t, tr, thresholdAt+128)
	if err := st.AppendToBranch(tr.Header.ID, tr.Entries[len(tr.Entries)-1]); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- a.RunTurn(ctx, tr.Header.ID, "retain this new prompt") }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("auto-compaction did not reach the provider")
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled compaction did not settle")
	}
	after, err := st.Load(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	path, err := after.PathToLeaf()
	if err != nil {
		t.Fatal(err)
	}
	if len(path) < 2 {
		t.Fatal("missing interrupted turn")
	}
	user, outcome := path[len(path)-2], path[len(path)-1]
	if user.Message == nil || user.Message.Text != "retain this new prompt" ||
		outcome.CustomType != "turn_outcome" || !strings.Contains(outcome.Content, "interrupted") || outcome.TurnID != user.TurnID {
		t.Fatalf("prompt and interruption were not retained together: %+v / %+v", user, outcome)
	}
}

func TestFailedSummariesPreserveAccountingWithoutMovingLeaf(t *testing.T) {
	for _, branch := range []bool{false, true} {
		for _, partial := range []bool{false, true} {
			name := "compact"
			if branch {
				name = "branch"
			}
			if partial {
				name += "/partial"
			} else {
				name += "/empty"
			}
			t.Run(name, func(t *testing.T) {
				var reqs []chatRequest
				sse := "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":42,\"completion_tokens\":1,\"cost\":0.01}}\n\n"
				if !partial {
					sse += "data: [DONE]\n\n"
				}
				a, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{sse}, &reqs), 2000)
				tr := seedHistory(t, st, 100)
				var err error
				if branch {
					_, err = a.BranchTo(context.Background(), tr.Header.ID, tr.Entries[0].ID, true)
				} else {
					_, err = a.CompactNow(context.Background(), tr.Header.ID)
				}
				if err == nil {
					t.Fatal("invalid summary succeeded")
				}
				after, err := st.Load(tr.Header.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.TipID() != tr.TipID() || len(after.Entries) != len(tr.Entries)+1 {
					t.Fatal("failed summary changed the branch or lost accounting")
				}
				usage := after.Entries[len(after.Entries)-1]
				if usage.Type != session.EntryProviderUsage || !strings.Contains(string(usage.RawResponse), `"input":42`) {
					t.Fatalf("missing failed call usage: %+v", usage)
				}
			})
		}
	}
}

func TestCompactionWriteFailureBlocksQueuedWork(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(textSSE("brief")))
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	a, st, _ := compactTestAgent(t, srv, 2000)
	tr := seedHistory(t, st, 100)
	s := NewService(a)
	op := s.BeginMaintenance(tr.Header.ID)
	defer func() { op.Cancel(); _ = s.Shutdown() }()
	go func() {
		_, err := a.CompactNow(op.Context, tr.Header.ID)
		op.Finish(err, "")
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("compaction did not start")
	}
	if err := s.Send(tr.Header.ID, "must remain queued"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, tr.Header.ID+".jsonl")
	if err := os.Rename(path, path+".preserved"); err != nil {
		t.Fatal(err)
	}
	// An empty directory at this synthetic file path forces an actual write
	// failure without filesystem-wide permissions or disk exhaustion.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	close(release)
	ev := waitForEvent(t, s.Events(tr.Header.ID), EventMaintenanceDone, 5*time.Second)
	if !ev.Unsaved || s.QueueDepth(tr.Header.ID) != 1 || s.IsAnyBusy() {
		t.Fatalf("failed save did not hold the queue: %+v", ev)
	}
	if err := s.Send(tr.Header.ID, "also blocked"); !errors.Is(err, ErrUnsaved) {
		t.Fatalf("uncertain session accepted more work: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".preserved", path); err != nil {
		t.Fatal(err)
	}
	after, err := st.Load(tr.Header.ID)
	if err != nil || after.TipID() != tr.TipID() || len(after.Entries) != len(tr.Entries) {
		t.Fatal("failed summary altered original history")
	}
}
