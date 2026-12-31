package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"harness/session"
)

func TestBranchCancellationsIdentifyExactStep(t *testing.T) {
	query := session.Entry{Type: session.EntryMessage, ID: "query", Message: userMsg("question")}
	call := session.Entry{Type: session.EntryMessage, ID: "call", ParentID: "query", Message: &session.MessagePayload{
		Role: "assistant", ToolCalls: []session.ToolCall{{ID: "tool", Name: "bash", Arguments: json.RawMessage(`{}`)}},
	}}
	result := session.Entry{Type: session.EntryMessage, ID: "result", ParentID: "call", Message: &session.MessagePayload{
		Role: "toolResult", ToolCallID: "tool", Text: "completed successfully",
	}}
	for _, tc := range []struct {
		name, parent, target, content, want string
		extra                               []session.Entry
		raw                                 json.RawMessage
	}{
		{name: "no output after completed tools", parent: "result", want: "outcome", raw: json.RawMessage(`{"partial":true}`)},
		{name: "no output before response headers", parent: "result", want: "outcome"},
		{name: "empty retry after earlier partial", parent: "recovery", target: "outcome", want: "outcome", extra: []session.Entry{
			{Type: session.EntryMessage, ID: "earlier-partial", ParentID: "result", RawResponse: json.RawMessage(`{"partial":true}`), Message: &session.MessagePayload{Role: "assistant", Text: "earlier interrupted attempt"}},
			{Type: session.EntryCustomMessage, ID: "recovery", ParentID: "earlier-partial", CustomType: "provider_recovery"},
		}},
		{name: "partial reply", parent: "partial", want: "partial", extra: []session.Entry{
			{Type: session.EntryMessage, ID: "partial", ParentID: "result", RawResponse: json.RawMessage(`{"partial":true}`), Message: &session.MessagePayload{Role: "assistant", Text: "half an answer"}},
		}},
		{name: "reasoning only", parent: "reason", want: "reason", extra: []session.Entry{
			{Type: session.EntryMessage, ID: "reason", ParentID: "result", RawResponse: json.RawMessage(`{"partial":true,"reasoning":"unfinished thought"}`), Message: &session.MessagePayload{Role: "assistant"}},
		}},
		{name: "explicit tool interruption", parent: "result", target: "call", want: "call"},
		{name: "legacy canceled tool", parent: "canceled-result", want: "call", extra: []session.Entry{
			{Type: session.EntryMessage, ID: "canceled-result", ParentID: "call", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "tool", Text: "error: context canceled", IsError: true}},
		}},
		{name: "parked sibling is not the canceled reply", parent: "result", want: "outcome", extra: []session.Entry{
			{Type: session.EntryMessage, ID: "sibling", ParentID: "query", RawResponse: json.RawMessage(`{"partial":true}`), Message: &session.MessagePayload{Role: "assistant", Text: "other branch"}},
		}},
		{name: "provider failure is not canceled", parent: "result", content: "[turn failed — received output is partial]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := []session.Entry{query, call, result}
			entries = append(entries, tc.extra...)
			content := tc.content
			if content == "" {
				content = "[turn interrupted by user — received output is partial]"
			}
			entries = append(entries, session.Entry{Type: session.EntryCustomMessage, ID: "outcome", ParentID: tc.parent,
				CustomType: "turn_outcome", Content: content, TargetID: tc.target, RawResponse: tc.raw})
			tr := &session.Transcript{Entries: entries}
			marked := BranchCancellations(tr)
			if tc.want == "" {
				if len(marked) != 0 {
					t.Fatalf("ordinary failure marked canceled: %v", marked)
				}
				return
			}
			if len(marked) != 1 || !marked[tc.want] {
				t.Fatalf("canceled targets = %v, want only %q", marked, tc.want)
			}
			found := false
			for _, target := range (&Agent{}).BranchTargets(tr) {
				found = found || target.ID == tc.want
			}
			if !found {
				t.Fatalf("interrupted step %q is not selectable", tc.want)
			}
		})
	}
}

