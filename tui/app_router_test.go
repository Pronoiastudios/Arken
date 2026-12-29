package tui

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/agent"
	"harness/session"
	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

func routedMain(t *testing.T) (Model, *agent.Agent, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Create(filepath.Join(dir, "project"), "Router test", "stealth/ox-alpha")
	if err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	m := New(testConfig(), store, ag)

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	updated, _ = m.Update(navMsg{to: screenMain, sess: meta.ID, model: meta.Model})
	m = updated.(Model)
	return m, ag, meta.ID
}

func keyPress(code rune, mod tea.KeyMod) tea.KeyPressMsg {
	return tea.KeyPressMsg(tea.Key{Code: code, Mod: mod})
}

func TestRootRoutesStoredWindowSizeIntoNewMainScreen(t *testing.T) {
	m, _, _ := routedMain(t)
	if m.main.width != 100 || m.main.height != 30 {
		t.Fatalf("main size = %dx%d, want 100x30", m.main.width, m.main.height)
	}
	// Width reports the editable portion; its two-cell prompt makes
	// the complete editor exactly 96 cells wide.
	if m.main.input.Width() != 94 {
		t.Fatalf("editor content width = %d, want 94", m.main.input.Width())
	}
	if m.main.vp.Width() != 96 || m.main.vp.Height() != 25 {
		t.Fatalf("viewport size = %dx%d, want 96x25", m.main.vp.Width(), m.main.vp.Height())
	}
}

func TestRootOwnsTerminalBackground(t *testing.T) {
	m, _, _ := routedMain(t)
	if got := m.View().BackgroundColor; got != canvasBackground {
		t.Fatalf("view background = %v, want %v", got, canvasBackground)
	}
}

func TestRootEmptyCtrlCIsInertAndCtrlQQuits(t *testing.T) {
	m, _, _ := routedMain(t)
	updated, cmd := m.Update(keyPress('c', tea.ModCtrl))
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("Ctrl+C returned a command; it must be inert")
	}
	if m.screen != screenMain {
		t.Fatalf("Ctrl+C changed screen to %v", m.screen)
	}

	_, cmd = m.Update(keyPress('q', tea.ModCtrl))
	if cmd == nil {
		t.Fatal("Ctrl+Q returned no quit command")
	}
	quitMsg := cmd()
	if _, ok := quitMsg.(tea.QuitMsg); !ok {
		t.Fatalf("Ctrl+Q command returned %T, want tea.QuitMsg", quitMsg)
	}
}

func TestRootRoutesCtrlCToDraftCopy(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.input.SetValue("draft\nwith café")
	previous := clipboardWrite
	defer func() { clipboardWrite = previous }()
	var copied string
	clipboardWrite = func(text string) error { copied = text; return nil }
	updated, cmd := m.Update(keyPress('c', tea.ModCtrl))
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("root swallowed draft copy")
	}
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if copied != "draft\nwith café" || m.main.input.Value() != copied || m.main.notice != "(prompt copied to clipboard)" {
		t.Fatalf("draft=%q clipboard=%q notice=%q", m.main.input.Value(), copied, m.main.notice)
	}
}

func TestMainEditorKeepsLongPasteAndRejectsLineOverflow(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.setEditorValue("Start\n")
	// Cross both former limits while leaving room below the widget's
	// hard line limit.
	paste := strings.Repeat("café 日本語\n", 4_200) + "End"
	updated, _ := m.Update(tea.PasteMsg{Content: paste})
	m = updated.(Model)
	expected := "Start\n" + paste
	if got := m.main.input.Value(); got != expected {
		t.Fatalf("editor contains %d bytes, want the full %d-byte draft", len(got), len(expected))
	}
	if got := m.main.input.Height(); got != 6 {
		t.Fatalf("visible editor has %d rows, want 6", got)
	}
	updated, _ = m.Update(tea.PasteMsg{Content: strings.Repeat("\n", 6_000)})
	m = updated.(Model)
	if m.main.input.Value() != expected || m.main.notice != promptLineLimitNotice {
		t.Fatalf("oversized paste changed draft or lacked a notice: %q", m.main.notice)
	}
}

func TestMainEditorAcceptsBracketedPasteAndMultilineKeys(t *testing.T) {
	m, _, _ := routedMain(t)
	updated, _ := m.Update(tea.PasteMsg{Content: "first\nsecond"})
	m = updated.(Model)
	if got := m.main.input.Value(); got != "first\nsecond" {
		t.Fatalf("pasted editor value = %q", got)
	}
	if m.main.input.Height() != 2 || m.main.vp.Height() != 24 {
		t.Fatalf("paste layout = editor %d, viewport %d; want 2 and 24", m.main.input.Height(), m.main.vp.Height())
	}

	updated, _ = m.Update(keyPress(tea.KeyEnter, tea.ModShift))
	m = updated.(Model)
	updated, _ = m.Update(keyPress('j', tea.ModCtrl))
	m = updated.(Model)
	if got := m.main.input.Value(); got != "first\nsecond\n\n" {
		t.Fatalf("multiline key value = %q", got)
	}
}

