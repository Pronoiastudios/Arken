package agent

import (
	"testing"

	"harness/session"
	"harness/tools"
)

func TestInitFreshResearchOnIsDurable(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create("", "fresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.InitFreshResearch(meta.ID, true); err != nil {
		t.Fatal(err)
	}
	if !ag.ResearchMode() {
		t.Fatal("fresh research-on must activate restrictions")
	}
	if hasAvailableTool(ag.reg, "write") {
		t.Fatal("fresh research-on must block write")
	}
	on, found := ag.RecordedResearchState(meta.ID)
	if !found || !on {
		t.Fatalf("fresh research-on must record ToolsOff: on=%v found=%v", on, found)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries) == 0 || tr.Entries[0].Type != session.EntryActiveTools || len(tr.Entries[0].ToolsOff) != len(tools.ResearchBlockedTools) {
		t.Fatalf("first entry must be durable ToolsOff: %+v", tr.Entries)
	}
	if ag.researchDebt {
		t.Fatal("fresh init must not leave research debt")
	}
}

func TestInitFreshResearchOffIsDurable(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	// Seed debt like a pre-session ToggleResearch("") then ensure fresh
	// build replaces it with the chosen mode.
	if on, err := ag.ToggleResearch(""); err != nil || !on {
		t.Fatalf("setup toggle: on=%v err=%v", on, err)
	}
	meta, err := st.Create("", "fresh-build")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.InitFreshResearch(meta.ID, false); err != nil {
		t.Fatal(err)
	}
	if ag.ResearchMode() {
		t.Fatal("fresh research-off must leave tools available")
	}
	if !hasAvailableTool(ag.reg, "write") {
		t.Fatal("fresh research-off must keep write available")
	}
	if on, found := ag.RecordedResearchState(meta.ID); !found || on {
		t.Fatal("fresh build mode must survive resume")
	}
	if ag.researchDebt {
		t.Fatal("fresh init must clear deferred debt")
	}
}

func TestResetPendingResearchSetsDebt(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, _, _ := testAgent(t, srv)
	ag.ResetPendingResearch(true)
	if !ag.ResearchMode() {
		t.Fatal("pending reset on must activate restrictions")
	}
	if !ag.researchDebt {
		t.Fatal("pending reset on must defer ToolsOff for the next session")
	}
	ag.ResetPendingResearch(false)
	if ag.ResearchMode() {
		t.Fatal("pending reset off must leave tools available")
	}
	if !ag.researchDebt {
		t.Fatal("pending reset off must defer ToolsOn for the next session")
	}
	// Reset on must override a build-mode leftover, not inherit it.
	ag.ResetPendingResearch(true)
	if !ag.ResearchMode() || !ag.researchDebt {
		t.Fatal("pending reset on must override previous build state")
	}
}
