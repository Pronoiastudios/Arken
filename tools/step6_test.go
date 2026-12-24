package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func call(t *testing.T, fn RunFunc, args map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return fn(context.Background(), raw)
}

func TestEditUniqueReplace(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("alpha beta gamma\nbeta again\n"), 0o644)

	out, err := call(t, runEdit, map[string]any{"path": p, "oldString": "alpha beta", "newString": "ALPHA BETA"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "ALPHA BETA gamma\nbeta again\n" || !strings.Contains(out, "1 occurrence") {
		t.Fatalf("edit wrong: %q / %q", got, out)
	}
}

func TestEditAmbiguityRefused(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("same\nsame\n"), 0o644)

	_, err := call(t, runEdit, map[string]any{"path": p, "oldString": "same", "newString": "x"})
	if err == nil || !strings.Contains(err.Error(), "2 matches") {
		t.Fatalf("ambiguity must be refused with count: %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"first 2 of 2 matches", p + ":1: same", p + ":2: same", "preview-only"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("ambiguity error must list file:line previews, missing %q in:\n%s", want, msg)
		}
	}
	got, _ := os.ReadFile(p)
	if string(got) != "same\nsame\n" {
		t.Fatal("refused edit must not touch the file")
	}

	out, err := call(t, runEdit, map[string]any{"path": p, "oldString": "same", "newString": "x", "replaceAll": true})
	if err != nil || !strings.Contains(out, "2 occurrence") {
		t.Fatalf("replaceAll must work: %v %q", err, out)
	}
}

func TestEditAmbiguityCapsPreviews(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	var sb strings.Builder
	for i := 1; i <= 8; i++ {
		sb.WriteString("needle here\n")
	}
	os.WriteFile(p, []byte(sb.String()), 0o644)

	_, err := call(t, runEdit, map[string]any{"path": p, "oldString": "needle", "newString": "x"})
	if err == nil {
		t.Fatal("expected ambiguity error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "8 matches") || !strings.Contains(msg, "first 5 of 8 matches") {
		t.Fatalf("must cap previews at 5 with total: %q", msg)
	}
	for _, want := range []string{p + ":1:", p + ":5:"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing preview %q in:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, p+":6:") {
		t.Fatalf("must not show beyond first 5:\n%s", msg)
	}
}

func TestEditAmbiguityMultilineAndIndent(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	content := "  indented one\n  indented one\nline1\nline2\nline1\nline2\n"
	os.WriteFile(p, []byte(content), 0o644)

	_, err := call(t, runEdit, map[string]any{"path": p, "oldString": "indented", "newString": "x"})
	if err == nil || !strings.Contains(err.Error(), p+":1:   indented one") {
		t.Fatalf("preview must preserve indentation verbatim: %v", err)
	}

	_, err = call(t, runEdit, map[string]any{"path": p, "oldString": "line1\nline2", "newString": "x"})
	if err == nil || !strings.Contains(err.Error(), "2 matches") || !strings.Contains(err.Error(), p+":3:") {
		t.Fatalf("multi-line oldString must report start line: %v", err)
	}
}

func TestEditAmbiguityLongLineClipped(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	long := strings.Repeat("日", 600) + " needle"
	os.WriteFile(p, []byte(long+"\n"+long+"\n"), 0o644)

	_, err := call(t, runEdit, map[string]any{"path": p, "oldString": "needle", "newString": "x"})
	if err == nil {
		t.Fatal("expected ambiguity error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "[...line truncated]") {
		t.Fatalf("long preview must be clipped: %q", msg)
	}
	for _, line := range strings.Split(msg, "\n") {
		if strings.Contains(line, p+":") && !strings.Contains(line, "matches found") && !strings.Contains(line, "first ") {
			preview := line[strings.Index(line, ": ")+2:]
			if !strings.Contains(preview, "[...line truncated]") {
				continue
			}
			// Clipped preview without the marker must stay within budget and valid UTF-8.
			raw := strings.TrimSuffix(preview, " [...line truncated]")
			if len(raw) > grepMaxLineLen {
				t.Fatalf("clipped preview exceeds budget: %d", len(raw))
			}
		}
	}
}

func TestEditNotFoundHint(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("hello\n"), 0o644)
	_, err := call(t, runEdit, map[string]any{"path": p, "oldString": "helo", "newString": "x"})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want not-found guidance: %v", err)
	}
}

