package tui

import (
	"fmt"
	"strings"
	"testing"

	"harness/agent"
	"harness/session"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestTUIAuditPermissionOwnsVisibleDialogAndPaste(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.at = atState{active: true, files: []string{"example.txt"}}
	m.at.finder.apply(m.at.files)
	reply := make(chan bool, 1)
	m, _ = m.Update(eventMsg{agent.Event{Kind: agent.EventPermission, Tool: "bash", Text: "echo synthetic", Reply: reply}})
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "Permission") || strings.Contains(view, "Reference") {
		t.Errorf("visible dialog does not match permission key routing:\n%s", view)
	}
	m, _ = m.Update(tea.PasteMsg{Content: "hidden edit"})
	if m.at.finder.query != "" {
		t.Error("paste modified the file picker behind a permission dialog")
	}
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	if granted := <-reply; granted {
		t.Fatal("Escape granted permission")
	}
	if !m.at.active || !strings.Contains(ansi.Strip(m.View()), "Reference") {
		t.Fatal("denying permission lost the underlying picker")
	}
}

func TestTUIAuditHistoryPreservesDraft(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.history = []string{"older", "latest"}
	m.setEditorValue("unsent draft")
	m, _ = m.Update(keyPress(tea.KeyDown, 0))
	if m.input.Value() != "unsent draft" {
		t.Fatalf("Down outside history erased the draft: %q", m.input.Value())
	}
	m, _ = m.Update(keyPress(tea.KeyUp, 0))
	m, _ = m.Update(keyPress(tea.KeyUp, 0))
	if m.input.Value() != "older" {
		t.Fatal("history navigation failed")
	}
	m, _ = m.Update(keyPress(tea.KeyDown, 0))
	m, _ = m.Update(keyPress(tea.KeyDown, 0))
	if m.input.Value() != "unsent draft" {
		t.Fatalf("returning from history lost draft: %q", m.input.Value())
	}
	// Editing a recalled message starts a new draft.
	m, _ = m.Update(keyPress(tea.KeyUp, 0))
	m, _ = m.Update(tea.PasteMsg{Content: " edited"})
	m, _ = m.Update(keyPress(tea.KeyUp, 0))
	m, _ = m.Update(keyPress(tea.KeyDown, 0))
	if m.input.Value() != "latest edited" {
		t.Fatalf("edited recall was lost: %q", m.input.Value())
	}
}

func TestTUIAuditResumePasteFiltersAndResetsCursor(t *testing.T) {
	root, _, _ := routedMain(t)
	r := newResumePicker(root.store, screenMain)
	r.items = []session.SessionMeta{{ID: "alpha"}, {ID: "beta"}, {ID: "gamma"}}
	r.cursor = 2
	r, _ = r.Update(tea.PasteMsg{Content: "beta"})
	if r.filter.Value() != "beta" || r.cursor != 0 || len(r.visible()) != 1 {
		t.Fatalf("paste left filter=%q cursor=%d matches=%d", r.filter.Value(), r.cursor, len(r.visible()))
	}
	_, cmd := r.Update(keyPress(tea.KeyEnter, 0))
	if cmd == nil || cmd().(navMsg).sess != "beta" {
		t.Fatal("pasted match cannot be resumed")
	}
}

func TestTUIAuditFolderPasteResetsCursor(t *testing.T) {
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work", []string{"alpha", "beta", "gamma"})}
	n.fb.cursor = 3
	n, _ = n.Update(tea.PasteMsg{Content: "beta"})
	if n.fb.filter.Value() != "beta" || n.fb.cursor != 0 {
		t.Fatalf("paste left filter=%q cursor=%d", n.fb.filter.Value(), n.fb.cursor)
	}
}

func TestTUIAuditClipboardNameAcceptsPaste(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.clipNameMode = true
	m.clipName = ""
	m.setEditorValue("keep draft")
	m, _ = m.Update(tea.PasteMsg{Content: "diagram.png"})
	if m.clipName != "diagram.png" || m.input.Value() != "keep draft" {
		t.Fatalf("paste name=%q draft=%q", m.clipName, m.input.Value())
	}
}

func TestTUIAuditCommandsFitAndKeepSelectionVisible(t *testing.T) {
	root, _, _ := routedMain(t)
	for _, size := range [][2]int{{100, 30}, {80, 24}, {55, 18}} {
		m, _ := root.main.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m.setEditorValue(":")
		for i, command := range cmdTable {
			m.cp.cursor = i
			m.syncGeometry()
			view := ansi.Strip(m.View())
			if lipgloss.Height(view) > size[1] || lipgloss.Width(view) > size[0] {
				t.Fatalf("command %s at %v overflows: %dx%d", command.verb, size, lipgloss.Width(view), lipgloss.Height(view))
			}
			if !strings.Contains(view, "› "+command.label()) || !strings.Contains(view, "esc close") {
				t.Fatalf("command %s at %v or controls hidden:\n%s", command.verb, size, view)
			}
		}
	}
}

