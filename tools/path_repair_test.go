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
	glob := r.Execute(context.Background(), "glob", mustJSON(t, map[string]string{"pattern": "**"}))
	if !glob.IsError || !strings.Contains(glob.Content, "protect") {
		t.Fatalf("protection failure hidden: %+v", glob)
	}
	got := r.Execute(context.Background(), "read", mustJSON(t, map[string]string{"path": filepath.Join(dir, "missing")}))
	if !got.IsError || !strings.Contains(got.Content, "protect") {
		t.Fatalf("invalid floor was not explicit: %+v", got)
	}
}

func TestBashNestedAndFutureMasks(t *testing.T) {
	dir := t.TempDir()
	setRegistryDir(t, NewRegistry(), dir)
	parent, child := filepath.Join(dir, "one"), filepath.Join(dir, "one", "two")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	futureDir := filepath.Join(dir, "future")
	if err := os.Mkdir(futureDir, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink("future/new", alias); err != nil {
		t.Fatal(err)
	}
	setProtectedRoots([]string{child, alias, parent, parent})
	if !CheckPath(filepath.Join(futureDir, "new", "file")).Blocked() {
		t.Fatal("dangling link target unprotected")
	}
	out, err := runBash(context.Background(), mustJSON(t, map[string]string{
		"command": "test ! -e one/two && ! mkdir future/new 2>/dev/null && printf ok",
	}))
	if out != "ok" || err != nil {
		t.Fatalf("sandbox masks: %q %v", out, err)
	}
	if _, err := os.Lstat(filepath.Join(futureDir, "new")); !os.IsNotExist(err) {
		t.Fatal("sandbox created a host placeholder")
	}
}

func TestGlobReportsUnreadableSubtree(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions")
	}
	dir := t.TempDir()
	setRegistryDir(t, NewRegistry(), dir)
	if err := os.WriteFile(filepath.Join(dir, "kept.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0700) })
	search := func(pattern string) (string, error) {
		return runGlob(context.Background(), mustJSON(t, map[string]string{"pattern": pattern}))
	}
	out, err := search("**/*.txt")
	if err != nil || !strings.Contains(out, "kept.txt") || !strings.Contains(out, "incomplete") {
		t.Fatalf("lost matches or warning: %q %v", out, err)
	}
	if _, err := search("locked/*.txt"); err == nil {
		t.Fatal("unreadable root reported success")
	}
}

func TestSearchDistinguishesUnresolvedAndProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	setRegistryDir(t, NewRegistry(), dir)
	for _, name := range []string{"kept.txt", "hidden.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("needle"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setProtectedRoots([]string{filepath.Join(dir, "hidden.txt")})
	defer setProtectedRoots(nil)
	for _, loop := range []bool{false, true} {
		if loop {
			if err := os.Symlink("loop.txt", filepath.Join(dir, "loop.txt")); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct {
			tool    Tool
			pattern string
		}{{GlobTool(), "*.txt"}, {GrepTool(), "needle"}} {
			out, err := tc.tool.Run(context.Background(), mustJSON(t, map[string]string{"pattern": tc.pattern}))
			if err != nil || !strings.Contains(out, "kept.txt") || strings.Contains(out, "hidden.txt") || strings.Contains(out, "incomplete") != loop {
				t.Errorf("%s loop=%t: %q, %v", tc.tool.Name, loop, out, err)
			}
		}
	}
}
