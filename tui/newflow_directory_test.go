package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func testFolderBrowser(home, current string, folders []string) folderBrowser {
	return folderBrowser{home: home, current: current, folders: folders, filter: newFolderFilter()}
}

func typeIntoFolder(n newflow, text string) newflow {
	for _, r := range text {
		var cmd tea.Cmd
		n, cmd = n.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		_ = cmd
	}
	return n
}

func TestDirectoryLegendFollowsSelection(t *testing.T) {
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work", []string{"child"})}

	here := stripANSI(n.renderFolder())
	if strings.Contains(here, "↕") {
		t.Fatal("inactive marker appears on the current-folder row")
	}
	if !strings.Contains(here, "enter use this folder") {
		t.Fatalf("current-folder legend is missing:\n%s", here)
	}

	n.fb.cursor = 1
	child := stripANSI(n.renderFolder())
	if !strings.Contains(child, "enter open folder") {
		t.Fatalf("child-folder legend is missing:\n%s", child)
	}
	if strings.Contains(child, "enter use this folder") {
		t.Fatalf("current-folder action remained visible for a child:\n%s", child)
	}
}

func TestDirectoryPickerWindowsLongList(t *testing.T) {
	var folders []string
	for i := 0; i < 30; i++ {
		folders = append(folders, fmt.Sprintf("dir%02d", i))
	}
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work", folders)}

	for _, cursor := range []int{0, 15, len(folders)} {
		n.fb.cursor = cursor
		got := stripANSI(n.renderFolder())
		lines := strings.Split(strings.TrimSpace(got), "\n")
		// header (2) + filter (2) + window (<=10) + indicators (<=2) + status (1) + blanks
		if len(lines) > 4+folderRowLimit+2+3 {
			t.Fatalf("cursor %d rendered %d lines, want a bounded window:\n%s", cursor, len(lines), got)
		}
		var want string
		if cursor == 0 {
			want = "here"
		} else {
			want = folders[cursor-1]
		}
		if !strings.Contains(got, want) {
			t.Fatalf("cursor %d selection %q scrolled out of view:\n%s", cursor, want, got)
		}
	}

	n.fb.cursor = len(folders)
	if got := stripANSI(n.renderFolder()); !strings.Contains(got, "  ↑ ") || strings.Contains(got, "  ↓ ") {
		t.Fatalf("bottom of list must show only the overflow above:\n%s", got)
	}
	n.fb.cursor = 0
	if got := stripANSI(n.renderFolder()); !strings.Contains(got, "  ↓ ") || strings.Contains(got, "  ↑ ") {
		t.Fatalf("top of list must show only the overflow below:\n%s", got)
	}
}

func TestDirectoryFilterNarrowsVisibleFolders(t *testing.T) {
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work",
		[]string{"Desktop", "Documents", "Downloads", "Music"})}

	n = typeIntoFolder(n, "doc")
	if got := n.fb.filter.Value(); got != "doc" {
		t.Fatalf("filter = %q, want doc", got)
	}
	if n.fb.cursor != 0 {
		t.Fatalf("cursor = %d, want reset to the here row", n.fb.cursor)
	}
	got := stripANSI(n.renderFolder())
	if !strings.Contains(got, "Documents") {
		t.Fatalf("match missing from filtered list:\n%s", got)
	}
	for _, unwanted := range []string{"Desktop", "Downloads", "Music"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("non-match %q survived the filter:\n%s", unwanted, got)
		}
	}
	if !strings.Contains(got, "here") {
		t.Fatalf("here row must stay selectable while filtering:\n%s", got)
	}
}

func TestDirectoryFilterEmptyStateKeepsHereSelectable(t *testing.T) {
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work", []string{"child"})}
	n = typeIntoFolder(n, "zzz")
	got := stripANSI(n.renderFolder())
	if !strings.Contains(got, "no folders match") {
		t.Fatalf("empty state missing:\n%s", got)
	}
	next, _ := n.finish(tea.KeyPressMsg{Code: tea.KeyEnter})
	if next.scr != newmodel || next.dir != "~" {
		t.Fatalf("here stopped working with no matches: screen=%v dir=%q", next.scr, next.dir)
	}
}

func TestDirectoryFilterBackspaceEditsThenEscClearsThenLeaves(t *testing.T) {
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work",
		[]string{"Documents", "Downloads"})}
	n = typeIntoFolder(n, "docu")

	backspaced, _ := n.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	n = backspaced
	if got := n.fb.filter.Value(); got != "doc" {
		t.Fatalf("filter after backspace = %q, want doc", got)
	}

	cleared, cmd := n.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	n = cleared
	if cmd != nil {
		t.Fatal("first esc with a filter must clear it, not leave the screen")
	}
	if n.fb.filter.Value() != "" {
		t.Fatalf("filter after esc = %q, want empty", n.fb.filter.Value())
	}
	if got := stripANSI(n.renderFolder()); !strings.Contains(got, "Downloads") {
		t.Fatalf("clearing the filter did not restore the list:\n%s", got)
	}

	if _, cmd := n.Update(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd == nil {
		t.Fatal("second esc with an empty filter must leave the screen")
	}
}

func TestDirectoryFilterEnterDescendsIntoMatch(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"apple", "apricot", "banana"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b := testFolderBrowser(dir, dir, nil)
	b.refresh()
	n := newflow{scr: newfold, fb: b}
	n = typeIntoFolder(n, "ap")

	moved, _ := n.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	n = moved
	stayed, cmd := n.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	n = stayed
	if cmd != nil {
		t.Fatal("enter on a match must descend, not advance the flow")
	}
	if n.fb.current != filepath.Join(dir, "apple") {
		t.Fatalf("current = %q, want apple", n.fb.current)
	}
	if n.fb.filter.Value() != "" {
		t.Fatalf("descending kept filter %q, want a fresh per-level filter", n.fb.filter.Value())
	}
}

func TestDirectoryClearFilterKeepsSelectedFolder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"alpha", "beta", "gamma"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	n := newflow{scr: newfold, fb: newFolderBrowser(dir)}
	n = typeIntoFolder(n, "gamma")
	n, _ = n.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	n, _ = n.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if selected, _ := n.fb.selectedName(); selected != "gamma" {
		t.Fatalf("clearing search silently changed selection to %q", selected)
	}
	n, _ = n.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if n.fb.current != filepath.Join(dir, "gamma") {
		t.Fatalf("Enter opened wrong folder: %q", n.fb.current)
	}
}
