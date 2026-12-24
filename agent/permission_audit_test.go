package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"harness/tools"
)

func TestPermissionAuditOwnershipAndIndefiniteWait(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "permissions", "untrusted/model")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	ctx, cancel := context.WithCancel(withSessionID(context.Background(), meta.ID))
	defer cancel()
	result := make(chan bool, 1)
	go func() { result <- s.checkGated(ctx, "write", json.RawMessage(`{"path":"note","content":"x"}`)) }()
	var ev Event
	select {
	case ev = <-s.Events(meta.ID):
	case <-time.After(time.Second):
		t.Fatal("no request")
	}
	if s.ApprovePermission(meta.ID, "", "write", EnableYolo, ev.Reply) {
		t.Fatal("Write approval could enable YOLO")
	}
	if s.ApprovePermission(meta.ID, "", "bash", EnableYolo, ev.Reply) {
		t.Fatal("mismatched tool approved")
	}
	if s.ApprovePermission(meta.ID, "", "write", AllowToolForSession, make(chan bool, 1)) {
		t.Fatal("unregistered request approved")
	}
	if s.grants[meta.ID]["bash"] || s.grants[meta.ID]["write"] {
		t.Fatal("rejected request left a grant")
	}
	// This is not a product deadline: the request must remain pending until a decision.
	select {
	case <-ev.Done:
		t.Fatal("request expired without a decision")
	case <-time.After(150 * time.Millisecond):
	}
	if !s.ApprovePermission(meta.ID, "", "write", AllowToolForSession, ev.Reply) {
		t.Fatal("valid held request refused")
	}
	select {
	case ok := <-result:
		if !ok {
			t.Fatal("approval lost")
		}
	case <-time.After(time.Second):
		t.Fatal("approval did not settle")
	}
	if s.ApprovePermission(meta.ID, "", "write", AllowToolForSession, ev.Reply) {
		t.Fatal("settled request approved twice")
	}
}

func TestPermissionAuditModelChangeWhileWaiting(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "permissions", "first/model")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	ctx, cancel := context.WithCancel(withSessionID(context.Background(), meta.ID))
	defer cancel()
	result := make(chan bool, 1)
	go func() { result <- s.checkGated(ctx, "write", json.RawMessage(`{"path":"note"}`)) }()
	ev := <-s.Events(meta.ID)
	if _, err := a.SwitchModel(meta.ID, "second/model"); err != nil {
		t.Fatal(err)
	}
	if s.ApprovePermission(meta.ID, "", "write", AllowToolForSession, ev.Reply) {
		t.Fatal("changed model inherited pending approval")
	}
	if s.grants[meta.ID]["write"] {
		t.Fatal("changed model retained a grant")
	}
	cancel()
	if <-result {
		t.Fatal("canceled request allowed")
	}
}

func TestPermissionAuditFullCommand(t *testing.T) {
	command := "echo begin\n" + strings.Repeat("echo detail\n", 30) + "echo END_OF_COMMAND"
	raw, _ := json.Marshal(map[string]string{"command": command})
	if got := tools.DescribeCall("bash", raw); got != command {
		t.Fatalf("approval omitted command tail: %q", got)
	}
}

// A second, hidden Bash grant would keep shell access open after Ctrl+Y.
func TestBashApprovalEnablesOnlyRevocableYolo(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "permissions", "untrusted/model")
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(a)
	ctx, cancel := context.WithTimeout(withSessionID(context.Background(), meta.ID), 3*time.Second)
	defer cancel()
	result := make(chan bool, 1)
	ask := func() Event {
		go func() { result <- s.checkGated(ctx, "bash", json.RawMessage(`{"command":"echo hello"}`)) }()
		return waitForEvent(t, s.Events(meta.ID), EventPermission, time.Second)
	}
	ev := ask()
	if s.ApprovePermission(meta.ID, "", "bash", AllowToolForSession, ev.Reply) {
		t.Fatal("Bash accepted a separate session grant")
	}
	if !s.ApprovePermission(meta.ID, "", "bash", EnableYolo, ev.Reply) || !<-result {
		t.Fatal("YOLO did not approve the pending call")
	}
	waitForEvent(t, s.Events(meta.ID), EventYoloEnabled, time.Second)
	if !s.Yolo(meta.ID) || !s.checkGated(ctx, "write", json.RawMessage(`{"path":"note","content":"hello"}`)) {
		t.Fatal("YOLO did not cover a different tool")
	}
	if err := s.SetYolo(meta.ID, false); err != nil {
		t.Fatal(err)
	}
	ev = ask()
	ev.Reply <- false
	if <-result || s.Yolo(meta.ID) {
		t.Fatal("Bash bypassed denial after disabling YOLO")
	}
}
