package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestContextMetadataAcceptsStringPricingAndCachesPerModel(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"model/a","context_length":100000,"pricing":{"prompt":"0.000001","completion":"0.000002"}},
			{"id":"model/b","context_length":200000,"pricing":{"prompt":"0.000003","completion":"0.000004"}}
		]}`))
	}))
	t.Cleanup(srv.Close)

	ag, _, _ := testAgent(t, srv)
	if got := ag.contextWindow(context.Background(), "model/a"); got != 100000 {
		t.Fatalf("model/a context = %d, want 100000", got)
	}
	if got := ag.contextWindow(context.Background(), "model/b"); got != 200000 {
		t.Fatalf("model/b context = %d, want 200000", got)
	}
	if got := ag.contextWindow(context.Background(), "model/a"); got != 100000 {
		t.Fatalf("model/a cache was overwritten by model/b: %d", got)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("metadata requests = %d, want one complete catalog", got)
	}
}

func TestModelCatalogCachesPickerCapabilitiesAndReasoning(t *testing.T) {
	var authorization string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"openai/gpt-5.6-luna","name":"OpenAI: GPT-5.6 Luna","context_length":1050000,
			 "pricing":{"prompt":"0.0000002","completion":"0.0000012"},
			 "supported_parameters":["reasoning","tools"],
			 "architecture":{"input_modalities":["image","text"]},
			 "reasoning":{"supported_efforts":["high","medium","low"],"default_effort":"medium","default_enabled":true,"mandatory":false}},
			{"id":"community/free:free","name":"Free","context_length":131072,
			 "pricing":{"prompt":"0","completion":"0","request":"0"},
			 "supported_parameters":["tools"],"architecture":{"input_modalities":["text"]}}
		]}`))
	}))

	ag, _, _ := testAgent(t, srv)
	cachePath := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(cachePath)
	models, err := ag.ModelCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if authorization != "Bearer test-key" {
		t.Fatalf("catalog authorization = %q", authorization)
	}
	if len(models) != 2 || models[0].ReasoningEffort() != "medium" || !models[0].Supports("tools") || !models[0].Accepts("image") {
		t.Fatalf("Luna catalogue metadata lost: %+v", models)
	}
	if !models[1].IsFree() {
		t.Fatalf("zero-priced model was not marked free: %+v", models[1])
	}
	if info, ok := ag.CachedModelInfo("openai/gpt-5.6-luna"); !ok || info.ReasoningEffort() != "medium" {
		t.Fatalf("cached Luna reasoning metadata = %+v ok=%v", info, ok)
	}
	stat, err := os.Stat(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0o600 {
		t.Fatalf("catalog cache mode = %v", stat.Mode().Perm())
	}

	cache := readWindowCacheFile(cachePath)
	cache.CatalogFetchedAt = time.Now().Add(-2 * catalogCacheTTL)
	if err := writeWindowCacheFile(cachePath, cache); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	cached, err := ag.ModelCatalog(context.Background())
	if err == nil || len(cached) != 2 || !strings.Contains(err.Error(), "showing cached models") {
		t.Fatalf("offline catalogue fallback = %d models, err=%v", len(cached), err)
	}
}

func TestReasoningEffortFallbacksTellTheTruth(t *testing.T) {
	if got := (ModelInfo{}).ReasoningEffort(); got != "auto" {
		t.Fatalf("missing model reasoning = %q", got)
	}
	if got := (ModelInfo{Reasoning: &ReasoningInfo{DefaultEffort: "medium"}}).ReasoningEffort(); got != "medium" {
		t.Fatalf("model with an omitted default_enabled value = %q", got)
	}
	disabled := ModelInfo{Reasoning: &ReasoningInfo{DefaultEffort: "medium", DefaultEnabledSet: true}}
	if got := disabled.ReasoningEffort(); got != "none" {
		t.Fatalf("explicitly disabled model reasoning = %q", got)
	}
}

