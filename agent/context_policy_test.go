package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"harness/session"
)

func TestSummaryKeepsReadableEvidenceAndBranchAttribution(t *testing.T) {
	raw := json.RawMessage(`{"reasoning":"duplicate scalar","reasoning_details":[{"type":"reasoning.text","text":"Rejected /tmp/old because its manifest failed."},{"type":"reasoning.summary","summary":"The alternative is still a proposal."},{"type":"reasoning.encrypted","data":"opaque-secret"}]}`)
	entries := []session.Entry{
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "Read /tmp/new."}, RawResponse: raw},
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "Partial visible work"}, RawResponse: json.RawMessage(`{"partial":true,"reasoning":"unfinished-secret"}`)},
		{Type: session.EntryBranchSummary, Summary: "Tried another approach."},
	}
	source := transcriptText(entries)
	for _, want := range []string{"Rejected /tmp/old", "still a proposal", "tentative", "Read /tmp/new", "Partial visible work", "BRANCH LEFT BEHIND"} {
		if !strings.Contains(source, want) {
			t.Fatalf("missing %q: %s", want, source)
		}
	}
	for _, unwanted := range []string{"duplicate scalar", "opaque-secret", "unfinished-secret"} {
		if strings.Contains(source, unwanted) {
			t.Fatalf("leaked %q", unwanted)
		}
	}
	messages, err := renderContext(entries)
	if err != nil || !strings.Contains(messages[len(messages)-1].Content, "branch left behind; historical context") {
		t.Fatalf("branch attribution missing from ordinary wire context: %v", err)
	}
}

func TestReasoningSwitchProjectionRestoresOriginalBlocks(t *testing.T) {
	var reqs []chatRequest
	a, st, _ := testAgent(t, scriptedServer(t, nil, &reqs))
	meta, _ := st.Create("", "switch reasoning", "test/original")
	raw := json.RawMessage(`{"reasoning_details":[{"type":"reasoning.text","text":"The first route failed.","signature":"signed","index":0},{"type":"reasoning.encrypted","data":"opaque","index":1}]}`)
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "u", Message: userMsg("inspect")},
		// No per-entry model: exercise legacy inference from the full path.
		{Type: session.EntryMessage, ID: "a", ParentID: "u", Message: &session.MessagePayload{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "c", Name: "read", ArgumentsText: "{  \"path\": \"x\" }"}}}, RawResponse: raw},
		{Type: session.EntryMessage, ID: "r", ParentID: "a", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "c", Text: "found"}},
	}
	for _, e := range entries {
		if err := st.AppendToBranch(meta.ID, e); err != nil {
			t.Fatal(err)
		}
	}
	before, err := a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SwitchModel(meta.ID, "test/destination"); err != nil {
		t.Fatal(err)
	}
	foreign, err := a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var assistant *chatMessage
	for i := range foreign.Messages {
		if foreign.Messages[i].Role == "assistant" {
			assistant = &foreign.Messages[i]
		}
	}
	if assistant == nil || len(assistant.ReasoningDetails) != 0 || assistant.Reasoning != "" || !strings.Contains(assistant.Content, "test/original") || !strings.Contains(assistant.Content, "first route failed") {
		t.Fatalf("incorrect foreign reasoning: %+v", assistant)
	}
	if assistant.ToolCalls[0].Function.Arguments != entries[1].Message.ToolCalls[0].ArgumentsText || foreign.Messages[len(foreign.Messages)-1].ToolCallID != "c" {
		t.Fatal("tool exchange changed on switch")
	}
	if _, err := a.SwitchModel(meta.ID, "test/original"); err != nil {
		t.Fatal(err)
	}
	restored, err := a.buildRequest(meta.ID)
	if err != nil || !reflect.DeepEqual(before.Messages, restored.Messages) {
		t.Fatalf("same-model replay not restored: %v", err)
	}
	reloaded, _ := st.Load(meta.ID)
	if !strings.Contains(string(reloaded.Entries[1].RawResponse), "opaque") || reloaded.Entries[1].Model != "" {
		t.Fatal("projection rewrote original history")
	}
}