func TestBranchBeforeCanceledEmptyReplyKeepsCompletedTools(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "empty-canceled-reply")
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "query", Message: userMsg("do work")},
		{Type: session.EntryMessage, ID: "call", ParentID: "query", Message: &session.MessagePayload{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "tool", Name: "bash", Arguments: json.RawMessage(`{}`)}}}},
		{Type: session.EntryMessage, ID: "result", ParentID: "call", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "tool", Text: "finished work"}},
		{Type: session.EntryCustomMessage, ID: "canceled", ParentID: "result", CustomType: "turn_outcome", Content: "[turn interrupted by user — received output is partial]"},
	}
	for _, e := range entries {
		if err := st.Append(meta.ID, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetLeaf(meta.ID, "canceled"); err != nil {
		t.Fatal(err)
	}
	if _, err := ag.BranchTo(context.Background(), meta.ID, "canceled", false); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.TipID() != "result" {
		t.Fatalf("branch before canceled reply discarded completed work: tip=%q", tr.TipID())
	}
	active, err := session.ContextEntries(tr)
	if err != nil || len(active) != 3 || active[2].ID != "result" {
		t.Fatalf("completed tool exchange missing: %+v, %v", active, err)
	}
	if len(ag.BranchTargets(tr)) != 3 {
		t.Fatal("parked cancellation disappeared from navigation")
	}
}

func TestLabelCurrentWaitsForRunningTurnAndLabelsSettledReply(t *testing.T) {
	requestStarted := make(chan struct{})
	releaseReply := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(requestStarted)
		<-releaseReply
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textSSE("settled reply")))
	}))
	t.Cleanup(srv.Close)
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create("", "label-running-turn")
	if err != nil {
		t.Fatal(err)
	}

	turnDone := make(chan error, 1)
	go func() { turnDone <- ag.RunTurn(context.Background(), meta.ID, "question") }()
	select {
	case <-requestStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not reach provider")
	}
	labelDone := make(chan error, 1)
	go func() { labelDone <- ag.LabelCurrent(meta.ID, "during reply") }()
	select {
	case err := <-labelDone:
		t.Fatalf("label completed before the running turn settled: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseReply)
	select {
	case err := <-turnDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not finish")
	}
	select {
	case err := <-labelDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("label did not save after the turn")
	}

	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var assistantID string
	for _, entry := range tr.Entries {
		if entry.Message != nil && entry.Message.Role == "assistant" {
			assistantID = entry.ID
		}
	}
	if got := ag.EntryLabelAt(tr, assistantID); got != "during reply" {
		t.Fatalf("settled reply label = %q", got)
	}
}

func TestCommonAncestorAndBranchTargets(t *testing.T) {
	dir := t.TempDir()
	st, _ := session.NewStore(dir)
	meta, _ := st.Create("", "branch-test")
	// build: A -> B -> C, then hop back to B and fork D
	mk := func(parent string, e session.Entry) string {
		e.ID = session.NewID()
		e.ParentID = parent
		if err := st.Append(meta.ID, e); err != nil {
			t.Fatal(err)
		}
		st.SetLeaf(meta.ID, e.ID)
		return e.ID
	}
	aID := mk("", session.Entry{Type: session.EntryMessage, Message: userMsg("a")})
	bID := mk(aID, session.Entry{Type: session.EntryMessage, Message: userMsg("b")})
	cID := mk(bID, session.Entry{Type: session.EntryMessage, Message: userMsg("c")})
	dID := mk(bID, session.Entry{Type: session.EntryMessage, Message: userMsg("d")})

	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	anc, err := tr.CommonAncestor(cID, dID)
	if err != nil {
		t.Fatal(err)
	}
	if anc != bID {
		t.Fatalf("common ancestor of c/d = %s, want b(%s)", anc, bID)
	}
	if tr.TipID() != dID {
		t.Fatalf("tip = %s, want d", tr.TipID())
	}
	targets := (&Agent{}).BranchTargets(tr)
	if len(targets) != 4 {
		t.Fatalf("branch targets = %d, want all four recorded turns", len(targets))
	}
	foundParked := false
	for _, target := range targets {
		if target.ID == cID {
			foundParked = true
		}
	}
	if !foundParked {
		t.Fatal("parked c branch disappeared from navigation targets")
	}

	// A second root has no shared entry with the first tree; the implicit
	// session root is the common ancestor, not an error.
	root2 := mk("", session.Entry{Type: session.EntryMessage, Message: userMsg("separate root")})
	tr, err = st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if anc, err := tr.CommonAncestor(aID, root2); err != nil || anc != "" {
		t.Fatalf("distinct roots = %q, %v; want the implicit root", anc, err)
	}
}

func TestBranchTargetsKeepImageOnlyTurnNavigable(t *testing.T) {
	tr := &session.Transcript{Entries: []session.Entry{{
		Type:    session.EntryMessage,
		ID:      "photo",
		Message: &session.MessagePayload{Role: "user", Images: []string{"/tmp/photo.png"}},
	}}}
	targets := (&Agent{}).BranchTargets(tr)
	if len(targets) != 1 || targets[0].ID != "photo" {
		t.Fatalf("image-only turn dropped from branch targets: %+v", targets)
	}
}

func TestBranchToMovesLeaf(t *testing.T) {
	srv := fakeOpenRouter(t, 200, textSSE("one brief"))
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "branch-nav")
	mk := func(parent string, e session.Entry) string {
		e.ID = session.NewID()
		e.ParentID = parent
		if err := st.Append(meta.ID, e); err != nil {
			t.Fatal(err)
		}
		st.SetLeaf(meta.ID, e.ID)
		return e.ID
	}
	aID := mk("", session.Entry{Type: session.EntryMessage, Message: userMsg("a")})
	mk(aID, session.Entry{Type: session.EntryMessage, Message: userMsg("b")})

	// Selecting a conversation message forks from its parent. Because a is the
	// root, this hop lands before the first entry and the summary becomes a new
	// root child.
	summary, err := ag.BranchTo(context.Background(), meta.ID, aID, true)
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	ents, _ := session.ContextEntries(tr)
	last := ents[len(ents)-1]
	// per §15.8.2 the branch_summary becomes the new leaf
	if last.Type != session.EntryBranchSummary {
		t.Fatalf("expected branch_summary at path tip, got %s", last.Type)
	}
	if tr.TipID() != last.ID {
		t.Fatalf("tip = %s, want the summary entry %s", tr.TipID(), last.ID)
	}
	if !strings.Contains(summary, "one brief") {
		t.Fatalf("summary missing content: %q", summary)
	}
	if last.Summary != summary {
		t.Fatalf("stored summary differs: %q vs %q", last.Summary, summary)
	}
	if last.FromID != "" || last.ParentID != "" {
		t.Fatalf("root fork alignment wrong: fromId=%q parentId=%q", last.FromID, last.ParentID)
	}
	if len(last.RawResponse) == 0 {
		t.Fatal("branch summary provider usage was not retained")
	}
}

