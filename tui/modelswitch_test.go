package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/agent"
	"harness/config"
	"harness/session"

	tea "charm.land/bubbletea/v2"
)

func TestYoloConfirmationReportsUnreadableSession(t *testing.T) {
	root, ag, id := routedMain(t)
	path := filepath.Join(root.store.Dir, id+".jsonl")
	if err := os.Rename(path, path+".preserved"); err != nil {
		t.Fatal(err)
	}
	m := root.main
	m.yolo, m.yoloAsk = false, true
	m, _ = m.yoloConfirmKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.yolo || root.svc.Yolo(id) || m.yoloAsk || !strings.Contains(m.notice, "yolo off") {
		t.Fatalf("UI reported trust that the service refused: %q", m.notice)
	}
	if !ag.ResearchMode() {
		t.Fatal("failed research persistence enabled tools")
	}
}

func TestModelFilterAcceptsPasteThroughRoot(t *testing.T) {
	for _, birth := range []bool{false, true} {
		t.Run(map[bool]string{false: "switch", true: "birth"}[birth], func(t *testing.T) {
			root, _, _ := routedMain(t)
			if birth {
				root.applyNav(navMsg{to: screenNewflow, from: screenMain})
				root.newf.scr = newmodel
			} else {
				root.main, _ = runModel(root.main)
			}
			picker := root.main.mp
			if birth {
				picker = &root.newf.modelPicker
				picker.loadCatalog()
			}
			updated, _ := root.Update(catalogMsg{request: picker.loading, models: []agent.ModelInfo{
				{ID: "stealth/ox-alpha"}, {ID: "vendor/beta"},
			}})
			root = updated.(Model)
			updated, _ = root.Update(tea.PasteMsg{Content: "vendor/beta"})
			root = updated.(Model)
			p := root.main.mp
			if birth {
				p = &root.newf.modelPicker
			}
			visible := p.visibleModels()
			if p.filter.Value() != "vendor/beta" || len(visible) != 1 || visible[0].name != "vendor/beta" || p.cur != 0 {
				t.Fatalf("paste did not filter picker: query=%q cursor=%d models=%+v", p.filter.Value(), p.cur, visible)
			}
			if root.main.input.Value() != "" {
				t.Fatal("picker paste leaked into the message editor")
			}
		})
	}
}

func TestModelPickerOfflineKeepsCurrentModel(t *testing.T) {
	for _, cfg := range []*config.Config{testConfig(), {TrustedModels: []string{"trusted/only"}}} {
		p := newModelPicker(cfg, nil, "vendor/current")
		p.applyCatalog(catalogMsg{err: errors.New("offline")})
		visible := p.visibleModels()
		if p.cur >= len(visible) || visible[p.cur].name != "vendor/current" {
			t.Fatalf("offline picker lost current model: cursor=%d models=%+v", p.cur, visible)
		}
		if p.catalogErr == "" {
			t.Fatal("offline fallback hid its warning")
		}
		// A successful catalogue still excludes retired models, including the
		// current one. The fallback must not override provider availability.
		p.applyCatalog(catalogMsg{models: []agent.ModelInfo{{ID: "vendor/available"}}})
		if len(p.lists) != 1 || p.lists[0].name != "vendor/available" {
			t.Fatalf("successful catalogue retained unavailable models: %+v", p.lists)
		}
	}
}

func TestModelPickerOfflineFreeModelDoesNotMatchPaid(t *testing.T) {
	p := newModelPicker(&config.Config{DefaultModel: "vendor/example:free"}, nil, "")
	p.applyCatalog(catalogMsg{err: errors.New("offline")})
	if !strings.Contains(stripANSI(strings.Join(p.renderModelRows(80), "\n")), "free") {
		t.Fatal("fixture did not render free status")
	}
	p, _ = p.updateFilter(tea.PasteMsg{Content: "paid"})
	if len(p.visibleModels()) != 0 {
		t.Fatal("a model displayed as free was also classified as paid")
	}
	for _, key := range []rune{tea.KeyDown, tea.KeyUp} {
		p, _, _ = p.updateModelKey(tea.KeyPressMsg{Code: key})
		if p.cur != 0 {
			t.Fatalf("empty results left invalid cursor %d", p.cur)
		}
	}
	p.applyCatalog(catalogMsg{err: errors.New("offline")})
	if p.cur != 0 {
		t.Fatalf("catalogue refresh left invalid cursor %d", p.cur)
	}
}

