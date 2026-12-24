package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAbsoluteSymlinkParentUsesTheSamePathAsItsFloor(t *testing.T) {
	dir := t.TempDir()
	vault := filepath.Join(dir, "vault")
	if err := os.MkdirAll(filepath.Join(vault, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, "secret.txt"), []byte("synthetic private content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("public sibling"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vault, "sub"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	// Do not filepath.Join this string: doing so removes link/.. before the
	// tool gets it, which made the interrupted model's regression ineffective.
	path := dir + "/link/../secret.txt"
	r, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	setRegistryDir(t, r, dir)
	r.SetFloor(PathFloor([]string{vault}))
	got := r.Execute(context.Background(), "read", mustJSON(t, map[string]string{"path": path}))
	if got.IsError {
		t.Fatalf("floor and read disagree: %+v", got)
	}
	content := got.Content
	if idx := strings.LastIndex(content, "\n["); idx >= 0 {
		content = content[:idx]
	}
	if content != "public sibling" {
		t.Fatalf("floor and read disagree: %+v", got)
	}
}

func TestFileChangedToProtectedSymlinkWhilePermissionWaits(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(secret, []byte("synthetic secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "approved.txt")
	if err := os.WriteFile(link, []byte("public"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	setRegistryDir(t, r, dir)
	r.SetFloor(PathFloor([]string{secret}))
	r.SetGate(func(context.Context, string, json.RawMessage) bool {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, link); err != nil {
			t.Fatal(err)
		}
		return true
	})
	got := r.Execute(context.Background(), "edit", mustJSON(t, map[string]string{"path": link, "oldString": "synthetic", "newString": "changed"}))
	if !got.IsError || !strings.Contains(got.Content, "protect") {
		t.Fatalf("tool used the changed protected target: %+v", got)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("edit copied protected content into the allowed path")
	}
}

func TestUnresolvableProtectionDoesNotSilentlyDisableFloor(t *testing.T) {
	dir := t.TempDir()
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	r, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	setRegistryDir(t, r, dir)
	r.SetFloor(PathFloor([]string{loop}))
	if _, err := sandboxedBashCommand(context.Background(), "true"); err == nil {
		t.Fatal("unresolvable protected root silently disabled Bash protection")
	}
	got := r.Execute(context.Background(), "read", mustJSON(t, map[string]string{"path": filepath.Join(dir, "missing")}))
	if !got.IsError || !strings.Contains(got.Content, "protect") {
		t.Fatalf("invalid floor was not explicit: %+v", got)
	}
}
