package tools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
)

func splitRead(t *testing.T, out string) (string, string) {
	t.Helper()
	idx := strings.LastIndex(out, "\n")
	if idx < 0 {
		t.Fatalf("missing machine footer in %q", out)
	}
	return out[:idx], out[idx+1:]
}

func mustContain(t *testing.T, footer string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(footer, s) {
			t.Fatalf("footer %q missing %q", footer, s)
		}
	}
}

func TestReadWholeFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("alpha\nbeta\ngamma\n"), 0o644)

	args, _ := json.Marshal(map[string]any{"path": p})
	out, err := runRead(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	content, footer := splitRead(t, out)
	if content != "alpha\nbeta\ngamma" {
		t.Fatalf("got %q", content)
	}
	mustContain(t, footer, "offset=1", "limit=2000", "shown=1-3", "total=3", "truncated=false", "next=-")
}

func TestReadReportsFinalNewlineBeyondWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lines.txt")
	args := mustJSON(t, readArgs{Path: path, Limit: 1, WithNumbers: true})
	for _, tc := range []struct {
		content, ending string
	}{
		{"first\nlast", "false"},
		{"first\nlast\n", "true"},
		{"first\nlast\r\n", "true"},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := runRead(context.Background(), args)
		if err != nil {
			t.Fatal(err)
		}
		content, footer := splitRead(t, out)
		if content != "1: first" {
			t.Fatalf("window changed: %q", content)
		}
		mustContain(t, footer, "next=2", "final_newline="+tc.ending+"]")
	}
}

func TestReadPreservesBlankLines(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		offset, limit     int
		shown, total      string
		truncated, next   string
	}{
		{"leading", "\n\nhello\n", "\n\nhello", 0, 0, "shown=1-3", "total=3", "truncated=false", "next=-"},
		{"only blank lines", "\n\n", "\n", 0, 0, "shown=1-2", "total=2", "truncated=false", "next=-"},
		{"offset to blank line", "before\n\nhello\n", "\nhello", 2, 0, "shown=2-3", "total=3", "truncated=false", "next=-"},
		{"blank window", "before\n\n\nafter\n", "\n", 2, 2, "shown=2-3", "total=4", "truncated=true", "next=4"},
		{"one blank line", "\n", "", 0, 0, "shown=1-1", "total=1", "truncated=false", "next=-"},
		{"interior and trailing", "hello\n\nworld\n\n", "hello\n\nworld\n", 0, 0, "shown=1-4", "total=4", "truncated=false", "next=-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "blank-lines.txt")
			if err := os.WriteFile(path, []byte(tc.input), 0o600); err != nil {
				t.Fatal(err)
			}
			args, err := json.Marshal(readArgs{Path: path, Offset: tc.offset, Limit: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			got, err := runRead(context.Background(), args)
			if err != nil {
				t.Fatal(err)
			}
			content, footer := splitRead(t, got)
			if content != tc.want {
				t.Fatalf("got %q, want %q", content, tc.want)
			}
			mustContain(t, footer, tc.shown, tc.total, tc.truncated, tc.next)
		})
	}
}

func TestReadWindowOffsetLimit(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("l1\nl2\nl3\nl4\nl5\n"), 0o644)

	args, _ := json.Marshal(map[string]any{"path": p, "offset": 3, "limit": 2})
	out, err := runRead(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	content, footer := splitRead(t, out)
	if content != "l3\nl4" {
		t.Fatalf("window wrong: %q", content)
	}
	// Explicit limit still reports truncation (fixes silent-when-explicit bug).
	mustContain(t, footer, "offset=3", "limit=2", "shown=3-4", "total=5", "truncated=true", "next=5")

	args, _ = json.Marshal(map[string]any{"path": p, "offset": 4})
	out, err = runRead(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	content, footer = splitRead(t, out)
	if content != "l4\nl5" {
		t.Fatalf("offset-to-end wrong: %q", content)
	}
	mustContain(t, footer, "offset=4", "shown=4-5", "total=5", "truncated=false", "next=-")
}

func TestReadExplicitLimitStillReports(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("l1\nl2\nl3\nl4\nl5\n"), 0o644)

	args, _ := json.Marshal(map[string]any{"path": p, "limit": 2})
	out, err := runRead(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	content, footer := splitRead(t, out)
	if content != "l1\nl2" {
		t.Fatalf("got %q", content)
	}
	mustContain(t, footer, "offset=1", "limit=2", "shown=1-2", "total=5", "truncated=true", "next=3")
}

func TestReadWithNumbers(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("alpha\nbeta\ngamma\n"), 0o644)

	// Raw by default.
	args, _ := json.Marshal(map[string]any{"path": p})
	raw, err := runRead(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	rawContent, _ := splitRead(t, raw)
	if rawContent != "alpha\nbeta\ngamma" {
		t.Fatalf("raw identity broken: %q", rawContent)
	}

	// Opt-in numbers prefix `${lineNo}: `.
	args, _ = json.Marshal(map[string]any{"path": p, "withNumbers": true})
	out, err := runRead(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	content, footer := splitRead(t, out)
	if content != "1: alpha\n2: beta\n3: gamma" {
		t.Fatalf("numbered wrong: %q", content)
	}
	mustContain(t, footer, "shown=1-3", "total=3", "truncated=false")
}

func TestReadLimitClamp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("one\n"), 0o644)

	args, _ := json.Marshal(map[string]any{"path": p, "limit": 10001})
	if _, err := runRead(context.Background(), args); err == nil || !strings.Contains(err.Error(), "10000") {
		t.Fatalf("limit>10000 must error, got %v", err)
	}
	args, _ = json.Marshal(map[string]any{"path": p, "limit": math.MaxInt})
	if _, err := runRead(context.Background(), args); err == nil || !strings.Contains(err.Error(), "10000") {
		t.Fatalf("huge limit must hit 10000 clamp, got %v", err)
	}
}