func TestCompactedModelProvenanceUsesChronologicalPath(t *testing.T) {
	tr := &session.Transcript{Header: session.SessionHeader{Model: "original"}, LeafID: "comp", Entries: []session.Entry{
		{Type: session.EntryMessage, ID: "old", Message: userMsg("old")},
		{Type: session.EntryModelChange, ID: "change", ParentID: "old", Model: "second"},
		{Type: session.EntryMessage, ID: "kept", ParentID: "change", Message: userMsg("keep")},
		{Type: session.EntryMessage, ID: "answer", ParentID: "kept", Message: &session.MessagePayload{Role: "assistant", Text: "answer"}},
		{Type: session.EntryCompaction, ID: "comp", ParentID: "answer", Model: "second", FirstKeptEntryID: "kept", Summary: "brief"},
	}}
	resolved, err := requestEntries(tr, false, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range resolved {
		if e.ID == "answer" && e.Model != "second" {
			t.Fatalf("lost model change hidden by compaction: %+v", e)
		}
	}
}

func TestBranchSourceExcludesSharedCompactionSummary(t *testing.T) {
	tr := &session.Transcript{LeafID: "comp", Entries: []session.Entry{
		{Type: session.EntryMessage, ID: "shared", Message: userMsg("shared instruction")},
		{Type: session.EntryMessage, ID: "left", ParentID: "shared", Message: userMsg("branch experiment")},
		{Type: session.EntryCompaction, ID: "comp", ParentID: "left", FirstKeptEntryID: "left", Summary: "shared instruction plus branch experiment"},
	}}
	entries, err := (&Agent{}).divergentEntries(tr, "shared", "comp")
	if err != nil {
		t.Fatal(err)
	}
	source := transcriptText(entries)
	if strings.Contains(source, "shared instruction") || strings.Count(source, "branch experiment") != 1 {
		t.Fatalf("branch span contaminated: %s", source)
	}
}

func TestSummaryAllowanceGrowsAndLeavesDestinationRoom(t *testing.T) {
	small, _ := summaryOutputBudget(2000, 10000)
	large, ceiling := summaryOutputBudget(60000, 10000)
	if large <= small || large > ceiling || ceiling > 4096 {
		t.Fatalf("bad growth: %d %d %d", small, large, ceiling)
	}
	_, limited := summaryOutputBudget(60000, 200)
	if limited != 200 {
		t.Fatalf("ignored retained context: %d", limited)
	}
}

func TestSummaryPolicyAppliesToEveryStageAndBothScopes(t *testing.T) {
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprint(branch), func(t *testing.T) {
			var reqs []chatRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req chatRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				reqs = append(reqs, req)
				fmt.Fprint(w, textSSE("brief"))
			}))
			defer srv.Close()
			a, st, _ := compactTestAgent(t, srv, viableStagingThreshold(summaryPromptText))
			assertStagingViable(t, a, summaryPromptText)
			seedReasoningCatalog(t, a, "test/model", []string{"high"})
			a.systemPrompt += "\n\nconfigured-instructions-marker"
			tr := seedHistory(t, st, 100)
			if _, err := a.SetSessionReasoningEffort(tr.Header.ID, "high"); err != nil {
				t.Fatal(err)
			}
			var err error
			if branch {
				_, err = a.BranchTo(context.Background(), tr.Header.ID, tr.Entries[0].ID, true)
			} else {
				_, err = a.CompactNow(context.Background(), tr.Header.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(reqs) < 2 {
				t.Fatal("fixture did not exercise staging")
			}
			for _, req := range reqs {
				if req.Messages[0].Role != "system" || req.Messages[0].Content != summarySystemPromptText || len(req.Tools) != 0 {
					t.Fatal("wrong summarizer instructions or tools")
				}
				if req.Reasoning == nil || req.Reasoning.Effort != "high" {
					t.Fatal("summary ignored supported pin")
				}
				wire, _ := json.Marshal(req)
				if strings.Contains(string(wire), "configured-instructions-marker") || strings.Contains(string(wire), "non-programmer") {
					t.Fatal("ordinary instructions copied into summary request")
				}
			}
			final := reqs[len(reqs)-1].Messages[1].Content
			if branch != strings.Contains(final, "ONLY the work on the branch") {
				t.Fatalf("wrong final scope: %s", final)
			}
		})
	}
}

func TestOversizedSummaryRetainsLeafAndAccountsUsage(t *testing.T) {
	var reqs []chatRequest
	a, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{costTextSSE(strings.Repeat("oversized ", 1000), 0.01)}, &reqs), 4000)
	tr := seedHistory(t, st, 100)
	if did, err := a.CompactNow(context.Background(), tr.Header.ID); err == nil || did {
		t.Fatal("oversized summary accepted")
	}
	after, _ := st.Load(tr.Header.ID)
	if after.TipID() != tr.TipID() {
		t.Fatal("failed summary moved leaf")
	}
	if cost, err := a.SessionCost(tr.Header.ID); err != nil || cost != 0.01 {
		t.Fatalf("lost summary cost: %v %v", cost, err)
	}
}

