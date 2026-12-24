package agent

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"harness/session"
	"harness/tools"
)

func TestResearchModeBlocksWritingTools(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "should-not-exist.txt")
	var reqs []chatRequest
	srv := scriptedServer(t, []string{
		toolCallSSE("cw", "write", `{"path":"`+target+`","content":"nope"}`),
		textSSE("Staying read-only."),
	}, &reqs)
	ag, st, _ := testAgent(t, srv)
	webTool, stopWeb := tools.NewWebsearchTool("http://127.0.0.1:1", "", "", false)
	t.Cleanup(stopWeb)
	if err := ag.reg.Register(webTool); err != nil {
		t.Fatal(err)
	}

	meta, err := st.Create("", "research")
	if err != nil {
		t.Fatal(err)
	}
	on, err := ag.ToggleResearch(meta.ID)
	if err != nil || !on {
		t.Fatalf("toggle on: on=%v err=%v", on, err)
	}

	if err := ag.RunTurn(context.Background(), meta.ID, "write a file please"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("write must never touch disk in discuss mode (stat err: %v)", err)
	}

	advertised := map[string]bool{}
	for _, tl := range reqs[0].Tools {
		advertised[tl.Function.Name] = true
	}
	for _, name := range []string{"read", "glob", "grep", "web", "write", "edit", "bash"} {
		if !advertised[name] {
			t.Fatalf("interactive discuss mode dropped %s from the tool list: %v", name, advertised)
		}
	}
	if len(reqs) != 2 {
		t.Fatalf("turn must continue past refusal, requests=%d", len(reqs))
	}

	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	first := tr.Entries[0]
	if first.Type != session.EntryActiveTools || len(first.ToolsOff) != 3 {
		t.Fatalf("toggle must record active_tools_change first: %+v", first)
	}
	user := tr.Entries[1]
	if user.Type != session.EntryMessage || user.Message.Role != "user" {
		t.Fatalf("no notice may sit between toggle and user message: %+v", user)
	}
	res := tr.Entries[3]
	if !res.Message.IsError || !strings.Contains(res.Message.Text, "blocked in discuss mode") {
		t.Fatalf("refusal must say 'blocked in discuss mode': %+v", res.Message)
	}

	for _, req := range reqs {
		assertModeNotices(t, req, "[Arken: Discuss mode enabled.]")
	}
	path, _ := tr.PathToLeaf()
	eqIDs(t, path, ids(tr.Entries))
}

func TestResearchToggleBeforeAnyTurnAnnouncesOnlyFinalMode(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("hello")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "flick")

	if _, err := ag.ToggleResearch(meta.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ag.ToggleResearch(meta.ID); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}

	tr, _ := st.Load(meta.ID)
	var kinds []session.EntryType
	for _, e := range tr.Entries {
		kinds = append(kinds, e.Type)
	}
	want := []session.EntryType{
		session.EntryActiveTools, session.EntryActiveTools,
		session.EntryMessage, session.EntryMessage,
	}
	if len(kinds) != len(want) {
		t.Fatalf("entry kinds: %v want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("entry kinds: %v want %v", kinds, want)
		}
	}
	if got, want := tr.Entries[1].ToolsOn, tools.ResearchBlockedTools; len(got) != len(want) {
		t.Fatalf("leaving research must record restored tools: %+v", tr.Entries[1])
	}
	assertModeNotices(t, reqs[0], "[Arken: Full tools enabled.]")
	for _, e := range tr.Entries {
		if e.Type == session.EntryCustomMessage {
			t.Fatalf("toggle without turns must not inject any message: %+v", e)
		}
	}
}

func TestToggleBeforeSessionStillAnnotatesFirstTurn(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("hello")}, &reqs)
	ag, st, _ := testAgent(t, srv)

	if on, err := ag.ToggleResearch(""); err != nil || !on {
		t.Fatalf("toggle without session: on=%v err=%v", on, err)
	}
	meta, _ := st.Create("", "late")
	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}

	tr, _ := st.Load(meta.ID)
	first := tr.Entries[0]
	if first.Type != session.EntryActiveTools || len(first.ToolsOff) != 3 {
		t.Fatalf("first entry must record the deferred toggle: %+v", first)
	}
	if tr.Entries[1].Message == nil || tr.Entries[1].Message.Role != "user" {
		t.Fatalf("user message must follow the annotation: %+v", tr.Entries[1])
	}
	if ag.researchDebt {
		t.Fatal("annotation debt must clear after first turn")
	}
}

