package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"harness/session"
	"harness/tools"
)

func enableTestVision(t *testing.T, a *Agent) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	if err := a.writeModelCatalog(path, []ModelInfo{{ID: "test/model", ContextLength: 200000, InputModalities: []string{"text", "image"}}, {ID: "test/text", ContextLength: 200000, InputModalities: []string{"text"}}}); err != nil {
		t.Fatal(err)
	}
	a.SetModelsCachePath(path)
}

func TestVisionToolAutonomousRoundTrip(t *testing.T) {
	var requests []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		requests = append(requests, req)
		w.Header().Set("Content-Type", "text/event-stream")
		if len(requests) == 1 {
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"see","type":"function","function":{"name":"vision","arguments":"{\"path\":\"pic.png\"}"}},{"index":1,"id":"read","type":"function","function":{"name":"read","arguments":"{\"path\":\"note.txt\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"))
		} else {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"seen\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		}
	}))
	defer srv.Close()
	a, st, _ := testAgent(t, srv)
	enableTestVision(t, a)
	a.SetResearch(true)
	a.reg.SetGate(func(context.Context, string, json.RawMessage) bool {
		t.Error("read/vision must not ask permission")
		return false
	})
	dir := t.TempDir()
	original := writeTestPNG(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(dir, "vision", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RunTurn(context.Background(), meta.ID, "inspect pic.png"); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	found := false
	for _, tool := range requests[0].Tools {
		if tool.Function.Name == "vision" {
			found = true
		}
	}
	if !found {
		t.Fatal("vision missing from request")
	}
	msgs := requests[1].Messages
	n := len(msgs)
	if n < 4 || msgs[n-4].Role != "assistant" || msgs[n-3].ToolCallID != "see" || msgs[n-2].ToolCallID != "read" || msgs[n-1].Role != "user" {
		t.Fatalf("tool pairing: %+v", msgs)
	}
	if len(msgs[n-1].Images) != 1 || msgs[n-1].Images[0] != "data:image/png;base64,"+tinyPNG {
		t.Fatalf("image not delivered: %+v", msgs[n-1])
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot string
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "toolResult" && e.Message.ToolCallID == "see" {
			if len(e.Message.Images) != 1 {
				t.Fatal("missing durable image")
			}
			snapshot = e.Message.Images[0]
		}
	}
	if snapshot == "" || snapshot == original {
		t.Fatalf("snapshot = %q", snapshot)
	}
	info, err := os.Stat(snapshot)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("snapshot permissions: %v %v", info, err)
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	replay, err := a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	imageCount := 0
	for _, m := range replay.Messages {
		imageCount += len(m.Images)
	}
	if imageCount != 1 {
		t.Fatal("replay lost image after original removal")
	}
	source := transcriptSource(tr.Entries)
	if len(source.Images) != 1 {
		t.Fatal("compaction lost tool image")
	}
	if err := os.Remove(snapshot); err != nil {
		t.Fatal(err)
	}
	replay, err = a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	missing := false
	for _, m := range replay.Messages {
		if strings.Contains(m.Content, "image attachment unavailable: pic.png") {
			missing = true
		}
	}
	if !missing {
		t.Fatal("missing snapshot must be explicit")
	}
}

func TestTextOnlyModelReplaysAttachmentAndToolImageAsLabels(t *testing.T) {
	a, st := repairAgent(t)
	enableTestVision(t, a)
	path := writeTestPNG(t, t.TempDir())
	meta, err := st.Create(t.TempDir(), "image replay", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "u", Message: &session.MessagePayload{Role: "user", Text: "inspect", Images: []string{path}}},
		{Type: session.EntryMessage, ID: "a", ParentID: "u", Message: &session.MessagePayload{
			Role: "assistant", ToolCalls: []session.ToolCall{{ID: "see", Name: "vision", Arguments: json.RawMessage(`{}`)}}}},
		{Type: session.EntryMessage, ID: "r", ParentID: "a", Message: &session.MessagePayload{Role: "toolResult", ToolCallID: "see", Text: "opened", Images: []string{path}}},
	}
	for _, entry := range entries {
		if err := st.AppendToBranch(meta.ID, entry); err != nil {
			t.Fatal(err)
		}
	}
	for _, model := range []string{"test/text", "test/model"} {
		if changed, err := a.SwitchModel(meta.ID, model); err != nil || !changed {
			t.Fatalf("switch to %s: changed=%v err=%v", model, changed, err)
		}
		req, err := a.buildRequest(meta.ID)
		if err != nil {
			t.Fatal(err)
		}
		msgs := req.Messages[len(req.Messages)-4:]
		if msgs[2].Role != "tool" || msgs[2].Content != "opened" || msgs[2].ToolCallID != "see" {
			t.Fatalf("tool result changed: %+v", msgs[2])
		}
		for _, msg := range []chatMessage{msgs[0], msgs[3]} {
			if model == "test/text" {
				if len(msg.Images) != 0 || !strings.Contains(msg.Content, "[image omitted for text-only model: "+filepath.Base(path)+"]") {
					t.Fatalf("missing text-only image label: %+v", msg)
				}
			} else if len(msg.Images) != 1 || msg.Images[0] != "data:image/png;base64,"+tinyPNG {
				t.Fatalf("restored model did not receive image: %+v", msg)
			}
		}
	}
}

