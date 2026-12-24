package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Added code uses distinct syntax colors. Removed code stays dim so the
// diff prefix and luminance still distinguish the two sides.

func TestPermNewHighlightUsesPalette(t *testing.T) {
	oldText := "package foo\n// old comment\nold := 1"
	newText := "package foo\n// new comment\nfunc hello() string {\n\treturn \"world\"\n}"
	c := buildPermChange("edit", "src/foo.go", oldText, newText, false, false)
	rows := permDiffRows(c, 60)
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "38;2;158;206;106") {
		t.Fatalf("highlighted string missing green: %q", joined)
	}
	if !strings.Contains(joined, "38;2;139;147;184") {
		t.Fatalf("highlighted comment missing slate: %q", joined)
	}
	if !strings.Contains(joined, "38;2;187;154;247") {
		t.Fatalf("highlighted keyword missing purple: %q", joined)
	}
	if !strings.Contains(joined, "38;2;220;223;231") {
		t.Fatalf("highlighted base missing light ink: %q", joined)
	}
	for _, banned := range []string{
		"38;2;247;118;142", // coral (retired)
		"38;2;255;133;200", // identity pink
		"38;2;255;244;79",  // yolo safety badge
	} {
		if strings.Contains(joined, banned) {
			t.Fatalf("reserved UI hue %q leaked into code: %q", banned, joined)
		}
	}
	plain := ansi.Strip(joined)
	for _, want := range []string{`return "world"`, "// new comment", "func hello"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("code text lost, missing %q: %q", want, plain)
		}
	}
}

func TestPermOldStaysDim(t *testing.T) {
	c := buildPermChange("edit", "src/foo.go", "old := \"x\"", "new := \"y\"", false, false)
	rows := permDiffRows(c, 60)
	var oldRows []string
	for _, r := range rows {
		if strings.Contains(ansi.Strip(r), "- old") {
			oldRows = append(oldRows, r)
		}
	}
	if len(oldRows) == 0 {
		t.Fatal("no old rows found")
	}
	joined := strings.Join(oldRows, "\n")
	if !strings.Contains(joined, "38;2;138;129;120") {
		t.Fatalf("old rows lost Payne's grey: %q", joined)
	}
	if strings.Contains(joined, "38;2;158;206;106") {
		t.Fatalf("old rows gained string highlighting: %q", joined)
	}
	if strings.Contains(joined, "\x1b[1m") {
		t.Fatalf("old rows gained bold: %q", joined)
	}
}

func TestPermHighlightWriteCoherent(t *testing.T) {
	c := buildPermChange("write", "main.py", "", "def foo():\n    return \"bar\"  # comment\n", false, true)
	rows := permDiffRows(c, 60)
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "38;2;158;206;106") {
		t.Fatalf("write new lines missing string highlighting: %q", joined)
	}
	if !strings.Contains(ansi.Strip(joined), "def foo") {
		t.Fatalf("write code lost: %q", ansi.Strip(joined))
	}
}

func TestPermHighlightFallbackPlain(t *testing.T) {
	for _, path := range []string{"notes.txt", "file.unknownext123", ""} {
		if _, ok := tryHighlightPermNew(path, []string{"hello"}); ok {
			t.Fatalf("path %q should fall back to plain", path)
		}
		c := buildPermChange("edit", path, "old", "new", false, false)
		joined := strings.Join(permDiffRows(c, 60), "\n")
		if strings.Contains(joined, "38;2;158;206;106") {
			t.Fatalf("path %q gained string highlighting: %q", path, joined)
		}
	}
}

func TestPermDiffWrapPreservesSourceLines(t *testing.T) {
	for _, path := range []string{"README.md", "notes.txt"} {
		c := buildPermChange("edit", path, "removed text", "12345678a\nshort\n\n12345678game.\nlast", false, false)
		rows := ansi.Strip(strings.Join(permDiffRows(c, 12), "\n"))
		want := "- removed \n  text\n+ 12345678\n  a\n+ short\n+  \n+ 12345678\n  game.\n+ last"
		if rows != want {
			t.Errorf("%s preview:\n%q\nwant:\n%q", path, rows, want)
		}
	}
}