func TestBranchToRejectsMissingTargetAndCanLeaveEmptyRoot(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "branch-validation")
	root := session.Entry{Type: session.EntryMessage, ID: "root", Message: userMsg("root")}
	if err := st.Append(meta.ID, root); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, root.ID); err != nil {
		t.Fatal(err)
	}
	child := session.Entry{Type: session.EntryMessage, ID: "child", ParentID: root.ID, Message: userMsg("child")}
	if err := st.Append(meta.ID, child); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, child.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := ag.BranchTo(context.Background(), meta.ID, "missing", false); err == nil {
		t.Fatal("missing branch target was accepted")
	}
	if _, err := ag.BranchTo(context.Background(), meta.ID, root.ID, false); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	if tr.TipID() != "" || !tr.HasLeaf {
		t.Fatalf("root fork = tip %q hasLeaf=%v, want explicit empty leaf", tr.TipID(), tr.HasLeaf)
	}
	if _, err := ag.BranchTo(context.Background(), meta.ID, root.ID, false); err != nil {
		t.Fatalf("explicit empty leaf could not be revisited: %v", err)
	}
}

func TestLabelEntryAndRead(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "label-test")
	mk := func(parent string, e session.Entry) string {
		e.ID = session.NewID()
		e.ParentID = parent
		if err := st.Append(meta.ID, e); err != nil {
			t.Fatal(err)
		}
		st.SetLeaf(meta.ID, e.ID)
		return e.ID
	}
	aID := mk("", session.Entry{Type: session.EntryMessage, Message: userMsg("hi")})

	if err := ag.LabelEntry(meta.ID, aID, "ideas"); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	if got := ag.EntryLabelAt(tr, aID); got != "ideas" {
		t.Fatalf("label at %s = %q, want ideas", aID, got)
	}
	if err := ag.LabelEntry(meta.ID, "nonexistent", "x"); err == nil {
		t.Fatal("labeling a missing entry must fail")
	}
}

