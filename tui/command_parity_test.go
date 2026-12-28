package tui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func typeCommand(m mainScreen, command string) (mainScreen, tea.Cmd) {
	m.input.SetValue(command)
	return m.handleEnter()
}

func TestResumeCommandOpensPicker(t *testing.T) {
	root, _, id := routedMain(t)
	var cmd tea.Cmd
	root.main, cmd = typeCommand(root.main, ":resume")
	if cmd == nil {
		t.Fatal("command did not open the resume picker")
	}
	nav := cmd().(navMsg)
	if nav.to != screenResume || nav.from != screenMain {
		t.Fatalf("wrong destination: %+v", nav)
	}
	root.applyNav(nav)
	root.resume, cmd = root.resume.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || cmd().(navMsg).sess != id {
		t.Fatal("picker did not resume the selected session")
	}
	root.applyNav(cmd().(navMsg))
	if root.main.sessID != id || root.main.input.Value() != "" {
		t.Fatal("resume restored the wrong session or retained the command as a draft")
	}
}

func TestResumeCommandRefusesDuringTurn(t *testing.T) {
	root, _, _ := routedMain(t)
	root.main.streaming = true
	m, cmd := typeCommand(root.main, ":resume")
	if cmd != nil || m.notice != busyNotice {
		t.Fatal("resume navigation was not blocked during a turn")
	}
}

func TestTitleBackspaceShowsEachDeletion(t *testing.T) {
	root, _, _ := routedMain(t)
	m, _ := typeCommand(root.main, ":title Draft, x")
	m, _ = typeCommand(m, ":title")
	for _, want := range []string{"Draft, ▌", "Draft,▌", "Draft▌"} {
		m, _ = m.Update(keyPress(tea.KeyBackspace, 0))
		if got := stripANSI(m.inputLine()); !strings.HasSuffix(got, want) {
			t.Fatalf("after Backspace, got %q, want ending %q", got, want)
		}
	}
}

