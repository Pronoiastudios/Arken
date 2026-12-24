package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/agent"
	"harness/session"

	tea "charm.land/bubbletea/v2"
)

func seedEffortCatalog(t *testing.T, ag *agent.Agent) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(path)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	payload := `{"models":{"stealth/ox-alpha":{"model":"stealth/ox-alpha","contextLength":100000,` +
		`"supportedParameters":["reasoning","tools"],` +
		`"reasoning":{"supported_efforts":["high","medium","low"],"default_effort":"medium","default_enabled":true,"mandatory":false},` +
		`"fetchedAt":"` + now + `"}},"catalogFetchedAt":"` + now + `"}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEffortCommandPinsValidatesAndUnpins(t *testing.T) {
	root, _, sessID := routedMain(t)
	seedEffortCatalog(t, root.svc.A)
	m := root.main

	m, _ = typeCommand(m, ":effort high")
	if got := m.svc.A.SessionReasoningEffort(sessID); got != "high" {
		t.Fatalf(":effort high stored %q", got)
	}
	if m.reasoningEffort != "high" {
		t.Fatalf("footer effort = %q, want high", m.reasoningEffort)
	}
	found := false
	for _, item := range m.items {
		if strings.Contains(item.text, "reasoning → high") {
			found = true
		}
	}
	if !found {
		t.Fatal("transcript does not show the effort pin")
	}

	m, _ = typeCommand(m, ":effort nonsense")
	if !strings.Contains(m.notice, "not a supported effort") {
		t.Fatalf("invalid level notice = %q", m.notice)
	}
	if got := m.svc.A.SessionReasoningEffort(sessID); got != "high" {
		t.Fatalf("invalid level changed the pin to %q", got)
	}

	m, _ = typeCommand(m, ":effort off")
	if got := m.svc.A.SessionReasoningEffort(sessID); got != "off" {
		t.Fatalf(":effort off stored %q", got)
	}

	m, _ = typeCommand(m, ":effort off")
	if !strings.Contains(m.notice, "effort unchanged") {
		t.Fatalf("same-effort notice = %q", m.notice)
	}

	m, _ = typeCommand(m, ":effort default")
	if got := m.svc.A.SessionReasoningEffort(sessID); got != "" {
		t.Fatalf(":effort default left %q pinned", got)
	}
	if !strings.Contains(m.notice, "effort default") {
		t.Fatalf("default notice = %q", m.notice)
	}
}

func TestEffortPickerOpensConfirmsAndEscCancels(t *testing.T) {
	root, _, sessID := routedMain(t)
	seedEffortCatalog(t, root.svc.A)
	m := root.main

	m, _ = typeCommand(m, ":effort")
	if m.ep == nil {
		t.Fatal("bare :effort did not open the effort popup")
	}
	if len(m.ep.levels) != 5 {
		t.Fatalf("level rows = %+v, want default, high, medium, low, off", m.ep.levels)
	}
	if m.ep.levels[m.ep.cur].value != "" {
		t.Fatalf("picker did not preselect the unpinned default: cur=%d", m.ep.cur)
	}

	mm, _ := m.effortPopupKey(tea.KeyPressMsg{Code: tea.KeyDown})
	m = mm
	mm, _ = m.effortPopupKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mm
	if m.ep != nil {
		t.Fatal("enter did not close the effort popup")
	}
	if got := m.svc.A.SessionReasoningEffort(sessID); got != "high" {
		t.Fatalf("picker confirm pinned %q, want high", got)
	}

	tr, err := m.store.Load(sessID)
	if err != nil {
		t.Fatal(err)
	}
	before := len(tr.Entries)
	m, _ = typeCommand(m, ":effort")
	if m.ep == nil {
		t.Fatal("picker did not reopen")
	}
	if m.ep.levels[m.ep.cur].value != "high" {
		t.Fatalf("picker did not preselect the pinned level: cur=%d", m.ep.cur)
	}
	mm, _ = m.effortPopupKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mm
	if m.ep != nil {
		t.Fatal("esc did not close the effort popup")
	}
	tr, err = m.store.Load(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries) != before {
		t.Fatal("esc from the effort popup wrote a session entry")
	}

	m.streaming = true
	m, _ = typeCommand(m, ":effort")
	if m.ep != nil {
		t.Fatal(":effort opened while a turn was running")
	}
	if !strings.Contains(m.notice, "turn running") {
		t.Fatalf("busy notice = %q", m.notice)
	}
}

func TestEffortPickerRefusesWithoutCataloguedLevels(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m, _ = typeCommand(m, ":effort")
	if m.ep != nil {
		t.Fatal("picker opened without catalogued reasoning metadata")
	}
	if !strings.Contains(m.notice, "no effort levels") {
		t.Fatalf("missing-metadata notice = %q", m.notice)
	}
}

func TestEffortPopupGolden(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures", "gold.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gold0000.jsonl"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	seedEffortCatalog(t, ag)
	svc := agent.NewService(ag)
	m := newMainScreen(testConfig(), store, svc, "gold0000", "stealth/ox-alpha")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = mm
	p, ok := newEffortPicker(ag, "stealth/ox-alpha", "medium")
	if !ok {
		t.Fatal("seeded catalogue was not readable")
	}
	m.ep = &p
	renderGolden(t, "effort_popup_80x24.golden", m.View())
}
