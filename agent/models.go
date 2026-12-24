package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const fallbackContextWindow = 32768

const modelsCacheTTL = 7 * 24 * time.Hour

const catalogCacheTTL = time.Hour

// Earlier caches collapsed an absent default_enabled into false.
const reasoningCacheVersion = 1

// This bound applies only to background catalogue refreshes with no cancel
// owner. Active turn/maintenance lookups use their own cancellation instead.
var metadataClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSHandshakeTimeout = 30 * time.Second
	return &http.Client{Timeout: 60 * time.Second, Transport: transport}
}()

func (a *Agent) catalogClient() *http.Client {
	if a.cfg.CredentialSocket != "" {
		return a.sys.client
	}
	return metadataClient
}

type windowCache struct {
	Model               string         `json:"model"`
	Name                string         `json:"name,omitempty"`
	ContextLength       int64          `json:"contextLength"`
	PromptPrice         string         `json:"promptPrice,omitempty"`
	CompletionPrice     string         `json:"completionPrice,omitempty"`
	RequestPrice        string         `json:"requestPrice,omitempty"`
	SupportedParameters []string       `json:"supportedParameters,omitempty"`
	InputModalities     []string       `json:"inputModalities,omitempty"`
	Reasoning           *ReasoningInfo `json:"reasoning,omitempty"`
	FetchedAt           time.Time      `json:"fetchedAt"`
}

type windowCacheFile struct {
	Models           map[string]windowCache `json:"models"`
	CatalogFetchedAt time.Time              `json:"catalogFetchedAt,omitempty"`
	ReasoningVersion int                    `json:"reasoningVersion,omitempty"`
}

// ReasoningInfo is OpenRouter's per-model reasoning contract. A nil value on
// ModelInfo means the provider does not expose a fixed reasoning configuration.
type ReasoningInfo struct {
	SupportedEfforts []string `json:"supported_efforts,omitempty"`
	DefaultEffort    string   `json:"default_effort,omitempty"`
	DefaultEnabled   bool     `json:"default_enabled"`
	// DefaultEnabledSet distinguishes OpenRouter's omitted field from false.
	// It is deliberately not persisted as provider metadata.
	DefaultEnabledSet bool `json:"-"`
	Mandatory         bool `json:"mandatory"`
}

func (r *ReasoningInfo) UnmarshalJSON(data []byte) error {
	type plain ReasoningInfo
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// OpenRouter distinguishes null (all gateway efforts accepted) from an
	// absent field (effort selection not exposed). Normalize only explicit
	// null so the picker, wire gate, and disk cache share that distinction.
	if raw, ok := fields["supported_efforts"]; ok && string(raw) == "null" {
		decoded.SupportedEfforts = []string{"max", "xhigh", "high", "medium", "low", "minimal"}
		if !decoded.Mandatory {
			decoded.SupportedEfforts = append(decoded.SupportedEfforts, "none")
		}
	}
	_, decoded.DefaultEnabledSet = fields["default_enabled"]
	*r = ReasoningInfo(decoded)
	return nil
}

func (r ReasoningInfo) MarshalJSON() ([]byte, error) {
	type wire struct {
		SupportedEfforts []string `json:"supported_efforts,omitempty"`
		DefaultEffort    string   `json:"default_effort,omitempty"`
		DefaultEnabled   *bool    `json:"default_enabled,omitempty"`
		Mandatory        bool     `json:"mandatory"`
	}
	out := wire{SupportedEfforts: r.SupportedEfforts, DefaultEffort: r.DefaultEffort, Mandatory: r.Mandatory}
	if r.DefaultEnabledSet || r.DefaultEnabled {
		v := r.DefaultEnabled
		out.DefaultEnabled = &v
	}
	return json.Marshal(out)
}

// ModelInfo is the small, provider-owned slice of model metadata needed by the
// picker and footer. Prices are kept as the exact decimal strings OpenRouter
// returns instead of being rounded in the cache.
type ModelInfo struct {
	ID                  string
	Name                string
	ContextLength       int64
	PromptPrice         string
	CompletionPrice     string
	RequestPrice        string
	SupportedParameters []string
	InputModalities     []string
	Reasoning           *ReasoningInfo
}

func (m ModelInfo) Supports(parameter string) bool {
	return contains(m.SupportedParameters, parameter)
}

func (m ModelInfo) Accepts(modality string) bool {
	return contains(m.InputModalities, modality)
}

