package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/config"
	"harness/session"
	"harness/tools"
)

func compactScriptedServer(t *testing.T, sseSteps []string, reqs *[]chatRequest) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		*reqs = append(*reqs, req)
		if len(*reqs) > len(sseSteps) {
			http.Error(w, "script exhausted", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseSteps[len(*reqs)-1]))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func compactTestAgent(t *testing.T, srv *httptest.Server, override int64) (*Agent, *session.Store, *strings.Builder) {
	t.Helper()
	cfg := &config.Config{
		APIKey: "test-key", DefaultModel: "test/model",
		BaseURL:         srv.URL,
		CompactAtTokens: override,
	}
	st, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	ag := New(cfg, st, "You work with a non-programmer.", reg, &out)
	seedContextWindow(ag, "test/model", 100000)
	return ag, st, &out
}

// viableStagingThreshold derives a compaction threshold from the live prompt
// constants so a fixture stays above the staged-merge floor no matter how the
// summarizer instructions are worded: instruction overhead + one full staged
// handoff + 256 tokens of split room. That keeps multi-stage fixtures staged
// and single-call fixtures single-call without hardcoding prompt sizes.
func viableStagingThreshold(scopePrompt string) int64 {
	return summaryInstructionTokens() +
		summaryRequestTokens(scopePrompt+stagedPromptSuffix, "") + 256
}

// assertStagingViable fails definitively when the agent's summary budget
// cannot cover the staged handoff instructions (threshold below the merge
// floor), instead of letting the staging loop burn futile provider calls.
func assertStagingViable(t *testing.T, a *Agent, scopePrompt string) {
	t.Helper()
	predicate := summaryRequestTokens(scopePrompt+stagedPromptSuffix, "")
	budget := a.summaryInputBudget(context.Background(), a.cfg.DefaultModel)
	if budget <= predicate {
		t.Fatalf("fixture below staged-merge floor: budget=%d predicate=%d", budget, predicate)
	}
}

func seedHistory(t *testing.T, st *session.Store, pairs int) *session.Transcript {
	t.Helper()
	meta, err := st.Create("", "compaction-test")
	if err != nil {
		t.Fatal(err)
	}
	parent := ""
	for i := 0; i < pairs; i++ {
		ue := session.Entry{Type: session.EntryMessage,
			Message: &session.MessagePayload{Role: "user", Text: "question number " + string(rune('a'+i%26))}}
		ue.ID = session.NewID()
		ue.ParentID = parent
		if err := st.Append(meta.ID, ue); err != nil {
			t.Fatal(err)
		}
		parent = ue.ID
		ae := session.Entry{Type: session.EntryMessage,
			Message: &session.MessagePayload{Role: "assistant", Text: "answer number " + string(rune('a'+i%26))}}
		ae.ID = session.NewID()
		ae.ParentID = parent
		if err := st.Append(meta.ID, ae); err != nil {
			t.Fatal(err)
		}
		parent = ae.ID
	}
	if err := st.SetLeaf(meta.ID, parent); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func injectUsageTail(t *testing.T, tr *session.Transcript, inputTokens int64) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"usage": map[string]any{"input": inputTokens}})
	e := session.Entry{Type: session.EntryMessage,
		Message:     &session.MessagePayload{Role: "assistant", Text: "done"},
		RawResponse: raw}
	e.ID = session.NewID()
	e.ParentID = tr.TipID()
	tr.Entries = append(tr.Entries, e)
	tr.LeafID = e.ID
}

func TestSplitKeepsRecentVerbatim(t *testing.T) {
	ents := make([]session.Entry, 0, 20)
	for i := 0; i < 20; i++ {
		ents = append(ents, session.Entry{Type: session.EntryCustomMessage, ID: "e" + string(rune('A'+i)), Content: strings.Repeat("x", 80)})
	}
	old, kept := splitForCompaction(ents, 150, allImages)
	if len(old) == 0 || len(kept) < minKeptEntries {
		t.Fatalf("split failed: old=%d kept=%d", len(old), len(kept))
	}
	for _, e := range kept {
		for _, o := range old {
			if o.ID == e.ID {
				t.Fatal("entry appears on both sides of the split")
			}
		}
	}
	old2, kept2 := splitForCompaction(ents[:4], 150, allImages)
	if old2 != nil || kept2 != nil {
		t.Fatal("tiny sessions must not split")
	}
}

