package tui

import (
	"os"
	"path/filepath"
	"testing"

	"harness/agent"
	"harness/config"
	"harness/session"
	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

func renderGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Fatalf("golden %s missing; run UPDATE_GOLDEN=1", name)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("golden mismatch %s\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func testConfig() *config.Config {
	return &config.Config{
		DefaultModel:  "stealth/ox-alpha",
		TrustedModels: []string{"stealth/ox-alpha"},
	}
}

func testAgent(t *testing.T, store *session.Store) *agent.Agent {
	t.Helper()
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	return agent.New(testConfig(), store, "system", reg, os.Stderr)
}

func TestEntryGolden(t *testing.T) {
	m := newEntry()
	m.width = 80
	m.height = 24
	renderGolden(t, "entry_80x24.golden", m.View())
}

func TestEntryBrutalistGolden(t *testing.T) {
	m := newEntry()
	m.width = 100
	m.height = 30
	renderGolden(t, "entry_100x30.golden", m.View())
}

func TestNewflowFolderGolden(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Desktop", "Documents", "Downloads"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.fb.home = dir
	n.fb.current = dir
	n.fb.refresh()
	renderGolden(t, "newflow_folder_80x24.golden", n.View())
}

func TestNewflowModelGolden(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.scr = newmodel
	n.dir = "~/work"
	renderGolden(t, "newflow_model_80x24.golden", n.View())
}

func TestResumeGolden(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	headers := []string{
		`{"type":"session","version":1,"id":"aaaa1111","timestamp":"2026-08-27T10:00:00Z","cwd":"/home/example/work","title":"TUI spec"}`,
		`{"type":"session","version":1,"id":"bbbb2222","timestamp":"2026-08-26T09:00:00Z","cwd":"/home/example/work","title":""}`,
		`{"type":"session","version":1,"id":"cccc3333","timestamp":"2026-08-25T08:00:00Z","cwd":"/home/example/work","title":"Prompt revision"}`,
	}
	names := []string{"aaaa1111", "bbbb2222", "cccc3333"}
	for i, h := range headers {
		if err := os.WriteFile(filepath.Join(dir, names[i]+".jsonl"), []byte(h+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := newResumePicker(store, screenEntry)
	r.width = 80
	renderGolden(t, "resume_80x24.golden", r.View())
}

var names = []string{"a", "b", "c"}

func TestPermDialogGolden(t *testing.T) {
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
	m.perm = &permDialog{tool: "bash", text: "go test ./...", cursor: 1}
	renderGolden(t, "perm_dialog_80x24.golden", m.View())
}

func TestPermEditDialogGolden(t *testing.T) {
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
	m.perm = &permDialog{
		tool:   "edit",
		text:   "modify src/foo.go —3 +3\n--- removed\nline1\nline2\nold3\n+++ added\nline1\nline2 changed\nnew4",
		cursor: 0,
	}
	renderGolden(t, "perm_edit_80x24.golden", m.View())
}

func TestCommandsPopupGolden(t *testing.T) {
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
	m.setEditorValue(":")
	m.cp.cursor = 2
	m.syncGeometry()
	renderGolden(t, "commands_popup_80x24.golden", m.View())
}

func TestVerbTitle(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create(filepath.Join(dir, "proj"), "Old")
	if err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	svc := agent.NewService(ag)
	m := newMainScreen(testConfig(), store, svc, meta.ID, "stealth/ox-alpha")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = mm
	m.input.SetValue(":title New Title")
	mm2, _ := m.handleEnter()
	m = mm2
	h, _ := store.Load(meta.ID)
	if h.Header.Title != "New Title" {
		t.Fatalf("title = %q, want New Title", h.Header.Title)
	}
}

func TestMainGolden(t *testing.T) {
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
	renderGolden(t, "main_80x24.golden", m.View())
}

// TestMainThinkingGolden pins the transcript's visual contract in one place:
// quiet grey thinking with lifted code and a tinted inline chip, a single-line
// tool row, one blank of air between blocks, and replies flush to the
// transcript edge in their own brighter style. These are pixels, so they are
// reviewed by eye and approved here, rather than asserted as escape sequences
// scattered through the interaction tests. Regenerate with UPDATE_GOLDEN=1 and
// read the diff.
func TestMainThinkingGolden(t *testing.T) {
	dir := t.TempDir()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures", "gold_thinking.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gold0000.jsonl"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	svc := agent.NewService(ag)
	m := newMainScreen(testConfig(), store, svc, "gold0000", "stealth/ox-alpha")
	// Tall enough to hold the whole transcript unpinned, so this golden pins
	// content rather than a scroll position.
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m = mm
	m.showReason = true
	m.vp.GotoTop()
	m.follow = false
	m.syncGeometry()
	renderGolden(t, "main_thinking_100x40.golden", m.View())
}