func TestTUIAuditPickersFitShortTerminal(t *testing.T) {
	root, _, _ := routedMain(t)
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work", nil), modelPicker: newModelPicker(testConfig(), nil, "")}
	r := newResumePicker(root.store, screenMain)
	r.items = nil
	var models []agent.ModelInfo
	for i := 0; i < 30; i++ {
		n.fb.folders = append(n.fb.folders, fmt.Sprintf("folder%02d", i))
		r.items = append(r.items, session.SessionMeta{ID: fmt.Sprintf("session%02d", i), Title: fmt.Sprintf("Session %02d", i)})
		models = append(models, agent.ModelInfo{ID: fmt.Sprintf("test/model%02d", i)})
	}
	// An unreadable session adds a warning above the model list.
	n.applyCatalog(catalogMsg{models: models, skipped: 1})
	n.fb.cursor, n.cur, r.cursor = 15, 15, 15
	for _, width := range []int{55, 40} {
		size := tea.WindowSizeMsg{Width: width, Height: 18}
		n, _ = n.Update(size)
		r, _ = r.Update(size)
		for name, content := range map[string]string{"folder": n.View(), "resume": r.View(), "model": n.renderModel()} {
			view := ansi.Strip(placePopup(width, size.Height, content))
			if lipgloss.Height(view) > size.Height || lipgloss.Width(view) > width || !strings.Contains(view, "╭") || !strings.Contains(view, "› ") {
				t.Errorf("%s lost its frame or selection at %dx18:\n%s", name, width, view)
			}
		}
	}
}

func TestTUIAuditLongInputAndAttachmentFit(t *testing.T) {
	root, _, _ := routedMain(t)
	for _, size := range [][2]int{{100, 30}, {80, 24}, {55, 18}} {
		m, _ := root.main.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m.attachMode = true
		m.attach = strings.Repeat("long folder/", 20) + "tail.png"
		m.pending = []pendingItem{{path: strings.Repeat("image", 40) + ".png"}}
		view := ansi.Strip(m.View())
		if lipgloss.Width(view) > size[0] || lipgloss.Height(view) > size[1] {
			t.Errorf("long input/attachment overflow %v: %dx%d", size, lipgloss.Width(view), lipgloss.Height(view))
		}
		if !strings.Contains(view, "tail.png▌") {
			t.Error("editing end of long path is hidden")
		}
	}
}

func TestTUIAuditLongFolderNamesFit(t *testing.T) {
	n := newflow{scr: newfold, fb: testFolderBrowser("/work", "/work/"+strings.Repeat("directory/", 12), []string{strings.Repeat("folder", 30)})}
	n, _ = n.Update(tea.WindowSizeMsg{Width: 55, Height: 18})
	if width := lipgloss.Width(n.View()); width > 55 {
		t.Fatalf("long folder rows span %d cells at width 55", width)
	}
}

func TestTUIAuditCancelLabelClearsPrompt(t *testing.T) {
	root, _, _ := routedMain(t)
	m, _ := runLabel(root.main)
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	if m.labelMode || m.notice != "" {
		t.Fatalf("canceled label left mode=%v notice=%q", m.labelMode, m.notice)
	}
}

func TestTUIAuditWideInputTailFits(t *testing.T) {
	for _, value := range []string{"日本語のファイル名▌", "👩‍💻👩‍💻👩‍💻 image▌", "café café café▌"} {
		for width := 1; width < 20; width++ {
			got := visibleTail(value, width)
			if lipgloss.Width(got) > width || !strings.HasSuffix(got, "▌") {
				t.Fatalf("input %q at width %d rendered %q", value, width, got)
			}
		}
	}
}

func TestTUIAuditResumeIdentitySurvivesCompaction(t *testing.T) {
	root, _, _ := routedMain(t)
	for _, label := range []string{"", "Stable branch label"} {
		meta, err := root.store.Create(t.TempDir(), "", "test/model")
		if err != nil {
			t.Fatal(err)
		}
		entries := []session.Entry{
			{Type: session.EntryMessage, ID: "first", Message: &session.MessagePayload{Role: "user", Text: "Original identity"}},
			{Type: session.EntryLabel, ID: "label", ParentID: "first", TargetID: "first", Label: label},
			{Type: session.EntryMessage, ID: "kept", ParentID: "label", Message: &session.MessagePayload{Role: "user", Text: "Recent question"}},
			{Type: session.EntryCompaction, ID: "compact", ParentID: "kept", FirstKeptEntryID: "kept", Summary: "Synthetic summary"},
		}
		for _, entry := range entries {
			if err := root.store.Append(meta.ID, entry); err != nil {
				t.Fatal(err)
			}
		}
		want := label
		if want == "" {
			want = "Original identity"
		}
		if got := resumeName(root.store, *meta); got != want {
			t.Errorf("compaction changed session identity from %q to %q", want, got)
		}
	}
}