func (m ModelInfo) SupportsReasoning() bool {
	return m.Supports("reasoning")
}

func (m ModelInfo) CanDisableReasoning() bool {
	return m.SupportsReasoning() && m.Reasoning != nil && !m.Reasoning.Mandatory
}

// Toggle-only models can enable reasoning without inventing effort levels.
func (m ModelInfo) CanEnableReasoning() bool {
	if !m.CanDisableReasoning() {
		return false
	}
	for _, effort := range m.Reasoning.SupportedEfforts {
		if effort != "none" && m.EffortAllowed(effort) {
			return false
		}
	}
	return true
}

// HasActionableReasoning reports whether the model exposes a reasoning
// control the user can act on. It is the single source of truth behind the
// effort picker's refusal predicate and the footer's effort suffix: both
// must agree, otherwise the footer claims a control the wire will not send
// (Audit F1/D3). A cache miss is handled by the caller via the ok return of
// CachedModelInfo, not here.
func (m ModelInfo) HasActionableReasoning() bool {
	if m.CanDisableReasoning() {
		return true
	}
	if m.Reasoning != nil {
		for _, effort := range m.Reasoning.SupportedEfforts {
			if m.EffortAllowed(effort) {
				return true
			}
		}
	}
	return false
}

func (m ModelInfo) EffortAllowed(effort string) bool {
	if !m.SupportsReasoning() || m.Reasoning == nil || effort == "" ||
		(effort == "none" && m.Reasoning.Mandatory) {
		return false
	}
	return contains(m.Reasoning.SupportedEfforts, effort)
}

// EffectiveEffort gates a stored pin before it reaches the wire. Storage stays
// lenient (SetSessionReasoningEffort records anything, Audit D2); the wire
// drops what the model cannot act on: "" never sends, toggles require
// CanDisableReasoning/CanEnableReasoning, anything else requires EffortAllowed. Callers must
// additionally require HasActionableReasoning (footer/picker agreement).
func (m ModelInfo) EffectiveEffort(pin string) (string, bool) {
	if pin == "" {
		return "", false
	}
	if pin == "off" {
		if !m.CanDisableReasoning() {
			return "", false
		}
		return pin, true
	}
	if pin == "on" {
		return pin, m.CanEnableReasoning()
	}
	if !m.EffortAllowed(pin) {
		return "", false
	}
	return pin, true
}

func (m ModelInfo) IsFree() bool {
	if strings.HasSuffix(m.ID, ":free") {
		return true
	}
	if m.PromptPrice == "" || m.CompletionPrice == "" {
		return false
	}
	return decimalZero(m.PromptPrice) && decimalZero(m.CompletionPrice) &&
		(m.RequestPrice == "" || decimalZero(m.RequestPrice))
}