func TestPendingContextIncludesOutputAndNewInput(t *testing.T) {
	a := &Agent{}
	tr := &session.Transcript{LeafID: "next", Entries: []session.Entry{
		{Type: session.EntryMessage, ID: "answer", Message: &session.MessagePayload{Role: "assistant", Text: strings.Repeat("a", 400)}, RawResponse: json.RawMessage(`{"usage":{"input":100}}`)},
		{Type: session.EntryMessage, ID: "next", ParentID: "answer", Message: userMsg(strings.Repeat("u", 400))},
	}}
	if got, ok := a.pendingContextTokens(tr, allImages); !ok || got < 300 {
		t.Fatalf("ignored request growth: %d %v", got, ok)
	}
	tr.Entries = append(tr.Entries, session.Entry{Type: session.EntryModelChange, ID: "switch", ParentID: "next", Model: "other"})
	tr.LeafID = "switch"
	if _, ok := a.pendingContextTokens(tr, allImages); ok {
		t.Fatal("reused measurement across model switch")
	}
}

func TestToolGrowthCompactsOlderTurnsWithoutSplittingActiveTurn(t *testing.T) {
	var reqs []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		reqs = append(reqs, req)
		if len(req.Tools) == 0 {
			fmt.Fprint(w, textSSE("brief"))
			return
		}
		if len(reqs) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call","function":{"name":"read","arguments":"{\"path\":\"missing\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1900,"completion_tokens":5}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, textSSE("done"))
	}))
	defer srv.Close()
	a, st, _ := compactTestAgent(t, srv, 1800)
	tr := seedHistory(t, st, 100)
	if err := a.RunTurn(context.Background(), tr.Header.ID, "active user intent"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) < 3 {
		t.Fatalf("no compaction between tool requests: %d", len(reqs))
	}
	final := reqs[len(reqs)-1]
	var user, call, result int = -1, -1, -1
	for i, m := range final.Messages {
		if m.Content == "active user intent" {
			user = i
		}
		if len(m.ToolCalls) > 0 {
			call = i
		}
		if m.Role == "tool" {
			result = i
		}
	}
	if user < 0 || call <= user || result != call+1 {
		t.Fatalf("active exchange split: user=%d call=%d result=%d", user, call, result)
	}
	after, _ := st.Load(tr.Header.ID)
	compactions := 0
	for _, e := range after.Entries {
		if e.Type == session.EntryCompaction {
			compactions++
		}
	}
	if compactions != 1 {
		t.Fatalf("compactions=%d, want one", compactions)
	}
}

func TestCompactionSummaryHasHistoricalAttribution(t *testing.T) {
	entries := []session.Entry{
		{Type: session.EntryCompaction, Summary: "Kept the plan and open work."},
		{Type: session.EntryBranchSummary, Summary: "Tried another approach."},
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages=%d", len(msgs))
	}
	if !strings.Contains(msgs[0].Content, "earlier conversation; historical context") || !strings.Contains(msgs[0].Content, "Kept the plan") {
		t.Fatalf("compaction attribution missing: %q", msgs[0].Content)
	}
	if msgs[0].Content == "Kept the plan and open work." {
		t.Fatal("compaction summary sent as bare user text")
	}
	if !strings.Contains(msgs[1].Content, "branch left behind; historical context") {
		t.Fatalf("branch attribution changed: %q", msgs[1].Content)
	}
	if msgs[0].Content == msgs[1].Content {
		t.Fatal("compaction and branch labels are indistinguishable")
	}
}

func TestWorkingDirectoryFactInStablePrefix(t *testing.T) {
	a, st, _ := testAgent(t, scriptedServer(t, nil, nil))
	cwd := t.TempDir()
	meta, err := st.Create(cwd, "cwd prefix")
	if err != nil {
		t.Fatal(err)
	}
	req, err := a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) < 2 || req.Messages[0].Role != "system" {
		t.Fatalf("prefix missing system: %+v", req.Messages)
	}
	// No configured extension in this fixture, so the directory fact is second.
	if req.Messages[1].Role != "user" || !strings.HasPrefix(req.Messages[1].Content, "[Working directory: "+cwd+" · Session started: ") {
		t.Fatalf("directory fact missing or misplaced: %+v", req.Messages)
	}
	// Stable across history growth within the same session.
	if err := st.AppendToBranch(meta.ID, session.Entry{Type: session.EntryMessage, ID: "u1", Message: userMsg("hello")}); err != nil {
		t.Fatal(err)
	}
	again, err := a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Messages[1].Content != req.Messages[1].Content {
		t.Fatalf("directory prefix unstable: %q vs %q", req.Messages[1].Content, again.Messages[1].Content)
	}

	// Legacy sessions without a stored CWD fall back to the launch dir.
	empty, err := st.Create("", "legacy cwd")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := a.buildRequest(empty.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy.Messages) < 2 || !strings.HasPrefix(legacy.Messages[1].Content, "[Working directory: ") {
		t.Fatalf("legacy fallback missing: %+v", legacy.Messages)
	}
}