func TestMultilineArrowsMoveInsideEditorBeforeHistory(t *testing.T) {
	m, _, _ := routedMain(t)
	m.main.history = []string{"older prompt"}
	updated, _ := m.Update(tea.PasteMsg{Content: "first\nsecond"})
	m = updated.(Model)

	updated, _ = m.Update(keyPress(tea.KeyUp, 0))
	m = updated.(Model)
	if got := m.main.input.Value(); got != "first\nsecond" || m.main.input.offset() != len("first") {
		t.Fatalf("first Up = value %q, offset %d; want unchanged value on line 0", got, m.main.input.offset())
	}

	updated, _ = m.Update(keyPress(tea.KeyUp, 0))
	m = updated.(Model)
	if got := m.main.input.Value(); got != "older prompt" {
		t.Fatalf("Up at editor boundary = %q, want history entry", got)
	}
}

func TestIdleEscapeClearsEditorAndPendingAttachments(t *testing.T) {
	m, ag, sessID := routedMain(t)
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
	if err := ag.AttachImage(sessID, path); err != nil {
		t.Fatal(err)
	}
	m.main.pending = pendingFrom(ag, sessID, false)
	m.main.setEditorValue("draft\nmessage")

	updated, _ := m.Update(keyPress(tea.KeyEscape, 0))
	m = updated.(Model)
	if got := m.main.input.Value(); got != "" {
		t.Fatalf("editor after Escape = %q, want empty", got)
	}
	if len(m.main.pending) != 0 {
		t.Fatalf("visible pending attachments after Escape = %d", len(m.main.pending))
	}
	if got := ag.PendingImages(sessID); len(got) != 0 {
		t.Fatalf("agent pending attachments after Escape = %v", got)
	}
	if m.main.input.Height() != 1 || m.main.vp.Height() != 25 {
		t.Fatalf("cleared layout = editor %d, viewport %d; want 1 and 25", m.main.input.Height(), m.main.vp.Height())
	}
}

func TestLongPromptPopupKeepsUnicodeAndCursorAcrossResize(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	step := func(msg tea.Msg) { m, _ = m.Update(msg) }
	m.setEditorValue("ab")
	step(keyPress(tea.KeyLeft, 0))
	block := "日e\u0301\n" + strings.Repeat("中", 5000)
	step(tea.PasteMsg{Content: block})
	if m.input.Value() != "a"+block+"b" {
		t.Fatal("entering preview lost text around insertion")
	}
	step(keyPress(tea.KeyF2, 0))
	step(tea.WindowSizeMsg{Width: 55, Height: 18})
	if !strings.Contains(stripANSI(m.View()), "Edit prompt") {
		t.Fatal("missing full editor")
	}
	// Click after the double-width character, then delete a composed accent.
	step(tea.MouseClickMsg{Button: tea.MouseLeft, X: 7, Y: 4})
	step(keyPress(tea.KeyDelete, 0))
	step(tea.PasteMsg{Content: "edited\r\nline"})
	step(keyPress(tea.KeyEnter, 0))
	if m.draftPopup != nil || m.input.Value() != "a日edited\nline\n"+strings.Repeat("中", 5000)+"b" {
		t.Fatal("popup changed text outside the edit or sent the draft")
	}
	step(keyPress(tea.KeyF2, 0))
	step(keyPress(tea.KeyEnd, tea.ModCtrl))
	step(tea.PasteMsg{Content: "discard"})
	step(keyPress(tea.KeyEscape, 0))
	step(tea.PasteMsg{Content: "!"})
	if m.draftPopup != nil || m.input.Value() != "a日edited\nline!\n"+strings.Repeat("中", 5000)+"b" {
		t.Fatal("Escape changed original text or insertion position")
	}
}

func TestPromptEditingAtLineBoundaries(t *testing.T) {
	for _, prefix := range []string{"", strings.Repeat("x", promptPreviewThreshold)} {
		e := newPromptEditor(true)
		// Alt+Left used to loop forever with no preceding word.
		e.edit(keyPress(tea.KeyLeft, tea.ModAlt))
		e.SetValue(prefix + "ae\u0301\nb")
		e.edit(keyPress('a', tea.ModCtrl))
		e.edit(keyPress(tea.KeyLeft, 0))
		e.edit(keyPress(tea.KeyLeft, 0))
		e.edit(keyPress(tea.KeyDelete, 0))
		if e.Value() != prefix+"a\nb" {
			t.Fatal("Delete split the accent or removed the following newline")
		}
		e.edit(keyPress(tea.KeyRight, 0))
		e.edit(keyPress('w', tea.ModCtrl))
		if e.Value() != prefix+"ab" {
			t.Fatal("Ctrl+W at line start deleted text on the preceding line")
		}
	}
}

