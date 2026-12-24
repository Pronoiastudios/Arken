package tui

import (
	"strings"

	"github.com/atotto/clipboard"

	"harness/session"

	tea "charm.land/bubbletea/v2"
)

var clipboardWrite = clipboard.WriteAll

type transcriptCopiedMsg struct {
	session, notice string
}

// Capture the draft before starting clipboard I/O. Editing, cursor position,
// attachments and a running response are independent of copying this snapshot.
func (m mainScreen) copyDraft() (mainScreen, tea.Cmd) {
	text := m.input.Value()
	if text == "" {
		return m, nil
	}
	sessID, write := m.sessID, clipboardWrite
	return m, func() tea.Msg {
		notice := "(prompt copied to clipboard)"
		if err := write(text); err != nil {
			notice = "clipboard write failed: " + err.Error()
		}
		return transcriptCopiedMsg{session: sessID, notice: notice}
	}
}

func lastReplyText(tr *session.Transcript) (string, bool) {
	ents, err := session.ContextEntries(tr)
	if err != nil {
		return "", false
	}
	return lastReplyFromEntries(ents)
}

func lastUserIndex(ents []session.Entry) int {
	for i := len(ents) - 1; i >= 0; i-- {
		if ents[i].Message != nil && ents[i].Message.Role == "user" {
			return i
		}
	}
	return -1
}

func lastReplyFromEntries(ents []session.Entry) (string, bool) {
	for i, user := len(ents)-1, lastUserIndex(ents); i > user; i-- {
		if text := assistantReplyText(ents[i]); text != "" {
			return text, true
		}
	}
	return "", false
}

func lastTurnText(tr *session.Transcript) (string, bool) {
	ents, err := session.ContextEntries(tr)
	if err != nil {
		return "", false
	}
	return lastTurnFromEntries(ents)
}

func lastTurnFromEntries(ents []session.Entry) (string, bool) {
	// Steering is another user message in the same execution. Modern logs
	// record that identity; legacy logs fall back to the nearest user below.
	if user := lastUserIndex(ents); user >= 0 && ents[user].TurnID != "" {
		turn := ents[user].TurnID
		var text []string
		hasReply := false
		for _, e := range ents {
			if e.TurnID != turn || e.Type != session.EntryMessage || e.Message == nil {
				continue
			}
			if e.Message.Role == "user" && strings.TrimSpace(e.Message.Text) != "" {
				text = append(text, e.Message.Text)
			} else if reply := assistantReplyText(e); reply != "" {
				text = append(text, reply)
				hasReply = true
			}
		}
		return strings.Join(text, "\n\n"), hasReply
	}
	var replies []string
	prompt := ""
	foundPrompt := false
	for i := len(ents) - 1; i >= 0; i-- {
		e := ents[i]
		if text := assistantReplyText(e); text != "" {
			replies = append([]string{text}, replies...)
			continue
		}
		if e.Type == session.EntryMessage && e.Message != nil &&
			e.Message.Role == "user" {
			foundPrompt = true
			prompt = e.Message.Text
			break
		}
	}
	if !foundPrompt || len(replies) == 0 {
		return "", false
	}
	if strings.TrimSpace(prompt) == "" {
		return strings.Join(replies, "\n\n"), true
	}
	return strings.Join(append([]string{prompt}, replies...), "\n\n"), true
}

func assistantReplyText(e session.Entry) string {
	if e.Type != session.EntryMessage || e.Message == nil || e.Message.Role != "assistant" {
		return ""
	}
	return strings.TrimSpace(e.Message.Text)
}

func (m mainScreen) copyTranscript(turn bool) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	store, sessID, write := m.store, m.sessID, clipboardWrite
	m.setNotice("(copying…)")
	return m, func() tea.Msg {
		return transcriptCopiedMsg{session: sessID, notice: copyStoredTranscript(store, sessID, turn, write)}
	}
}

func copyStoredTranscript(store *session.Store, sessID string, turn bool, write func(string) error) string {
	tr, err := store.Load(sessID)
	if err != nil {
		return err.Error()
	}
	label := "last reply"
	partial := false
	ents, err := session.ContextEntries(tr)
	if err != nil {
		return err.Error()
	}
	for _, e := range ents[lastUserIndex(ents)+1:] {
		if e.Type == session.EntryCustomMessage && e.CustomType == "turn_outcome" {
			partial = true
		}
	}
	text, ok := lastReplyFromEntries(ents)
	if turn {
		label = "last turn"
		text, ok = lastTurnFromEntries(ents)
	}
	if !ok {
		return "(nothing to copy yet)"
	}
	if partial {
		label += " (partial)"
	}
	if err := write(text); err != nil {
		return "clipboard write failed: " + err.Error()
	}
	return "(" + label + " copied to clipboard)"
}