func TestPermHighlightMultilineString(t *testing.T) {
	newText := "x = \"\"\"\nhello\nworld\n\"\"\"\nprint(x)"
	c := buildPermChange("edit", "main.py", "old", newText, false, false)
	hl, ok := tryHighlightPermNew(c.path, c.newLines)
	if !ok {
		t.Fatal("python block did not highlight")
	}
	if len(hl) != len(c.newLines) {
		t.Fatalf("line count drifted: %d != %d", len(hl), len(c.newLines))
	}
	joined := strings.Join(permDiffRows(c, 60), "\n")
	if strings.Count(joined, "38;2;158;206;106") < 2 {
		t.Fatalf("multi-line string lost highlighting on some lines: %q", joined)
	}
}

func TestBashHighlightsCommandRoles(t *testing.T) {
	source := `GOCACHE=/tmp/build go test ./... && rg --color=never -n 'TODO|FIXME' "$HOME/src" | head -20 > matches.txt # inspect`
	highlighted := highlightBash(source)
	if ansi.Strip(highlighted) != source {
		t.Fatalf("command text changed: %q", ansi.Strip(highlighted))
	}
	for _, want := range []struct{ word, color string }{
		{"go", "122;162;247"}, {"rg", "122;162;247"}, {"head", "122;162;247"},
		{" test ./... ", "220;223;231"}, // test is an argument to go, not a shell builtin.
		{"--color", "224;175;104"}, {"-n", "224;175;104"}, {"-20", "224;175;104"},
		{"'TODO|FIXME'", "158;206;106"}, {"$HOME", "125;207;255"},
		{"&&", "187;154;247"}, {"|", "187;154;247"}, {">", "187;154;247"},
		{"# inspect", "139;147;184"},
	} {
		if !strings.Contains(highlighted, "\x1b[38;2;"+want.color+"m"+want.word+"\x1b[0m") {
			t.Errorf("%q missing its syntax color %s in %q", want.word, want.color, highlighted)
		}
	}
}

func TestBashHighlightsNestedAndIncompleteCommands(t *testing.T) {
	for _, source := range []string{
		`printf '%s\n' "$(git --version)"`,
		"cd /tmp && git --version <<'EOF'",  // first-line preview without the body
		`if true; then git --version`,       // truncated compound command
		`git --version --format='café 日本語…`, // truncated quote
	} {
		highlighted := highlightBash(source)
		if ansi.Strip(highlighted) != source {
			t.Fatalf("command text changed: %q", ansi.Strip(highlighted))
		}
		if !strings.Contains(highlighted, "\x1b[38;2;122;162;247mgit\x1b[0m") ||
			!strings.Contains(highlighted, "\x1b[38;2;224;175;104m--version\x1b[0m") {
			t.Errorf("nested/incomplete command lost command or option highlighting: %q", highlighted)
		}
	}
}

func TestBashOptionValuesAndEndOfOptions(t *testing.T) {
	source := `rg --glob="*.go" --regexp="$PATTERN" -- '-n' -literal`
	highlighted := highlightBash(source)
	for _, want := range []string{
		"\x1b[38;2;158;206;106m\"*.go\"\x1b[0m",
		"\x1b[38;2;125;207;255m$PATTERN\x1b[0m",
		"\x1b[38;2;220;223;231m -literal\x1b[0m",
	} {
		if !strings.Contains(highlighted, want) {
			t.Errorf("option parsing lost string/variable/argument color: missing %q in %q", want, highlighted)
		}
	}
	if ansi.Strip(highlighted) != source {
		t.Fatalf("command text changed: %q", ansi.Strip(highlighted))
	}
}

func TestBashPreservesIncompleteAndMultilineText(t *testing.T) {
	for _, source := range []string{
		"", " ", "git >", "git |", "git &&", "if", "$(", "<<", "foo ;; bar", ")",
		"printf 'café 日本語 👩🏽‍💻'\n# comment\n",
		"python3 - <<'PY'\nprint('hello')\nPY\n",
		"for file in *.go; do\n  rg -n \"$file\" src\ndone",
		"printf '%s' \"${HOME:-$(pwd)}/src\"",
		"echo <(rg --files) 2>> errors.log",
	} {
		if got := ansi.Strip(highlightBash(source)); got != source {
			t.Errorf("highlighting changed %q to %q", source, got)
		}
	}
}