func TestModelSameSelectionKeepsLoweredTrustAndTranscript(t *testing.T) {
	root, _, id := routedMain(t)
	root.svc.SetYolo(id, false)
	m := switchFixturePicker(root.main)
	m.yolo = false
	before, err := m.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = m.confirmModelSwitch()
	after, err := m.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.yolo || root.svc.Yolo(id) || len(after.Entries) != len(before.Entries) {
		t.Fatal("same-model confirmation changed trust or wrote a transcript entry")
	}
}

func TestModelCommandOpensPopupAndEscCloses(t *testing.T) {
	root, _, sessID := routedMain(t)
	m := root.main
	mm, cmd := typeCommand(m, ":model")
	m = mm
	if m.mp == nil {
		t.Fatal(":model did not open the model popup")
	}
	if m.mp.loading == nil || cmd == nil {
		t.Fatal(":model did not start a catalogue load")
	}
	tr, err := m.store.Load(sessID)
	if err != nil {
		t.Fatal(err)
	}
	before := len(tr.Entries)
	m, _ = m.modelPopupKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mp != nil {
		t.Fatal("esc did not close the model popup")
	}
	if m.model != "stealth/ox-alpha" {
		t.Fatalf("esc changed the model to %q", m.model)
	}
	tr, err = m.store.Load(sessID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Entries) != before {
		t.Fatal("esc from the model popup wrote a session entry")
	}
}

