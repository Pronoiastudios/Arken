package agent

import (
	"context"
	"io"
	"testing"

	"harness/config"
	"harness/session"
	"harness/tools"
)

func TestCompactedBranchRetainsSettingsAcrossReloadAndNavigation(t *testing.T) {
	for _, effort := range []string{"high", "off", ""} {
		t.Run("effort="+effort, func(t *testing.T) {
			st, err := session.NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			meta, err := st.Create(t.TempDir(), "state", "alpha")
			if err != nil {
				t.Fatal(err)
			}
			reg, err := tools.Default()
			if err != nil {
				t.Fatal(err)
			}
			ag := New(&config.Config{DefaultModel: "fallback", Models: map[string]config.ModelPreferences{"beta": {ReasoningEffort: "high"}}}, st, "system", reg, io.Discard)
			parent := ""
			appendEntry := func(e session.Entry) string {
				t.Helper()
				if err := ag.appendEntry(meta.ID, parent, &e); err != nil {
					t.Fatal(err)
				}
				parent = e.ID
				return e.ID
			}
			appendEntry(session.Entry{Type: session.EntryReasoningChange, Effort: "low"})
			oldBranch := appendEntry(session.Entry{Type: session.EntryActiveTools, ToolsOff: tools.ResearchBlockedTools})
			appendEntry(session.Entry{Type: session.EntryModelChange, Model: "beta"})
			appendEntry(session.Entry{Type: session.EntryReasoningChange, Effort: effort})
			appendEntry(session.Entry{Type: session.EntryActiveTools, ToolsOn: tools.ResearchBlockedTools})
			firstKept := appendEntry(session.Entry{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "keep this"}})
			appendEntry(session.Entry{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "answer"}})
			appendEntry(session.Entry{Type: session.EntryCompaction, FirstKeptEntryID: firstKept, Summary: "brief", Model: "beta", ToolsOn: tools.ResearchBlockedTools})
			// A second compaction must not require a new pin or rewrite old entries.
			secondKept := appendEntry(session.Entry{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "continue"}})
			compactedBranch := appendEntry(session.Entry{Type: session.EntryCompaction, FirstKeptEntryID: secondKept, Summary: "new brief", Model: "beta", ToolsOn: tools.ResearchBlockedTools})
			st, err = session.NewStore(st.Dir)
			if err != nil {
				t.Fatal(err)
			}
			ag = New(ag.cfg, st, "system", reg, io.Discard)
			check := func(model, pin string, research bool) {
				t.Helper()
				if got := ag.SessionModel(meta.ID); got != model {
					t.Errorf("model=%q, want %q", got, model)
				}
				if got := ag.SessionReasoningEffort(meta.ID); got != pin {
					t.Errorf("effort=%q, want %q", got, pin)
				}
				if got, found := ag.RecordedResearchState(meta.ID); !found || got != research {
					t.Errorf("research=%v found=%v, want %v", got, found, research)
				}
			}
			check("beta", effort, false)
			if _, err := ag.BranchTo(context.Background(), meta.ID, oldBranch, false); err != nil {
				t.Fatal(err)
			}
			check("alpha", "low", true)
			if _, err := ag.BranchTo(context.Background(), meta.ID, compactedBranch, false); err != nil {
				t.Fatal(err)
			}
			check("beta", effort, false)
			if _, err := ag.SwitchModel(meta.ID, "alpha"); err != nil {
				t.Fatal(err)
			}
			check("alpha", "", false)
		})
	}
}

func TestManualCompactionDoesNotReusePreviousContextMeasurement(t *testing.T) {
	var reqs []chatRequest
	steps := make([]string, 64)
	for i := range steps {
		steps[i] = textSSE("brief")
	}
	ag, st, _ := compactTestAgent(t, compactScriptedServer(t, steps, &reqs), 800)
	tr := seedHistory(t, st, 15)
	injectUsageTail(t, tr, 550)
	tail := tr.Entries[len(tr.Entries)-1]
	if err := st.Append(tr.Header.ID, tail); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(tr.Header.ID, tail.ID); err != nil {
		t.Fatal(err)
	}
	if did, err := ag.CompactNow(context.Background(), tr.Header.ID); err != nil || !did {
		t.Fatalf("compact=%v: %v", did, err)
	}
	before := len(reqs)
	if err := ag.RunTurn(context.Background(), tr.Header.ID, "continue"); err != nil {
		t.Fatal(err)
	}
	if got := len(reqs) - before; got != 1 {
		t.Fatalf("next turn made %d calls, want exactly one (no redundant summary)", got)
	}
	after, err := st.Load(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range after.Entries {
		if e.Type == session.EntryCompaction {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("stored %d compactions, want 1", count)
	}
}
