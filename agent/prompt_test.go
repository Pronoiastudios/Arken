package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemPromptSentOnceBeforeEachTurnsHistory(t *testing.T) {
	sse := textSSE("ok")
	var reqs []chatRequest
	srv := scriptedServer(t, []string{sse, sse}, &reqs)
	ag, st, _ := testAgent(t, srv)
	const extension = "Machine facts: Example Linux."
	prompt := ag.systemPrompt + "\n\n" + extension
	ag = New(ag.cfg, st, prompt, ag.reg, ag.out)

	meta, _ := st.Create("", "instructions")
	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "continue"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("captured %d requests, want two", len(reqs))
	}
	for i, req := range reqs {
		msgs := req.Messages
		if len(msgs) != 4+2*i {
			t.Fatalf("request %d: unexpected messages: %+v", i, msgs)
		}
		if msgs[0].Role != "system" || msgs[0].Content != prompt {
			t.Fatalf("first message must contain the complete system prompt: %+v", msgs[0])
		}
		if msgs[1].Role != "user" || !strings.HasPrefix(msgs[1].Content, "[Working directory: ") {
			t.Fatalf("second message must state the working directory: %+v", msgs[1])
		}
		if msgs[2].Role != "user" || msgs[2].Content != "[Arken: Full tools enabled.]" {
			t.Fatalf("initial mode missing after orientation: %+v", msgs[2])
		}
		if msgs[3].Role != "user" || msgs[3].Content != "hi" {
			t.Fatalf("mode must precede the original user message: %+v", msgs[3])
		}
		for _, m := range msgs[1:] {
			if m.Role == "system" || strings.Contains(m.Content, extension) {
				t.Fatalf("system instructions repeated after the first message: %+v", m)
			}
		}
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tr.Entries {
		if e.Message != nil && strings.Contains(e.Message.Text, extension) {
			t.Fatal("system instructions must not be written into conversation history")
		}
	}
}

func TestUnextendedSystemPromptSentAsIs(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("ok")}, &reqs)
	ag, st, _ := testAgent(t, srv)

	meta, _ := st.Create("", "built-in prompt")
	if err := ag.RunTurn(context.Background(), meta.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	sysCount := 0
	for _, m := range reqs[0].Messages {
		if m.Role == "system" {
			sysCount++
		}
	}
	if sysCount != 1 {
		t.Fatalf("expected one system message, got %d", sysCount)
	}
	if first := reqs[0].Messages[0]; first.Role != "system" || first.Content != ag.systemPrompt {
		t.Fatalf("unexpected first message: %+v", first)
	}
}

// A file edited between turns must never silently change the system message,
// including after a restart or during the cache warning.
func TestInstructionSelectionRequiresApprovalForChangedText(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("ok"), textSSE("ok")}, &reqs)
	a, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "instructions")
	if err != nil {
		t.Fatal(err)
	}
	id := meta.ID
	path := filepath.Join(t.TempDir(), "instructions with spaces")
	write := func(content string) {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(" first\r\n")
	paths := []string{path}
	before, err := a.InstructionChoices(id)
	if err != nil {
		t.Fatal(err)
	}
	if warning, err := a.ApplyInstructions(id, before, paths, paths, ""); err != nil || warning != "" {
		t.Fatalf("fresh apply: %q, %v", warning, err)
	}
	write("second")
	if err := a.RunTurn(t.Context(), id, "hello"); err != nil {
		t.Fatal(err)
	}
	if got := reqs[0].Messages[0].Content; got != a.systemPrompt+"\n\n first\r\n" {
		t.Fatalf("applied text changed: %q", got)
	}
	a = New(a.cfg, st, a.systemPrompt, a.reg, a.out)
	if err := a.RunTurn(t.Context(), id, "must be held"); err == nil || !strings.Contains(err.Error(), ":instructions") {
		t.Fatalf("changed file accepted on resume: %v", err)
	}
	before, err = a.InstructionChoices(id)
	if err != nil {
		t.Fatal(err)
	}
	warning, err := a.ApplyInstructions(id, before, paths, paths, "")
	if err != nil || warning == "" {
		t.Fatalf("missing warning: %v", err)
	}
	write("third")
	next, err := a.ApplyInstructions(id, before, paths, paths, warning)
	if err != nil || next == "" || next == warning {
		t.Fatalf("stale confirmation accepted: %v", err)
	}
	if warning, err := a.ApplyInstructions(id, before, paths, paths, next); err != nil || warning != "" {
		t.Fatalf("confirmed apply: %q, %v", warning, err)
	}
	if err := a.RunTurn(t.Context(), id, "continue"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 || reqs[1].Messages[0].Content != a.systemPrompt+"\n\nthird" {
		t.Fatal("wrong resumed system message")
	}
	for _, msg := range reqs[1].Messages[1:] {
		if strings.Contains(msg.Content, "must be held") {
			t.Fatal("failed submission leaked into history")
		}
	}
}
