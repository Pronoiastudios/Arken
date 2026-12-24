package tui

import (
	"os"
	"path/filepath"
	"testing"

	"harness/agent"
)

func TestNewflowSeedsFolderAndModelFromSession(t *testing.T) {
	dir := t.TempDir()
	n := newNewflow(testConfig(), nil, screenMain, dir, "vendor/current")
	if n.fb.current != filepath.Clean(dir) {
		t.Fatalf("folder seed = %q, want %q", n.fb.current, dir)
	}
	if n.modelPicker.preselect != "vendor/current" {
		t.Fatalf("model preselect = %q, want vendor/current", n.modelPicker.preselect)
	}
	n.mergeCatalog([]agent.ModelInfo{{ID: "stealth/ox-alpha"}, {ID: "vendor/current"}})
	visible := n.visibleModels()
	if len(visible) == 0 || visible[n.cur].name != "vendor/current" {
		t.Fatalf("cursor did not snap to session model: cur=%d models=%+v", n.cur, visible)
	}
}

func TestNewflowEntryKeepsDefaultModel(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, t.TempDir(), "vendor/current")
	if n.modelPicker.preselect != "" {
		t.Fatalf("entry preselect = %q, want empty (config default pins first)", n.modelPicker.preselect)
	}
}

func TestConfiguredDirectorySeedsOnlyInitialPicker(t *testing.T) {
	cfg := testConfig()
	cfg.DefaultWorkingDirectory = t.TempDir()
	if n := newNewflow(cfg, nil, screenEntry, "", ""); n.fb.current != cfg.DefaultWorkingDirectory {
		t.Fatal("configured directory not used")
	}
	dir := t.TempDir()
	if n := newNewflow(cfg, nil, screenMain, dir, "test/model"); n.fb.current != dir {
		t.Fatal("configured directory overrode session folder")
	}
}

func TestNewFolderBrowserFallsBackOnBadStartDir(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	b := newFolderBrowser(filepath.Join(t.TempDir(), "nonexistent"))
	if b.current != filepath.Clean(cwd) {
		t.Fatalf("bad start dir = %q, want launch dir %q", b.current, cwd)
	}
}

func TestRunNewForwardsSessionContext(t *testing.T) {
	root, _, _ := routedMain(t)
	if err := os.MkdirAll(root.main.cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	_, cmd := runNew(root.main)
	if cmd == nil {
		t.Fatal(":new returned no navigation command")
	}
	msg, ok := cmd().(navMsg)
	if !ok || msg.to != screenNewflow || msg.from != screenMain {
		t.Fatalf(":new navigation = %#v", msg)
	}
	if msg.startDir != root.main.cwd || msg.seedModel != root.main.model {
		t.Fatalf(":new seed = dir %q model %q, want dir %q model %q",
			msg.startDir, msg.seedModel, root.main.cwd, root.main.model)
	}
	root.applyNav(msg)
	if root.newf.fb.current != filepath.Clean(root.main.cwd) {
		t.Fatalf("newflow folder = %q, want session cwd %q", root.newf.fb.current, root.main.cwd)
	}
	if root.newf.modelPicker.preselect != root.main.model {
		t.Fatalf("newflow model preselect = %q, want %q", root.newf.modelPicker.preselect, root.main.model)
	}
}