func TestBareAndArgumentCommands(t *testing.T) {
	root, ag, sessID := routedMain(t)
	m := root.main

	m, _ = typeCommand(m, ":title Renamed through command")
	tr, err := m.store.Load(sessID)
	if err != nil || tr.Header.Title != "Renamed through command" {
		t.Fatalf(":title <name> did not rename: title=%q err=%v", tr.Header.Title, err)
	}

	m, _ = typeCommand(m, ":title")
	if m.rename == nil {
		t.Fatal("bare :title did not open rename input")
	}
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	m, _ = typeCommand(m, ":label")
	if !m.labelMode {
		t.Fatal("bare :label did not open label input")
	}
	m.labelMode = false
	m, _ = typeCommand(m, ":open")
	if m.input.Value() != ":open " {
		t.Fatalf("bare :open did not prepare an id argument: %q", m.input.Value())
	}
	m.resetEditor()

	before := ag.ResearchMode()
	m, _ = typeCommand(m, ":discuss")
	if ag.ResearchMode() == before {
		t.Fatal(":discuss did not toggle discuss mode")
	}

	other, err := m.store.Create(m.cwd, "Other", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	m, cmd := typeCommand(m, ":open "+other.ID)
	if cmd == nil {
		t.Fatal(":open <id> returned no navigation command")
	}
	msg, ok := cmd().(navMsg)
	if !ok || msg.sess != other.ID {
		t.Fatalf(":open <id> navigation = %#v", msg)
	}
}

func TestImageCommandsAttachListAndClear(t *testing.T) {
	root, ag, sessID := routedMain(t)
	m := root.main
	path := filepath.Join(t.TempDir(), "pixel.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.White)
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	m, _ = typeCommand(m, ":img "+path)
	if got := ag.PendingImages(sessID); len(got) != 1 || got[0] != path {
		t.Fatalf(":img pending images = %v", got)
	}
	m, _ = typeCommand(m, ":imgs")
	if !strings.Contains(m.notice, "1 pending image") {
		t.Fatalf(":imgs notice = %q", m.notice)
	}
	m, _ = typeCommand(m, ":imgs clear")
	if got := ag.PendingImages(sessID); len(got) != 0 || len(m.pending) != 0 {
		t.Fatalf(":imgs clear left agent=%v visible=%v", got, m.pending)
	}
	m, _ = typeCommand(m, ":img")
	if !m.attachMode {
		t.Fatal("bare :img did not open path input")
	}
}

func TestYoloCommandTogglesOffWhenOn(t *testing.T) {
	root, ag, sessID := routedMain(t)
	m := root.main
	m, _ = typeCommand(m, ":yolo")
	if !m.yoloAsk || !ag.ResearchMode() || m.svc.Yolo(sessID) {
		t.Fatal(":yolo must open confirmation from research without changing mode")
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "Leave Discuss") || !strings.Contains(view, "esc stay in Discuss") {
		t.Fatalf("YOLO confirmation hid the mode change: %s", view)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.yoloAsk || ag.ResearchMode() || !m.yolo || !m.svc.Yolo(sessID) {
		t.Fatal("confirming :yolo did not switch directly from research to yolo")
	}
	if on, recorded := ag.RecordedResearchState(sessID); on || !recorded {
		t.Fatal("leaving research through :yolo was not recorded on the branch")
	}

	m, _ = typeCommand(m, ":yolo")
	if m.yolo {
		t.Fatal(":yolo while on did not turn yolo off")
	}
	if m.yoloAsk {
		t.Fatal(":yolo while on must turn off instantly, not ask")
	}
	if m.svc.Yolo(sessID) {
		t.Fatal(":yolo while on did not clear the service grant")
	}
	if !strings.Contains(m.notice, "yolo off") {
		t.Fatalf("toggle-off notice = %q", m.notice)
	}

	m, _ = typeCommand(m, ":yolo")
	if m.yolo {
		t.Fatal(":yolo while off must not raise instantly")
	}
	if !m.yoloAsk {
		t.Fatal(":yolo while off must open the raise confirmation")
	}
	if m.svc.Yolo(sessID) {
		t.Fatal("raise confirmation must not grant before enter")
	}
	m, _ = m.yoloConfirmKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.yolo || !m.svc.Yolo(sessID) {
		t.Fatal("confirming :yolo did not raise yolo")
	}
	if m.yoloAsk {
		t.Fatal("raise confirmation did not close")
	}
}

func TestResearchDisablesYolo(t *testing.T) {
	for _, command := range []string{":discuss", "tab"} {
		t.Run(command, func(t *testing.T) {
			root, ag, id := routedMain(t)
			m, _ := runDiscuss(root.main)
			if err := m.svc.SetYolo(id, true); err != nil {
				t.Fatal(err)
			}
			m.yolo = m.svc.Yolo(id)
			if command == "tab" {
				m, _ = m.Update(keyPress(tea.KeyTab, 0))
			} else {
				m, _ = typeCommand(m, command)
			}
			if !ag.ResearchMode() || m.yolo || m.svc.Yolo(id) {
				t.Fatal("research did not clear both visible and effective yolo")
			}
			m, _ = typeCommand(m, ":yolo")
			if !m.yoloAsk {
				t.Fatal("research blocked the yolo confirmation")
			}
			before, err := m.store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			after, err := m.store.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if m.yoloAsk || !ag.ResearchMode() || m.yolo || m.svc.Yolo(id) || before.TipID() != after.TipID() {
				t.Fatal("canceling :yolo changed research, grants, or the branch")
			}
			m, _ = runDiscuss(m)
			if ag.ResearchMode() || m.yolo || m.svc.Yolo(id) {
				t.Fatal("leaving research rearmed yolo")
			}
		})
	}
}

// Exercise real editor events: selection must never silently override arguments,
// reach the model, or quit on a keystroke without Enter.
func TestLiveCommandEntry(t *testing.T) {
	root, ag, id := routedMain(t)
	m := root.main
	typeText := func(value string) {
		for _, r := range value {
			m, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
	press := func(code rune) { m, _ = m.Update(keyPress(code, 0)) }
	typeText(":")
	if m.cp == nil || !strings.Contains(stripANSI(m.View()), "Commands") {
		t.Fatal("colon did not open suggestions beside the editor")
	}
	typeText("re")
	if got := m.cp.matches(); len(got) != 2 || got[0].verb != ":resume" || got[1].verb != ":reason" {
		t.Fatalf("ambiguous prefix matches = %v", got)
	}
	press(tea.KeyDown)
	if m.cp.matches()[m.cp.cursor].verb != ":reason" {
		t.Fatal("arrow did not select reason")
	}
	press(tea.KeyEscape)
	if m.cp != nil || m.input.Value() != ":re" {
		t.Fatal("escape did not dismiss while preserving the draft")
	}
	// Cursor movement/ticks must not reopen a dismissed popup.
	press(tea.KeyLeft)
	if m.cp != nil {
		t.Fatal("cursor movement reopened popup")
	}
	m.resetEditor()
	typeText(":q")
	if m.cp == nil || m.input.Value() != ":q" {
		t.Fatal("q closed the popup instead of filtering")
	}
	if matches := m.cp.matches(); len(matches) != 2 || matches[0].verb != ":quit" || matches[1].verb != ":queue" {
		t.Fatalf("q should offer quit before queue: %v", matches)
	}
	_, quit := m.Update(keyPress(tea.KeyEnter, 0))
	if quit == nil {
		t.Fatal("q followed by Enter did not quit")
	}
	if got := quit(); got != (tea.QuitMsg{}) {
		t.Fatalf("q followed by Enter returned %T, want tea.QuitMsg", got)
	}
	m.resetEditor()
	typeText(":q")
	press(tea.KeyEscape)
	before := ag.ResearchMode()
	m, cmd := m.handleEnter()
	if cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatal("exact :q should still quit after dismissing suggestions")
	}
	typeText(":qu")
	if matches := m.cp.matches(); len(matches) != 2 || matches[0].verb != ":queue" {
		t.Fatalf("partial commands should use menu order: %v", matches)
	}
	m.resetEditor()
	typeText(":r")
	m, _ = m.Update(keyPress(tea.KeyTab, 0))
	if ag.ResearchMode() == before || m.input.Value() != ":r" || m.cp == nil {
		t.Fatal("Tab stopped toggling discuss or changed the command")
	}
	m.resetEditor()
	typeText(":t")
	m, _ = m.Update(tea.PasteMsg{Content: "itle A title with spaces"})
	if m.cp != nil || !strings.Contains(m.commandUsage(), ":title <name>") {
		t.Fatal("arguments did not replace suggestions with usage")
	}
	press(tea.KeyEnter)
	tr, err := m.store.Load(id)
	if err != nil || tr.Header.Title != "A title with spaces" || m.input.Value() != "" || m.cp != nil {
		t.Fatal("pasted command arguments were not executed intact")
	}
	typeText(":tit")
	press(tea.KeyEnter)
	if m.rename == nil || m.cp != nil || m.input.Value() != "" {
		t.Fatal("selected command did not open its existing input")
	}
	press(tea.KeyEscape)
	typeText(":nonsense")
	press(tea.KeyEnter)
	if m.input.Value() != ":nonsense" || !strings.Contains(stripANSI(m.View()), "No matching commands") {
		t.Fatal("unmatched command was submitted or lost")
	}
	m.resetEditor()
	typeText(":")
	press(tea.KeyBackspace)
	if m.cp != nil {
		t.Fatal("deleting colon left suggestions open")
	}
	typeText("ordinary: text")
	if m.cp != nil {
		t.Fatal("ordinary colon opened commands")
	}
}

func TestCommandPopupPermissionAndPaste(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m.setEditorValue(":di")
	m.perm = &permDialog{tool: "bash", text: "echo synthetic", reply: make(chan bool, 1)}
	m, _ = m.Update(tea.PasteMsg{Content: "scuss"})
	if m.input.Value() != ":di" || m.commandPanel() != "" {
		t.Fatal("hidden command editor accepted paste or painted over permission")
	}
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	if m.perm != nil || m.cp == nil {
		t.Fatal("permission dismissal lost command popup")
	}
	m, _ = m.Update(tea.PasteMsg{Content: "scuss"})
	if m.cp == nil || m.cp.matches()[0].verb != ":discuss" {
		t.Fatal("paste did not resume filtering after permission")
	}
	m.streaming = true
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	if !m.streaming || m.input.Value() != ":discuss" || m.cp != nil {
		t.Fatal("popup dismissal canceled the turn or lost the command")
	}
}

func TestYoloUsesOpenSessionMode(t *testing.T) {
	for _, discuss := range []bool{false, true} {
		root, ag, id := routedMain(t)
		if err := ag.InitFreshResearch(id, discuss); err != nil {
			t.Fatal(err)
		}
		ag.SetSessionResearch("other", !discuss)
		m := root.main
		if strings.Contains(stripANSI(m.footer()), "[discuss]") != discuss {
			t.Fatal("other session changed footer")
		}
		m, _ = typeCommand(m, ":yolo")
		if strings.Contains(stripANSI(m.View()), "Leave Discuss") != discuss {
			t.Fatal("wrong session in confirmation")
		}
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if !m.svc.Yolo(id) || m.svc.SessionResearch(id) || m.svc.SessionResearch("other") != !discuss {
			t.Fatal("wrong session mode after confirmation")
		}
	}
}