func TestSplitNeverStartsInsideToolExchange(t *testing.T) {
	var entries []session.Entry
	parent := ""
	appendMessage := func(role, text string, calls []session.ToolCall, callID string) {
		e := session.Entry{
			Type:     session.EntryMessage,
			ID:       session.NewID(),
			ParentID: parent,
			Message:  &session.MessagePayload{Role: role, Text: text, ToolCalls: calls, ToolCallID: callID},
		}
		entries = append(entries, e)
		parent = e.ID
	}
	for i := 0; i < 5; i++ {
		appendMessage("user", strings.Repeat("question ", 8), nil, "")
		callID := fmt.Sprintf("call-%d", i)
		appendMessage("assistant", "", []session.ToolCall{{ID: callID, Name: "read"}}, "")
		appendMessage("toolResult", strings.Repeat("result ", 8), nil, callID)
		appendMessage("assistant", strings.Repeat("answer ", 8), nil, "")
	}

	old, kept := splitForCompaction(entries, 80, allImages)
	if len(old) == 0 || len(kept) == 0 {
		t.Fatalf("expected a split, got old=%d kept=%d", len(old), len(kept))
	}
	if !startsConversationTurn(kept[0]) {
		t.Fatalf("kept context begins inside a tool exchange: %+v", kept[0])
	}
}

func TestAutoCompactFiresBeforeTurn(t *testing.T) {
	var reqs []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reqs = append(reqs, req)
		response := "ok"
		if len(req.Tools) == 0 && strings.Contains(req.Messages[len(req.Messages)-1].Content, "Summarize") {
			response = "the brief"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textSSE(response)))
	}))
	t.Cleanup(srv.Close)
	ag, st, out := compactTestAgent(t, srv, 800)

	tr := seedHistory(t, st, 15)
	injectUsageTail(t, tr, 850)
	if err := st.Append(tr.Header.ID, tr.Entries[len(tr.Entries)-1]); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(tr.Header.ID, tr.Entries[len(tr.Entries)-1].ID); err != nil {
		t.Fatal(err)
	}

	if err := ag.RunTurn(context.Background(), tr.Header.ID, "continue"); err != nil {
		t.Fatal(err)
	}

	after, err := st.Load(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	var comp *session.Entry
	for i := range after.Entries {
		if after.Entries[i].Type == session.EntryCompaction {
			comp = &after.Entries[i]
		}
	}
	if comp == nil {
		t.Fatal("no compaction entry was appended")
	}
	if comp.Summary != "the brief" {
		t.Fatalf("summary not stored from summarizer call: %q", comp.Summary)
	}
	if comp.TokensBefore != 850 {
		t.Fatalf("tokensBefore not recorded: %d", comp.TokensBefore)
	}
	if comp.FirstKeptEntryID == "" {
		t.Fatal("firstKeptEntryId missing")
	}

	if len(reqs) < 2 {
		t.Fatalf("expected summary request(s) + turn request, got %d", len(reqs))
	}
	realTurn := reqs[len(reqs)-1]
	if len(realTurn.Messages) < 2 {
		t.Fatalf("final request is not the real turn: %+v", realTurn)
	}
	if strings.Contains(realTurn.Messages[1].Content, "CONVERSATION") {
		t.Fatal("summarizer prompt leaked into the real turn")
	}
	briefSeen := false
	for _, m := range realTurn.Messages {
		if m.Role == "user" && strings.Contains(m.Content, "the brief") {
			briefSeen = true
			if !strings.Contains(m.Content, "earlier conversation; historical context") {
				t.Fatalf("compaction summary missing attribution: %q", m.Content)
			}
		}
	}
	if !briefSeen {
		t.Fatal("brief did not reach the model context as a user message")
	}
	if !strings.Contains(out.String(), "[compacted]") {
		t.Fatalf("user-facing notice missing:\n%s", out.String())
	}
	path, _ := after.PathToLeaf()
	ids := map[string]bool{}
	for _, e := range path {
		ids[e.ID] = true
	}
	if !ids[comp.ID] {
		t.Fatal("compaction entry must sit on the active path")
	}
}

