package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"harness/session"
)

// Simulate cancellation immediately after the caller samples a live context.
type cancelAfterSample struct {
	context.Context
	cancel context.CancelFunc
}

func TestPermissionRevalidatesAfterReply(t *testing.T) {
	for _, change := range []string{"model", "research", "cancel", "turn", "remember"} {
		t.Run(change, func(t *testing.T) {
			a, st := repairAgent(t)
			meta, err := st.Create(t.TempDir(), "wait", "test/model")
			if err != nil {
				t.Fatal(err)
			}
			s := NewService(a)
			ctx, cancel := context.WithCancel(context.WithValue(withSessionID(context.Background(), meta.ID), turnContextKey{}, "turn"))
			defer cancel()
			s.runningSess, s.runningTurn, s.turnDone = meta.ID, "turn", ctx.Done()
			result := make(chan bool, 1)
			go func() { result <- s.checkGated(ctx, "write", json.RawMessage(`{"path":"note","content":"text"}`)) }()
			ev := waitForEvent(t, s.Events(meta.ID), EventPermission, time.Second)
			// A raw positive reply also has to be revalidated; only the registered
			// approval method can request a remembered grant.
			switch change {
			case "model":
				if _, err := a.SwitchModel(meta.ID, "other/model"); err != nil {
					t.Fatal(err)
				}
			case "research":
				a.SetResearch(true)
			case "cancel":
				cancel()
			case "turn":
				s.mu.Lock()
				s.runningTurn = "next"
				s.mu.Unlock()
			case "remember":
				if !s.ApprovePermission(meta.ID, "turn", "write", AllowToolForSession, ev.Reply) {
					t.Fatal("valid approval refused")
				}
			}
			if change != "remember" {
				ev.Reply <- true
			}
			select {
			case ok := <-result:
				if ok != (change == "remember") {
					t.Fatalf("approval result=%v", ok)
				}
			case <-time.After(time.Second):
				t.Fatal("gate did not settle")
			}
			if s.grants[meta.ID]["write"] != (change == "remember") {
				t.Fatal("remembered grant does not match accepted decision")
			}
		})
	}
}

func TestSessionLocksReleaseIdleEntriesWithoutSplittingWaiters(t *testing.T) {
	a, st := repairAgent(t)
	var wg sync.WaitGroup
	var inside atomic.Int32
	var overlap atomic.Bool
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				unlock, err := a.lockSession("same")
				if err != nil {
					t.Error(err)
					return
				}
				if inside.Add(1) != 1 {
					overlap.Store(true)
				}
				inside.Add(-1)
				unlock()
			}
		}()
	}
	wg.Wait()
	if overlap.Load() {
		t.Fatal("same-session mutations overlapped")
	}
	for i := 0; i < 30; i++ {
		meta, err := st.Create(t.TempDir(), "lock fixture")
		if err != nil {
			t.Fatal(err)
		}
		unlock, err := a.lockSession(meta.ID)
		if err != nil {
			t.Fatal(err)
		}
		unlock()
		if err := st.Delete(meta.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.sessionLocks) != 0 {
		t.Fatalf("retained %d idle locks", len(a.sessionLocks))
	}
}