func TestResearchPolicyIsRestoredPerSession(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	restricted, _ := st.Create("", "restricted")
	defaultMode, _ := st.Create("", "default")

	if err := ag.InitFreshResearch(restricted.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := ag.InitFreshResearch(defaultMode.ID, false); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(restricted.ID)
	if err != nil {
		t.Fatal(err)
	}
	ag.activateSessionResearch(restricted.ID, tr)
	if !ag.ResearchMode() || hasAvailableTool(ag.reg, "write") {
		t.Fatal("restricted session did not restore its blocked write policy")
	}
	tr, err = st.Load(defaultMode.ID)
	if err != nil {
		t.Fatal(err)
	}
	ag.activateSessionResearch(defaultMode.ID, tr)
	if ag.ResearchMode() || !hasAvailableTool(ag.reg, "write") {
		t.Fatal("default-mode session inherited another session's restrictions")
	}
}

func hasAvailableTool(reg *tools.Registry, name string) bool {
	for _, def := range reg.Available() {
		if def.Name == name {
			return true
		}
	}
	return false
}

func ids(es []session.Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}

func assertModeNotices(t *testing.T, req chatRequest, want ...string) {
	t.Helper()
	var got []string
	for _, m := range req.Messages {
		if m.Role == "user" && strings.HasPrefix(m.Content, "[Arken: ") {
			got = append(got, m.Content)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mode notices %q, want %q", got, want)
	}
}

func TestModeChangesPreservePrefixAcrossResumeAndBranch(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("plan"), textSSE("done"), textSSE("review"), textSSE("other")}, &reqs)
	a, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "modes")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.InitFreshResearch(meta.ID, true); err != nil {
		t.Fatal(err)
	}
	run := func(prompt string) {
		t.Helper()
		if err := a.RunTurn(context.Background(), meta.ID, prompt); err != nil {
			t.Fatal(err)
		}
	}
	run("plan")
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	branchPoint := tr.TipID()
	for _, prompt := range []string{"go ahead", "review"} {
		if _, err := a.ToggleResearch(meta.ID); err != nil {
			t.Fatal(err)
		}
		run(prompt)
	}
	const restricted = "[Arken: Discuss mode enabled.]"
	const full = "[Arken: Full tools enabled.]"
	assertModeNotices(t, reqs[0], restricted)
	assertModeNotices(t, reqs[1], restricted, full)
	assertModeNotices(t, reqs[2], restricted, full, restricted)
	for i := 1; i < 3; i++ {
		prev, next := reqs[i-1], reqs[i]
		if !reflect.DeepEqual(prev.Tools, next.Tools) || len(next.Messages) <= len(prev.Messages) || !reflect.DeepEqual(prev.Messages, next.Messages[:len(prev.Messages)]) {
			t.Fatalf("toggle %d changed an earlier message or tool definition", i)
		}
	}
	// Rebuild using a fresh registry, with no inherited in-memory mode.
	resumed, _, _ := testAgent(t, srv)
	resumed.store = st
	a = resumed
	restored, err := a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.Messages) < len(reqs[2].Messages) || !reflect.DeepEqual(restored.Messages[:len(reqs[2].Messages)], reqs[2].Messages) {
		t.Fatal("resume changed the earlier mode sequence")
	}
	if err := st.SetLeaf(meta.ID, branchPoint); err != nil {
		t.Fatal(err)
	}
	run("another plan")
	assertModeNotices(t, reqs[3], restricted)
	if !a.ResearchMode() || hasAvailableTool(a.reg, "write") {
		t.Fatal("branch lost its dispatch restriction")
	}
}

func TestCompactionPreservesModesAtRetainedUserTurns(t *testing.T) {
	// The cut removes the full-tools setting and puts a discuss snapshot
	// ahead of a retained full-tools turn. Neither should change that turn.
	tr := &session.Transcript{LeafID: "cut", Entries: []session.Entry{
		{Type: session.EntryActiveTools, ID: "on", ToolsOn: tools.ResearchBlockedTools},
		{Type: session.EntryMessage, ID: "kept", ParentID: "on", Message: userMsg("make it")},
		{Type: session.EntryActiveTools, ID: "off", ParentID: "kept", ToolsOff: tools.ResearchBlockedTools},
		{Type: session.EntryMessage, ID: "next", ParentID: "off", Message: userMsg("review")},
		{Type: session.EntryCompaction, ID: "cut", ParentID: "next", FirstKeptEntryID: "kept", Summary: "prior", ToolsOff: tools.ResearchBlockedTools},
	}}
	entries, err := requestEntries(tr, false, true)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Content)
	}
	want := []string{"[Summary of earlier conversation; historical context]\nprior", "[Arken: Full tools enabled.]", "make it", "[Arken: Discuss mode enabled.]", "review"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mode placement after cut: %q", got)
	}
}

func TestPipedTurnOnFullToolsBranch(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("plan"), textSSE("review"), textSSE("done")}, &reqs)
	ui, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "mixed input")
	if err != nil {
		t.Fatal(err)
	}
	if err := ui.InitFreshResearch(meta.ID, false); err != nil {
		t.Fatal(err)
	}
	pipe, _, _ := testAgent(t, srv)
	pipe.store = st
	pipe.SetPipedMode()
	for _, a := range []*Agent{ui, pipe, ui} {
		if err := a.RunTurn(context.Background(), meta.ID, "next"); err != nil {
			t.Fatal(err)
		}
	}
	assertModeNotices(t, reqs[1])
	assertModeNotices(t, reqs[2], fullToolsNotice, discussNotice, fullToolsNotice)
	if ui.ResearchMode() {
		t.Fatal("piped input changed the saved interactive mode")
	}
}