func TestAutoCompactSkipsTinySessions(t *testing.T) {
	var reqs []chatRequest
	srv := compactScriptedServer(t, []string{textSSE("hello")}, &reqs)
	ag, st, _ := compactTestAgent(t, srv, 100)

	meta, _ := st.Create("", "small")
	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	for _, e := range tr.Entries {
		if e.Type == session.EntryCompaction {
			t.Fatal("tiny session must never compact")
		}
	}
	if len(reqs) != 1 {
		t.Fatalf("turn should be the only request, got %d", len(reqs))
	}
}

func TestSummarizerFailureWarnsButTurnProceeds(t *testing.T) {
	failFirst := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if failFirst && len(req.Tools) == 0 && len(req.Messages) > 0 && strings.Contains(req.Messages[len(req.Messages)-1].Content, "Summarize") {
			failFirst = false
			http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textSSE("reply after failure")))
	}))
	t.Cleanup(srv.Close)

	thresholdAt := viableStagingThreshold(summaryPromptText)
	ag, st, out := compactTestAgent(t, srv, thresholdAt)
	assertStagingViable(t, ag, summaryPromptText)
	tr := seedHistory(t, st, 15)
	injectUsageTail(t, tr, thresholdAt+128)
	if err := st.Append(tr.Header.ID, tr.Entries[len(tr.Entries)-1]); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(tr.Header.ID, tr.Entries[len(tr.Entries)-1].ID); err != nil {
		t.Fatal(err)
	}

	if err := ag.RunTurn(context.Background(), tr.Header.ID, "continue"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "[compaction skipped") {
		t.Fatalf("warning missing:\n%s", out.String())
	}
	after, _ := st.Load(tr.Header.ID)
	for _, e := range after.Entries {
		if e.Type == session.EntryCompaction {
			t.Fatal("failed summary must leave no compaction entry")
		}
	}
}

