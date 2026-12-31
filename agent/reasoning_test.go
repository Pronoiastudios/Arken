package agent

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"harness/config"
	"harness/session"
)

func seedReasoningCatalog(t *testing.T, ag *Agent, id string, supported []string) {
	t.Helper()
	cachePath := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(cachePath)
	info := ModelInfo{
		ID: id, ContextLength: 100000,
		SupportedParameters: []string{"reasoning", "tools"},
		Reasoning: &ReasoningInfo{
			SupportedEfforts: supported, DefaultEffort: "medium",
			DefaultEnabled: true,
		},
	}
	if err := ag.writeModelCatalog(cachePath, []ModelInfo{info}); err != nil {
		t.Fatal(err)
	}
}

// An unset temperature must leave the wire entirely so the provider applies its
// own default. Forcing a low value onto a reasoning model is a known cause of
// repetitive thinking loops, so inventing one here is the failure to prevent.
func TestUnsetTemperatureIsOmittedFromTheRequest(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("ok")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	ag.cfg.Temperature = nil
	meta, err := st.Create(t.TempDir(), "no temperature", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "synthetic prompt"); err != nil {
		t.Fatal(err)
	}
	req := reqs[len(reqs)-1]
	if req.Temperature != nil {
		t.Fatalf("unset temperature was invented: %v", *req.Temperature)
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"temperature"`) {
		t.Fatalf("temperature reached the wire: %s", encoded)
	}
}

func TestModelPreferencesAndExplicitProviderDefault(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("one"), textSSE("two"), textSSE("three"), textSSE("four"), textSSE("five"), textSSE("brief")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	seedReasoningCatalog(t, ag, "test/model", []string{"high", "medium", "low"})
	temp := 0.0
	ag.cfg.Models = map[string]config.ModelPreferences{"test/model": {Temperature: &temp, ReasoningEffort: "high"}, "other/model": {ReasoningEffort: "high"}}
	meta, err := st.Create(t.TempDir(), "preferences", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	run := func() chatRequest {
		t.Helper()
		if err := ag.RunTurn(context.Background(), meta.ID, "synthetic prompt"); err != nil {
			t.Fatal(err)
		}
		return reqs[len(reqs)-1]
	}
	if req := run(); req.Temperature == nil || *req.Temperature != 0 || req.Reasoning == nil || req.Reasoning.Effort != "high" {
		t.Fatalf("configured preferences missing: %+v", req)
	}
	if changed, err := ag.SetSessionReasoningEffort(meta.ID, "default"); err != nil || !changed {
		t.Fatalf("explicit provider default: changed=%v err=%v", changed, err)
	}
	// Reload the agent to prove the explicit override survives a restart.
	ag = New(ag.cfg, st, ag.systemPrompt, ag.reg, io.Discard)
	seedReasoningCatalog(t, ag, "test/model", []string{"high", "medium", "low"})
	if req := run(); req.Reasoning != nil {
		t.Fatal("TOML overrode the saved provider-default choice")
	}
	if _, err := ag.SetSessionReasoningEffort(meta.ID, "low"); err != nil {
		t.Fatal(err)
	}
	if req := run(); req.Reasoning == nil || req.Reasoning.Effort != "low" {
		t.Fatal("session choice lost to TOML")
	}
	if _, err := ag.SwitchModel(meta.ID, "other/model"); err != nil {
		t.Fatal(err)
	}
	if req := run(); req.Reasoning != nil || req.Temperature == nil || *req.Temperature != 0.7 {
		t.Fatal("unsupported preference sent, or global temperature fallback lost")
	}
	if _, err := ag.SwitchModel(meta.ID, "test/model"); err != nil {
		t.Fatal(err)
	}
	if req := run(); req.Reasoning == nil || req.Reasoning.Effort != "high" {
		t.Fatal("model switch did not reset to configured preference")
	}
	if _, _, err := ag.summarizeSource(context.Background(), meta.ID, "test/model", ag.systemPrompt, "summarize", summarySource{Text: "synthetic history"}); err != nil {
		t.Fatal(err)
	}
	if req := reqs[len(reqs)-1]; req.Temperature == nil || *req.Temperature != 0 || req.Reasoning == nil || req.Reasoning.Effort != "high" {
		t.Fatal("summary ignored model preferences")
	}
}

func TestSessionReasoningEffortPinsRequestsAndResetsOnModelChange(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("one"), textSSE("two"), textSSE("three"), textSSE("four"), textSSE("five")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	seedReasoningCatalog(t, ag, "test/model", []string{"high", "medium", "low"})

	meta, err := st.Create(t.TempDir(), "reasoning lifecycle", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	run := func(prompt string) chatRequest {
		t.Helper()
		before := len(reqs)
		if err := ag.RunTurn(context.Background(), meta.ID, prompt); err != nil {
			t.Fatal(err)
		}
		return reqs[before]
	}

	req := run("first question")
	if req.Reasoning != nil {
		t.Fatalf("unpinned session sent a reasoning field: %+v", req.Reasoning)
	}
	if got := ag.SessionReasoningEffort(meta.ID); got != "" {
		t.Fatalf("fresh session effort = %q, want empty", got)
	}

	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "high"); err != nil || !pinned {
		t.Fatalf("pin high: pinned=%v err=%v", pinned, err)
	}
	req = run("second question")
	if req.Reasoning == nil || req.Reasoning.Effort != "high" {
		t.Fatalf("pinned effort missing from request: %+v", req.Reasoning)
	}

	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "high"); err != nil || pinned {
		t.Fatalf("re-pin same effort: pinned=%v err=%v", pinned, err)
	}

	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "default"); err != nil || !pinned {
		t.Fatalf("pin default: pinned=%v err=%v", pinned, err)
	}
	req = run("third question")
	if req.Reasoning != nil {
		t.Fatalf("explicit default still sent a reasoning field: %+v", req.Reasoning)
	}

	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "low"); err != nil || !pinned {
		t.Fatalf("pin low: pinned=%v err=%v", pinned, err)
	}
	if _, err := ag.SwitchModel(meta.ID, "other/model"); err != nil {
		t.Fatal(err)
	}
	if got := ag.SessionReasoningEffort(meta.ID); got != "" {
		t.Fatalf("model switch must reset the effort pin, got %q", got)
	}
	req = run("fourth question")
	if req.Model != "other/model" || req.Reasoning != nil {
		t.Fatalf("post-switch request wrong: model=%s reasoning=%+v", req.Model, req.Reasoning)
	}

	if _, err := ag.SwitchModel(meta.ID, "test/model"); err != nil {
		t.Fatal(err)
	}
	if got := ag.SessionReasoningEffort(meta.ID); got != "" {
		t.Fatalf("switching back must not resurrect the old pin, got %q", got)
	}
	req = run("fifth question")
	if req.Reasoning != nil {
		t.Fatalf("stale effort pin reached the wire after model round trip: %+v", req.Reasoning)
	}
}

func TestSessionReasoningOffSendsEnabledFalse(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("quiet reply")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	seedReasoningCatalog(t, ag, "test/model", []string{"high", "medium"})

	meta, err := st.Create(t.TempDir(), "reasoning off", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "off"); err != nil || !pinned {
		t.Fatalf("pin off: pinned=%v err=%v", pinned, err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "speak plainly"); err != nil {
		t.Fatal(err)
	}
	req := reqs[0]
	if req.Reasoning == nil || req.Reasoning.Enabled == nil || *req.Reasoning.Enabled || req.Reasoning.Effort != "" {
		t.Fatalf("off pin must send reasoning.enabled=false: %+v", req.Reasoning)
	}
}

func TestReasoningPinNeverReachesTheWireWithoutMetadataSupport(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("reply")}, &reqs)
	ag, st, _ := testAgent(t, srv)

	cachePath := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(cachePath)
	if err := ag.writeModelCatalog(cachePath, []ModelInfo{{
		ID: "test/model", ContextLength: 100000,
		SupportedParameters: []string{"tools"},
	}}); err != nil {
		t.Fatal(err)
	}

	meta, err := st.Create(t.TempDir(), "no reasoning support", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "high"); err != nil || !pinned {
		t.Fatalf("pin on an unsupported model is still recorded: pinned=%v err=%v", pinned, err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	if reqs[0].Reasoning != nil {
		t.Fatalf("model without catalogued reasoning support must not get the field: %+v", reqs[0].Reasoning)
	}
}

func TestEffectiveEffortGate(t *testing.T) {
	full := ModelInfo{
		ID: "test/model", SupportedParameters: []string{"reasoning"},
		Reasoning: &ReasoningInfo{SupportedEfforts: []string{"high", "low"}, DefaultEnabled: true},
	}
	if _, ok := full.EffectiveEffort(""); ok {
		t.Fatal("empty pin must never reach the wire")
	}
	if eff, ok := full.EffectiveEffort("high"); !ok || eff != "high" {
		t.Fatalf("listed effort dropped: %q %v", eff, ok)
	}
	if _, ok := full.EffectiveEffort("medium"); ok {
		t.Fatal("unlisted effort passed the gate")
	}
	if eff, ok := full.EffectiveEffort("off"); !ok || eff != "off" {
		t.Fatal("off dropped on a disablable model")
	}
	nodef := full
	nodef.Reasoning = &ReasoningInfo{SupportedEfforts: []string{"high"}, Mandatory: true}
	if _, ok := nodef.EffectiveEffort("off"); ok {
		t.Fatal("off passed on a model without CanDisableReasoning")
	}
	nilReason := ModelInfo{ID: "test/plain", SupportedParameters: []string{"reasoning"}}
	if _, ok := nilReason.EffectiveEffort("high"); ok {
		t.Fatal("effort passed with nil reasoning metadata")
	}
}

// The wire drops pins the model cannot act on, but storage stays lenient
// (Audit D2): the pin survives for the transcript and for a later model.
func TestReasoningIllegalPinDroppedFromWireButStored(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("reply")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	seedReasoningCatalog(t, ag, "test/model", []string{"low"})

	meta, err := st.Create(t.TempDir(), "illegal pin", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "high"); err != nil || !pinned {
		t.Fatalf("storage must stay lenient: pinned=%v err=%v", pinned, err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	if reqs[0].Reasoning != nil {
		t.Fatalf("unlisted effort reached the wire: %+v", reqs[0].Reasoning)
	}
	if got := ag.SessionReasoningEffort(meta.ID); got != "high" {
		t.Fatalf("dropped pin must stay stored, got %q", got)
	}
}

func TestReasoningPinDroppedWhenNotActionable(t *testing.T) {
	cases := map[string]ModelInfo{
		"nil metadata": {
			ID: "test/model", ContextLength: 100000,
			SupportedParameters: []string{"reasoning", "tools"},
		},
		"empty levels without disable": {
			ID: "test/model", ContextLength: 100000,
			SupportedParameters: []string{"reasoning", "tools"},
			Reasoning:           &ReasoningInfo{},
		},
	}
	for name, info := range cases {
		t.Run(name, func(t *testing.T) {
			var reqs []chatRequest
			srv := scriptedServer(t, []string{textSSE("reply")}, &reqs)
			ag, st, _ := testAgent(t, srv)
			cachePath := filepath.Join(t.TempDir(), "models-cache.json")
			ag.SetModelsCachePath(cachePath)
			if err := ag.writeModelCatalog(cachePath, []ModelInfo{info}); err != nil {
				t.Fatal(err)
			}
			meta, err := st.Create(t.TempDir(), "not actionable", "test/model")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ag.SetSessionReasoningEffort(meta.ID, "high"); err != nil {
				t.Fatal(err)
			}
			if err := ag.RunTurn(context.Background(), meta.ID, "hello"); err != nil {
				t.Fatal(err)
			}
			if reqs[0].Reasoning != nil {
				t.Fatalf("non-actionable model got a reasoning field: %+v", reqs[0].Reasoning)
			}
		})
	}
}

// A mandatory-reasoning model cannot turn reasoning off, so the "off" pin is
// stored leniently but never reaches the wire (Audit D2: wire drops what the
// model cannot act on).
func TestReasoningOffDroppedWhenCannotDisable(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("reply")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	cachePath := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(cachePath)
	if err := ag.writeModelCatalog(cachePath, []ModelInfo{{
		ID: "test/model", ContextLength: 100000,
		SupportedParameters: []string{"reasoning", "tools"},
		Reasoning: &ReasoningInfo{
			SupportedEfforts: []string{"high", "medium"},
			DefaultEffort:    "medium", DefaultEnabled: true,
			Mandatory: true,
		},
	}}); err != nil {
		t.Fatal(err)
	}

	meta, err := st.Create(t.TempDir(), "cannot disable", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ag.SetSessionReasoningEffort(meta.ID, "off"); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	if reqs[0].Reasoning != nil {
		t.Fatalf("off reached the wire on a non-disablable model: %+v", reqs[0].Reasoning)
	}
	if got := ag.SessionReasoningEffort(meta.ID); got != "off" {
		t.Fatalf("dropped pin must stay stored, got %q", got)
	}
}

func TestReasoningEntriesSurviveStoreRoundTrip(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("first")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	seedReasoningCatalog(t, ag, "test/model", []string{"high", "medium", "low"})

	meta, err := st.Create(t.TempDir(), "durable pin", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if pinned, err := ag.SetSessionReasoningEffort(meta.ID, "medium"); err != nil || !pinned {
		t.Fatalf("pin: pinned=%v err=%v", pinned, err)
	}

	reopened, err := session.NewStore(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	fresh := New(ag.cfg, reopened, "You work with a non-programmer.", ag.reg, io.Discard)
	if got := fresh.SessionReasoningEffort(meta.ID); got != "medium" {
		t.Fatalf("reopened session lost the pin: %q", got)
	}
}