func TestModelPrefixOpensPopup(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m, _ = m.Update(tea.PasteMsg{Content: ":m"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mp == nil {
		t.Fatal(":m did not open the model popup")
	}
}

func TestModelCommandRefusesWhileBusy(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.streaming = true
	m, _ = typeCommand(m, ":model")
	if m.mp != nil {
		t.Fatal(":model opened while a turn was running")
	}
	if !strings.Contains(m.notice, "turn running") {
		t.Fatalf("busy notice = %q", m.notice)
	}
}

func switchFixturePicker(m mainScreen) mainScreen {
	mp := newModelPicker(testConfig(), nil, m.model)
	mp.lists = []modelDef{
		{name: "stealth/ox-alpha", trusted: true, tag: "default"},
		{name: "vendor/beta"},
	}
	m.mp = &mp
	return m
}

func TestModelSwitchConfirmsAndPersists(t *testing.T) {
	root, _, sessID := routedMain(t)
	root.main, _ = runDiscuss(root.main)
	m := switchFixturePicker(root.main)

	m, _ = m.confirmModelSwitch()
	if m.mp != nil || m.model != "stealth/ox-alpha" {
		t.Fatal("confirming the current model should close with no change")
	}
	if !strings.Contains(m.notice, "already on") {
		t.Fatalf("same-model notice = %q", m.notice)
	}

	m = switchFixturePicker(m)
	m.mp.cur = 1
	m, _ = m.confirmModelSwitch()
	if m.mp != nil {
		t.Fatal("confirm did not close the model popup")
	}
	if m.model != "vendor/beta" {
		t.Fatalf("session model = %q, want vendor/beta", m.model)
	}
	if m.yolo || m.svc.Yolo(sessID) {
		t.Fatal("switching to an untrusted model left yolo armed")
	}
	if !strings.Contains(m.notice, "switched to") || !strings.Contains(m.notice, "yolo off") {
		t.Fatalf("switch notice = %q", m.notice)
	}
	tr, err := m.store.Load(sessID)
	if err != nil {
		t.Fatal(err)
	}
	last := tr.Entries[len(tr.Entries)-1]
	if last.Type != session.EntryModelChange || last.Model != "vendor/beta" {
		t.Fatalf("tip entry = %+v, want model_change to vendor/beta", last)
	}
	if got := m.svc.A.SessionModel(sessID); got != "vendor/beta" {
		t.Fatalf("agent session model = %q", got)
	}
	found := false
	for _, item := range m.items {
		if strings.Contains(item.text, "model → vendor/beta") {
			found = true
		}
	}
	if !found {
		t.Fatal("transcript does not show the model switch")
	}

	m = switchFixturePicker(m)
	m.mp.mergeCatalog([]agent.ModelInfo{
		{ID: "stealth/ox-alpha", Name: "Ox Alpha"},
		{ID: "vendor/beta", Name: "Beta"},
	})
	visible := m.mp.visibleModels()
	if m.mp.cur >= len(visible) || visible[m.mp.cur].name != "vendor/beta" {
		t.Fatal("popup did not preselect the current session model")
	}
	m.mp.cur = 0
	m, _ = m.confirmModelSwitch()
	if m.model != "stealth/ox-alpha" || !m.yolo || !m.svc.Yolo(sessID) {
		t.Fatal("switching back to a trusted model did not re-arm yolo")
	}
	if !strings.Contains(m.notice, "yolo on") {
		t.Fatalf("trusted-switch notice = %q", m.notice)
	}
}

func TestModelPickerPreselectsCurrentModel(t *testing.T) {
	p := newModelPicker(testConfig(), nil, "vendor/beta")
	p.mergeCatalog([]agent.ModelInfo{
		{ID: "stealth/ox-alpha", Name: "Ox Alpha", PromptPrice: "0.1", CompletionPrice: "0.2"},
		{ID: "vendor/beta", Name: "Beta", PromptPrice: "0", CompletionPrice: "0"},
	})
	visible := p.visibleModels()
	if p.cur >= len(visible) || visible[p.cur].name != "vendor/beta" {
		t.Fatalf("preselected cursor at %d of %+v", p.cur, visible)
	}
}

func TestModelPopupGolden(t *testing.T) {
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
	svc := agent.NewService(ag)
	m := newMainScreen(testConfig(), store, svc, "gold0000", "stealth/ox-alpha")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = mm
	mp := newModelPicker(testConfig(), nil, "stealth/ox-alpha")
	mp.lists = []modelDef{
		{name: "stealth/ox-alpha", trusted: true, tag: "default"},
		{
			name: "dots-studio/dots-3-note-preview:free",
			info: agent.ModelInfo{
				ID:          "dots-studio/dots-3-note-preview:free",
				PromptPrice: "0", CompletionPrice: "0",
				SupportedParameters: []string{"tools"}, InputModalities: []string{"image", "text"},
			},
		},
		{name: "minimax/minimax-m2.7", info: agent.ModelInfo{ID: "minimax/minimax-m2.7", PromptPrice: "0.1", CompletionPrice: "0.2"}},
	}
	mp.cur = 1
	m.mp = &mp
	renderGolden(t, "model_popup_80x24.golden", m.View())
}

func TestModelPickerIgnoresUnrelatedCatalogs(t *testing.T) {
	root, _, _ := routedMain(t)
	m, _ := runModel(root.main)
	stale := m.mp.loading
	m, _ = m.modelPopupKey(keyPress(tea.KeyEscape, 0))
	m, _ = runModel(m)
	m, _ = m.Update(catalogMsg{request: m.mp.loading, models: []agent.ModelInfo{{ID: m.model}, {ID: "other"}}, recent: []string{"other"}})
	m, _ = m.modelPopupKey(keyPress(tea.KeyUp, 0))
	for _, request := range []*catalogRequest{nil, stale} {
		m, _ = m.Update(catalogMsg{request: request, err: errors.New("offline")})
		if len(m.mp.recent) != 1 || m.mp.catalogErr != "" || m.mp.visibleModels()[m.mp.cur].name != "other" {
			t.Fatal("late catalogue replaced recency, warning or cursor")
		}
	}
}
