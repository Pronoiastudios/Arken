package session

import (
	"encoding/json"
	"testing"
)

func TestRecoveredCostIsAnOverlayNotAnotherCharge(t *testing.T) {
	tr := &Transcript{Entries: []Entry{
		{ID: "partial", RawResponse: json.RawMessage(`{"generation_id":"gen-partial","partial":true,"usage":{"input":40}}`)},
		{ID: "known", RawResponse: json.RawMessage(`{"generation_id":"gen-known","usage":{"cost":0.03}}`)},
		{ID: "unknown", RawResponse: json.RawMessage(`{"partial":true}`)},
		{ID: "free", RawResponse: json.RawMessage(`{"usage":{"cost":0}}`)},
	}}
	recovery := func(target, generation string, cost float64) Entry {
		raw, _ := json.Marshal(map[string]any{"generation_id": generation, "usage": map[string]any{"cost": cost}})
		return Entry{Type: EntryProviderUsage, ID: NewID(), TargetID: target, RawResponse: raw}
	}
	tr.Entries = append(tr.Entries,
		recovery("partial", "gen-wrong", 99),  // Wrong request cannot settle it.
		recovery("absent", "gen-partial", 99), // An orphan is not a charge.
		recovery("known", "gen-known", 99),    // Received costs remain authoritative.
	)
	before := TranscriptCost(tr)
	if before.Total != 0.03 || len(before.Missing) != 2 {
		t.Fatalf("invalid recovery changed accounting: %+v", before)
	}
	tr.Entries = append(tr.Entries, recovery("partial", "gen-partial", 0.02), recovery("partial", "gen-partial", 0.02))
	after := TranscriptCost(tr)
	if after.Total != 0.05 || len(after.Missing) != 1 || after.Missing[0].EntryID != "unknown" {
		t.Fatalf("recovered charge missing or duplicated: %+v", after)
	}
}
