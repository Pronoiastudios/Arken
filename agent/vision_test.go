package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/session"
)

const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func writeTestPNG(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "pic.png")
	raw, err := base64.StdEncoding.DecodeString(tinyPNG)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, raw, 0o644)
	return p
}

func TestChatMessageMultipartMarshal(t *testing.T) {
	m := chatMessage{
		Role:    "user",
		Content: "look at this",
		Images:  []string{"data:image/png;base64," + tinyPNG},
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL *struct {
				URL string `json:"url"`
			} `json:"image_url"`
		} `json:"content"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		t.Fatal(err)
	}
	if len(probe.Content) != 2 || probe.Content[0].Type != "text" || probe.Content[0].Text != "look at this" ||
		probe.Content[1].Type != "image_url" || !strings.HasPrefix(probe.Content[1].ImageURL.URL, "data:image/png") {
		t.Fatalf("multipart shape wrong: %s", b)
	}

	var back chatMessage
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Role != "user" || back.Content != "look at this" || len(back.Images) != 1 {
		t.Fatalf("unmarshal round-trip broken: %+v", back)
	}

	plain, _ := json.Marshal(chatMessage{Role: "user", Content: "just text"})
	var s string
	json.Unmarshal(plainContent(t, plain), &s)
	if s != "just text" {
		t.Fatalf("plain messages must stay strings: %s", plain)
	}
}

func plainContent(t *testing.T, b []byte) []byte {
	t.Helper()
	var probe struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		t.Fatal(err)
	}
	return probe.Content
}

func TestAttachValidation(t *testing.T) {
	dir := t.TempDir()
	const sessID = "attach-validation"
	srv := httptest.NewServer(nil)
	defer srv.Close()
	ag, _, _ := testAgent(t, srv)

	if err := ag.AttachImage(sessID, filepath.Join(dir, "missing.png")); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("missing file must fail: %v", err)
	}

	txt := filepath.Join(dir, "notes.txt")
	os.WriteFile(txt, []byte("plain text"), 0o644)
	if err := ag.AttachImage(sessID, txt); err == nil || !strings.Contains(err.Error(), "not a picture") {
		t.Fatalf("non-image must fail: %v", err)
	}

	fake := filepath.Join(dir, "huge.png")
	buf := append(pngMagic(), make([]byte, maxImageBytes+1)...)
	os.WriteFile(fake, buf, 0o644)
	if err := ag.AttachImage(sessID, fake); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized image must fail: %v", err)
	}

	p := writeTestPNG(t, dir)
	if err := ag.AttachImage(sessID, p); err != nil {
		t.Fatalf("valid png rejected: %v", err)
	}
	if len(ag.PendingImages(sessID)) != 1 {
		t.Fatal("pending image not stored")
	}
	ag.ClearImages(sessID)
	if len(ag.PendingImages(sessID)) != 0 {
		t.Fatal("clear failed")
	}
}

func TestAttachRelativePathUsesSessionCWD(t *testing.T) {
	dir := t.TempDir()
	writeTestPNG(t, dir)
	srv := httptest.NewServer(nil)
	defer srv.Close()
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create(dir, "relative attachment")
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.AttachImage(meta.ID, "pic.png"); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "pic.png")
	if got := ag.PendingImages(meta.ID); len(got) != 1 || got[0] != want {
		t.Fatalf("relative attachment resolved to %v, want %q", got, want)
	}
}

func pngMagic() []byte {
	raw, _ := base64.StdEncoding.DecodeString(tinyPNG[:32])
	return raw
}

func TestRunTurnSendsAndStoresAttachment(t *testing.T) {
	dir := t.TempDir()
	picPath := writeTestPNG(t, dir)

	var reqs []chatRequest
	steps := []string{textSSE("I see a tiny picture."), textSSE("No picture this time.")}
	srv := scriptedServer(t, steps, &reqs)
	ag, st, out := testAgent(t, srv)

	meta, _ := st.Create("", "vision")
	if err := ag.AttachImage(meta.ID, picPath); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "what is this?"); err != nil {
		t.Fatal(err)
	}

	if len(reqs[0].Messages) < 2 {
		t.Fatal("request too short")
	}
	userMsg := reqs[0].Messages[len(reqs[0].Messages)-1]
	if userMsg.Role != "user" || len(userMsg.Images) != 1 {
		t.Fatalf("user message lost its image: %+v", userMsg)
	}
	if userMsg.Content != "what is this?\n[attached image: pic.png]" {
		t.Fatalf("user message lost its filename caption: %q", userMsg.Content)
	}
	if !strings.HasPrefix(userMsg.Images[0], "data:image/png;base64,") {
		t.Fatalf("image must travel as data URL: %q", userMsg.Images[0][:40])
	}

	tr, _ := st.Load(meta.ID)
	if imgs := tr.Entries[0].Message.Images; len(imgs) != 1 || imgs[0] == picPath {
		t.Fatalf("session must store the snapshot path, not the original: %v", imgs)
	}

	if err := ag.RunTurn(context.Background(), meta.ID, "and now?"); err != nil {
		t.Fatal(err)
	}
	lastUser := reqs[1].Messages[len(reqs[1].Messages)-1]
	if len(lastUser.Images) != 0 {
		t.Fatalf("attachments must clear after sending: %+v", lastUser)
	}
	if lastUser.Content != "and now?" {
		t.Fatalf("plain follow-up gained a caption: %q", lastUser.Content)
	}
	// History replay must keep the original filename, not the snapshot id.
	var historyCaption bool
	for _, m := range reqs[1].Messages {
		if m.Role == "user" && strings.Contains(m.Content, "[attached image: pic.png]") {
			historyCaption = true
		}
	}
	if !historyCaption {
		t.Fatalf("replay lost the original filename: %+v", reqs[1].Messages)
	}

	if !strings.Contains(out.String(), "tiny picture") {
		t.Fatalf("reply never streamed: %s", out.String())
	}
}

func TestRunTurnFailsCleanlyOnVanishedImage(t *testing.T) {
	dir := t.TempDir()
	picPath := writeTestPNG(t, dir)

	var reqs []chatRequest
	srv := scriptedServer(t, []string{}, &reqs)
	ag, st, _ := testAgent(t, srv)

	meta, _ := st.Create("", "vanished")
	if err := ag.AttachImage(meta.ID, picPath); err != nil {
		t.Fatal(err)
	}
	os.Remove(picPath)
	err := ag.RunTurn(context.Background(), meta.ID, "look")
	if err == nil {
		t.Fatal("vanished image must fail the turn before recording")
	}
	if !strings.Contains(err.Error(), "no such file") && !strings.Contains(err.Error(), "could not read image") {
		t.Fatalf("error should mention the missing image: %v", err)
	}
	tr, _ := st.Load(meta.ID)
	if len(tr.Entries) != 0 {
		t.Fatalf("failed turn must not persist anything, got %d entries", len(tr.Entries))
	}
	if len(ag.PendingImages(meta.ID)) != 0 {
		t.Fatal("pending list should be empty after failed turn")
	}
}

func TestRenderContextUserImages(t *testing.T) {
	dir := t.TempDir()
	picPath := writeTestPNG(t, dir)
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "a", Message: &session.MessagePayload{
			Role: "user", Text: "see attached", Images: []string{picPath},
		}},
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Content != "see attached\n[attached image: pic.png]" {
		t.Fatalf("basic render broken: %+v", msgs)
	}
	if len(msgs[0].Images) != 1 || !strings.HasPrefix(msgs[0].Images[0], "data:image/png;base64,") {
		t.Fatalf("stored path must become a data URL: %+v", msgs[0])
	}
}

func TestSnapshotSurvivesOriginalDeletion(t *testing.T) {
	dir := t.TempDir()
	// A 255-byte name leaves no space for an inline snapshot ID.
	name := strings.Repeat("界", 83) + "xx.png"
	picPath := filepath.Join(dir, name)
	if err := os.Rename(writeTestPNG(t, dir), picPath); err != nil {
		t.Fatal(err)
	}

	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("I see it."), textSSE("still see it.")}, &reqs)
	ag, st, _ := testAgent(t, srv)

	meta, _ := st.Create("", "durable")
	if err := ag.AttachImage(meta.ID, picPath); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "what is this?"); err != nil {
		t.Fatal(err)
	}

	tr, _ := st.Load(meta.ID)
	var stored string
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "user" && len(e.Message.Images) == 1 {
			stored = e.Message.Images[0]
		}
	}
	if stored == "" || !strings.Contains(stored, ".attachments") {
		t.Fatalf("session must reference its own snapshot: %q", stored)
	}
	if raw, err := os.ReadFile(stored); err != nil {
		t.Fatalf("snapshot unreadable: %v", err)
	} else if len(raw) == 0 {
		t.Fatal("snapshot is empty")
	}

	os.Remove(picPath)
	if err := ag.RunTurn(context.Background(), meta.ID, "and now?"); err != nil {
		t.Fatalf("replay must survive deletion of the original file: %v", err)
	}
	if !strings.HasPrefix(reqs[1].Messages[len(reqs[1].Messages)-1].Content, "and now?") {
		t.Fatalf("second turn lost its message: %+v", reqs[1].Messages[len(reqs[1].Messages)-1])
	}
	var replayCaption bool
	for _, m := range reqs[1].Messages {
		if m.Role == "user" && strings.Contains(m.Content, "[attached image: "+name+"]") && len(m.Images) == 1 {
			replayCaption = true
		}
	}
	if !replayCaption {
		t.Fatalf("snapshot replay lost its filename caption: %+v", reqs[1].Messages)
	}
}

func TestReplayDegradesGracefullyOnMissingSnapshot(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("ok")}, &reqs)
	ag, st, _ := testAgent(t, srv)

	meta, _ := st.Create("", "gone")
	ue := session.Entry{Type: session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: "old turn", Images: []string{"/nonexistent/vanished.png"}}}
	ue.ID = session.NewID()
	if err := st.Append(meta.ID, ue); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, ue.ID); err != nil {
		t.Fatal(err)
	}

	if err := ag.RunTurn(context.Background(), meta.ID, "continue"); err != nil {
		t.Fatalf("a vanished historical image must not block new turns: %v", err)
	}
	var found bool
	for _, m := range reqs[0].Messages {
		if m.Role == "user" && strings.Contains(m.Content, "[image attachment unavailable: vanished.png]") {
			found = true
		}
	}
	if !found {
		t.Fatal("unavailable image must be named honestly in context")
	}
}

func TestFailedImageBundleRollsBackCopiesAndKeepsValidSourcesPending(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("ok")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, _ := st.Create("", "atomic images")
	valid := writeTestPNG(t, t.TempDir())
	vanished := writeTestPNG(t, t.TempDir())
	if err := ag.AttachImage(meta.ID, valid); err != nil {
		t.Fatal(err)
	}
	if err := ag.AttachImage(meta.ID, vanished); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(vanished); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "two images"); err == nil {
		t.Fatal("turn unexpectedly accepted a vanished image")
	}
	if got := ag.PendingImages(meta.ID); len(got) != 1 || got[0] != valid {
		t.Fatalf("valid source did not remain pending: %v", got)
	}
	dir := filepath.Join(st.Dir, meta.ID+".attachments")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("failed bundle left copied data behind: %v", err)
	}
	tr, _ := st.Load(meta.ID)
	if len(tr.Entries) != 0 {
		t.Fatalf("failed bundle recorded %d session entries", len(tr.Entries))
	}

	if err := ag.RunTurn(context.Background(), meta.ID, "valid image only"); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 {
		t.Fatalf("provider requests=%d, want 1", len(reqs))
	}
}

func TestImageCountReachesTurnStartedEvent(t *testing.T) {
	var reqs []chatRequest
	srv := scriptedServer(t, []string{textSSE("Picture received."), textSSE("Plain message.")}, &reqs)
	ag, st, _ := testAgent(t, srv)
	meta, err := st.Create(t.TempDir(), "visible attachment")
	if err != nil {
		t.Fatal(err)
	}
	var starts []Event
	ag.SetEventHandler(func(ev Event) {
		if ev.Kind == EventTurnStarted {
			starts = append(starts, ev)
		}
	})
	if err := ag.AttachImage(meta.ID, writeTestPNG(t, t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "Look"); err != nil {
		t.Fatal(err)
	}
	if err := ag.RunTurn(context.Background(), meta.ID, "Next"); err != nil {
		t.Fatal(err)
	}
	if len(starts) != 2 || starts[0].ImageCount != 1 || starts[1].ImageCount != 0 {
		t.Fatalf("wrong attachment metadata: %+v", starts)
	}
	if starts[0].Text != "Look" || starts[1].Text != "Next" {
		t.Fatal("indicator was added to prompt text")
	}
}

func TestOriginalImageNameStripsSnapshotPrefix(t *testing.T) {
	id := session.NewID()
	if got := originalImageName("/tmp/sess.attachments/" + id + "-pic.png"); got != "pic.png" {
		t.Fatalf("snapshot prefix not stripped: %q", got)
	}
	if got := originalImageName("/tmp/pic.png"); got != "pic.png" {
		t.Fatalf("ordinary path mangled: %q", got)
	}
	if got := originalImageName("/tmp/other/pic-with-dash.png"); got != "pic-with-dash.png" {
		t.Fatalf("dashed name mangled: %q", got)
	}
}

func TestRenderContextPreservesImageOrderWithCaptions(t *testing.T) {
	dir := t.TempDir()
	a := writeTestPNG(t, dir)
	bDir := t.TempDir()
	bSrc := writeTestPNG(t, bDir)
	// Distinct basenames in distinct dirs to check ordering.
	bRenamed := filepath.Join(bDir, "second.png")
	if err := os.Rename(bSrc, bRenamed); err != nil {
		t.Fatal(err)
	}
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "a", Message: &session.MessagePayload{
			Role: "user", Text: "compare", Images: []string{a, bRenamed},
		}},
	}
	msgs, err := renderContext(entries)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || len(msgs[0].Images) != 2 {
		t.Fatalf("multi-image render broken: %+v", msgs)
	}
	want := "compare\n[attached image: pic.png]\n[attached image: second.png]"
	if msgs[0].Content != want {
		t.Fatalf("caption order wrong: %q, want %q", msgs[0].Content, want)
	}
}

func TestStagedImageCleanupKeepsUserFiles(t *testing.T) {
	for _, action := range []string{"snapshot", "clear", "shutdown", "replacement"} {
		t.Run(action, func(t *testing.T) {
			a, st := repairAgent(t)
			meta, err := st.Create(t.TempDir(), "staged")
			if err != nil {
				t.Fatal(err)
			}
			owned := writeTestPNG(t, t.TempDir())
			paste := writeTestPNG(t, t.TempDir())
			info, err := os.Stat(paste)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.AttachImage(meta.ID, owned); err != nil {
				t.Fatal(err)
			}
			if err := a.AttachStagedImage(meta.ID, paste, info); err != nil {
				t.Fatal(err)
			}
			switch action {
			case "snapshot":
				svc := NewService(a)
				defer svc.Shutdown()
				op := svc.BeginMaintenance(meta.ID)
				if op == nil {
					t.Fatal("could not reserve maintenance lane")
				}
				defer op.Finish(nil, "")
				if err := svc.Send(meta.ID, "queued"); err != nil {
					t.Fatal(err)
				}
				if _, count, ok := svc.QueuedHeadImages(meta.ID); !ok || count != 2 {
					t.Fatalf("queued images = %d", count)
				}
				svc.ClearQueue(meta.ID)
			case "clear":
				a.ClearImages(meta.ID)
			case "shutdown":
				if err := NewService(a).Shutdown(); err != nil {
					t.Fatal(err)
				}
			case "replacement":
				if err := os.Rename(writeTestPNG(t, t.TempDir()), paste); err != nil {
					t.Fatal(err)
				}
				a.ClearImages(meta.ID)
				if err := checkImage(paste); err != nil {
					t.Fatal("deleted unrelated replacement")
				}
				return
			}
			if _, err := os.Stat(paste); !os.IsNotExist(err) {
				t.Fatal("staging file leaked")
			}
			if err := checkImage(owned); err != nil {
				t.Fatal("original file removed")
			}
		})
	}
}