func TestSessionStartPrefixFromSavedHeader(t *testing.T) {
	a, st, _ := testAgent(t, scriptedServer(t, nil, nil))
	const work = "/synthetic/work"
	for _, tc := range []struct {
		name, cwd, timestamp, want string
	}{
		{"utc", work, "2001-02-03T04:05:06.123456789Z", "[Working directory: " + work + " · Session started: 2001-02-03 04:05:06 UTC (Saturday)]"},
		{"offset", work, "2001-02-04T00:05:06+02:00", "[Working directory: " + work + " · Session started: 2001-02-03 22:05:06 UTC (Saturday)]"},
		{"missing", work, "", "[Working directory: " + work + "]"},
		{"invalid", work, "not a timestamp", "[Working directory: " + work + "]"},
		{"zero", work, "0001-01-01T00:00:00Z", "[Working directory: " + work + "]"},
		// A header without a CWD keeps the saved start; the directory falls back to the launch dir.
		{"no-cwd", "", "2001-02-03T04:05:06Z", "[Working directory: " + a.launchDir + " · Session started: 2001-02-03 04:05:06 UTC (Saturday)]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Read a historical session from disk so using launch time or the
			// current date cannot accidentally satisfy the expected prefix.
			header := session.SessionHeader{Type: "session", Version: session.FormatVersion,
				ID: tc.name, CWD: tc.cwd, Timestamp: tc.timestamp}
			data, err := json.Marshal(header)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(st.Dir, tc.name+".jsonl")
			original := append(data, '\n')
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			req, err := a.buildRequest(tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if len(req.Messages) != 2 || req.Messages[1].Role != "user" || req.Messages[1].Content != tc.want {
				t.Fatalf("session orientation: %+v, want %q", req.Messages, tc.want)
			}
			reopened, err := session.NewStore(st.Dir)
			if err != nil {
				t.Fatal(err)
			}
			resumed := New(a.cfg, reopened, a.systemPrompt, a.reg, &strings.Builder{})
			again, err := resumed.buildRequest(tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(req.Messages, again.Messages) {
				t.Fatalf("prefix changed on resume: %+v vs %+v", req.Messages, again.Messages)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(original) {
				t.Fatalf("reading session changed saved data: %v", err)
			}
		})
	}
}

func TestReasoningScalarDedupedOnlyWhenRedundant(t *testing.T) {
	duplicate := json.RawMessage(`{"reasoning":"hello world","reasoning_details":[{"type":"reasoning.text","text":"hello world"}]}`)
	msgs, err := renderContext([]session.Entry{
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "done"}, RawResponse: duplicate},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Reasoning != "" || len(msgs[0].ReasoningDetails) != 1 {
		t.Fatalf("duplicate scalar not deduped: %+v", msgs)
	}

	// Whitespace may carry meaning in code and literals: keep both forms.
	wrapped := json.RawMessage(`{"reasoning":"hello\nworld","reasoning_details":[{"type":"reasoning.text","text":"hello world"}]}`)
	msgs, err = renderContext([]session.Entry{
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "done"}, RawResponse: wrapped},
	})
	if err != nil {
		t.Fatal(err)
	}
	if msgs[0].Reasoning != "hello\nworld" || len(msgs[0].ReasoningDetails) != 1 {
		t.Fatalf("whitespace-distinct reasoning lost: %+v", msgs[0])
	}

	// Divergent scalar contributes additional content: keep both.
	divergent := json.RawMessage(`{"reasoning":"extra insight","reasoning_details":[{"type":"reasoning.text","text":"different"}]}`)
	msgs, err = renderContext([]session.Entry{
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "done"}, RawResponse: divergent},
	})
	if err != nil {
		t.Fatal(err)
	}
	if msgs[0].Reasoning != "extra insight" || len(msgs[0].ReasoningDetails) != 1 {
		t.Fatalf("divergent scalar incorrectly dropped: %+v", msgs)
	}

	// Opaque-only details carry no readable text: scalar is the only
	// readable form and must be kept alongside the complete blocks.
	opaque := json.RawMessage(`{"reasoning":"visible","reasoning_details":[{"type":"reasoning.encrypted","data":"opaque"}]}`)
	msgs, err = renderContext([]session.Entry{
		{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "done"}, RawResponse: opaque},
	})
	if err != nil {
		t.Fatal(err)
	}
	if msgs[0].Reasoning != "visible" || len(msgs[0].ReasoningDetails) != 1 {
		t.Fatalf("opaque case lost data: %+v", msgs)
	}
}
