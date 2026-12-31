package tui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakePNGClipboard installs wl-paste serving raw PNG bytes, mirroring the
// fixture pattern in input_audit_test.go.
func fakePNGClipboard(t *testing.T, raw []byte) {
	t.Helper()
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("WAYLAND_DISPLAY", "synthetic-wayland")
	fixture := filepath.Join(bin, "fixture.png")
	if err := os.WriteFile(fixture, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARKEN_CLIPBOARD_FIXTURE", fixture)
	if err := os.WriteFile(filepath.Join(bin, "wl-paste"), []byte("#!/bin/sh\ncat \"$ARKEN_CLIPBOARD_FIXTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "xclip"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestSanitizeClipName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"error-dialog", "error-dialog.png"},
		{"shot.PNG", "shot.png"},
		{"  spaced name  ", "spaced name.png"},
		{`a/b\c`, "a-b-c.png"},
		{"../etc/passwd", "-etc-passwd.png"},
		{"pic.jpg", "pic.jpg.png"},
		{".png", "png.png"},
	}
	for _, tc := range cases {
		if got := sanitizeClipName(tc.in); got != tc.want {
			t.Errorf("sanitizeClipName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := sanitizeClipName(""); !strings.HasPrefix(got, "clip-") || !strings.HasSuffix(got, ".png") {
		t.Errorf("empty name must fall back to timestamped default, got %q", got)
	}
}

func TestWriteClipFileDisambiguates(t *testing.T) {
	dir := t.TempDir()
	data := testPNGBytes(t)
	first, _, err := writeClipFile(dir, "shot", data)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(first) != "shot.png" {
		t.Fatalf("first write = %q, want shot.png", first)
	}
	second, _, err := writeClipFile(dir, "shot", data)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(second) != "shot-2.png" {
		t.Fatalf("second write = %q, want shot-2.png", second)
	}
	for _, p := range []string{first, second} {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("stored payload changed for %q: err=%v", p, err)
		}
	}
}

func completePaste(t *testing.T, root Model) mainScreen {
	t.Helper()
	updated, cmd := root.Update(keyPress('v', tea.ModCtrl|tea.ModShift))
	root = updated.(Model)
	if cmd == nil || root.main.paste == nil || root.main.clipNameMode {
		t.Fatal("clipboard read must be deferred")
	}
	updated, _ = root.Update(cmd())
	return updated.(Model).main
}

func TestLatePasteCannotAttachToClearedDraft(t *testing.T) {
	path := filepath.Join(t.TempDir(), "picture.png")
	if err := os.WriteFile(path, testPNGBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	fakePNGClipboard(t, []byte(path))
	root, ag, id := routedMain(t)
	m, cmd := root.main.pasteClipboard()
	late := cmd()
	m, _ = m.Update(keyPress(tea.KeyEscape, 0))
	m, _ = m.Update(late)
	if len(ag.PendingImages(id)) != 0 || m.clipNameMode {
		t.Fatal("canceled paste attached to the next draft")
	}
}

func TestPasteOversizedImagePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-name.png")
	if err := os.WriteFile(path, testPNGBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, tools.MaxImageBytes+1); err != nil {
		t.Fatal(err)
	}
	fakePNGClipboard(t, []byte(path))
	root, ag, sessID := routedMain(t)
	m := completePaste(t, root)
	if !strings.Contains(m.notice, "5 MiB") || strings.Contains(m.notice, filepath.Base(path)) {
		t.Fatalf("expected size limit without clipboard contents, got %q", m.notice)
	}
	if m.clipNameMode || len(ag.PendingImages(sessID)) != 0 {
		t.Fatal("oversized image accepted")
	}
}

func TestPasteClipboardBytesAskForName(t *testing.T) {
	raw := testPNGBytes(t)
	fakePNGClipboard(t, raw)
	root, ag, sessID := routedMain(t)

	m := completePaste(t, root)
	if !m.clipNameMode {
		t.Fatal("clipboard bytes must open the naming prompt, not attach silently")
	}
	if !bytes.Equal(m.clipBytes, raw) {
		t.Fatal("naming prompt did not hold the pasted bytes")
	}
	if got := ag.PendingImages(sessID); len(got) != 0 {
		t.Fatalf("nothing may attach before confirm: %v", got)
	}
	if !strings.HasSuffix(m.clipName, ".png") {
		t.Fatalf("default name = %q, want timestamped .png", m.clipName)
	}
}

func TestClipNameEnterAttachesWithChosenName(t *testing.T) {
	raw := testPNGBytes(t)
	fakePNGClipboard(t, raw)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	root, ag, sessID := routedMain(t)
	m := completePaste(t, root)
	m.clipName = "error-dialog"
	m, _ = m.clipNameKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	if m.clipNameMode || m.clipBytes != nil {
		t.Fatal("confirm must leave naming mode and release the bytes")
	}
	got := ag.PendingImages(sessID)
	if len(got) != 1 || filepath.Base(got[0]) != "error-dialog.png" {
		t.Fatalf("pending images = %v, want [error-dialog.png]", got)
	}
	if filepath.Dir(got[0]) != tmp {
		t.Fatalf("paste staged at %q, want TMPDIR %q", got[0], tmp)
	}
	if !strings.Contains(m.notice, "error-dialog.png") {
		t.Fatalf("notice = %q, want the confirmed name", m.notice)
	}
}

func TestClipNameEnterAcceptsTimestampedDefault(t *testing.T) {
	fakePNGClipboard(t, testPNGBytes(t))
	t.Setenv("TMPDIR", t.TempDir())
	root, ag, sessID := routedMain(t)
	m := completePaste(t, root)
	m, _ = m.clipNameKey(tea.KeyPressMsg{Code: tea.KeyEnter})

	got := ag.PendingImages(sessID)
	if len(got) != 1 {
		t.Fatalf("pending images = %v", got)
	}
	base := filepath.Base(got[0])
	if !strings.HasPrefix(base, "clip-") || !strings.HasSuffix(base, ".png") {
		t.Fatalf("default attach = %q, want clip-<timestamp>.png", base)
	}
}

func TestClipNameEscDiscardsPaste(t *testing.T) {
	fakePNGClipboard(t, testPNGBytes(t))
	root, ag, sessID := routedMain(t)
	m := completePaste(t, root)
	m, _ = m.clipNameKey(tea.KeyPressMsg{Code: tea.KeyEscape})

	if m.clipNameMode || m.clipBytes != nil {
		t.Fatal("esc must leave naming mode and drop the bytes")
	}
	if got := ag.PendingImages(sessID); len(got) != 0 {
		t.Fatalf("discarded paste attached: %v", got)
	}
}
