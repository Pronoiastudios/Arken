package tui

import (
	"strings"
	"testing"

	"harness/session"

	tea "charm.land/bubbletea/v2"
)

func TestResumePickerCachesAndFiltersCurrentLabel(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "")
	if err != nil {
		t.Fatal(err)
	}
	message := session.Entry{Type: session.EntryMessage, ID: "message", Message: &session.MessagePayload{Role: "user", Text: "hello"}}
	label := session.Entry{Type: session.EntryLabel, ID: "label", ParentID: message.ID, TargetID: message.ID, Label: "specific branch"}
	for _, entry := range []session.Entry{message, label} {
		if err := store.Append(meta.ID, entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetLeaf(meta.ID, label.ID); err != nil {
		t.Fatal(err)
	}

	picker := newResumePicker(store, screenEntry)
	if got := picker.labeledName(*meta); got != "specific branch" {
		t.Fatalf("resume identity = %q", got)
	}
	picker.filter.SetValue("specific")
	visible := picker.visible()
	if len(visible) != 1 || visible[0].ID != meta.ID {
		t.Fatalf("label did not participate in filtering: %+v", visible)
	}
}

func TestResumePickerUsesCommandRenameOverBranchLabel(t *testing.T) {
	for _, command := range []string{":title Updated session", ":title", "stored"} {
		t.Run(command, func(t *testing.T) {
			root, ag, id := routedMain(t)
			if err := ag.LabelCurrent(id, "Old branch label"); err != nil {
				t.Fatal(err)
			}
			if command == "stored" {
				// Same storage path used by the piped :title command and older versions.
				if err := root.store.Rename(id, "Updated session"); err != nil {
					t.Fatal(err)
				}
			} else {
				root.main, _ = typeCommand(root.main, command)
				if command == ":title" {
					root.main, _ = root.main.Update(keyPress('u', tea.ModCtrl))
					root.main, _ = root.main.Update(tea.PasteMsg{Content: "Updated sessin"})
					root.main, _ = root.main.Update(keyPress(tea.KeyLeft, 0))
					root.main, _ = root.main.Update(keyPress('o', 0))
					root.main, _ = root.main.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
				}
			}
			for range 2 {
				root.applyNav(navMsg{to: screenResume, from: screenMain})
				if got := stripANSI(root.resume.View()); !strings.Contains(got, "Updated session") || strings.Contains(got, "Old branch label") {
					t.Fatalf("renamed identity not rendered: %s", got)
				}
				root.resume, _ = root.resume.Update(tea.PasteMsg{Content: " Updated session "})
				_, cmd := root.resume.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
				if cmd == nil || cmd().(navMsg).sess != id {
					t.Fatal("renamed session cannot be found and resumed")
				}
				root.applyNav(cmd().(navMsg))
				if root.main.title != "Updated session" {
					t.Fatalf("resumed title = %q", root.main.title)
				}
			}
		})
	}
}

func TestResumePickerFallsBackToFirstPrompt(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create("/tmp", "")
	if err != nil {
		t.Fatal(err)
	}
	message := session.Entry{Type: session.EntryMessage, ID: "message", Message: &session.MessagePayload{Role: "user", Text: "recognizable first prompt"}}
	if err := store.Append(meta.ID, message); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLeaf(meta.ID, message.ID); err != nil {
		t.Fatal(err)
	}

	picker := newResumePicker(store, screenEntry)
	if got := picker.labeledName(*meta); got != "recognizable first prompt" {
		t.Fatalf("resume identity = %q, want first prompt", got)
	}
}

func TestResumeRowHidesIDWhileIDRemainsSearchable(t *testing.T) {
	meta := session.SessionMeta{
		ID:        "machine-only-id",
		Title:     "Human session",
		Timestamp: "2026-09-03T18:42:00Z",
	}
	picker := resumepicker{
		items: []session.SessionMeta{meta},
		names: map[string]string{meta.ID: meta.Title},
		width: 80,
	}
	row := stripANSI(resumeRow(picker, meta, true, resumePanelWidth(picker.width)))
	if strings.Contains(row, meta.ID) || strings.Contains(row, "\n") {
		t.Fatalf("resume row exposed machine identity or wrapped: %q", row)
	}
	if !strings.Contains(row, meta.Title) || !strings.Contains(row, resumeTime(meta.Timestamp)) {
		t.Fatalf("resume row omitted human identity or time: %q", row)
	}

	picker.filter.SetValue(meta.ID)
	if got := picker.visible(); len(got) != 1 || got[0].ID != meta.ID {
		t.Fatalf("hidden ID was not searchable: %+v", got)
	}
}
