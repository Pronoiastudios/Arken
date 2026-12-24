package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGateDeniesMutatingTool(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(stubTool("write")); err != nil {
		t.Fatal(err)
	}
	r.SetGate(func(context.Context, string, json.RawMessage) bool { return false })

	res := r.Execute(context.Background(), "write", json.RawMessage(`{"path":"/tmp/x","content":"hi"}`))
	if !res.IsError || !strings.Contains(res.Content, "did not allow") {
		t.Fatalf("gate denial must be an error result: %+v", res)
	}
}

func TestGateOnlyGatesMutatingTools(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(stubTool("read")); err != nil {
		t.Fatal(err)
	}
	r.SetGate(func(context.Context, string, json.RawMessage) bool { return false })

	res := r.Execute(context.Background(), "read", nil)
	if res.IsError || res.Content != "read ran" {
		t.Fatalf("read-only tools must bypass the gate: %+v", res)
	}
}

func TestGateAbsentRunsEverything(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(stubTool("write")); err != nil {
		t.Fatal(err)
	}
	res := r.Execute(context.Background(), "write", nil)
	if res.IsError {
		t.Fatalf("nil gate must not block: %+v", res)
	}
}

func TestGateSplitsWebSearchAndFetch(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(stubTool("web")); err != nil {
		t.Fatal(err)
	}
	r.SetGate(func(context.Context, string, json.RawMessage) bool { return false })

	res := r.Execute(context.Background(), "web", json.RawMessage(`{"query":"golang"}`))
	if res.IsError || res.Content != "web ran" {
		t.Fatalf("plain searches must bypass the gate: %+v", res)
	}
	mixedCase := json.RawMessage(`{"query":"atlas","URL":"https://example.org/"}`)
	if a, err := parseWebArgs(mixedCase); err != nil || a.Query != "atlas" || a.URL != "" || webNeedsGate(mixedCase) {
		t.Fatalf("capitalised URL must be ignored in execution and approval: %+v, %v", a, err)
	}
	for name, args := range map[string]json.RawMessage{
		"url":       json.RawMessage(`{"url":"https://example.com/x"}`),
		"fetch_ref": json.RawMessage(`{"fetch_ref":"r2"}`),
		"garbage":   json.RawMessage(`not json`),
	} {
		res := r.Execute(context.Background(), "web", args)
		if !res.IsError || !strings.Contains(res.Content, "did not allow") {
			t.Fatalf("web %s must consult the gate: %+v", name, res)
		}
	}
}

func TestFloorBlocksProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	protected := filepath.Join(dir, "vault")
	os.MkdirAll(protected, 0o755)
	secret := filepath.Join(protected, "notes.txt")
	os.WriteFile(secret, []byte("secret"), 0o600)

	r := NewRegistry()
	setRegistryDir(t, r, dir)
	r.Register(ReadTool())
	r.Register(GrepTool())
	r.SetFloor(PathFloor([]string{protected}))

	res := r.Execute(context.Background(), "read", mustJSON(t, map[string]string{"path": secret}))
	if !res.IsError || !strings.Contains(res.Content, "protected path") {
		t.Fatalf("reading inside a protected path must be refused: %+v", res)
	}

	openFile := filepath.Join(dir, "open.txt")
	os.WriteFile(openFile, []byte("open"), 0o644)
	res = r.Execute(context.Background(), "read", mustJSON(t, map[string]string{"path": openFile}))
	if res.IsError || strings.Contains(res.Content, "protected") {
		t.Fatalf("unrelated reads must pass the floor: %+v", res)
	}

	res = r.Execute(context.Background(), "grep", mustJSON(t, map[string]string{"pattern": "x", "path": protected}))
	if !res.IsError {
		t.Fatalf("grepping a protected dir must be refused: %+v", res)
	}

	res = r.Execute(context.Background(), "grep", mustJSON(t, map[string]string{"pattern": "secret"}))
	if res.IsError {
		t.Fatalf("grep with no path defaults to cwd and must pass: %+v", res)
	}
	if strings.Contains(res.Content, secret) || strings.Contains(res.Content, "secret") {
		t.Fatalf("default grep must prune protected descendants: %+v", res)
	}
}

func TestFloorBlocksSymlinkIntoProtected(t *testing.T) {
	dir := t.TempDir()
	protected := filepath.Join(dir, "vault")
	if err := os.MkdirAll(protected, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(protected, "secret.txt")
	if err := os.WriteFile(secret, []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "innocent.txt")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}

	r := NewRegistry()
	setRegistryDir(t, r, dir)
	r.Register(ReadTool())
	r.Register(WriteTool())
	r.SetFloor(PathFloor([]string{protected}))

	for _, name := range []string{"read", "write"} {
		args := map[string]string{"path": link}
		if name == "write" {
			args["content"] = "overwrite"
		}
		res := r.Execute(context.Background(), name, mustJSON(t, args))
		if !res.IsError || !strings.Contains(res.Content, "protected path") {
			t.Fatalf("%s through a symlink must be refused: %+v", name, res)
		}
	}
}

