package tools

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestPDFCacheUsesConfiguredStorageAndRecreatesAfterRemoval(t *testing.T) {
	setProtectedRoots(nil)
	t.Cleanup(func() { setProtectedRoots(nil) })
	work := t.TempDir()
	t.Chdir(work)
	w := newWebsearch("", "", "", true)
	w.cacheDir = filepath.Join(t.TempDir(), "cache", "web")
	u, _ := url.Parse("https://example.invalid/synthetic.pdf")
	for i := 0; i < 2; i++ {
		dest, _, _, dir, _, msg := w.writePDFCache(u, u, []byte("%PDF-synthetic"))
		if msg != "" || dir != w.cacheDir || filepath.Dir(dest) != w.cacheDir {
			t.Fatalf("wrong cache: %s %s", dest, msg)
		}
		if _, err := os.Stat(filepath.Join(work, "webcache")); !os.IsNotExist(err) {
			t.Fatal("PDF polluted project folder")
		}
		if err := os.RemoveAll(filepath.Dir(w.cacheDir)); err != nil {
			t.Fatal(err)
		}
	}
	setProtectedRoots([]string{w.cacheDir})
	if _, _, _, _, _, msg := w.writePDFCache(u, u, []byte("%PDF-synthetic")); msg == "" {
		t.Fatal("configured cache bypassed protected paths")
	}
}

func TestWebcacheSweepIgnoresFilesystemFailures(t *testing.T) {
	setProtectedRoots(nil)
	dir := t.TempDir()
	if got := sweepWebcache(filepath.Join(dir, "missing"), "", 0); got != 0 {
		t.Fatalf("unreadable directory reported %d evictions", got)
	}
	path := filepath.Join(dir, "saved.pdf")
	if err := os.WriteFile(path, []byte("synthetic saved original"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := sweepWebcache(path, "", 0); got != 0 {
		t.Fatal("non-directory reported evictions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write restrictions")
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if err := os.Remove(path); !os.IsPermission(err) {
		t.Fatalf("fixture must deny removal, got %v", err)
	}
	if got := sweepWebcache(dir, "", 0); got != 0 {
		t.Fatalf("failed removal reported %d evictions", got)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "synthetic saved original" {
		t.Fatalf("failed eviction damaged saved original: %q, %v", data, err)
	}
}
