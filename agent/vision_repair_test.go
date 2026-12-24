package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/tools"
)

func TestImagesRespectProtectionAtEveryReadBoundary(t *testing.T) {
	a, st := repairAgent(t)
	meta, err := st.Create(t.TempDir(), "images")
	if err != nil {
		t.Fatal(err)
	}
	vault := t.TempDir()
	protected := writeTestPNG(t, vault)
	alias := filepath.Join(t.TempDir(), "alias.png")
	if err := os.Symlink(protected, alias); err != nil {
		t.Fatal(err)
	}
	tools.PathFloor([]string{vault})
	t.Cleanup(func() { tools.PathFloor(nil) })
	for _, path := range []string{protected, alias} {
		for name, read := range map[string]func() error{
			"attach":   func() error { return a.AttachImage(meta.ID, path) },
			"snapshot": func() error { _, err := a.snapshotImage(meta.ID, path); return err },
			"replay":   func() error { _, err := imageDataURL(path); return err },
		} {
			t.Run(name+"/"+filepath.Base(path), func(t *testing.T) {
				if err := read(); err == nil || !strings.Contains(err.Error(), "protected") {
					t.Fatalf("protected image read was not refused: %v", err)
				}
			})
		}
	}
	if len(a.PendingImages(meta.ID)) != 0 {
		t.Fatal("protected image was retained")
	}
}

func TestImageReplayRetainsSizeLimit(t *testing.T) {
	path := writeTestPNG(t, t.TempDir())
	if err := os.Truncate(path, maxImageBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := imageDataURL(path); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized replay image was not refused: %v", err)
	}
}

func TestImageAuditQuotedAndHomePaths(t *testing.T) {
	a, st := repairAgent(t)
	dir := t.TempDir()
	path := writeTestPNG(t, dir)
	renamed := filepath.Join(dir, "picture with spaces.png")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(dir, "image paths")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{`"picture with spaces.png"`, `'picture with spaces.png'`, renamed} {
		a.ClearImages(meta.ID)
		if err := a.AttachImage(meta.ID, path); err != nil {
			t.Fatal(err)
		}
		if got := a.PendingImages(meta.ID); len(got) != 1 || got[0] != renamed {
			t.Fatalf("wrong pending image: %v", got)
		}
	}
}