func TestReadErrorsArePlain(t *testing.T) {
	dir := t.TempDir()
	if _, err := runRead(context.Background(), json.RawMessage(`{"path":"does-not-exist.txt"}`)); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("want plain missing-file error, got %v", err)
	}
	if _, err := runRead(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("missing path must error")
	}
	realFile := filepath.Join(dir, "real.txt")
	os.WriteFile(realFile, []byte("one\n"), 0o644)
	if _, err := runRead(context.Background(), json.RawMessage(`{"path":"`+realFile+`","offset":99}`)); err == nil || !strings.Contains(err.Error(), "past the end") || !strings.Contains(err.Error(), "1 lines") {
		t.Fatalf("offset past end must error plainly with total, got %v", err)
	}
}

func TestReadLongLinePassthrough(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	long := strings.Repeat("界", 5000)
	os.WriteFile(p, []byte(long+"\nshort\n"), 0o644)

	out, err := runRead(context.Background(), json.RawMessage(`{"path":"`+p+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	content, footer := splitRead(t, out)
	if strings.Contains(content, "[...line truncated]") {
		t.Fatalf("per-line clip must be gone:\n%q", content)
	}
	lines := strings.Split(content, "\n")
	if len(lines) != 2 || lines[0] != long || lines[1] != "short" {
		t.Fatalf("long line did not pass through intact: %d lines, first %d runes", len(lines), len([]rune(lines[0])))
	}
	if !utf8.ValidString(lines[0]) {
		t.Fatal("long line broke UTF-8")
	}
	mustContain(t, footer, "shown=1-2", "total=2", "truncated=false")
}

func TestReadByteCap(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.txt")
	var sb strings.Builder
	for i := 0; i < 150; i++ {
		sb.WriteString(strings.Repeat("z", 1900))
		sb.WriteString("\n")
	}
	os.WriteFile(p, []byte(sb.String()), 0o644)

	out, err := runRead(context.Background(), json.RawMessage(`{"path":"`+p+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	content, footer := splitRead(t, out)
	mustContain(t, footer, "offset=1", "shown=1-137", "total=150", "truncated=true", "next=138")
	if strings.Contains(out, "output truncated") || strings.Contains(out, "more line(s)") {
		t.Fatalf("prose footers must be gone: %q", footer)
	}
	// Content part stays within the 256 KiB default budget; footer is metadata.
	if len(content) >= (256 << 10) {
		t.Fatalf("byte cap not applied: %d bytes", len(content))
	}
}

func TestReadEmptyFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "empty.txt")
	os.WriteFile(p, nil, 0o644)
	out, err := runRead(context.Background(), json.RawMessage(`{"path":"`+p+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if out != "["+p+" offset=1 limit=2000 shown=0-0 total=0 truncated=false next=- final_newline=false]" {
		t.Fatalf("unexpected empty file footer: %q", out)
	}
}

func TestReadOffsetsCancellationAndRegularFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "lines.txt")
	if err := os.WriteFile(p, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	args, _ := json.Marshal(map[string]any{"path": p, "offset": 3, "limit": 10000})
	out, err := runRead(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	content, footer := splitRead(t, out)
	if content != "three" {
		t.Fatalf("huge limit changed EOF offset: %q", content)
	}
	mustContain(t, footer, "shown=3-3", "total=3", "truncated=false")
	args, _ = json.Marshal(map[string]any{"path": p, "offset": 4, "limit": 10000})
	if _, err := runRead(context.Background(), args); err == nil || !strings.Contains(err.Error(), "3 lines") {
		t.Fatalf("offset beyond EOF did not report the streamed line count: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	args, _ = json.Marshal(map[string]any{"path": p, "limit": 10000})
	if _, err := runRead(ctx, args); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read returned %v", err)
	}
	args, _ = json.Marshal(map[string]any{"path": dir})
	if _, err := runRead(context.Background(), args); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("directory was not refused as a non-regular input: %v", err)
	}
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ = json.Marshal(map[string]any{"path": fifo})
	if _, err := runRead(context.Background(), args); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("FIFO was not refused without reading it: %v", err)
	}
}

func TestReadRefusesOversizedPhysicalLinesWithoutClipping(t *testing.T) {
	for _, prefix := range []string{"", "small\n"} {
		p := filepath.Join(t.TempDir(), "long.txt")
		if err := os.WriteFile(p, []byte(prefix+strings.Repeat("x", 2<<20)+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, limit := range []int{0, 1, 100} {
			raw, _ := json.Marshal(map[string]any{"path": p, "limit": limit})
			got, err := runRead(context.Background(), raw)
			if prefix != "" && limit == 1 {
				if err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err == nil || got != "" || !strings.Contains(err.Error(), "source was not clipped") {
				t.Fatalf("limit=%d returned %d bytes, err=%v", limit, len(got), err)
			}
		}
	}
}
