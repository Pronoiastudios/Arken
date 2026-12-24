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

// The free router is a real model (openrouter/free, "Free Models Router"), but
// its namespace-stripped slug is the bare word "free" — the same token the
// picker and footer use for the free/paid status. Every display path must
// resolve it through the catalogue name instead of shipping a naked tier word.

// seedNamedCatalog writes a one-model catalogue carrying the provider's own
// display name.
func seedNamedCatalog(t *testing.T, ag *agent.Agent, id, name string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(path)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	payload := `{"models":{"` + id + `":{"model":"` + id + `","name":"` + name + `",` +
		`"contextLength":200000,"promptPrice":"0","completionPrice":"0",` +
		`"supportedParameters":["tools"],` +
		`"fetchedAt":"` + now + `"}},"catalogFetchedAt":"` + now + `"}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
}

func routerFixture(t *testing.T) mainScreen {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	seedNamedCatalog(t, ag, "openrouter/free", "Free Models Router")
	svc := agent.NewService(ag)
	meta, err := store.Create(t.TempDir(), "router", "openrouter/free")
	if err != nil {
		t.Fatal(err)
	}
	return newMainScreen(testConfig(), store, svc, meta.ID, "openrouter/free")
}

func TestFooterNamesTheFreeRouterInsteadOfTheFreeTier(t *testing.T) {
	m := routerFixture(t)
	got := stripANSI(m.footer())
	if !strings.Contains(got, "Free Models Router") {
		t.Fatalf("footer lost the free router identity: %q", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.TrimSpace(line) == "free" {
			t.Fatalf("footer collapsed the model identity to a bare tier word: %q", got)
		}
	}
}

func TestFooterKeepsSlugIdentityForOrdinaryModels(t *testing.T) {
	m := footerFixture(t)
	if got := stripANSI(m.footer()); !strings.Contains(got, "ox-alpha") {
		t.Fatalf("footer lost an ordinary model identity: %q", got)
	}
}

func TestModelSwitchNoticeNamesTheFreeRouter(t *testing.T) {
	m := routerFixture(t)
	mp := newModelPicker(testConfig(), m.svc.A, "openrouter/free")
	mp.loading = false
	mp.lists = []modelDef{
		{name: "openrouter/free", title: "Free Models Router", tag: "default"},
		{name: "vendor/beta", title: "Beta"},
	}
	mp.cur = 0
	m.mp = &mp

	// The session already runs the router, so confirmation reports the
	// selected model by name without mutating anything.
	switched, _ := m.confirmModelSwitch()
	if !strings.Contains(switched.notice, "Free Models Router") {
		t.Fatalf("switch notice did not name the selected model: %q", switched.notice)
	}
	if strings.Contains(switched.notice, "on free") {
		t.Fatalf("switch notice used the bare tier word: %q", switched.notice)
	}
}
