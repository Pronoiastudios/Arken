package agent

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"harness/config"
	"harness/session"
	"harness/tools"
)

func TestMissingSessionCannotInheritDefaultModelTrust(t *testing.T) {
	a, st := repairAgent(t)
	a.cfg.DefaultModel = "trusted/model"
	a.cfg.TrustedModels = []string{"trusted/model"}
	meta, err := st.Create(t.TempDir(), "trust", "untrusted/model")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	s.AllowSession(meta.ID, "write")
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	if err := os.Rename(path, path+".preserved"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(withSessionID(context.Background(), meta.ID), time.Second)
	defer cancel()
	if s.checkGated(ctx, "write", json.RawMessage(`{"path":"placeholder"}`)) {
		t.Fatal("unreadable session inherited trust or retained a stale grant")
	}
	if len(s.Events(meta.ID)) != 0 {
		t.Fatal("unknown session authority should refuse, not request a grant")
	}
	s.SetYolo(meta.ID, true)
	s.AllowSession(meta.ID, "write")
	if s.Yolo(meta.ID) {
		t.Fatal("unreadable session accepted yolo")
	}
	if err := os.Rename(path+".preserved", path); err != nil {
		t.Fatal(err)
	}
	model, trusted := s.SyncModelTrust(meta.ID)
	if model != "untrusted/model" || trusted || s.grants[meta.ID]["write"] {
		t.Fatal("recovered session retained authority from an unreadable history")
	}
}

func TestAuditSwitchMustResetExistingGrants(t *testing.T) {
	st, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "audit", "trusted/model")
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	a := New(&config.Config{DefaultModel: "trusted/model", TrustedModels: []string{"trusted/model"}}, st, "audit", reg, io.Discard)
	s := NewService(a)
	s.SetYolo(meta.ID, false)
	s.AllowSession(meta.ID, "write")
	ctx, cancel := context.WithTimeout(withSessionID(context.Background(), meta.ID), time.Second)
	defer cancel()
	args := json.RawMessage(`{"path":"placeholder"}`)
	if !s.checkGated(ctx, "write", args) {
		t.Fatal("explicit write grant did not allow original model")
	}
	if _, err := a.SwitchModel(meta.ID, "untrusted/model"); err != nil {
		t.Fatal(err)
	}
	result := make(chan bool, 1)
	go func() { result <- s.checkGated(ctx, "write", args) }()
	select {
	case ev := <-s.Events(meta.ID):
		if ev.Kind != EventPermission || ev.Tool != "write" {
			t.Fatalf("wrong permission event: %+v", ev)
		}
		ev.Reply <- false
	case allowed := <-result:
		t.Fatalf("new model skipped permission prompt: allowed=%v", allowed)
	case <-ctx.Done():
		t.Fatal("new model never requested permission")
	}
	select {
	case allowed := <-result:
		if allowed {
			t.Fatal("new model ignored denial")
		}
	case <-ctx.Done():
		t.Fatal("permission denial never settled")
	}
}

func TestResearchOverridesYoloAndModelTrust(t *testing.T) {
	a, st := repairAgent(t)
	a.cfg.TrustedModels = []string{"trusted/one", "trusted/two"}
	meta, err := st.Create(t.TempDir(), "research trust", "trusted/one")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	if err := s.SetYolo(meta.ID, true); err != nil {
		t.Fatal(err)
	}
	if on, err := a.ToggleResearch(meta.ID); err != nil || !on {
		t.Fatalf("enable research: on=%v err=%v", on, err)
	}
	if s.Yolo(meta.ID) {
		t.Fatal("research retained yolo")
	}
	if err := s.SetYolo(meta.ID, true); err == nil || s.Yolo(meta.ID) {
		t.Fatal("explicit yolo enabling must fail in research")
	}
	if _, err := a.SwitchModel(meta.ID, "trusted/two"); err != nil {
		t.Fatal(err)
	}
	if _, yolo := s.SyncModelTrust(meta.ID); yolo {
		t.Fatal("trusted model switch enabled yolo in research")
	}
	// A fresh agent must also respect research recorded on disk.
	reopened := New(a.cfg, st, "synthetic", tools.NewRegistry(), io.Discard)
	if _, yolo := NewService(reopened).SyncModelTrust(meta.ID); yolo {
		t.Fatal("restoring research enabled yolo")
	}
	if on, err := a.ToggleResearch(meta.ID); err != nil || on {
		t.Fatalf("disable research: on=%v err=%v", on, err)
	}
	if _, yolo := s.SyncModelTrust(meta.ID); yolo {
		t.Fatal("leaving research automatically rearmed yolo")
	}
	if err := s.SetYolo(meta.ID, true); err != nil || !s.Yolo(meta.ID) {
		t.Fatalf("explicit yolo enabling after research: %v", err)
	}
}
