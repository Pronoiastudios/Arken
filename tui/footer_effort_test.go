package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/agent"
	"harness/session"
)

// F1: the footer must not show an effort pin the wire will not send.
// buildRequest (agent/loop.go) omits the reasoning field unless the catalog
// hits and the model supports reasoning, so the footer must hide its
// [effort] suffix in exactly those cases (Audit D3).

func seedUnsupportedCatalog(t *testing.T, ag *agent.Agent, id string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(path)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	payload := `{"models":{"` + id + `":{"model":"` + id + `","contextLength":100000,` +
		`"supportedParameters":["tools"],` +
		`"fetchedAt":"` + now + `"}},"catalogFetchedAt":"` + now + `"}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFooterHidesPinOnCacheMiss(t *testing.T) {
	m := footerFixture(t) // no catalog seeded: cache miss
	if _, err := m.svc.A.SetSessionReasoningEffort(m.sessID, "high"); err != nil {
		t.Fatal(err)
	}
	m.refreshReasoningEffort()
	got := stripANSI(m.footer())
	if strings.Contains(got, "[high]") {
		t.Fatalf("footer shows a pin the wire omits (cache miss): %q", got)
	}
	if strings.Contains(got, "[") {
		t.Fatalf("footer shows an effort suffix with no actionable reasoning config: %q", got)
	}
	if !strings.Contains(got, "ox-alpha") {
		t.Fatalf("model identity lost while hiding effort: %q", got)
	}
}

func TestFooterHidesPinOnUnsupportedModel(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	seedUnsupportedCatalog(t, ag, "plain/model")
	svc := agent.NewService(ag)
	meta, err := store.Create(t.TempDir(), "unsupported", "plain/model")
	if err != nil {
		t.Fatal(err)
	}
	m := newMainScreen(testConfig(), store, svc, meta.ID, "plain/model")
	if _, err := m.svc.A.SetSessionReasoningEffort(meta.ID, "high"); err != nil {
		t.Fatal(err)
	}
	m.refreshReasoningEffort()
	got := stripANSI(m.footer())
	if strings.Contains(got, "[high]") {
		t.Fatalf("footer shows a pin the wire omits (unsupported model): %q", got)
	}
	if strings.Contains(got, "[") {
		t.Fatalf("footer shows an effort suffix with no actionable reasoning config: %q", got)
	}
}

func TestFooterKeepsPinOnSupportedModel(t *testing.T) {
	m := footerFixture(t)
	seedEffortCatalog(t, m.svc.A)
	if _, err := m.svc.A.SetSessionReasoningEffort(m.sessID, "high"); err != nil {
		t.Fatal(err)
	}
	m.refreshReasoningEffort()
	got := stripANSI(m.footer())
	if !strings.Contains(got, "ox-alpha [high]") {
		t.Fatalf("supported-model pin hidden, want %q in %q", "ox-alpha [high]", got)
	}
}

func TestFooterKeepsDefaultOnSupportedModel(t *testing.T) {
	m := footerFixture(t)
	seedEffortCatalog(t, m.svc.A)
	m.refreshReasoningEffort()
	got := stripANSI(m.footer())
	if !strings.Contains(got, "ox-alpha [medium]") {
		t.Fatalf("supported-model default hidden, want %q in %q", "ox-alpha [medium]", got)
	}
}