func TestWriteCreatesAndOverwrites(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "nested", "dir", "f.txt")

	out, err := call(t, runWrite, map[string]any{"path": p, "content": "one"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if string(data) != "one" || !strings.Contains(out, "3 bytes") {
		t.Fatalf("create failed: %q %q", data, out)
	}
	os.Chmod(p, 0o600)
	call(t, runWrite, map[string]any{"path": p, "content": "two-longer"})
	fi, _ := os.Stat(p)
	data, _ = os.ReadFile(p)
	if string(data) != "two-longer" || fi.Mode().Perm() != 0o600 {
		t.Fatal("overwrite must replace content and keep permissions")
	}
}

func TestGlobPatterns(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{
		"a.txt", "b.md",
		"src/main.go", "src/util/util.go",
		"src/deep/nest/x.go",
		".hidden/z.go", ".config/settings.json",
		"node_modules/y.go", ".git/g.go",
	} {
		full := filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte("x"), 0o644)
	}

	chdir(t, dir)

	out, _ := call(t, runGlob, map[string]any{"pattern": "*.txt"})
	if out != "a.txt" {
		t.Fatalf("top-level glob: %q", out)
	}
	out, _ = call(t, runGlob, map[string]any{"pattern": "**/*.go"})
	for _, want := range []string{"src/main.go", filepath.Join("src", "util", "util.go"), filepath.Join("src", "deep", "nest", "x.go"), filepath.Join(".hidden", "z.go")} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "node_modules") || strings.Contains(out, ".git") {
		t.Fatalf("must skip node_modules/.git by default:\n%s", out)
	}
	// Explicitly naming a skipped directory opts back in.
	out, _ = call(t, runGlob, map[string]any{"pattern": ".hidden/*.go"})
	if !strings.Contains(out, filepath.Join(".hidden", "z.go")) {
		t.Fatalf("explicit dot-dir pattern must match:\n%s", out)
	}
	out, _ = call(t, runGlob, map[string]any{"pattern": ".git/*.go"})
	if !strings.Contains(out, filepath.Join(".git", "g.go")) {
		t.Fatalf("explicit .git pattern must match:\n%s", out)
	}
	out, _ = call(t, runGlob, map[string]any{"pattern": "node_modules/*.go"})
	if !strings.Contains(out, filepath.Join("node_modules", "y.go")) {
		t.Fatalf("explicit node_modules pattern must match:\n%s", out)
	}
	out, _ = call(t, runGlob, map[string]any{"pattern": "*.{go}"})
	if out != "(no matches)" {
		t.Fatalf("brace unsupported is fine but result wrong: %q", out)
	}
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
}

func TestGrepBasics(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "code.go"), []byte("package main\n\nfunc Harness() {}\n// harness comment\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("the harness rocks\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "skip.bin"), []byte("harness\x00binary\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	os.WriteFile(filepath.Join(dir, ".git", "hidden.go"), []byte("harness secret\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, ".config"), 0o755)
	os.WriteFile(filepath.Join(dir, ".config", "app.go"), []byte("package cfg\n\n// harness dotdir\n"), 0o644)

	chdir(t, dir)

	out, err := call(t, runGrep, map[string]any{"pattern": "(?i)harness", "include": "*.go"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "code.go:3:") || !strings.Contains(out, "code.go:4:") {
		t.Fatalf("matches missing:\n%s", out)
	}
	if !strings.Contains(out, filepath.Join(".config", "app.go")) {
		t.Fatalf("broad grep must enter ordinary dot-dirs:\n%s", out)
	}
	if strings.Contains(out, "notes.md") || strings.Contains(out, ".git") || strings.Contains(out, "skip.bin") {
		t.Fatalf("filters/skips broken:\n%s", out)
	}
	out, err = call(t, runGrep, map[string]any{"pattern": "secret", "path": filepath.Join(dir, ".git")})
	if err != nil || !strings.Contains(out, "hidden.go") {
		t.Fatalf("explicit .git grep must work: %v %q", err, out)
	}

	out, err = call(t, runGrep, map[string]any{"pattern": "rocks", "path": filepath.Join(dir, "notes.md")})
	if err != nil || !strings.Contains(out, "notes.md:1: the harness rocks") {
		t.Fatalf("single-file grep broken: %v %q", err, out)
	}

	out, _ = call(t, runGrep, map[string]any{"pattern": "zzz-nowhere"})
	if out != "(no matches)" {
		t.Fatalf("empty result wording: %q", out)
	}

	if _, err := call(t, runGrep, map[string]any{"pattern": "("}); err == nil || !strings.Contains(err.Error(), "invalid regular expression") {
		t.Fatalf("bad regex must error plainly: %v", err)
	}
}

func TestGrepMatchCap(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 0; i < 300; i++ {
		sb.WriteString("needle here\n")
	}
	os.WriteFile(filepath.Join(dir, "big.txt"), []byte(sb.String()), 0o644)
	chdir(t, dir)

	out, err := call(t, runGrep, map[string]any{"pattern": "needle"})
	if err != nil || !strings.Contains(out, "showing 100 of 300 (more=true)") {
		t.Fatalf("cap notice missing: %v\n%s", err, out)
	}
	if strings.Count(out, "\n") != 100 {
		t.Fatalf("too many lines emitted: %d", strings.Count(out, "\n"))
	}
}

func TestGrepLimitParam(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 0; i < 300; i++ {
		sb.WriteString("needle here\n")
	}
	os.WriteFile(filepath.Join(dir, "big.txt"), []byte(sb.String()), 0o644)
	chdir(t, dir)

	out, err := call(t, runGrep, map[string]any{"pattern": "needle", "limit": 50})
	if err != nil || !strings.Contains(out, "showing 50 of 300 (more=true)") {
		t.Fatalf("custom limit footer wrong: %v\n%s", err, out)
	}
	if strings.Count(out, "needle here") != 50 {
		t.Fatalf("expected 50 matches, got %d", strings.Count(out, "needle here"))
	}

	out, err = call(t, runGrep, map[string]any{"pattern": "needle", "limit": 300})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "more=true") {
		t.Fatalf("exact-fit result must carry no footer:\n%s", out)
	}
	if strings.Count(out, "needle here") != 300 {
		t.Fatalf("expected 300 matches, got %d", strings.Count(out, "needle here"))
	}

	if _, err := call(t, runGrep, map[string]any{"pattern": "needle", "limit": 501}); err == nil || !strings.Contains(err.Error(), "maximum of 500") {
		t.Fatalf("limit>500 must error plainly: %v", err)
	}
}

func TestGrepVerbatimIndentation(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ind.go"), []byte("package p\n\t  indented needle here\n"), 0o644)
	chdir(t, dir)

	out, err := call(t, runGrep, map[string]any{"pattern": "needle"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, ":2: \t  indented needle here") {
		t.Fatalf("grep must preserve leading whitespace, got:\n%q", out)
	}
}
