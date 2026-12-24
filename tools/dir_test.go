package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirScopesTools(t *testing.T) {
	configureBashFloor(t)
	work := t.TempDir()
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "note.txt"), []byte("in the session dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "note.txt"), []byte("elsewhere"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	reg.SetDir(work)
	defer reg.SetDir("")

	// read resolves a relative path against the session dir
	res := reg.Execute(context.Background(), "read", json.RawMessage(`{"path":"note.txt"}`))
	if res.IsError || !strings.Contains(res.Content, "in the session dir") {
		t.Fatalf("read did not resolve against exec dir: %+v", res)
	}
	// absolute paths still pass through untouched
	res = reg.Execute(context.Background(), "read", json.RawMessage(`{"path":"`+filepath.Join(other, "note.txt")+`"}`))
	if res.IsError || !strings.Contains(res.Content, "elsewhere") {
		t.Fatalf("absolute path must not be re-scoped: %+v", res)
	}
	// bash runs inside the session dir
	res = reg.Execute(context.Background(), "bash", json.RawMessage(`{"command":"pwd"}`))
	if res.IsError || strings.TrimSpace(res.Content) != work {
		t.Fatalf("bash did not run in exec dir: %+v", res)
	}
	// glob on a relative pattern is rooted at the session dir and returns absolute paths
	res = reg.Execute(context.Background(), "glob", json.RawMessage(`{"pattern":"note.txt"}`))
	if res.IsError || !strings.HasPrefix(res.Content, work) {
		t.Fatalf("glob not rooted at exec dir: %+v", res)
	}
	// grep without a path searches the session dir
	res = reg.Execute(context.Background(), "grep", json.RawMessage(`{"pattern":"session dir"}`))
	if res.IsError || !strings.Contains(res.Content, "note.txt") {
		t.Fatalf("grep default target must be exec dir: %+v", res)
	}
}