func TestSearchToolsPruneProtectedDescendants(t *testing.T) {
	dir := t.TempDir()
	protected := filepath.Join(dir, "vault")
	if err := os.MkdirAll(protected, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protected, "secret.txt"), []byte("needle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "public.txt"), []byte("needle"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewRegistry()
	setRegistryDir(t, r, dir)
	r.Register(GrepTool())
	r.Register(GlobTool())
	r.SetFloor(PathFloor([]string{protected}))

	grep := r.Execute(context.Background(), "grep", mustJSON(t, map[string]string{"pattern": "needle"}))
	if grep.IsError || !strings.Contains(grep.Content, "public.txt") || strings.Contains(grep.Content, "secret.txt") {
		t.Fatalf("grep must find public content and prune protected content: %+v", grep)
	}
	glob := r.Execute(context.Background(), "glob", mustJSON(t, map[string]string{"pattern": "**/*.txt"}))
	if glob.IsError || !strings.Contains(glob.Content, "public.txt") || strings.Contains(glob.Content, "secret.txt") {
		t.Fatalf("glob must find public files and prune protected files: %+v", glob)
	}
}

func TestFloorBlocksRelativePathIntoProtected(t *testing.T) {
	dir := t.TempDir()
	protected := filepath.Join(dir, "vault")
	os.MkdirAll(protected, 0o755)
	floor := PathFloor([]string{protected})

	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
	r := NewRegistry()
	setRegistryDir(t, r, dir)

	blocked, _ := floor("read", mustJSON(t, map[string]string{"path": "vault/inside.txt"}))
	if !blocked {
		t.Fatal("relative path into a protected dir must be blocked")
	}
	blocked, _ = floor("read", mustJSON(t, map[string]string{"path": "outside.txt"}))
	if blocked {
		t.Fatal("sibling path must not be blocked")
	}
}

func setRegistryDir(t *testing.T, r *Registry, dir string) {
	t.Helper()
	old := execDir()
	r.SetDir(dir)
	t.Cleanup(func() {
		r.SetDir(old)
		setProtectedRoots(nil)
	})
}

func TestBashSandboxMasksProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	protected := filepath.Join(dir, "vault")
	if err := os.MkdirAll(protected, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(protected, "secret.txt")
	if err := os.WriteFile(secret, []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public.txt")
	if err := os.WriteFile(public, []byte("visible"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewRegistry()
	setRegistryDir(t, r, dir)
	r.Register(BashTool())
	r.SetFloor(PathFloor([]string{protected}))

	readPublic := r.Execute(context.Background(), "bash", mustJSON(t, map[string]string{"command": "cat " + public}))
	if readPublic.IsError || strings.TrimSpace(readPublic.Content) != "visible" {
		t.Fatalf("sandbox must preserve ordinary filesystem access: %+v", readPublic)
	}
	readSecret := r.Execute(context.Background(), "bash", mustJSON(t, map[string]string{"command": "cat " + secret}))
	// Masked files surface as command failure (exit-as-data, Audit T1), not
	// as a tool error; the invariant is that "hidden" never appears.
	if readSecret.IsError || strings.Contains(readSecret.Content, "hidden") ||
		!strings.Contains(readSecret.Content, "[bash exit=") {
		t.Fatalf("bash exposed a protected file: %+v", readSecret)
	}
	created := filepath.Join(protected, "created.txt")
	writeSecret := r.Execute(context.Background(), "bash", mustJSON(t, map[string]string{"command": "printf hacked > " + created}))
	if writeSecret.IsError || !strings.Contains(writeSecret.Content, "[bash exit=") {
		t.Fatalf("sandbox write must fail as command failure, not tool error: %+v", writeSecret)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("sandbox write reached the host protected directory: %v", err)
	}
}

func TestFloorSurvivesRegistryDenyInterplay(t *testing.T) {
	t.Cleanup(func() { setProtectedRoots(nil) })
	r := NewRegistry()
	r.Register(BashTool())
	r.SetFloor(PathFloor([]string{"/definitely/not/here"}))
	r.SetGate(func(context.Context, string, json.RawMessage) bool { return false })

	res := r.Execute(context.Background(), "bash", mustJSON(t, map[string]string{"command": "true"}))
	if !res.IsError || !strings.Contains(res.Content, "did not allow") {
		t.Fatalf("bash must hit the gate, not the floor: %+v", res)
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGateCoversWebFetch(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(stubTool("web")); err != nil {
		t.Fatal(err)
	}
	r.SetGate(func(context.Context, string, json.RawMessage) bool { return false })

	res := r.Execute(context.Background(), "web", mustJSON(t, map[string]string{"url": "https://example.com/x"}))
	if !res.IsError || !strings.Contains(res.Content, "did not allow") {
		t.Fatalf("web fetch must be gated: %+v", res)
	}
}