func TestIncompleteSummaryStreamLeavesHistoryRecoverable(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"partial brief"},"finish_reason":"stop"}]}`))
			return
		}
		_, _ = w.Write([]byte(textSSE("reply after interrupted summary")))
	}))
	t.Cleanup(srv.Close)

	thresholdAt := viableStagingThreshold(summaryPromptText)
	ag, st, out := compactTestAgent(t, srv, thresholdAt)
	assertStagingViable(t, ag, summaryPromptText)
	tr := seedHistory(t, st, 40)
	injectUsageTail(t, tr, thresholdAt+128)
	if err := st.Append(tr.Header.ID, tr.Entries[len(tr.Entries)-1]); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(tr.Header.ID, tr.Entries[len(tr.Entries)-1].ID); err != nil {
		t.Fatal(err)
	}

	if err := ag.RunTurn(context.Background(), tr.Header.ID, "continue"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "compaction skipped") || !strings.Contains(out.String(), "before [DONE]") {
		t.Fatalf("interrupted compaction warning missing: %s", out.String())
	}
	after, _ := st.Load(tr.Header.ID)
	for _, e := range after.Entries {
		if e.Type == session.EntryCompaction {
			t.Fatal("an incomplete summary must never become the active brief")
		}
	}
	last := after.Entries[len(after.Entries)-1]
	if last.Message == nil || last.Message.Role != "assistant" || last.Message.Text != "reply after interrupted summary" {
		t.Fatalf("real turn did not recover after skipped compaction: %+v", last)
	}
}

func TestManualCompact(t *testing.T) {
	var reqs []chatRequest
	var warmup []chatRequest
	ag, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{textSSE("warmup")}, &warmup), 800)
	tr := seedHistory(t, st, 15)
	ents, err := session.ContextEntries(tr)
	if err != nil {
		t.Fatal(err)
	}
	model := ag.modelForTranscript(tr)
	old, kept := splitForCompaction(ents, keepTokensForThreshold(ag.compactThreshold(context.Background(), model)), allImages)
	if len(old) == 0 || len(kept) == 0 {
		t.Fatal("test history must be splittable")
	}
	steps := make([]string, 0, 64)
	for range 64 {
		steps = append(steps, textSSE("manual brief"))
	}
	srv := compactScriptedServer(t, steps, &reqs)
	ag.sys.baseURL = srv.URL

	did, err := ag.CompactNow(context.Background(), tr.Header.ID)
	if err != nil || !did {
		t.Fatalf("manual compact: did=%v err=%v", did, err)
	}
	after, _ := st.Load(tr.Header.ID)
	found := false
	for _, e := range after.Entries {
		if e.Type == session.EntryCompaction && e.Summary == "manual brief" {
			found = true
		}
	}
	if !found {
		t.Fatal("manual compaction brief not stored")
	}

	meta2, _ := st.Create("", "thin")
	if _, err := ag.CompactNow(context.Background(), meta2.ID); err == nil || !strings.Contains(err.Error(), "not enough history") {
		t.Fatalf("thin session must refuse politely, got: %v", err)
	}
}

func TestContextWindowFromMetadataAndCache(t *testing.T) {
	hits := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/models", func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"data":[{"id":"other/model","context_length":999},{"id":"test/model","context_length":123456}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cachePath := filepath.Join(t.TempDir(), "models-cache.json")
	cfg := &config.Config{APIKey: "k", DefaultModel: "test/model", BaseURL: srv.URL}
	st, _ := session.NewStore(t.TempDir())
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	ag := New(cfg, st, "sys", reg, os.Stdout)
	ag.SetModelsCachePath(cachePath)

	if got := ag.contextWindow(context.Background()); got != 123456 {
		t.Fatalf("contextWindow = %d, want 123456", got)
	}
	if hits != 1 {
		t.Fatalf("metadata fetched %d times, want 1", hits)
	}
	b, err := os.ReadFile(cachePath)
	if err != nil || !strings.Contains(string(b), "123456") {
		t.Fatalf("cache file missing/invalid: %v %s", err, b)
	}
	if got := ag.contextWindow(context.Background()); got != 123456 || hits != 1 {
		t.Fatalf("second call must come from memory (got %d, hits %d)", got, hits)
	}

	var stale windowCache
	stale.Model = "test/model"
	stale.ContextLength = 777
	stale.FetchedAt = time.Now().Add(-8 * 24 * time.Hour)
	sb, _ := json.Marshal(stale)
	os.WriteFile(cachePath, sb, 0o600)

	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	ag2 := New(cfg, st, "sys", reg, os.Stdout)
	ag2.SetModelsCachePath(cachePath)
	ag2.sys.baseURL = deadURL
	if got := ag2.contextWindow(context.Background()); got != fallbackContextWindow {
		t.Fatalf("cache of unknown origin supplied a window (got %d)", got)
	}

	unknownCfg := &config.Config{APIKey: "k", DefaultModel: "ghost/model", BaseURL: srv.URL}
	ag3 := New(unknownCfg, st, "sys", reg, os.Stdout)
	ag3.SetModelsCachePath(filepath.Join(t.TempDir(), "c.json"))
	if got := ag3.contextWindow(context.Background()); got != fallbackContextWindow {
		t.Fatalf("unknown model must fall back to %d, got %d", fallbackContextWindow, got)
	}
	if hits != 2 {
		t.Fatalf("unexpected fetch count: %d", hits)
	}
}

func TestCompactionStagesOversizedHistory(t *testing.T) {
	// Threshold 800 keeps the fixture above the summarizer instruction
	// overhead (system + scope + staged suffix + allowance ≈ 690 tokens) so
	// one staging level suffices, as the assertions below assume.
	var warmupReqs []chatRequest
	ag, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{textSSE("warmup")}, &warmupReqs), 800)
	tr := seedHistory(t, st, 40)
	ents, err := session.ContextEntries(tr)
	if err != nil {
		t.Fatal(err)
	}
	model := ag.modelForTranscript(tr)
	budget := ag.summaryInputBudget(context.Background(), model)
	old, kept := splitForCompaction(ents, keepTokensForThreshold(ag.compactThreshold(context.Background(), model)), allImages)
	if len(old) == 0 || len(kept) == 0 {
		t.Fatal("test history must be splittable")
	}
	source := transcriptText(old)
	blocks := splitSummarySource(source, summarySourceLimit(chunkSummaryPromptText, budget))
	if len(blocks) < 2 {
		t.Fatalf("test history must need staging, got %d block(s)", len(blocks))
	}
	var reqs []chatRequest
	steps := make([]string, 0, len(blocks)+1)
	for range cap(steps) - 1 {
		steps = append(steps, textSSE("part brief number one"))
	}
	steps = append(steps, textSSE("the final brief"))
	srv := compactScriptedServer(t, steps, &reqs)
	ag.sys.baseURL = srv.URL

	did, err := ag.CompactNow(context.Background(), tr.Header.ID)
	if err != nil || !did {
		t.Fatalf("staged compact: did=%v err=%v", did, err)
	}
	if len(reqs) != len(blocks)+1 {
		t.Fatalf("expected %d summarizer requests (staged), got %d", len(blocks)+1, len(reqs))
	}
	for i, req := range reqs {
		body := req.Messages[len(req.Messages)-1].Content
		if est := int64(len(body)+3)/4 + 8; est > 800 {
			t.Fatalf("chunk request %d exceeds the per-call budget: %d > %d", i, est, budget)
		}
	}
	last := reqs[len(reqs)-1]
	if !strings.Contains(last.Messages[len(last.Messages)-1].Content, "LEVEL 1 PART 1 SUMMARY") {
		t.Fatal("final request must consume the stage-one summaries")
	}
	after, _ := st.Load(tr.Header.ID)
	found := false
	for _, e := range after.Entries {
		if e.Type == session.EntryCompaction && e.Summary == "the final brief" {
			found = true
		}
	}
	if !found {
		t.Fatal("final brief not stored")
	}
}

func TestSummarySourceSplitsSingleOversizedEntryWithinBudget(t *testing.T) {
	const budget int64 = 200
	limit := summarySourceLimit(chunkSummaryPromptText, budget)
	blocks := splitSummarySource("USER: "+strings.Repeat("x", 4000), limit)
	if len(blocks) < 2 {
		t.Fatalf("oversized entry stayed in %d block", len(blocks))
	}
	for i, block := range blocks {
		if got := summaryRequestTokens(chunkSummaryPromptText, block); got > budget {
			t.Fatalf("block %d request = %d tokens, budget %d", i, got, budget)
		}
	}
}

func costTextSSE(text string, cost float64) string {
	return `data: {"choices":[{"delta":{"content":` + strconvQuote(text) + `}}]}` + "\n" +
		fmt.Sprintf(`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"cost":%.6f}}`, cost) + "\n" +
		`data: [DONE]`
}

func TestStagedCompactionAccountsEveryProviderCall(t *testing.T) {
	var warmupReqs []chatRequest
	ag, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{textSSE("warmup")}, &warmupReqs), 900)
	tr := seedHistory(t, st, 80)
	ents, err := session.ContextEntries(tr)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := splitForCompaction(ents, keepTokensForThreshold(ag.compactThreshold(context.Background(), ag.modelForTranscript(tr))), allImages)
	blocks := splitSummarySource(transcriptText(old), summarySourceLimit(chunkSummaryPromptText, ag.summaryInputBudget(context.Background(), ag.cfg.DefaultModel)))
	steps := make([]string, 0, len(blocks)+1)
	for range blocks {
		steps = append(steps, costTextSSE("part brief", 0.001))
	}
	steps = append(steps, costTextSSE("final brief", 0.001))
	var reqs []chatRequest
	srv := compactScriptedServer(t, steps, &reqs)
	ag.sys.baseURL = srv.URL

	if did, err := ag.CompactNow(context.Background(), tr.Header.ID); err != nil || !did {
		t.Fatalf("staged compact: did=%v err=%v", did, err)
	}
	cost, err := ag.SessionCost(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := float64(len(reqs)) * 0.001
	if cost < want-0.0000001 || cost > want+0.0000001 {
		t.Fatalf("stored cost %.6f, want all %d calls = %.6f", cost, len(reqs), want)
	}
	after, _ := st.Load(tr.Header.ID)
	var accounting int
	for _, e := range after.Entries {
		if e.Type == session.EntryProviderUsage {
			accounting++
		}
	}
	if accounting != len(reqs)-1 {
		t.Fatalf("intermediate accounting entries=%d, want %d", accounting, len(reqs)-1)
	}
}

func TestFailedFinalCompactionStillAccountsCompletedCalls(t *testing.T) {
	var warmupReqs []chatRequest
	ag, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{textSSE("warmup")}, &warmupReqs), 900)
	tr := seedHistory(t, st, 80)
	ents, _ := session.ContextEntries(tr)
	old, _ := splitForCompaction(ents, keepTokensForThreshold(ag.compactThreshold(context.Background(), ag.modelForTranscript(tr))), allImages)
	blocks := splitSummarySource(transcriptText(old), summarySourceLimit(chunkSummaryPromptText, ag.summaryInputBudget(context.Background(), ag.cfg.DefaultModel)))
	steps := make([]string, 0, len(blocks)+1)
	for range blocks {
		steps = append(steps, costTextSSE("part brief", 0.001))
	}
	steps = append(steps, costTextSSE("", 0.001))
	var reqs []chatRequest
	srv := compactScriptedServer(t, steps, &reqs)
	ag.sys.baseURL = srv.URL

	if did, err := ag.CompactNow(context.Background(), tr.Header.ID); err == nil || did {
		t.Fatalf("empty final summary accepted: did=%v err=%v", did, err)
	}
	cost, err := ag.SessionCost(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := float64(len(reqs)) * 0.001
	if cost < want-0.0000001 || cost > want+0.0000001 {
		t.Fatalf("failed compaction stored cost %.6f, want %.6f", cost, want)
	}
	after, _ := st.Load(tr.Header.ID)
	var accounting, compactions int
	for _, e := range after.Entries {
		switch e.Type {
		case session.EntryProviderUsage:
			accounting++
		case session.EntryCompaction:
			compactions++
		}
	}
	if accounting != len(reqs) || compactions != 0 {
		t.Fatalf("accounting=%d compactions=%d calls=%d", accounting, compactions, len(reqs))
	}
}

func TestCompactionRecursivelyReducesFinalStage(t *testing.T) {
	var reqs []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reqs = append(reqs, req)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textSSE("brief-" + strings.Repeat("x", 40))))
	}))
	t.Cleanup(srv.Close)
	ag, st, _ := compactTestAgent(t, srv, 1200)
	tr := seedHistory(t, st, 2000)
	ents, _ := session.ContextEntries(tr)
	old, _ := splitForCompaction(ents, keepTokensForThreshold(ag.compactThreshold(context.Background(), ag.modelForTranscript(tr))), allImages)
	firstLevel := splitSummarySource(transcriptText(old), summarySourceLimit(chunkSummaryPromptText, ag.summaryInputBudget(context.Background(), ag.cfg.DefaultModel)))

	if did, err := ag.CompactNow(context.Background(), tr.Header.ID); err != nil || !did {
		t.Fatalf("recursive compact: did=%v err=%v", did, err)
	}
	if len(reqs) <= len(firstLevel)+1 {
		t.Fatalf("final aggregation did not recurse: requests=%d first-level=%d", len(reqs), len(firstLevel))
	}
	for i, req := range reqs {
		if got := int64(len(req.Messages[0].Content)+3)/4 + 8; got > 1200 {
			t.Fatalf("request %d = %d estimated tokens, budget 1200", i, got)
		}
	}
}

func TestAnnotateSizeError(t *testing.T) {
	var warmupReqs []chatRequest
	ag, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{textSSE("x")}, &warmupReqs), 200)
	tr := seedHistory(t, st, 3)
	injectUsageTail(t, tr, 42000)

	err := ag.annotateSizeError(context.Background(), (providerError{Message: "This model's maximum context length is 65536 tokens"}).asError("provider error: ", 0, nil), tr)
	pending, _ := ag.pendingContextTokens(tr, allImages)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprint(pending)) || !strings.Contains(err.Error(), ":model") {
		t.Fatalf("size annotation missing: %v", err)
	}
	plain := ag.annotateSizeError(context.Background(), fmt.Errorf("provider error: unauthorized"), tr)
	if plain.Error() != "provider error: unauthorized" {
		t.Fatal("non-size error must pass through unchanged")
	}
}

func TestEstimateTokensCountsImages(t *testing.T) {
	textOnly := []session.Entry{{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: "hello"}}}
	base := estimateTokens(textOnly, allImages)

	imgPath := filepath.Join(t.TempDir(), "pic.png")
	withImage := []session.Entry{{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: "hello", Images: []string{imgPath}}}}
	if cost := estimateTokens(withImage, noImages) - base; cost <= 0 || cost > 30 {
		t.Fatalf("expected only the omitted-image label for a text-only model, got %d tokens", cost)
	}
	// The same pixels take a few KiB compressed and several MiB uncompressed.
	img := image.NewGray(image.Rect(0, 0, 1400, 1050))
	var first int64
	for _, level := range []png.CompressionLevel{png.DefaultCompression, png.NoCompression} {
		f, err := os.Create(imgPath)
		if err != nil {
			t.Fatal(err)
		}
		enc := png.Encoder{CompressionLevel: level}
		err = enc.Encode(f, img)
		if closeErr := f.Close(); err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
		cost := estimateTokens(withImage, allImages) - base
		source := transcriptSource(withImage)
		if cost < 1000 || cost > 4000 || (first != 0 && cost != first) || len(source.Images) != 1 || source.tokens("") > 4100 {
			t.Fatalf("image cost changed with compression or encoding: history=%d summary=%d", cost, source.tokens(""))
		}
		first = cost
	}
	withImage[0].Message.Images[0] = writeTestPNG(t, t.TempDir())
	if tiny := estimateTokens(withImage, allImages) - base; tiny <= 0 || tiny >= first {
		t.Fatalf("tiny image cost %d vs full-size %d", tiny, first)
	}

	missing := []session.Entry{{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: "hello", Images: []string{filepath.Join(t.TempDir(), "gone.png")}}}}
	missingEst := estimateTokens(missing, allImages)
	if missingEst <= base {
		t.Fatalf("vanished snapshot must still cost something: base=%d missing=%d", base, missingEst)
	}
}

func TestEstimateTokensCountsReasoning(t *testing.T) {
	plain := []session.Entry{{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "assistant", Text: "done"}}}
	base := estimateTokens(plain, allImages)

	raw, _ := json.Marshal(map[string]any{
		"reasoning":         strings.Repeat("r", 4000),
		"reasoning_details": []string{strings.Repeat("d", 4000)},
	})
	withReasoning := []session.Entry{{Type: session.EntryMessage,
		Message:     &session.MessagePayload{Role: "assistant", Text: "done"},
		RawResponse: raw}}
	got := estimateTokens(withReasoning, allImages)
	if got-base < 1500 {
		t.Fatalf("reasoning barely counted: base=%d withReasoning=%d", base, got)
	}
}

func TestImageHeavyHistorySplitsEarlier(t *testing.T) {
	build := func(withImages bool) []session.Entry {
		var ents []session.Entry
		for i := 0; i < 12; i++ {
			msg := &session.MessagePayload{Role: "user", Text: "question " + strings.Repeat("x", 40)}
			if withImages && i%2 == 0 {
				msg.Images = []string{filepath.Join(t.TempDir(), "gone.png")}
			}
			ents = append(ents, session.Entry{Type: session.EntryMessage, ID: fmt.Sprintf("u%d-%v", i, withImages), Message: msg})
			ents = append(ents, session.Entry{Type: session.EntryMessage, ID: fmt.Sprintf("a%d-%v", i, withImages),
				Message: &session.MessagePayload{Role: "assistant", Text: "answer " + strings.Repeat("y", 40)}})
		}
		return ents
	}
	_, keptPlain := splitForCompaction(build(false), 150, allImages)
	oldImg, keptImg := splitForCompaction(build(true), 150, allImages)
	if len(oldImg) == 0 || len(keptImg) == 0 {
		t.Fatal("image-heavy history must still split")
	}
	// Same text, but images cost extra, so fewer recent entries fit the budget.
	if len(keptImg) >= len(keptPlain) {
		t.Fatalf("images did not move the split earlier: plainKept=%d imageKept=%d", len(keptPlain), len(keptImg))
	}
	if !startsConversationTurn(keptImg[0]) {
		t.Fatal("image-heavy split must still start at a user turn")
	}
}

func TestKeepTokensForThresholdCapsVerbatimTail(t *testing.T) {
	if got := keepTokensForThreshold(200); got != 80 {
		t.Fatalf("small threshold keep = %d, want 80", got)
	}
	if got := keepTokensForThreshold(1_000_000); got != maxKeptVerbatimTokens {
		t.Fatalf("large threshold keep = %d, want cap %d", got, maxKeptVerbatimTokens)
	}
	if maxKeptVerbatimTokens != 60000 {
		t.Fatalf("cap drifted: %d", maxKeptVerbatimTokens)
	}
}

func TestSummaryPromptAsksForImageGist(t *testing.T) {
	if !strings.Contains(summaryPromptText, "[attached image:") {
		t.Fatal("summary prompt must mention attached-image captions")
	}
	if !strings.Contains(summaryPromptText, "never invent content") {
		t.Fatal("summary prompt must forbid inventing unavailable image content")
	}
	if strings.Contains(summaryPromptText, "You have vision") {
		t.Fatal("summary prompt must not reintroduce a vision notice")
	}
}

func TestAutoCompactAfterInstructionChange(t *testing.T) {
	for _, tc := range []struct {
		name, input    string
		remove, legacy bool
	}{
		{"add", "3000", false, false},
		{"remove", "6500", true, false},
		{"add to older session", "3000", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reqs []chatRequest
			first := strings.Replace(textSSE("ok"), `"prompt_tokens":7`, `"prompt_tokens":`+tc.input, 1)
			srv := compactScriptedServer(t, []string{first, textSSE("brief"), textSSE("done")}, &reqs)
			a, st, _ := compactTestAgent(t, srv, 5000)
			tr := seedHistory(t, st, 10)
			id := tr.Header.ID
			path := filepath.Join(t.TempDir(), "extra")
			if err := os.WriteFile(path, []byte(strings.Repeat("new ", 3500)), 0600); err != nil {
				t.Fatal(err)
			}
			apply := func(paths ...string) {
				before, err := a.InstructionChoices(id)
				if err != nil {
					t.Fatal(err)
				}
				warning, err := a.ApplyInstructions(id, before, paths, nil, "")
				if err != nil || warning == "" {
					t.Fatalf("expected warning, got %q, %v", warning, err)
				}
				if warning, err = a.ApplyInstructions(id, before, paths, nil, warning); err != nil || warning != "" {
					t.Fatalf("apply: %q, %v", warning, err)
				}
			}
			if tc.remove {
				apply(path)
			}
			if tc.legacy {
				// Pre-upgrade history has usage but no saved prompt length.
				e := usageEntry("old", tr.TipID(), 3000)
				e.Message.Text = strings.Repeat("old ", 2250)
				if err := a.appendEntry(id, tr.TipID(), &e); err != nil {
					t.Fatal(err)
				}
			} else if err := a.RunTurn(t.Context(), id, strings.Repeat("old ", 2250)); err != nil {
				t.Fatal(err)
			}
			if tc.remove {
				apply()
			} else {
				apply(path)
			}
			start := len(reqs)
			// A resumed turn must use the measurement from the previous request.
			a = New(a.cfg, st, a.systemPrompt, a.reg, a.out)
			seedContextWindow(a, "test/model", 100000)
			if err := a.RunTurn(t.Context(), id, "continue"); err != nil {
				t.Fatal(err)
			}
			if got := reqs[start].Messages[0].Content == summarySystemPromptText; got == tc.remove {
				t.Fatalf("started next turn with summary = %v", got)
			}
		})
	}
}

func TestManualCompactionBelowTailTargetKeepsRecentTurns(t *testing.T) {
	var reqs []chatRequest
	a, st, _ := compactTestAgent(t, compactScriptedServer(t, []string{textSSE("brief")}, &reqs), 0)
	tr := seedHistory(t, st, 12)
	id := tr.Header.ID
	photo := session.Entry{Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Images: []string{writeTestPNG(t, t.TempDir())}}}
	if err := a.appendEntry(id, tr.TipID(), &photo); err != nil {
		t.Fatal(err)
	}
	if did, err := a.CompactNow(context.Background(), id); err != nil || !did {
		t.Fatalf("manual compaction failed: %v", err)
	}
	after, err := st.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	active, err := session.ContextEntries(after)
	if err != nil || len(active) < 7 || active[len(active)-1].ID != photo.ID || active[0].Type != session.EntryCompaction {
		t.Fatalf("lost recent history: %d entries, %v", len(active), err)
	}
	if did, err := a.CompactNow(context.Background(), id); did || err == nil || len(reqs) != 1 {
		t.Fatal("compacted the same checkpoint again")
	}
}