func TestSessionLeaseExcludesOtherStoresUntilRelease(t *testing.T) {
	a, st := repairAgent(t)
	other, err := session.NewStore(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "lock fixture")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := a.lockSession(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := other.LockSession(meta.ID); err == nil {
		release()
		t.Fatal("second store acquired an active session lease")
	}
	if err := other.Delete(meta.ID); err == nil {
		t.Fatal("second store deleted an active session")
	}
	unlock()
	if err := other.Delete(meta.ID); err != nil {
		t.Fatalf("session remained busy after release: %v", err)
	}
}

func TestCompactionOverrideCannotExceedModelBudget(t *testing.T) {
	a, _ := repairAgent(t)
	seedContextWindow(a, "test/model", 32000)
	for _, tc := range []struct{ override, want int64 }{{100000, 25600}, {10000, 10000}, {0, 25600}} {
		a.cfg.CompactAtTokens = tc.override
		if got := a.compactThreshold(context.Background(), "test/model"); got != tc.want {
			t.Fatalf("override %d: threshold=%d want %d", tc.override, got, tc.want)
		}
		if got := a.summaryInputBudget(context.Background(), "test/model"); got != tc.want-summaryInstructionTokens() {
			t.Fatalf("summary budget diverged: %d", got)
		}
	}
}

func (c cancelAfterSample) Err() error {
	err := c.Context.Err()
	c.cancel()
	return err
}

func TestPermissionCancelAfterInitialCheckDoesNotRemember(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "cancel", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reply := make(chan bool, 1)
	s.permissions[reply] = &permissionWait{session: meta.ID, tool: "write", model: "test/model", ctx: cancelAfterSample{ctx, cancel}, done: make(chan struct{})}
	s.ApprovePermission(meta.ID, "", "write", AllowToolForSession, reply)
	if s.acceptPermission(&permissionWait{session: meta.ID, tool: "write", model: "test/model", ctx: ctx, scope: AllowToolForSession}) {
		t.Fatal("canceled reply was accepted after the wait")
	}
	if s.grants[meta.ID]["write"] {
		t.Fatal("canceled decision left a grant for the next turn")
	}
}

func TestPermissionModelLoadDoesNotHoldScheduler(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "slow load", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reply := make(chan bool, 1)
	s.permissions[reply] = &permissionWait{session: meta.ID, tool: "write", model: "test/model", ctx: ctx, done: make(chan struct{})}
	approved := make(chan bool, 1)
	go func() { approved <- s.ApprovePermission(meta.ID, "", "write", AllowToolForSession, reply) }()
	// Opening the writer handshakes with Load's reader. Keep it open to block
	// ReadAll deterministically, without a production test hook or a timing race.
	opened := make(chan *os.File, 1)
	go func() { f, _ := os.OpenFile(path, os.O_WRONLY, 0); opened <- f }()
	var writer *os.File
	select {
	case writer = <-opened:
	case <-time.After(time.Second):
		t.Fatal("model load did not open fixture")
	}
	if writer == nil {
		t.Fatal("could not open FIFO writer")
	}
	responsive := make(chan struct{})
	go func() { s.Events(meta.ID); close(responsive) }()
	var blocked bool
	select {
	case <-responsive:
	case <-time.After(time.Second):
		blocked = true
	}
	cancel() // The decision must also be revalidated after the slow read.
	_, writeErr := writer.Write(data)
	writer.Close()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if <-approved {
		t.Fatal("cancellation during load was ignored")
	}
	if blocked {
		t.Fatal("model load held scheduler lock")
	}
}

func TestServiceRejectedSendPreservesPendingImages(t *testing.T) {
	for _, stopping := range []bool{false, true} {
		a, st := repairAgent(t)
		meta, err := st.Create(t.TempDir(), "rejected")
		if err != nil {
			t.Fatal(err)
		}
		if err := a.AttachImage(meta.ID, writeTestPNG(t, t.TempDir())); err != nil {
			t.Fatal(err)
		}
		s := NewService(a)
		if stopping {
			if err := s.Shutdown(); err != nil {
				t.Fatal(err)
			}
		} else {
			s.blocked[meta.ID] = ErrUnsaved
		}
		err = s.Send(meta.ID, "keep this")
		if err == nil || (!stopping && !errors.Is(err, ErrUnsaved)) {
			t.Fatalf("unexpected refusal: %v", err)
		}
		if len(a.PendingImages(meta.ID)) != 1 || s.QueueDepth(meta.ID) != 0 || len(s.order) != 0 {
			t.Fatal("rejected submission consumed input or queued work")
		}
	}
}
