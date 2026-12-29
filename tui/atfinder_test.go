package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"harness/tools"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func scanFolder(dir string) atState {
	m, next := (mainScreen{cwd: dir}).atOpen()
	for next != nil {
		m, next = m.atBatch(next().(atBatchMsg))
	}
	return m.at
}

func TestIndexFiles(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "src", "main.go"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "src", "utils.go"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, ".hidden"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(dir, ".config"), 0o755)
	os.WriteFile(filepath.Join(dir, ".config", "settings.json"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	os.WriteFile(filepath.Join(dir, ".git", "objects"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(dir, "node_modules", "pkg"), 0o755)
	os.WriteFile(filepath.Join(dir, "node_modules", "pkg", "index.js"), []byte("x"), 0o644)

	files := scanFolder(dir).files
	if len(files) != 5 {
		t.Fatalf("indexed %d files, want 5 (dotfiles in, .git/node_modules out): %v", len(files), files)
	}
	if files[0] != ".hidden" || files[1] != "README.md" || files[2] != ".config/settings.json" {
		t.Fatalf("want files in the session folder first, then subfolders: %v", files)
	}
}

func TestIndexFilesPrunesProtectedRootsBeforeWalking(t *testing.T) {
	dir := t.TempDir()
	open := filepath.Join(dir, "open")
	protected := filepath.Join(dir, "protected")
	if err := os.MkdirAll(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(protected, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(open, "visible.md"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protected, "nested", "secret.md"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools.PathFloor([]string{protected})
	t.Cleanup(func() { tools.PathFloor(nil) })

	files := scanFolder(dir).files
	if len(files) != 1 || files[0] != "open/visible.md" {
		t.Fatalf("protected files entered the @ index: %v", files)
	}

	b := folderBrowser{home: dir, current: dir, filter: newFolderFilter()}
	b.refresh()
	for _, name := range b.folders {
		if name == "protected" {
			t.Fatalf("protected folder appeared in the new-session browser: %v", b.folders)
		}
	}
	found := false
	for _, name := range b.folders {
		if name == ".config" {
			found = true
		}
	}
	if !found {
		t.Fatalf("dot-dir missing from the new-session browser: %v", b.folders)
	}
	b.current = protected
	b.refresh()
	n := newflow{scr: newfold, fb: b}
	n, cmd := n.finish(tea.KeyPressMsg{})
	if cmd != nil || n.scr != newfold || !strings.Contains(n.fb.err, "protected") {
		t.Fatalf("protected current folder was selectable: screen=%v err=%q", n.scr, n.fb.err)
	}
}

func TestAtFinderSearchesPastLargeSubfolder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"alpha", "later"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"target.md", "z-target.md", "later/target.md"}
	for i := 0; i < 1100; i++ {
		names = append(names, fmt.Sprintf("alpha/%04d.md", i))
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	root, _, _ := routedMain(t)
	m := root.main
	m.cwd = dir
	m, next := m.atOpen()
	m, _ = m.Update(tea.PasteMsg{Content: "TARGET"})
	m, next = m.atBatch(next().(atBatchMsg))
	m, _ = m.Update(keyPress(tea.KeyDown, 0))
	for next != nil {
		m, next = m.atBatch(next().(atBatchMsg))
	}
	if len(m.at.files) != len(names) || strings.Join(m.at.finder.items, " ") != "target.md z-target.md later/target.md" {
		t.Fatalf("got %d files, matches %v", len(m.at.files), m.at.finder.items)
	}
	m, _ = m.Update(keyPress(tea.KeyEnter, 0))
	if got := m.input.Value(); got != "z-target.md " {
		t.Fatalf("late results moved the selection: %q", got)
	}
}

func TestAtFinderDiscardsClosedSearch(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.cwd = t.TempDir()
	if err := os.WriteFile(filepath.Join(m.cwd, "old.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	m, old := m.atOpen()
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	m, _ = m.atOpen()
	m, _ = m.Update(old())
	if len(m.at.files) != 0 || m.at.scan == nil {
		t.Fatal("late result leaked into the reopened picker or ended its search")
	}
}

func TestAtFinderInsertionIsADraftEdit(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.history = []string{"read "}
	m, _ = m.Update(keyPress(tea.KeyUp, 0))
	m.at = atState{active: true, finder: atFinder{items: []string{"my file.md"}}}
	m, _ = m.Update(keyPress(tea.KeyEnter, 0))
	m, _ = m.Update(keyPress(tea.KeyUp, 0))
	m, _ = m.Update(keyPress(tea.KeyDown, 0))
	if got := m.input.Value(); got != `read "my file.md" ` {
		t.Fatalf("history lost the inserted path: %q", got)
	}
	m.input.CharLimit = m.input.Length() + 4
	before := m.input.Value()
	m.at = atState{active: true, finder: atFinder{items: []string{"my file.md"}}}
	m, _ = m.Update(keyPress(tea.KeyEnter, 0))
	if m.input.Value() != before || !strings.Contains(stripANSI(m.View()), "won't fit") {
		t.Fatalf("overlong insertion: %q, view %q", m.input.Value(), stripANSI(m.View()))
	}
}

func TestAtFinderOpenInsert(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "utils.go"), []byte("x"), 0o644)
	m := mainScreen{at: atState{}}
	m.at = scanFolder(dir)
	if len(m.at.finder.items) != 2 {
		t.Fatalf("items = %v, want both files", m.at.finder.items)
	}
	// filter narrows
	m.at.finder.query = "util"
	m.at.finder.apply(m.at.files)
	if len(m.at.finder.items) != 1 || m.at.finder.items[0] != "utils.go" {
		t.Fatalf("filtered = %v, want [utils.go]", m.at.finder.items)
	}
}

func TestAtFinderAcceptsSpacesAndComposedText(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.at = atState{active: true, files: []string{"café notes.md", "other.md"}}
	m.at.finder.apply(m.at.files)
	for _, key := range []tea.KeyPressMsg{
		{Code: 'c', Text: "café"}, // A terminal can deliver composed text together.
		{Code: ' ', Text: " "},
		{Code: 'n', Text: "notes"},
	} {
		m, _ = m.Update(key)
	}
	if m.at.finder.query != "café notes" || len(m.at.finder.items) != 1 {
		t.Fatalf("typed filename did not match: query=%q matches=%v", m.at.finder.query, m.at.finder.items)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.at.active || m.input.Value() != `"café notes.md" ` {
		t.Fatalf("incorrect insertion: %q", m.input.Value())
	}
}

func TestAtFinderUnusualPathsStayOneRowAndInsertExactly(t *testing.T) {
	for _, path := range []string{"line\nbreak.md", "tab\tname.md", `a"quote.md`, `a\slash.md`, ":quit", "x\x1by.md", "replacement\uFFFD.md"} {
		root, _, _ := routedMain(t)
		m := root.main
		m.at = atState{active: true, files: []string{path}}
		m.at.finder.apply(m.at.files)
		view := stripANSI(m.renderAt())
		if lipgloss.Height(view) != 8 {
			t.Fatalf("filename %q broke picker rows:\n%s", path, view)
		}
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		inserted, err := strconv.Unquote(strings.TrimSpace(m.input.Value()))
		if err != nil || inserted != path {
			t.Fatalf("path changed on insertion: %q, %v", m.input.Value(), err)
		}
	}
}

func TestAtFinderLongQueryFitsAndEscPreservesDraft(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setEditorValue("keep this draft")
	m.at = atState{active: true}
	query := strings.Repeat("日本語", 40) + "tail"
	m, _ = m.Update(tea.PasteMsg{Content: query})
	for _, size := range [][2]int{{100, 30}, {80, 24}, {55, 18}} {
		m, _ = m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		view := stripANSI(m.renderAt())
		if lipgloss.Width(view) > size[0] || !strings.Contains(view, "tail") || m.at.finder.query != query {
			t.Fatalf("query overflowed or changed at %v:\n%s", size, view)
		}
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.at.active || m.input.Value() != "keep this draft" {
		t.Fatal("canceling reference search damaged the draft")
	}
}

func TestFinderReportsUnavailableProtection(t *testing.T) {
	dir := t.TempDir()
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	tools.PathFloor([]string{loop})
	t.Cleanup(func() { tools.PathFloor(nil) })
	m := mainScreen{at: scanFolder(dir), width: 80, height: 30}
	if !strings.Contains(m.renderAt(), "search unavailable") || len(m.at.files) != 0 {
		t.Fatal("invalid protection appeared as an ordinary empty search")
	}
}

func TestFinderShowsPartialSearchForUnresolvedEntry(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kept"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop", filepath.Join(dir, "loop")); err != nil {
		t.Fatal(err)
	}
	m := mainScreen{at: scanFolder(dir), width: 80, height: 30}
	if len(m.at.files) != 1 || m.at.files[0] != "kept" || !strings.Contains(m.renderAt(), "incomplete") {
		t.Fatalf("unresolved entry should leave visible matches and a warning: %s", m.renderAt())
	}
}