func TestPromptTextAndRecalledCursor(t *testing.T) {
	m, _, _ := routedMain(t)
	step := func(msg tea.Msg) {
		next, _ := m.Update(msg)
		m = next.(Model)
	}
	for _, word := range []string{"left", "ctrl+q", "enter"} {
		step(tea.KeyPressMsg{Code: tea.KeyExtended, Text: word})
	}
	step(tea.PasteMsg{Content: "\t�\r\n👩‍💻"})
	step(keyPress(tea.KeyBackspace, 0))
	if got := m.main.input.Value(); got != "leftctrl+qenter\t�\n" {
		t.Fatalf("changed composed text, paste or emoji: %q", got)
	}
	m.main.history = []string{strings.Repeat("line\n", 12) + "last"}
	step(keyPress(tea.KeyHome, tea.ModCtrl))
	step(keyPress(tea.KeyUp, 0))
	if !strings.Contains(stripANSI(m.main.input.View()), "last") {
		t.Fatal("history recall hid the insertion point")
	}
}

func TestReopenRetiresEventReader(t *testing.T) {
	app, _, id := routedMain(t)
	receive := app.main.pump()
	// Hold a completed batch across navigation, then let its old command
	// return after the reopened screen has already subscribed.
	op := app.svc.BeginMaintenance(id)
	op.Finish(nil, "")
	old := receive()
	app.applyNav(navMsg{to: screenMain, sess: id})
	wait := app.main.pump()
	current := app.main.reader
	app.main, _ = app.main.Update(old)
	if app.main.reader != current || app.main.pump() != nil {
		t.Fatal("late batch released a new subscription")
	}
	// A reader blocked with no events must also exit on replacement.
	done := make(chan tea.Msg, 1)
	go func() { done <- wait() }()
	app.applyNav(navMsg{to: screenMain, sess: id})
	select {
	case msg := <-done:
		if msg != nil {
			t.Fatal("retired reader delivered a batch")
		}
	case <-time.After(time.Second):
		t.Fatal("abandoned reader still waiting for events")
	}
}

func TestPickerRejoinsRunningJobAnimation(t *testing.T) {
	app, a, id := routedMain(t)
	jobs := a.Jobs()
	defer jobs.Close()
	if _, err := jobs.Run(tools.WithJobSession(context.Background(), id), []byte("{\"command\":\"sleep 30\",\"background\":true}")); err != nil {
		t.Fatal(err)
	}
	tick := app.main.startAnimation()
	if tick == nil {
		t.Fatal("no initial job tick")
	}
	app.applyNav(navMsg{to: screenResume, from: screenMain})
	app.updateActive(tick())
	app.applyNav(navMsg{to: screenMain})
	tick = app.main.startAnimation()
	if tick == nil {
		t.Fatal("job clock frozen after returning")
	}
	app.updateActive(tick())
	if app.main.animFrame == 0 {
		t.Fatal("job spinner did not advance")
	}
}

func TestComposedEnterNeverConfirmsDialog(t *testing.T) {
	app, _, _ := routedMain(t)
	m := app.main
	enter := tea.KeyPressMsg{Code: 'e', Text: "enter"}
	m.perm = &permDialog{tool: "write", cursor: 1, reply: make(chan bool, 1)}
	m, _ = m.Update(enter)
	if m.perm == nil || len(m.perm.reply) != 0 {
		t.Fatal("composed text answered permission")
	}
	m.perm = nil
	m.labelMode = true
	m, _ = m.Update(enter)
	if !m.labelMode || m.label != "enter" {
		t.Fatal("composed text submitted label")
	}
	m.labelMode = false
	m.at = atState{active: true, files: []string{"enter.txt"}}
	m.at.finder.apply(m.at.files)
	m, _ = m.Update(enter)
	if !m.at.active || m.at.finder.query != "enter" {
		t.Fatal("text selected file instead of filtering")
	}
}

func TestReopenDrainsWaitingEvents(t *testing.T) {
	app, _, id := routedMain(t)
	app.applyNav(navMsg{to: screenResume, from: screenMain})
	// A completion can already be waiting even though the service is idle.
	op := app.svc.BeginMaintenance(id)
	op.Finish(nil, "")
	updated, _ := app.Update(navMsg{to: screenMain, sess: id})
	app = updated.(Model)
	defer app.main.stopReader()
	if app.main.reader == nil {
		t.Fatal("reopened screen left a buffered event waiting for the next prompt")
	}
}