// ReasoningEffort describes what an omitted reasoning request means for this
// model. Arken currently leaves the choice to the model, so this is a display
// value, not a locally imposed override.
func (m ModelInfo) ReasoningEffort() string {
	if m.Reasoning == nil {
		return "auto"
	}
	if !m.Reasoning.Mandatory {
		if m.Reasoning.DefaultEffort == "none" {
			return "none"
		}
		if m.Reasoning.DefaultEnabledSet && !m.Reasoning.DefaultEnabled {
			return "none"
		}
	}
	if m.Reasoning.DefaultEffort != "" && m.Reasoning.DefaultEffort != "none" {
		return m.Reasoning.DefaultEffort
	}
	return "auto"
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func decimalZero(value string) bool {
	n, err := strconv.ParseFloat(value, 64)
	return err == nil && n == 0
}

func (a *Agent) contextWindow(ctx context.Context, model ...string) int64 {
	modelID := a.cfg.DefaultModel
	if len(model) > 0 && model[0] != "" {
		modelID = model[0]
	}
	a.windowMu.Lock()
	window := a.windows[modelID]
	fetchedAt := a.windowsFetched[modelID]
	cachePath := a.modelsCache
	a.windowMu.Unlock()
	if window > 0 && (fetchedAt.IsZero() || time.Since(fetchedAt) < modelsCacheTTL) {
		return window
	}
	// Network waits must not hold the mutex used by the UI's cached reads.
	info := loadModelInfo(ctx, a.catalogClient(), a.sys.baseURL, modelID, cachePath)
	if ctx.Err() != nil {
		return info.ContextLength
	}
	a.windowMu.Lock()
	defer a.windowMu.Unlock()
	if info.fetched && cachePath != "" {
		_ = writeWindowCache(cachePath, modelID, info.ContextLength)
	}
	if !info.fallback {
		a.windows[modelID] = info.ContextLength
		a.windowsFetched[modelID] = info.FetchedAt
	}
	return info.ContextLength
}

func loadContextWindow(ctx context.Context, baseURL, modelID, cachePath string) int64 {
	info := loadModelInfo(ctx, metadataClient, baseURL, modelID, cachePath)
	return info.ContextLength
}

func loadModelInfo(ctx context.Context, client *http.Client, baseURL, modelID, cachePath string) modelInfo {
	var cl int64
	var stale *windowCache
	if cachePath != "" {
		if caches := readWindowCaches(cachePath); caches != nil {
			if c, ok := caches[modelID]; ok {
				if time.Since(c.FetchedAt) < modelsCacheTTL && c.ContextLength > 0 {
					return c.modelInfo()
				}
				stale = &c
				cl = c.ContextLength
			}
		}
	}
	info, err := fetchModelInfo(ctx, client, baseURL, modelID)
	if err == nil && info.ContextLength > 0 {
		return info
	}
	if stale != nil && cl > 0 {
		return stale.modelInfo()
	}
	return modelInfo{ContextLength: fallbackContextWindow, fallback: true}
}

type modelInfo struct {
	fetched       bool
	fallback      bool
	FetchedAt     time.Time
	ContextLength int64
}

func fetchModelInfo(ctx context.Context, client *http.Client, baseURL, modelID string) (modelInfo, error) {
	models, err := fetchModelCatalog(ctx, client, baseURL, "")
	if err != nil {
		return modelInfo{}, err
	}
	for _, model := range models {
		if model.ID == modelID {
			return modelInfo{ContextLength: model.ContextLength, fetched: true, FetchedAt: time.Now().UTC()}, nil
		}
	}
	return modelInfo{}, fmt.Errorf("model %q not found in provider catalog", modelID)
}

func fetchModelCatalog(ctx context.Context, source *http.Client, baseURL, apiKey string) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := *source
	client.Timeout = metadataClient.Timeout
	if ctx.Done() != nil {
		client.Timeout = 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("models request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models endpoint returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Data []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			ContextLength int64  `json:"context_length"`
			Pricing       struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
				Request    string `json:"request"`
			} `json:"pricing"`
			SupportedParameters []string `json:"supported_parameters"`
			Architecture        struct {
				InputModalities []string `json:"input_modalities"`
			} `json:"architecture"`
			Reasoning *ReasoningInfo `json:"reasoning"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("models payload unreadable: %w", err)
	}
	models := make([]ModelInfo, 0, len(payload.Data))
	for _, model := range payload.Data {
		if model.ID == "" {
			continue
		}
		models = append(models, ModelInfo{
			ID:                  model.ID,
			Name:                model.Name,
			ContextLength:       model.ContextLength,
			PromptPrice:         model.Pricing.Prompt,
			CompletionPrice:     model.Pricing.Completion,
			RequestPrice:        model.Pricing.Request,
			SupportedParameters: model.SupportedParameters,
			InputModalities:     model.Architecture.InputModalities,
			Reasoning:           model.Reasoning,
		})
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("models payload contained no models")
	}
	return models, nil
}

func writeWindowCache(path, modelID string, cl int64) error {
	cache := readWindowCacheFile(path)
	if cache == nil {
		cache = &windowCacheFile{Models: map[string]windowCache{}}
	}
	if cache.Models == nil {
		cache.Models = map[string]windowCache{}
	}
	entry := cache.Models[modelID]
	entry.Model = modelID
	entry.ContextLength = cl
	entry.FetchedAt = time.Now().UTC()
	cache.Models[modelID] = entry
	return writeWindowCacheFile(path, cache)
}

func writeModelCatalog(path string, models []ModelInfo) error {
	fetchedAt := time.Now().UTC()
	caches := make(map[string]windowCache, len(models))
	for _, model := range models {
		caches[model.ID] = windowCache{
			Model: model.ID, Name: model.Name, ContextLength: model.ContextLength,
			PromptPrice: model.PromptPrice, CompletionPrice: model.CompletionPrice,
			RequestPrice: model.RequestPrice, SupportedParameters: model.SupportedParameters,
			InputModalities: model.InputModalities, Reasoning: model.Reasoning,
			FetchedAt: fetchedAt,
		}
	}
	return writeWindowCacheFile(path, &windowCacheFile{
		Models: caches, CatalogFetchedAt: fetchedAt, ReasoningVersion: reasoningCacheVersion,
	})
}

func writeWindowCacheFile(path string, cache *windowCacheFile) error {
	b, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".arken-models-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (c windowCache) modelInfo() modelInfo {
	return modelInfo{ContextLength: c.ContextLength, FetchedAt: c.FetchedAt}
}

func (c windowCache) publicInfo() ModelInfo {
	return ModelInfo{
		ID: c.Model, Name: c.Name, ContextLength: c.ContextLength,
		PromptPrice: c.PromptPrice, CompletionPrice: c.CompletionPrice,
		RequestPrice: c.RequestPrice, SupportedParameters: c.SupportedParameters,
		InputModalities: c.InputModalities, Reasoning: c.Reasoning,
	}
}

func readWindowCacheFile(path string) *windowCacheFile {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var current windowCacheFile
	if json.Unmarshal(b, &current) == nil && len(current.Models) > 0 {
		return &current
	}
	// Migrate the original one-model cache in place on the next successful
	// metadata fetch instead of throwing away a still-useful offline fallback.
	var legacy windowCache
	if json.Unmarshal(b, &legacy) == nil && legacy.Model != "" {
		return &windowCacheFile{Models: map[string]windowCache{legacy.Model: legacy}}
	}
	return nil
}

func readWindowCaches(path string) map[string]windowCache {
	cache := readWindowCacheFile(path)
	if cache == nil {
		return nil
	}
	return cache.Models
}

// ModelCatalog refreshes the OpenRouter catalogue and atomically replaces the
// on-disk cache. If the network is unavailable it returns the last complete
// catalogue as a stale-but-useful fallback alongside the refresh error.
func (a *Agent) ModelCatalog(ctx context.Context) ([]ModelInfo, error) {
	a.windowMu.Lock()
	cache := readWindowCacheFile(a.modelsCache)
	if cache != nil && cache.ReasoningVersion == reasoningCacheVersion && !cache.CatalogFetchedAt.IsZero() && time.Since(cache.CatalogFetchedAt) < catalogCacheTTL {
		models := catalogFromCache(cache)
		for _, m := range models {
			if m.ContextLength > 0 {
				a.windows[m.ID] = m.ContextLength
				a.windowsFetched[m.ID] = cache.Models[m.ID].FetchedAt
			}
		}
		a.windowMu.Unlock()
		return models, nil
	}
	a.windowMu.Unlock()

	models, err := fetchModelCatalog(ctx, a.catalogClient(), a.sys.baseURL, a.sys.currentAPIKey())
	a.windowMu.Lock()
	defer a.windowMu.Unlock()
	if err == nil {
		for _, model := range models {
			if model.ContextLength > 0 {
				a.windows[model.ID] = model.ContextLength
				a.windowsFetched[model.ID] = time.Now().UTC()
			}
		}
		if a.modelsCache != "" {
			if cacheErr := writeModelCatalog(a.modelsCache, models); cacheErr != nil {
				return models, fmt.Errorf("model list loaded but cache could not be saved: %w", cacheErr)
			}
		}
		return models, nil
	}
	cached := cachedCatalog(a.modelsCache)
	if len(cached) > 0 {
		return cached, fmt.Errorf("OpenRouter refresh failed; showing cached models: %w", err)
	}
	return nil, err
}

func (a *Agent) RecentModels() []string {
	return a.store.RecentModels(a.cfg.DefaultModel)
}

func (a *Agent) CachedModelInfo(modelID string) (ModelInfo, bool) {
	a.windowMu.Lock()
	defer a.windowMu.Unlock()
	cache := readWindowCacheFile(a.modelsCache)
	if cache == nil {
		return ModelInfo{}, false
	}
	entry, ok := cache.Models[modelID]
	if !ok {
		return ModelInfo{}, false
	}
	return entry.publicInfo(), true
}

func cachedCatalog(path string) []ModelInfo {
	cache := readWindowCacheFile(path)
	if cache == nil || cache.CatalogFetchedAt.IsZero() {
		return nil
	}
	return catalogFromCache(cache)
}

func catalogFromCache(cache *windowCacheFile) []ModelInfo {
	models := make([]ModelInfo, 0, len(cache.Models))
	for _, entry := range cache.Models {
		models = append(models, entry.publicInfo())
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models
}
