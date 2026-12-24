package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func permArgs(t *testing.T, v map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPermChangeFromArgsPrefersStructure(t *testing.T) {
	// Code containing marker literals must not corrupt the diff when args
	// are present (the text fallback would split on them).
	args := permArgs(t, map[string]any{
		"path":      "src/foo.go",
		"oldString": "--- removed\nreal old",
		"newString": "+++ added\nreal new",
	})
	c, ok := permChangeForDialog("edit", args, "modify src/foo.go —2 +2\n--- removed\nstale\n+++ added\nstale")
	if !ok || c.path != "src/foo.go" {
		t.Fatalf("args-backed change lost: %+v ok=%v", c, ok)
	}
	rows := permDiffRows(c, 60)
	plain := ansi.Strip(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "real old") || !strings.Contains(plain, "real new") {
		t.Fatalf("code body lost: %q", plain)
	}
	if strings.Contains(plain, "stale") {
		t.Fatalf("stale text leaked into args-backed diff: %q", plain)
	}
}

func TestWriteApprovalShowsRequestedFinalNewline(t *testing.T) {
	args := permArgs(t, map[string]any{"path": "receipt.txt", "content": "", "ensureFinalNewline": true})
	c, ok := permChangeFromArgs("write", args)
	if !ok {
		t.Fatal("write preview missing")
	}
	if c.newTotal != 1 || len(c.newLines) != 1 || c.newLines[0] != "" {
		t.Fatalf("preview should show one blank line: %+v", c)
	}
	rows := ansi.Strip(strings.Join(permDiffRows(c, 54), "\n"))
	if !strings.Contains(rows, "Final newline present") {
		t.Fatalf("preview omits requested newline: %q", rows)
	}

	args = permArgs(t, map[string]any{
		"path": "receipt.txt", "content": strings.Repeat("text\n", 59) + "text", "ensureFinalNewline": true,
	})
	c, ok = permChangeFromArgs("write", args)
	if !ok || c.newTotal != 60 || len(c.newLines) != 60 || c.omitted != 0 {
		t.Fatalf("the terminal newline does not add a preview line: %+v", c)
	}
}

func TestParsePermTextNewFormat(t *testing.T) {
	text := "modify src/foo.go —3 +3 [replaceAll]\n--- removed\nline1\nline2\nold3\n+++ added\nline1\nline2 changed\nnew4"
	c, ok := parsePermText("edit", text)
	if !ok {
		t.Fatal("new format did not parse")
	}
	if c.path != "src/foo.go" || c.oldTotal != 3 || c.newTotal != 3 || !c.replaceAll {
		t.Fatalf("header misparsed: %+v", c)
	}
	header := ansi.Strip(permHeaderRow(c, 60))
	for _, want := range []string{"src/foo.go", "—3", "+3", "[replaceAll]"} {
		if !strings.Contains(header, want) {
			t.Fatalf("header missing %q: %q", want, header)
		}
	}
	rows := ansi.Strip(strings.Join(permDiffRows(c, 60), "\n"))
	for _, want := range []string{"- line2", "+ line2 changed"} {
		if !strings.Contains(rows, want) {
			t.Fatalf("diff missing %q: %q", want, rows)
		}
	}
}

func TestParsePermTextLegacyFormats(t *testing.T) {
	edit, ok := parsePermText("edit", "modify a.go\nReplace all: false\nExact text:\nold\nReplacement:\nnew")
	if !ok || len(edit.oldLines) != 1 || len(edit.newLines) != 1 {
		t.Fatalf("legacy edit did not parse: %+v ok=%v", edit, ok)
	}
	write, ok := parsePermText("write", "modify n.txt\nFull replacement content:\nhello\nworld")
	if !ok || !write.fullOverwrite || write.newTotal != 2 {
		t.Fatalf("legacy write did not parse: %+v ok=%v", write, ok)
	}
}

func TestPermDiffTruncatesWithCount(t *testing.T) {
	var old, new strings.Builder
	for i := 0; i < 200; i++ {
		old.WriteString("old line\n")
		new.WriteString("new line\n")
	}
	c := buildPermChange("edit", "big.go", strings.TrimSuffix(old.String(), "\n"), strings.TrimSuffix(new.String(), "\n"), false, false)
	if c.omitted == 0 {
		t.Fatal("large change reported no omission")
	}
	if c.oldTotal != 200 || c.newTotal != 200 {
		t.Fatalf("stats must stay exact, got —%d +%d", c.oldTotal, c.newTotal)
	}
	plain := ansi.Strip(strings.Join(permDiffRows(c, 70), "\n"))
	if !strings.Contains(plain, "lines omitted") {
		t.Fatalf("omission count missing: %q", plain[len(plain)-200:])
	}
}

func TestPermDiffManuscriptInks(t *testing.T) {
	c := buildPermChange("edit", "src/foo.go", "old", "new", false, false)
	joined := strings.Join(permDiffRows(c, 60), "\n")
	// Removed recedes as Payne's grey ghost; added reads as light ink.
	// RGB triples: 138;129;120 ghost, 220;223;231 ink.
	if !strings.Contains(joined, "38;2;138;129;120") {
		t.Fatalf("removed ink missing Payne's grey: %q", joined)
	}
	if !strings.Contains(joined, "38;2;220;223;231") {
		t.Fatalf("added ink missing light ink: %q", joined)
	}
	for _, banned := range []string{"38;2;247;118;142", "38;2;122;162;247"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("old coral/blue ink leaked into diff: %q contains %q", joined, banned)
		}
	}
	header := permHeaderRow(c, 60)
	if !strings.Contains(header, "38;2;138;129;120") || !strings.Contains(header, "38;2;220;223;231") {
		t.Fatalf("header stats must mirror diff inks: %q", header)
	}
	full := buildPermChange("write", "n.txt", "", "hello", false, true)
	fullHeader := permHeaderRow(full, 60)
	// Danger badge stays in the amber risk family with ! Edit.
	if !strings.Contains(fullHeader, "38;2;224;175;104") {
		t.Fatalf("full overwrite badge must be amber: %q", fullHeader)
	}
}

func TestPermGenericEscapesControls(t *testing.T) {
	rows := permGenericRows("bash", "echo hi\x1b[2J\nLAST", 60)
	plain := ansi.Strip(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "LAST") {
		t.Fatalf("tail lost: %q", plain)
	}
	if strings.Contains(plain, "\x1b") {
		t.Fatal("control leaked through")
	}
}
