package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"harness/session"
)

func TestCachePercentageKeepsPartialHitsBelowFullReuse(t *testing.T) {
	for _, tc := range []struct {
		read, input int64
		want        string
	}{
		{0, 0, "0.0%"},
		{0, 10000, "0.0%"},
		{9876, 10000, "98.8%"},
		{9990, 10000, "99.9%"},
		{9991, 10000, ">99.9%"},
		{9999, 10000, ">99.9%"},
		{10000, 10000, "100%"},
		{1<<63 - 2, 1<<63 - 1, ">99.9%"},
		{10001, 10000, "unreported"},
	} {
		if got := CachePercentage(tc.read, tc.input); got != tc.want {
			t.Fatalf("%d/%d: got %q, want %q", tc.read, tc.input, got, tc.want)
		}
		evidence := CacheEvidence{Reported: 1, Read: tc.read, Input: tc.input}
		if got := evidence.String(); !strings.HasPrefix(got, "cache "+tc.want+" of reported input") {
			t.Fatalf("session display: %q", got)
		}
	}
}

func seedUsage(t *testing.T, st *session.Store, sessID, parent string, u map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"usage": u})
	if err != nil {
		t.Fatal(err)
	}
	e := session.Entry{
		Type:        session.EntryMessage,
		ID:          session.NewID(),
		ParentID:    parent,
		Message:     &session.MessagePayload{Role: "assistant", Text: "x"},
		RawResponse: raw,
	}
	if err := st.Append(sessID, e); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func TestSessionUsageDisjointBuckets(t *testing.T) {
	st, _ := session.NewStore(t.TempDir())
	meta, _ := st.Create("", "usage")
	parent := ""
	parent = seedUsage(t, st, meta.ID, parent, map[string]any{"input": 1000, "output": 50})
	parent = seedUsage(t, st, meta.ID, parent, map[string]any{
		"input": 800, "output": 30, "cache_read": 600, "cache_write": 120})
	parent = seedUsage(t, st, meta.ID, parent, map[string]any{"input": 900, "output": 20, "cache_read": 850})

	got, err := SessionUsage(st, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := UsageTotals{FreshInput: 1250, CacheRead: 1450, CacheWrite: 120, Output: 100}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	hit := got.CacheHitPct()
	if hit < 52 || hit > 54 {
		t.Fatalf("hit rate %d%%, want ~53%% (1450/2700)", hit)
	}

	if _, err := SessionUsage(st, "nonexistent"); err == nil {
		t.Fatal("unknown session must error")
	}
}

func TestSessionUsageEmptyAndClamped(t *testing.T) {
	st, _ := session.NewStore(t.TempDir())
	meta, _ := st.Create("", "empty")

	got, err := SessionUsage(st, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got != (UsageTotals{}) || got.CacheHitPct() != 0 {
		t.Fatalf("empty session must be zero-valued, got %+v", got)
	}

	seedUsage(t, st, meta.ID, "", map[string]any{"input": 10, "cache_read": 99})
	clamped, _ := SessionUsage(st, meta.ID)
	if clamped.FreshInput != 0 || clamped.CacheRead != 99 {
		t.Fatalf("negative fresh input must clamp to zero: %+v", clamped)
	}
}

func TestSessionCostUsesExactProviderCharge(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "cost", "some/other-model")
	parent := seedUsage(t, st, meta.ID, "", map[string]any{
		"input": 1000000, "output": 500000, "cache_read": 900000, "cost": 0.0123,
	})
	seedUsage(t, st, meta.ID, parent, map[string]any{
		"input": 2000000, "output": 1, "cache_write": 1500000, "cost": 0.0045,
	})
	// A legacy entry without provider cost must not trigger the old catalog
	// estimate or invent a universal cache discount.
	seedUsage(t, st, meta.ID, parent, map[string]any{
		"input": 9000000, "output": 9000000,
	})

	got, err := ag.SessionCost(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got < 0.016799999 || got > 0.016800001 {
		t.Fatalf("exact provider cost = %.10f, want 0.0168", got)
	}
}

func TestHiddenSummaryCallsAreIncludedInUsageAndCost(t *testing.T) {
	srv := fakeOpenRouter(t, 200, "")
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "summary-cost")
	raw := json.RawMessage(`{"usage":{"input":40,"output":8,"reasoning":3,"cache_read":30,"cost":0.002}}`)
	entry := session.Entry{
		Type: session.EntryBranchSummary, ID: "summary", Summary: "brief", RawResponse: raw,
	}
	if err := st.Append(meta.ID, entry); err != nil {
		t.Fatal(err)
	}
	usage, err := SessionUsage(st, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := UsageTotals{FreshInput: 10, CacheRead: 30, Output: 8, Reasoning: 3}
	if usage != want {
		t.Fatalf("hidden summary usage = %+v, want %+v", usage, want)
	}
	cost, err := ag.SessionCost(meta.ID)
	if err != nil || cost != 0.002 {
		t.Fatalf("hidden summary cost = %v err=%v", cost, err)
	}
}

func TestWireUsageDecodesCurrentOpenRouterShape(t *testing.T) {
	var wire wireUsage
	err := json.Unmarshal([]byte(`{
		"prompt_tokens":10339,
		"completion_tokens":60,
		"prompt_tokens_details":{"cached_tokens":10318,"cache_write_tokens":41},
		"completion_tokens_details":{"reasoning_tokens":17},
		"cost":0.0095,
		"cost_details":{"upstream_inference_cost":0.008}
	}`), &wire)
	if err != nil {
		t.Fatal(err)
	}
	got := wire.turn()
	if got.Input != 10339 || got.Output != 60 || got.CacheRead != 10318 || got.CacheWrite != 41 || got.Reasoning != 17 {
		t.Fatalf("current usage fields decoded incorrectly: %+v", got)
	}
	if !got.CostKnown || got.Cost != 0.0095 || got.UpstreamCost == nil || *got.UpstreamCost != 0.008 {
		t.Fatalf("provider cost metadata decoded incorrectly: %+v", got)
	}
}
