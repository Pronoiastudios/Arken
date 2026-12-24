package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"harness/config"
	"harness/session"
	"harness/tools"
)

func repairAgent(t *testing.T) (*Agent, *session.Store) {
	t.Helper()
	st, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	a := New(&config.Config{DefaultModel: "test/model", BaseURL: "http://127.0.0.1:1", CompactAtTokens: 200}, st, "system", reg, io.Discard)
	return a, st
}

func TestMaintenanceIdentityAndUnsavedQueueBarrier(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "maintenance")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	if s.BeginMaintenance("") != nil || s.IsAnyBusy() {
		t.Fatal("empty session acquired the operation lane")
	}
	op := s.BeginMaintenance(meta.ID)
	if op == nil {
		t.Fatal("maintenance refused")
	}
	if s.CancelTurn(meta.ID, "stale-turn") || s.CancelTurn(meta.ID, "") {
		t.Fatal("turn cancellation reached maintenance")
	}
	if op.Context.Err() != nil {
		t.Fatal("stale turn canceled maintenance")
	}
	if err := s.Send(meta.ID, "wait"); err != nil {
		t.Fatal(err)
	}
	if !op.Cancel() || op.Cancel() {
		t.Fatal("cancel was not owned/idempotent")
	}
	saveErr := fmt.Errorf("%w: synthetic disk failure", ErrUnsaved)
	op.Finish(saveErr, "")
	ev := <-s.Events(meta.ID)
	if ev.Kind != EventMaintenanceDone || ev.OperationID != op.ID || !ev.Unsaved || ev.Canceled {
		t.Fatalf("wrong outcome: %+v", ev)
	}
	if s.QueueDepth(meta.ID) != 1 || s.IsAnyBusy() {
		t.Fatal("failed maintenance promoted queued work")
	}
	if s.Send(meta.ID, "late") == nil || s.BeginMaintenance(meta.ID) != nil {
		t.Fatal("uncertain history accepted further work")
	}
	if !errors.Is(s.Shutdown(), ErrUnsaved) {
		t.Fatal("shutdown hid storage failure")
	}
}

func TestOldMaintenanceHandleCannotAffectNewOperation(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "identity")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	first := s.BeginMaintenance(meta.ID)
	first.Finish(nil, "")
	<-s.Events(meta.ID)
	second := s.BeginMaintenance(meta.ID)
	if second == nil || second.ID == first.ID {
		t.Fatal("missing new operation identity")
	}
	first.Finish(ErrUnsaved, "late")
	if first.Cancel() || second.Context.Err() != nil || !s.IsBusy(meta.ID) {
		t.Fatal("retired operation affected current work")
	}
	second.Finish(nil, "done")
	ev := <-s.Events(meta.ID)
	if ev.OperationID != second.ID || ev.IsError || ev.Summary != "done" {
		t.Fatalf("wrong completion: %+v", ev)
	}
	if len(s.Events(meta.ID)) != 0 {
		t.Fatal("duplicate completion")
	}
	if err := s.Shutdown(); err != nil {
		t.Fatal(err)
	}
}

func TestCanceledBranchLeavesLeafAndResearchUnchanged(t *testing.T) {
	a, st := repairAgent(t)
	tr := seedHistory(t, st, 4)
	a.SetSessionResearch(tr.Header.ID, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.BranchTo(ctx, tr.Header.ID, tr.Entries[0].ID, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled branch: %v", err)
	}
	after, err := st.Load(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.TipID() != tr.TipID() || a.ResearchMode() {
		t.Fatal("canceled branch changed durable or live state")
	}
}

func TestFailedResearchToggleKeepsLiveRestrictions(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "restrictions")
	if err != nil {
		t.Fatal(err)
	}
	a.SetSessionResearch(meta.ID, true)
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	if err := os.Rename(path, path+".preserved"); err != nil {
		t.Fatal(err)
	}
	if on, err := a.ToggleResearch(meta.ID); err == nil || !on {
		t.Fatalf("failed toggle reported on=%v err=%v", on, err)
	}
	if !a.ResearchMode() {
		t.Fatal("failed save lowered the live research restrictions")
	}
	for _, d := range a.reg.Available() {
		if d.Name == "write" || d.Name == "edit" || d.Name == "bash" {
			t.Fatalf("failed toggle enabled %s", d.Name)
		}
	}
}