func userMsg(text string) *session.MessagePayload {
	return &session.MessagePayload{Role: "user", Text: text}
}

func TestBranchSummaryLifecycleNoSummarize(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "branch-quiet")
	mk := func(parent string, e session.Entry) string {
		e.ID = session.NewID()
		e.ParentID = parent
		if err := st.Append(meta.ID, e); err != nil {
			t.Fatal(err)
		}
		st.SetLeaf(meta.ID, e.ID)
		return e.ID
	}
	aID := mk("", session.Entry{Type: session.EntryMessage, Message: userMsg("a")})
	mk(aID, session.Entry{Type: session.EntryMessage, Message: userMsg("b")})

	if _, err := ag.BranchTo(context.Background(), meta.ID, aID, false); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	ents, _ := session.ContextEntries(tr)
	for _, e := range ents {
		if e.Type == session.EntryBranchSummary {
			t.Fatalf("summarize=false must not append a branch_summary")
		}
	}
	// no provider call should have happened; verify no assistant entries
	var asst int
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "assistant" {
			asst++
		}
	}
	if asst != 0 {
		t.Fatalf("summarize=false must not call the provider; %d assistant entries", asst)
	}
}

func TestBranchToCurrentLeafIsNoOp(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "current-leaf")
	root := session.Entry{Type: session.EntryMessage, ID: "root", Message: userMsg("root")}
	if err := st.Append(meta.ID, root); err != nil {
		t.Fatal(err)
	}
	leaf := session.Entry{Type: session.EntryMessage, ID: "leaf", ParentID: root.ID, Message: userMsg("leaf")}
	if err := st.Append(meta.ID, leaf); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, leaf.ID); err != nil {
		t.Fatal(err)
	}

	summary, err := ag.BranchTo(context.Background(), meta.ID, leaf.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if summary != "" {
		t.Fatalf("no-op produced a summary: %q", summary)
	}
	after, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.TipID() != leaf.ID {
		t.Fatalf("current-leaf no-op moved tip to %q", after.TipID())
	}
}

func TestCurrentReplyBehindSettingsStaysOnBranch(t *testing.T) {
	a, st, _ := testAgent(t, fakeOpenRouter(t, 500, "unexpected summary"))
	meta, _ := st.Create("", "settings")
	for _, e := range []session.Entry{
		{Type: session.EntryMessage, ID: "q", Message: userMsg("hello")},
		{Type: session.EntryMessage, ID: "reply", ParentID: "q", Message: &session.MessagePayload{Role: "assistant", Text: "answer"}},
	} {
		if err := st.AppendToBranch(meta.ID, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.InitFreshResearch(meta.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := a.LabelCurrent(meta.ID, "keep"); err != nil {
		t.Fatal(err)
	}
	before, _ := st.Load(meta.ID)
	if _, err := a.BranchTo(context.Background(), meta.ID, "reply", true); err != nil {
		t.Fatal(err)
	}
	after, _ := st.Load(meta.ID)
	if before.TipID() != after.TipID() || len(before.Entries) != len(after.Entries) || !a.ResearchMode() {
		t.Fatal("dropped answer or settings")
	}
}