func TestVisionCapabilityAndProtection(t *testing.T) {
	a, st, _ := testAgent(t, &httptest.Server{URL: "http://127.0.0.1:1"})
	enableTestVision(t, a)
	dir := t.TempDir()
	pic := writeTestPNG(t, dir)
	meta, err := st.Create(dir, "vision", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	a.setTurnDir(dir)
	for _, model := range []string{"test/model", "test/text", "test/unknown", "test/model"} {
		if _, err := a.SwitchModel(meta.ID, model); err != nil {
			t.Fatal(err)
		}
		req, err := a.buildRequest(meta.ID)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range req.Tools {
			if tool.Function.Name == "vision" {
				found = true
			}
		}
		want := model == "test/model"
		if found != want {
			t.Fatalf("%s advertised = %t", model, found)
		}
		res := a.executeTool(context.Background(), meta.ID, model, "vision", json.RawMessage(`{"path":"pic.png"}`))
		if res.IsError == want {
			t.Fatalf("%s: %+v", model, res)
		}
	}
	a.reg.SetFloor(tools.PathFloor([]string{dir}))
	outside := t.TempDir()
	link := filepath.Join(outside, "alias.png")
	if err := os.Symlink(pic, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pic, link} {
		raw, _ := json.Marshal(map[string]string{"path": path})
		res := a.executeTool(context.Background(), meta.ID, "test/model", "vision", raw)
		if !res.IsError || !strings.Contains(res.Content, "protected") || len(res.Images) != 0 {
			t.Fatalf("protected vision: %+v", res)
		}
	}
	tools.PathFloor(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := a.executeTool(ctx, meta.ID, "test/model", "vision", json.RawMessage(`{"path":"pic.png"}`))
	if !res.IsError || len(res.Images) != 0 {
		t.Fatalf("canceled vision: %+v", res)
	}
}

func TestWebImageApprovalSnapshotAndModelSwitch(t *testing.T) {
	a, store := repairAgent(t)
	enableTestVision(t, a)
	dir := t.TempDir()
	meta, err := store.Create(dir, "web image", "test/model")
	if err != nil {
		t.Fatal(err)
	}
	png, err := os.ReadFile(writeTestPNG(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	hits := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]string{"title": "Map", "url": srv.URL + "/collection", "img_src": "/original", "thumbnail_src": "/thumb"}}})
		case "/thumb":
			hits++
			w.Header().Set("Content-Type", "image/png")
			w.Write(png)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer srv.Close()
	cache := t.TempDir()
	tool, stop := tools.NewWebsearchToolWithLimitsAndCategories(srv.URL, "", "", true, 0, 0, 0, nil, nil, cache)
	defer stop()
	if err := a.reg.Register(tool); err != nil {
		t.Fatal(err)
	}
	approve := false
	gates := 0
	a.reg.SetGate(func(_ context.Context, name string, args json.RawMessage) bool {
		gates++
		if !strings.Contains(tools.DescribeCall(name, args), srv.URL+"/thumb") {
			t.Errorf("wrong approval %s", args)
		}
		return approve
	})
	run := func(model, arg string) tools.Result {
		return a.executeTool(context.Background(), meta.ID, model, "web", json.RawMessage(arg))
	}
	result := run("test/model", `{"query":"map","categories":"images"}`)
	ref := regexp.MustCompile(`\[(s[a-z0-9]+-r1\.preview)\]`).FindStringSubmatch(result.Content)
	if len(ref) != 2 || hits != 0 || gates != 0 {
		t.Fatal(result)
	}
	arg := `{"fetch_ref":"` + ref[1] + `"}`
	if res := run("test/model", arg); !res.IsError || hits != 0 {
		t.Fatal(res)
	}
	approve = true
	for _, model := range []string{"test/text", "test/unknown"} {
		res := run(model, arg)
		if res.IsError || len(res.Images) != 0 || !strings.Contains(res.Content, "saved only") {
			t.Fatal(res)
		}
	}
	res := run("test/model", arg)
	if res.IsError || len(res.Images) != 1 || hits != 1 || gates != 4 {
		t.Fatalf("result %+v hits=%d gates=%d", res, hits, gates)
	}
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	entries := []session.Entry{
		{Type: session.EntryMessage, ID: "a", Message: &session.MessagePayload{
			Role: "assistant", ToolCalls: []session.ToolCall{{ID: "map", Name: "web", Arguments: json.RawMessage(arg)}}}},
		{Type: session.EntryMessage, ID: "r", ParentID: "a", Message: &session.MessagePayload{
			Role: "toolResult", ToolCallID: "map", Text: res.Content, Images: res.Images}},
	}
	for _, entry := range entries {
		if err := store.AppendToBranch(meta.ID, entry); err != nil {
			t.Fatal(err)
		}
	}
	// Replay from the saved snapshot after cache eviction, including a round
	// trip through a model missing from the catalogue.
	for _, model := range []string{"test/unknown", "test/model"} {
		if _, err := a.SwitchModel(meta.ID, model); err != nil {
			t.Fatal(err)
		}
		req, err := a.buildRequest(meta.ID)
		if err != nil {
			t.Fatal(err)
		}
		msg := req.Messages[len(req.Messages)-1]
		source := transcriptSourceForModel(entries, a.imagePolicy(model))
		if model == "test/unknown" {
			for _, m := range req.Messages {
				if len(m.Images) != 0 {
					t.Fatal("sent saved web image without confirmed image support")
				}
			}
			if len(source.Images) != 0 || !strings.Contains(source.Text, "image input is unconfirmed") {
				t.Fatal("summary failed to omit the web image")
			}
			if !strings.Contains(msg.Content, "image input is unconfirmed") {
				t.Fatalf("missing omission label: %s", msg.Content)
			}
		} else if len(source.Images) != 1 || len(msg.Images) != 1 || msg.Images[0] != "data:image/png;base64,"+tinyPNG {
			t.Fatal("image missing after switching back")
		}
	}
}
