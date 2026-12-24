package tools

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDirectFileToolsEnforceProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(vault, "secret.txt")
	if err := os.WriteFile(secret, []byte("SYNTHETIC_SECRET"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(vault, alias); err != nil {
		t.Fatal(err)
	}
	setProtectedRoots([]string{vault})
	t.Cleanup(func() { setProtectedRoots(nil) })
	for _, path := range []string{secret, filepath.Join(alias, "secret.txt")} {
		for _, tool := range []Tool{ReadTool(), WriteTool(), EditTool(), GrepTool()} {
			raw := mustJSON(t, map[string]any{"path": path, "content": "changed", "oldString": "SYNTHETIC_SECRET", "newString": "changed", "pattern": "SECRET"})
			out, err := tool.Run(context.Background(), raw)
			if err == nil || !strings.Contains(err.Error(), "protected path") || strings.Contains(out, "SYNTHETIC_SECRET") {
				t.Fatalf("%s direct run: %q, %v", tool.Name, out, err)
			}
		}
		out, err := GlobTool().Run(context.Background(), mustJSON(t, map[string]string{"pattern": path}))
		if err != nil || out != "(no matches)" {
			t.Fatalf("glob must prune: %q, %v", out, err)
		}
	}
	data, err := os.ReadFile(secret)
	if err != nil || string(data) != "SYNTHETIC_SECRET" {
		t.Fatalf("protected contents changed: %q, %v", data, err)
	}
}

func TestPDFCacheProtectsIndividualFilesAndCleanup(t *testing.T) {
	r := NewRegistry()
	setRegistryDir(t, r, t.TempDir())
	u, _ := url.Parse("https://example.invalid/synthetic.pdf")
	w := &WebsearchTool{}
	dest, _, name, dir, _, msg := w.writePDFCache(u, u, []byte("ORIGINAL"))
	if msg != "" {
		t.Fatal(msg)
	}
	stale := filepath.Join(dir, ".download-protected.pdf")
	writeSizedFile(t, dir, filepath.Base(stale), 10, 2*time.Hour)
	setProtectedRoots([]string{dest, stale})
	_, _, _, _, _, msg = w.writePDFCache(u, u, []byte("REPLACEMENT"))
	if !strings.Contains(msg, "protected") {
		t.Fatalf("protected refresh accepted: %q", msg)
	}
	writeSizedFile(t, dir, "ordinary.pdf", 10, time.Hour)
	if got := sweepWebcache(dir, "", 0); got != 1 {
		t.Fatalf("cleanup should remove only ordinary PDF: %d", got)
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "ORIGINAL" {
		t.Fatalf("protected cache %s changed: %q, %v", name, data, err)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("protected stale download removed: %v", err)
	}
	setProtectedRoots([]string{dir})
	if got := sweepWebcache(dir, "", 0); got != 0 {
		t.Fatalf("protected cache traversed: %d", got)
	}
}
