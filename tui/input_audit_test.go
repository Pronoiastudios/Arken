package tui

import (
	"context"
	"encoding/base64"
	"fmt"
	"harness/agent"
	"harness/config"
	"harness/session"
	"harness/tools"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestInputAuditAtCursorPasteAndLetters(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.cwd = t.TempDir()
	os.WriteFile(filepath.Join(m.cwd, "joke file.md"), []byte("x"), 0600)
	m.setEditorValue("look here later")
	m, _ = m.Update(keyPress(tea.KeyLeft, tea.ModAlt))
	m, _ = m.Update(keyPress(tea.KeyLeft, tea.ModAlt))
	m, scan := m.updateEditor(tea.KeyPressMsg{Code: '@', Text: "@"}, true)
	if !m.at.active {
		t.Fatal("@ did not open at the middle cursor")
	}
	for _, r := range "jk" {
		m, _ = m.atKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if m.at.finder.query != "jk" {
		t.Fatalf("letters swallowed: %q", m.at.finder.query)
	}
	m.at.finder.query = ""
	m, _ = m.Update(tea.PasteMsg{Content: "joke"})
	if m.at.finder.query != "joke" {
		t.Fatal("paste ignored")
	}
	m, _ = m.Update(scan())
	m, _ = m.atKey(keyPress(tea.KeyEnter, 0))
	if got := m.input.Value(); got != `look "joke file.md" here later` {
		t.Fatalf("insertion damaged draft: %q", got)
	}
	m.setEditorValue("name")
	m, _ = m.updateEditor(tea.KeyPressMsg{Code: '@', Text: "@"}, true)
	if m.at.active || m.input.Value() != "name@" {
		t.Fatalf("email incorrectly opens finder: %q", m.input.Value())
	}
}

func TestInputAuditFinderCanReachAllMatches(t *testing.T) {
	var f atFinder
	var files []string
	for i := 0; i < 30; i++ {
		files = append(files, fmt.Sprintf("%02d.md", i))
	}
	f.apply(files)
	if len(f.items) != 30 {
		t.Fatal("matching files hidden beyond first ten")
	}
}

func TestInputAuditPermissionDetails(t *testing.T) {
	for _, size := range [][2]int{{100, 30}, {80, 24}, {55, 18}} {
		m := mainScreen{width: size[0], height: size[1], perm: &permDialog{tool: "bash", text: "echo start\n" + strings.Repeat("detail café 日本語 ", 100) + "\nLAST_COMMAND\x1b[2J", reply: make(chan bool, 1)}}
		rows, page := m.permissionRows()
		plain := ansi.Strip(strings.Join(rows, "\n"))
		if !strings.Contains(plain, "LAST_COMMAND") {
			t.Fatal("command tail lost")
		}
		if strings.Contains(plain, "\x1b") {
			t.Fatal("command contains terminal control")
		}
		m.perm.offset = len(rows) - page
		view := ansi.Strip(m.renderPermDialog())
		if !strings.Contains(view, "LAST_COMMAND") || !strings.Contains(view, "Allow once") {
			t.Fatalf("details or choices inaccessible: %s", view)
		}
		if lipgloss.Width(view) > size[0] || lipgloss.Height(view) > size[1] {
			t.Fatalf("dialog exceeds %v: %dx%d", size, lipgloss.Width(view), lipgloss.Height(view))
		}
	}
}

func TestInputAuditClipboardImageUsesWayland(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("WAYLAND_DISPLAY", "synthetic-wayland")
	png := []byte("\x89PNG\r\n\x1a\nfixture")
	fixture := filepath.Join(bin, "fixture.png")
	os.WriteFile(fixture, png, 0600)
	t.Setenv("ARKEN_CLIPBOARD_FIXTURE", fixture)
	os.WriteFile(filepath.Join(bin, "wl-paste"), []byte("#!/bin/sh\ncat \"$ARKEN_CLIPBOARD_FIXTURE\"\n"), 0700)
	os.WriteFile(filepath.Join(bin, "xclip"), []byte("#!/bin/sh\nexit 1\n"), 0700)
	got, err := clipboardImageBytes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(png) {
		t.Fatal("clipboard payload changed")
	}
}

func TestImageOnlyOpenerCanQueueFollowUpWithoutBlockingUI(t *testing.T) {
	root := t.TempDir()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"synthetic","context_length":32768}]}`)
			return
		}
		io.Copy(io.Discard, r.Body)
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer provider.Close()
	defer close(release)
	cfg := &config.Config{DefaultModel: "synthetic", BaseURL: provider.URL}
	store, err := session.NewStore(filepath.Join(root, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create(root, "", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	a := agent.New(cfg, store, "synthetic instructions", tools.NewRegistry(), io.Discard)
	svc := agent.NewService(a)
	defer svc.Shutdown()
	m := newMainScreen(cfg, store, svc, sess.ID, "synthetic")
	data, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aX1sAAAAASUVORK5CYII=")
	image := filepath.Join(root, "image.png")
	if err := os.WriteFile(image, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.AttachImage(sess.ID, image); err != nil {
		t.Fatal(err)
	}
	m.pending = pendingFrom(a, sess.ID, false)
	m, _ = m.handleEnter()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not start")
	}
	done := make(chan struct{})
	m.input.SetValue("queued follow-up")
	go func() { m.handleEnter(); close(done) }()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("queued send blocked UI")
	}
	if svc.QueueDepth(sess.ID) != 1 {
		t.Fatal("follow-up was not queued")
	}
	svc.CancelActive(sess.ID)
}

func TestInstructionsPreviewBindsOriginalBytes(t *testing.T) {
	root, a, id := routedMain(t)
	m, _ := runInstructions(root.main)
	dir := t.TempDir()
	path := filepath.Join(dir, "rules")
	write := func(content string) {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first\r\n")
	m.ip.choose(path, false)
	m, _ = m.instructionKey(keyPress(tea.KeyTab, 0))
	m, _ = m.instructionKey(keyPress(tea.KeyEsc, 0))
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	m.ip.choose(other, true)
	m, _ = m.instructionKey(keyPress(tea.KeyEsc, 0))
	write("first\n")
	m, _ = m.applyInstructions()
	if m.ip == nil || !strings.Contains(m.ip.err, "preview") || m.ip.confirm != "" {
		t.Fatal("apply did not flag the stale preview")
	}
	if before, err := a.InstructionChoices(id); err != nil || len(before.Active.Paths)+len(before.Library) != 0 {
		t.Fatalf("stale apply changed stored choices: %+v, %v", before, err)
	}
	m, _ = m.instructionKey(keyPress(tea.KeyTab, 0))
	m, _ = m.instructionKey(keyPress(tea.KeyEsc, 0))
	m, _ = m.applyInstructions()
	if m.ip != nil {
		t.Fatal("fresh preview did not allow apply")
	}
}

func TestInstructionsRecoveryWithBrokenLibrary(t *testing.T) {
	root, a, id := routedMain(t)
	path := filepath.Join(t.TempDir(), "missing")
	if err := root.store.SetInstructions(id, &session.Instructions{Paths: []string{path}}); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(root.store.Dir, "instructions.json")
	if err := os.WriteFile(list, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	m, _ := runInstructions(root.main)
	if m.ip == nil {
		t.Fatal("broken shared list blocked conversation recovery")
	}
	m, _ = m.instructionKey(keyPress(tea.KeySpace, 0))
	replacement := filepath.Join(t.TempDir(), "new")
	if err := os.WriteFile(replacement, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	m.ip.choose(replacement, false)
	m, _ = m.applyInstructions()
	if tr, err := a.Load(id); err != nil || m.ip != nil || tr.Header.Instructions == nil || len(tr.Header.Instructions.Paths) != 1 || tr.Header.Instructions.Paths[0] != replacement {
		t.Fatalf("failed to replace missing instructions: %v", err)
	}
	if raw, err := os.ReadFile(list); err != nil || string(raw) != "broken" {
		t.Fatal("damaged library overwritten")
	}
}

func TestInstructionsBrowseSymlinkRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rules"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	p := instructionPicker{}
	parent := p.browse(filepath.Dir(link), "rules")().(atBatchMsg)
	p.find.receive(parent)
	if p.selected() != "" {
		t.Fatal("recursive search followed a directory link")
	}
	p.find.receive(p.filter("")().(atBatchMsg))
	if p.selected() != link {
		t.Fatal("picker did not offer the directory link")
	}
	batch := p.choose(p.selected(), false)().(atBatchMsg)
	p.find.receive(batch)
	if batch.incomplete || filepath.Base(p.selected()) != "rules" {
		t.Fatalf("cannot browse explicit directory: %+v", batch)
	}
}

func TestHomePathsInPickers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home+"/")
	p := instructionPicker{home: userHome(), files: []string{filepath.Join(home, "note")}}
	p.filter("~/note")
	if p.short(p.selected()) != "~/note" {
		t.Fatal("trailing HOME slash broke matching")
	}
	t.Setenv("HOME", "")
	p.home = userHome()
	p.filter("~/note")
	if p.err == "" || p.selected() != "" || p.directPath() != "" {
		t.Fatal("missing HOME resolved a different path")
	}
	b := folderBrowser{home: userHome(), current: "/"}
	n := newflow{dir: b.displayPath()}
	if n.resolvedPath() != "/" {
		t.Fatal("root cannot be selected without HOME")
	}
}