func TestHasActionableReasoningMatchesPickerRefusal(t *testing.T) {
	cases := []struct {
		name string
		info ModelInfo
		want bool
	}{
		{"multi-level", ModelInfo{SupportedParameters: []string{"reasoning"}, Reasoning: &ReasoningInfo{SupportedEfforts: []string{"high", "low"}, DefaultEnabled: true}}, true},
		{"single-level", ModelInfo{SupportedParameters: []string{"reasoning"}, Reasoning: &ReasoningInfo{SupportedEfforts: []string{"high"}}}, true},
		{"off-only", ModelInfo{SupportedParameters: []string{"reasoning"}, Reasoning: &ReasoningInfo{DefaultEnabled: true}}, true},
		{"no supported parameter", ModelInfo{Reasoning: &ReasoningInfo{SupportedEfforts: []string{"high"}}}, false},
		{"nil reasoning", ModelInfo{SupportedParameters: []string{"reasoning"}}, false},
		{"empty levels with disable control", ModelInfo{SupportedParameters: []string{"reasoning"}, Reasoning: &ReasoningInfo{}}, true},
	}
	for _, tc := range cases {
		if got := tc.info.HasActionableReasoning(); got != tc.want {
			t.Fatalf("%s: HasActionableReasoning = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDiskContextCacheKeepsMultipleModelsAndRejectsUnknownSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
	defer srv.Close()
	a, _, _ := testAgent(t, srv)
	if err := a.writeModelCatalog(path, []ModelInfo{{ID: "model/a", ContextLength: 100000}, {ID: "model/b", ContextLength: 200000}}); err != nil {
		t.Fatal(err)
	}
	a.SetModelsCachePath(path)
	if a.contextWindow(context.Background(), "model/a") != 100000 || a.contextWindow(context.Background(), "model/b") != 200000 || hits.Load() != 0 {
		t.Fatal("fresh catalog was lost or fetched again")
	}

	legacyPath := filepath.Join(t.TempDir(), "legacy.json")
	b, _ := json.Marshal(windowCache{Model: "old/model", ContextLength: 64000, FetchedAt: time.Now().UTC()})
	if err := os.WriteFile(legacyPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	a.SetModelsCachePath(legacyPath)
	if got := a.contextWindow(context.Background(), "old/model"); got != fallbackContextWindow || hits.Load() != 1 {
		t.Fatalf("trusted an unscoped legacy window: %d", got)
	}
}

func TestStaleWindowOfflineBackoff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
	defer srv.Close()
	a, _, _ := testAgent(t, srv)
	path := filepath.Join(t.TempDir(), "models.json")
	a.SetModelsCachePath(path)
	stale := windowCache{Model: "test/model", ContextLength: 65000, FetchedAt: time.Now().Add(-2 * modelsCacheTTL)}
	if err := writeWindowCacheFile(path, &windowCacheFile{Source: a.catalogSource(), Models: map[string]windowCache{"test/model": stale}}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if got := a.contextWindow(context.Background()); got != 65000 {
			t.Fatalf("lost offline window: %d", got)
		}
	}
	if hits.Load() != 1 || !readWindowCacheFile(path).Models["test/model"].FetchedAt.Equal(stale.FetchedAt) {
		t.Fatal("stale age changed or lookup repeated")
	}
}

// A successful refresh must remain usable for the whole request even when
// the catalogue can't be persisted for the next process.
func TestCapabilitiesSurviveCacheWriteFailure(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"data":[{"id":"test/model","context_length":125000,
			"architecture":{"input_modalities":["text","image"]},
			"supported_parameters":["reasoning"],"reasoning":{"supported_efforts":["high"]}}]}`))
	}))
	defer srv.Close()
	a, _, _ := testAgent(t, srv)
	// Renaming a file over a directory fails even as root.
	a.SetModelsCachePath(t.TempDir())
	models, err := a.ModelCatalog(context.Background())
	if !errors.Is(err, ErrCatalogSave) || len(models) != 1 || !models[0].Accepts("image") {
		t.Fatalf("expected a loaded catalogue with a save warning: %v %v", models, err)
	}
	if a.contextWindow(context.Background()) != 125000 || !a.supportsVision("test/model") || a.effectiveReasoning("test/model", "high") == nil {
		t.Fatal("request lost the capabilities shown by the picker")
	}
	if models, err := a.ModelCatalog(context.Background()); !errors.Is(err, ErrCatalogSave) || len(models) != 1 || hits.Load() != 1 {
		t.Fatal("reopening the picker discarded a fresh in-memory catalogue")
	}
}

func seedContextWindow(a *Agent, id string, length int64) {
	if a.catalog.Models == nil {
		a.catalog = newCatalog(nil)
	}
	a.catalog.Models[id] = windowCache{Model: id, ContextLength: length, FetchedAt: a.catalog.CatalogFetchedAt}
}

func (a *Agent) writeModelCatalog(path string, models []ModelInfo) error {
	cache := newCatalog(models)
	cache.Source = a.catalogSource()
	return writeWindowCacheFile(path, &cache)
}

func TestSharedCatalogCacheRejectsOtherEndpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache")
	for _, window := range []int64{50100, 72300} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":[{"id":"test/model","context_length":%d}]}`, window)
		}))
		a, _, _ := testAgent(t, srv)
		a.SetModelsCachePath(path)
		got := a.contextWindow(context.Background())
		srv.Close()
		if got != window {
			t.Fatalf("new endpoint wanted %d got %d", window, got)
		}
	}
}
