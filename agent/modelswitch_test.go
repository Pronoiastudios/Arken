package agent

import (
	"context"
	"io"
	"testing"

	"harness/session"
)

func TestModelSwitchRoutesRequestsAcrossResumeAndBranches(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("alpha reply"), textSSE("beta reply"), textSSE("alpha fork"), textSSE("beta resumed")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "switch lifecycle", "provider/alpha")
	if err != nil {
		t.Fatal(err)
	}
	run := func(prompt, model string) {
		t.Helper()
		before := len(reqs)
		if err := ag.RunTurn(context.Background(), meta.ID, prompt); err != nil {
			t.Fatal(err)
		}
		if len(reqs) != before+1 || reqs[before].Model != model {
			t.Fatalf("request %d did not use %s: %+v", before, model, reqs)
		}
	}
	run("first question", "provider/alpha")
	if changed, err := ag.SwitchModel(meta.ID, "provider/beta"); err != nil || !changed {
		t.Fatalf("switch: changed=%v err=%v", changed, err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	switchID := tr.TipID()

	// Start a new agent and store instance, so the selected model must come
	// from disk, not an in-memory field left over from confirmation.
	st, err = session.NewStore(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	ag = New(ag.cfg, st, ag.systemPrompt, ag.reg, io.Discard)
	run("second question", "provider/beta")
	if len(reqs[1].Messages) < len(reqs[0].Messages)+2 {
		t.Fatal("switch discarded the previous conversation")
	}
	// Fork before the original assistant reply, leaving the beta switch on
	// the old branch. The new request must use the original alpha model.
	if _, err := ag.BranchTo(context.Background(), meta.ID, tr.Entries[1].ID, false); err != nil {
		t.Fatal(err)
	}
	run("fork question", "provider/alpha")
	if _, err := ag.BranchTo(context.Background(), meta.ID, switchID, false); err != nil {
		t.Fatal(err)
	}
	run("return to beta", "provider/beta")
}
