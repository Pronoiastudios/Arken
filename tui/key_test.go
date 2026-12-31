package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/agent"
	"harness/config"
	"harness/session"
	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

func TestVimMovementAliasesAreInert(t *testing.T) {
	letter := func(r rune) tea.KeyPressMsg {
		return tea.KeyPressMsg{Code: r, Text: string(r)}
	}
	vim := []rune{'h', 'j', 'k', 'l'}

	// Entry: h/l must not move between options; arrows still do.
	e := newEntry()
	for _, k := range vim {
		after, _ := e.Update(letter(k))
		if after.cursor != e.cursor {
			t.Fatalf("entry cursor moved on %q", string(k))
		}
	}
	afterEntry, _ := e.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if afterEntry.cursor != 1 {
		t.Fatal("right arrow stopped choosing entry options")
	}

	// Folder browser: letters filter instead of moving; arrows still move.
	n := newflow{scr: newfold, fb: folderBrowser{
		home: "/work", current: "/work/sub", folders: []string{"a", "b", "c"}, cursor: 1,
		filter: newFolderFilter(),
	}}
	for _, k := range vim {
		after, _ := n.Update(letter(k))
		if after.fb.filter.Value() != string(k) {
			t.Fatalf("folder browser did not filter on %q", string(k))
		}
	}
	n.fb.clearFilter()
	n.fb.cursor = 1
	movedUp, _ := n.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if movedUp.fb.cursor != 0 {
		t.Fatal("up arrow stopped moving in the folder browser")
	}
	movedDown, _ := n.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if movedDown.fb.cursor != 2 {
		t.Fatal("down arrow stopped moving in the folder browser")
	}

	// Branch picker: j/k must not move; arrows still do.
	b := mainScreen{bp: &branchPicker{entries: []session.Entry{{}, {}, {}}, cursor: 1}}
	for _, k := range vim {
		after, _ := b.branchKey(letter(k))
		if after.bp.cursor != 1 {
			t.Fatalf("branch cursor moved on %q", string(k))
		}
	}
	afterBranch, _ := b.branchKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if afterBranch.bp.cursor != 2 {
		t.Fatal("down arrow stopped moving in the branch picker")
	}

	// Permission dialog: j/k must not move; arrows still do.
	p := mainScreen{perm: &permDialog{cursor: 1}}
	for _, k := range vim {
		after, _ := p.permKey(letter(k))
		if after.perm.cursor != 1 {
			t.Fatalf("permission cursor moved on %q", string(k))
		}
	}
	afterPerm, _ := p.permKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if afterPerm.perm.cursor != 2 {
		t.Fatal("down arrow stopped moving in the permission dialog")
	}

}

func TestManagedKeyNeverOpensLocalEditorOrRotatesAnotherService(t *testing.T) {
	m := contractMain(t)
	m.cfg.APIKey = ""
	m.cfg.CredentialSocket = "/another/service.sock"
	m, cmd := typeCommand(m, ":key")
	if cmd != nil || m.keyMode || m.rotatingKey || m.input.Value() != "" || !strings.Contains(m.notice, "Custom socket") {
		t.Fatal("custom service did not keep control of its own key")
	}

	m.cfg.CredentialSocket = serviceSocket
	m.streaming = true
	m, cmd = typeCommand(m, ":key")
	if cmd != nil || m.keyMode || m.rotatingKey || m.notice != busyNotice {
		t.Fatal("an active turn allowed credential rotation")
	}
}

func TestKeyHandoffDropsEarlyPaste(t *testing.T) {
	m := contractMain(t)
	m.rotatingKey = true
	m, _ = m.Update(tea.PasteMsg{Content: "early paste"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m, _ = m.Update(keyRotationDone{})
	if m.input.Value() != "" || len(m.history) != 0 {
		t.Fatal("input during terminal handoff leaked into the conversation")
	}
	m, _ = m.Update(tea.PasteMsg{Content: "ordinary message"})
	if m.input.Value() != "ordinary message" {
		t.Fatal("editor did not resume after terminal handoff")
	}
}

func TestKeyCommandMasksPersistsAndActivatesReplacement(t *testing.T) {
	const oldKey = "sk-or-v1-old-secret"
	const newKey = "sk-or-v1-new-secret"
	seenAuth := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"test/model","name":"Test","context_length":32768,"pricing":{"prompt":"0","completion":"0"}}]}`)
	}))
	defer server.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	raw := fmt.Sprintf("api_key = %q\ndefault_model = \"test/model\"\nbase_url = %q\n", oldKey, server.URL)
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := session.NewStore(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create(dir, "Key test", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tools.Default()
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.New(cfg, store, "system", reg, os.Stderr)
	m := newMainScreen(cfg, store, agent.NewService(ag), meta.ID, meta.Model)
	m.resize(80, 24)
	m.input.SetValue(":key")
	m, cmd := m.handleEnter()
	if cmd != nil || !m.keyMode || m.input.Value() != "" {
		t.Fatalf(":key did not enter isolated key mode: mode=%v input=%q", m.keyMode, m.input.Value())
	}

	m, _ = m.Update(tea.PasteMsg{Content: newKey})
	if m.keyInput.Value() != newKey {
		t.Fatal("pasted key did not reach masked key input")
	}
	if view := m.View(); strings.Contains(view, newKey) || !strings.Contains(view, "••") {
		t.Fatal("TUI did not render the API key exclusively as a mask")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.keyMode || cfg.APIKey != newKey || len(m.history) != 0 {
		t.Fatalf("key completion state wrong: mode=%v history=%d", m.keyMode, len(m.history))
	}

	reloaded, err := config.Load(cfgPath)
	if err != nil || reloaded.APIKey != newKey {
		t.Fatal("replacement key was not persisted")
	}
	if _, err := ag.ModelCatalog(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seenAuth != "Bearer "+newKey {
		t.Fatal("running OpenRouter client did not switch to the replacement key")
	}
}
