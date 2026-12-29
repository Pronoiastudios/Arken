package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"harness/agent"
	"harness/session"
)

func completeCopy(m mainScreen, cmd tea.Cmd) mainScreen {
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	return m
}

func appendChainEntry(t *testing.T, st *session.Store, sessID, parent string, e *session.Entry) string {
	t.Helper()
	e.ID = session.NewID()
	e.ParentID = parent
	if err := st.Append(sessID, *e); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(sessID, e.ID); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func appendCopyFixture(t *testing.T, st *session.Store, sessID string) {
	t.Helper()
	tip := ""
	tip = appendChainEntry(t, st, sessID, tip, &session.Entry{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: "first question"}})
	tip = appendChainEntry(t, st, sessID, tip, &session.Entry{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "assistant", Text: "first answer"}})
	tip = appendChainEntry(t, st, sessID, tip, &session.Entry{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: "second question"}})
	tip = appendChainEntry(t, st, sessID, tip, &session.Entry{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "assistant", Text: "intermediate note"}})
	tip = appendChainEntry(t, st, sessID, tip, &session.Entry{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "toolResult", Text: "tool output"}})
	appendChainEntry(t, st, sessID, tip, &session.Entry{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "assistant", Text: "final answer"}})
}

func TestLastReplyAndTurnTextWalkTheActivePath(t *testing.T) {
	dir := t.TempDir()
	st, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create("", "copy fixture")
	if err != nil {
		t.Fatal(err)
	}
	appendCopyFixture(t, st, meta.ID)
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}

	reply, ok := lastReplyText(tr)
	if !ok || reply != "final answer" {
		t.Fatalf("lastReplyText = %q ok=%v", reply, ok)
	}
	turn, ok := lastTurnText(tr)
	if !ok || turn != "second question\n\nintermediate note\n\nfinal answer" {
		t.Fatalf("lastTurnText = %q ok=%v", turn, ok)
	}
}

func TestCopyCommandCopiesReplyTurnAndRefusesJunk(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	appendCopyFixture(t, m.store, m.sessID)

	var captured string
	previous := clipboardWrite
	clipboardWrite = func(text string) error {
		captured = text
		return nil
	}
	defer func() { clipboardWrite = previous }()

	m, cmd := typeCommand(m, ":copy")
	m = completeCopy(m, cmd)
	if !strings.Contains(m.notice, "last reply copied") {
		t.Fatalf("bare copy notice = %q", m.notice)
	}
	if captured != "final answer" {
		t.Fatalf("bare copy clipboard = %q", captured)
	}

	m, cmd = typeCommand(m, ":copy turn")
	m = completeCopy(m, cmd)
	if !strings.Contains(m.notice, "last turn copied") {
		t.Fatalf("turn copy notice = %q", m.notice)
	}
	if captured != "second question\n\nintermediate note\n\nfinal answer" {
		t.Fatalf("turn copy clipboard = %q", captured)
	}

	m, _ = typeCommand(m, ":copy nonsense")
	if !strings.Contains(m.notice, "usage: :copy") {
		t.Fatalf("invalid argument notice = %q", m.notice)
	}
}

func TestCopyRefusesEmptyTurnAndFailingClipboardLoudly(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main

	m, cmd := typeCommand(m, ":copy")
	m = completeCopy(m, cmd)
	if !strings.Contains(m.notice, "nothing to copy yet") {
		t.Fatalf("empty session notice = %q", m.notice)
	}

	appendCopyFixture(t, m.store, m.sessID)
	previous := clipboardWrite
	clipboardWrite = func(string) error { return errors.New("no clipboard daemon") }
	m, cmd = typeCommand(m, ":copy")
	m = completeCopy(m, cmd)
	clipboardWrite = previous
	if !strings.Contains(m.notice, "clipboard write failed") {
		t.Fatalf("failing write notice = %q", m.notice)
	}
}

func TestCopyBlocksWhileTurnRuns(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	appendCopyFixture(t, m.store, m.sessID)
	m.streaming = true
	m, _ = typeCommand(m, ":copy")
	if !strings.Contains(m.notice, "turn running") {
		t.Fatalf("busy notice = %q", m.notice)
	}
	m.streaming = false
	writes := 0
	previous := clipboardWrite
	clipboardWrite = func(string) error { writes++; return nil }
	m, cmd := typeCommand(m, ":copy turn")
	m = completeCopy(m, cmd)
	clipboardWrite = previous
	if writes != 1 {
		t.Fatal("idle copy did not reach the clipboard")
	}
}

func TestCopyAuditTurnBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, suffix, keep, reply, turn string
		partial, broken, parked         bool
	}{
		{name: "tool only", suffix: "utr o"},
		{name: "intermediate", suffix: "un tro", reply: "note", turn: "new\n\nnote", partial: true},
		{name: "stale outcome", suffix: "ua", reply: "answer", turn: "new\n\nanswer"},
		{name: "no output", suffix: "uo"},
		{name: "kept partial", suffix: "uao", keep: "u", reply: "answer", turn: "new\n\nanswer", partial: true},
		{name: "cut old outcome", suffix: "ua", keep: "u", reply: "answer", turn: "new\n\nanswer"},
		{name: "no retained user", suffix: "oa", keep: "o", reply: "answer", partial: true},
		{name: "blank prompt", suffix: "ba", reply: "answer", turn: "answer"},
		{name: "blank tool only", suffix: "btro"},
		{name: "parked outcome", suffix: "ua", reply: "answer", turn: "new\n\nanswer", parked: true},
		{name: "broken cut", suffix: "ua", keep: "missing", broken: true},
		{name: "wrong outcome type", suffix: "uax", reply: "answer", turn: "new\n\nanswer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _, _ := routedMain(t)
			m := root.main
			entries := map[rune]session.Entry{
				'U': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "old"}},
				'A': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "old answer"}},
				'u': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "new"}},
				'b': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "user", Text: "  "}},
				'a': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "answer"}},
				'n': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", Text: "note"}},
				't': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "call", Name: "read"}}}},
				'r': {Type: session.EntryMessage, Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "call", Text: "data"}},
				'o': {Type: session.EntryCustomMessage, CustomType: "turn_outcome", Content: "no output received"},
				'x': {Type: session.EntryMessage, CustomType: "turn_outcome", Message: &session.MessagePayload{Role: "toolResult", Text: "data"}},
			}
			tip := ""
			ids := map[string]string{}
			for _, key := range "UAo" + tc.suffix {
				if key == ' ' {
					continue
				}
				e := entries[key]
				tip = appendChainEntry(t, m.store, m.sessID, tip, &e)
				ids[string(key)] = tip
			}
			if tc.keep != "" {
				keep := ids[tc.keep]
				if tc.broken {
					keep = "missing"
				}
				tip = appendChainEntry(t, m.store, m.sessID, tip, &session.Entry{Type: session.EntryCompaction, Summary: "summary", FirstKeptEntryID: keep})
			}
			if tc.parked {
				e := entries['o']
				appendChainEntry(t, m.store, m.sessID, tip, &e)
				if err := m.store.SetLeaf(m.sessID, tip); err != nil {
					t.Fatal(err)
				}
			}
			previous := clipboardWrite
			defer func() { clipboardWrite = previous }()
			for _, turn := range []bool{false, true} {
				captured, writes := "", 0
				clipboardWrite = func(text string) error { captured = text; writes++; return nil }
				command, want, label := ":copy", tc.reply, "last reply"
				if turn {
					command, want, label = ":copy turn", tc.turn, "last turn"
				}
				next, cmd := typeCommand(m, command)
				next = completeCopy(next, cmd)
				if tc.broken {
					if writes != 0 || !strings.Contains(next.notice, "kept entry") {
						t.Fatalf("broken cut: writes=%d notice=%q", writes, next.notice)
					}
					continue
				}
				notice := "(nothing to copy yet)"
				wantWrites := 0
				if want != "" {
					wantWrites = 1
					if tc.partial {
						label += " (partial)"
					}
					notice = "(" + label + " copied to clipboard)"
				}
				if captured != want || writes != wantWrites || next.notice != notice {
					t.Fatalf("%s: clipboard=%q writes=%d notice=%q; want %q / %d / %q", command, captured, writes, next.notice, want, wantWrites, notice)
				}
			}
		})
	}
}

func TestCtrlCCopiesDraftWithoutChangingInput(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	draft := "  draft café 日本語\nsecond line  "
	m.input.SetValue(draft)
	m, _ = m.Update(keyPress('a', tea.ModCtrl))
	pos := m.input.offset()
	previous := clipboardWrite
	defer func() { clipboardWrite = previous }()
	var captured string
	clipboardWrite = func(text string) error { captured = text; return nil }
	for _, streaming := range []bool{false, true} {
		if streaming {
			m, _ = m.Update(eventMsg{agent.Event{Kind: agent.EventTurnStarted, TurnID: "copy"}})
			defer m.stopReader()
		}
		next, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		if cmd == nil {
			t.Fatal("Ctrl+C did not copy draft")
		}
		// A later edit must survive completion, while the original snapshot copies.
		next.input.SetValue("later draft")
		next = completeCopy(next, cmd)
		if captured != draft || next.input.Value() != "later draft" || next.notice != "(prompt copied to clipboard)" {
			t.Fatalf("draft copy: clipboard=%q input=%q notice=%q", captured, next.input.Value(), next.notice)
		}
		if m.input.offset() != pos {
			t.Fatal("copy moved cursor")
		}
	}
	m.input.Reset()
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); cmd != nil {
		t.Fatal("empty draft should not replace clipboard")
	}
	m.input.SetValue(draft)
	m.keyMode = true
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); cmd != nil {
		t.Fatal("hidden draft copied during credential entry")
	}
	m.keyMode = false
	clipboardWrite = func(string) error { return errors.New("offline clipboard") }
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = completeCopy(m, cmd)
	if m.input.Value() != draft || !strings.Contains(m.notice, "clipboard write failed") {
		t.Fatalf("failed draft copy: input=%q notice=%q", m.input.Value(), m.notice)
	}
}

func TestCopyTurnIncludesOriginalTaskAndSteering(t *testing.T) {
	var entries []session.Entry
	for i, text := range []string{"Original task", "First part", "Steering", "Last part"} {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		entries = append(entries, session.Entry{Type: session.EntryMessage, TurnID: "execution", Message: &session.MessagePayload{Role: role, Text: text}})
	}
	got, ok := lastTurnFromEntries(entries)
	if !ok || got != "Original task\n\nFirst part\n\nSteering\n\nLast part" {
		t.Fatalf("incomplete turn: %q", got)
	}
}
