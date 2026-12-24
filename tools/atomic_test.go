package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteEnsuresFinalNewlineOnlyWhenRequested(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipt.txt")
	for _, tc := range []struct {
		name, content, want string
		ensure              bool
	}{
		{"plain", "APPROVED_RECEIPT", "APPROVED_RECEIPT", false},
		{"add", "APPROVED_RECEIPT", "APPROVED_RECEIPT\n", true},
		{"already terminated", "text\r\n\r\n", "text\r\n\r\n", true},
		{"empty", "", "", false},
		{"one blank line", "", "\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"path": path, "content": tc.content}
			if tc.ensure {
				args["ensureFinalNewline"] = true
			}
			out, err := runWrite(context.Background(), mustJSON(t, args))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != tc.want {
				t.Fatalf("wrote %q, want %q (%v)", got, tc.want, err)
			}
			ending := strings.HasSuffix(tc.want, "\n")
			if !strings.Contains(out, fmt.Sprintf("wrote %d bytes", len(tc.want))) ||
				!strings.Contains(out, fmt.Sprintf("final_newline=%t", ending)) {
				t.Fatalf("write receipt disagrees with disk: %q", out)
			}
		})
	}
}

func TestAuditAtomicWriteCannotFollowProtectedTempSymlink(t *testing.T) {
	dir := t.TempDir()
	vault := filepath.Join(dir, "synthetic-protected.txt")
	target := filepath.Join(dir, "ordinary.txt")
	if err := os.WriteFile(vault, []byte("original synthetic content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(vault, target+".harness-tmp"); err != nil {
		t.Fatal(err)
	}
	r := NewRegistry()
	setRegistryDir(t, r, dir)
	if err := r.Register(WriteTool()); err != nil {
		t.Fatal(err)
	}
	r.SetFloor(PathFloor([]string{vault}))
	t.Cleanup(func() { setProtectedRoots(nil) })
	res := r.Execute(context.Background(), "write", mustJSON(t, map[string]string{"path": target, "content": "replacement"}))
	data, err := os.ReadFile(vault)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "original synthetic content" {
		t.Fatalf("protected stand-in overwritten through helper temporary symlink: result=%+v", res)
	}
}
