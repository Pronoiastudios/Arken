package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestLocalAuditRequiredReplacementContent(t *testing.T) {
	for _, name := range []string{"write", "edit"} {
		for _, value := range []string{"", ",\"VALUE\":null"} {
			t.Run(name+value, func(t *testing.T) {
				dir := t.TempDir()
				p := filepath.Join(dir, "note")
				os.WriteFile(p, []byte("original"), 0600)
				field, fn := "content", RunFunc(runWrite)
				if name == "edit" {
					field, fn = "newString", runEdit
				}
				raw := fmt.Sprintf(`{"path":%q,"oldString":"original"%s}`, p, strings.ReplaceAll(value, "VALUE", field))
				_, err := fn(context.Background(), []byte(raw))
				data, _ := os.ReadFile(p)
				if err == nil || string(data) != "original" {
					t.Fatalf("missing/null %s changed file: %q, %v", field, data, err)
				}
			})
		}
	}
}

func TestLocalAuditSymlinkMutationPreservesLink(t *testing.T) {
	for _, fn := range []RunFunc{runWrite, runEdit} {
		dir := t.TempDir()
		target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
		os.WriteFile(target, []byte("before"), 0600)
		os.Symlink(target, link)
		_, err := call(t, fn, map[string]any{"path": link, "content": "after", "oldString": "before", "newString": "after"})
		info, _ := os.Lstat(link)
		data, _ := os.ReadFile(target)
		if err != nil || info.Mode()&os.ModeSymlink == 0 || string(data) != "after" {
			t.Fatalf("symlink edit diverged from read: %q, mode=%v, err=%v", data, info.Mode(), err)
		}
	}
}

func TestLocalAuditCanceledTools(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "note")
	os.WriteFile(p, []byte("before"), 0600)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, fn := range map[string]RunFunc{"glob": runGlob, "grep": runGrep, "write": runWrite, "edit": runEdit} {
		raw := mustJSON(t, map[string]any{"path": p, "pattern": p, "oldString": "before", "newString": "after", "content": "after"})
		if _, err := fn(ctx, raw); !errors.Is(err, context.Canceled) {
			t.Errorf("%s ignored cancellation: %v", name, err)
		}
	}
	data, _ := os.ReadFile(p)
	if string(data) != "before" {
		t.Fatalf("canceled mutation changed file: %q", data)
	}
}

func TestLocalAuditSearchSemantics(t *testing.T) {
	dir := t.TempDir()
	r := NewRegistry()
	setRegistryDir(t, r, filepath.Join(dir, "child"))
	os.Mkdir(filepath.Join(dir, "child"), 0700)
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("needle\n"), 0600)
	os.WriteFile(filepath.Join(dir, "child", "a.go"), []byte("needle\n"), 0600)
	for _, pattern := range []string{"../*.go", "**/**/a.go"} {
		out, err := call(t, runGlob, map[string]any{"pattern": pattern})
		if err != nil || out == "(no matches)" {
			t.Errorf("glob %s: %q %v", pattern, out, err)
		}
		seen := map[string]bool{}
		for _, line := range strings.Split(out, "\n") {
			if seen[line] {
				t.Errorf("duplicate glob result %q", line)
			}
			seen[line] = true
		}
	}
	out, err := call(t, runGrep, map[string]any{"pattern": "needle", "path": dir, "include": "[ab].go"})
	if err != nil || !strings.Contains(out, "a.go:1:") {
		t.Errorf("include character class: %q %v", out, err)
	}
	if _, err := call(t, runGlob, map[string]any{"pattern": "["}); err == nil {
		t.Error("malformed glob reported as no matches")
	}
	if _, err := call(t, runGrep, map[string]any{"pattern": "needle", "path": dir, "include": "["}); err == nil {
		t.Error("malformed include reported as no matches")
	}
}

func TestLocalAuditGrepLongLinesAndUnicode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "long")
	os.WriteFile(p, []byte("needle\n"+strings.Repeat("x", 2<<20)+"needle\r\nneedle"), 0600)
	out, err := call(t, runGrep, map[string]any{"path": p, "pattern": "needle"})
	if err != nil || !strings.Contains(out, ":2:") || !strings.Contains(out, "truncated") || !strings.Contains(out, ":3:") {
		t.Fatalf("lost matches on or after long line: %q %v", out, err)
	}
	os.WriteFile(p, []byte(strings.Repeat("日", 200)+"\n"), 0600)
	out, err = call(t, runGrep, map[string]any{"path": p, "pattern": "日"})
	if err != nil || !utf8.ValidString(out) || !strings.Contains(out, "truncated") {
		t.Fatalf("invalid or unmarked clipped Unicode: %q %v", out, err)
	}
}

func TestLocalAuditSpecialFiles(t *testing.T) {
	for name, fn := range map[string]RunFunc{"grep": runGrep, "edit": runEdit, "write": runWrite} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "pipe")
			if err := syscall.Mkfifo(p, 0600); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := fn(context.Background(), mustJSON(t, map[string]any{"path": p, "pattern": "needle", "oldString": "needle", "newString": "after", "content": "after"}))
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Error("special file accepted")
				}
			case <-time.After(150 * time.Millisecond):
				// Unblock the old implementation without leaving a hanging goroutine.
				f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0)
				if err == nil {
					f.WriteString("needle\n")
					f.Close()
				}
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("fixture could not unblock tool")
				}
				t.Error("tool blocked opening FIFO")
			}
			info, _ := os.Lstat(p)
			if info.Mode()&os.ModeNamedPipe == 0 {
				t.Error("special file replaced")
			}
		})
	}
}

func TestLocalAuditExplicitEmptyContent(t *testing.T) {
	for _, fn := range []RunFunc{runWrite, runEdit} {
		p := filepath.Join(t.TempDir(), "note")
		os.WriteFile(p, []byte("before"), 0600)
		_, err := call(t, fn, map[string]any{"path": p, "content": "", "oldString": "before", "newString": ""})
		data, _ := os.ReadFile(p)
		if err != nil || len(data) != 0 {
			t.Fatalf("explicit deletion refused: %q %v", data, err)
		}
	}
}

func TestLocalAuditGlobBoundAndDuplicates(t *testing.T) {
	dir := t.TempDir()
	r := NewRegistry()
	setRegistryDir(t, r, dir)
	os.MkdirAll(filepath.Join(dir, "child", "nested"), 0700)
	os.WriteFile(filepath.Join(dir, "child", "nested", "note"), []byte("x"), 0600)
	out, err := call(t, runGlob, map[string]any{"pattern": "**/**/note"})
	if err != nil || strings.Count(out, "note") != 1 {
		t.Fatalf("duplicate recursive match: %q %v", out, err)
	}
	for i := 0; i < 450; i++ {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d", i)), nil, 0600)
	}
	out, err = call(t, runGlob, map[string]any{"pattern": "**"})
	if err != nil || len(strings.Split(out, "\n")) != globMaxResults+1 || !strings.Contains(out, "showing 200 of 451 (more=true)") {
		t.Fatalf("unbounded/false glob result: %d bytes, %v", len(out), err)
	}
	// Exact total distinguishes 201 from 20000: 1 file over the cap.
	// Recreate a 201-match case in a fresh dir for an exact-total check.
	dir2 := t.TempDir()
	setRegistryDir(t, r, dir2)
	for i := 0; i < 201; i++ {
		os.WriteFile(filepath.Join(dir2, fmt.Sprintf("%03d", i)), nil, 0600)
	}
	out, err = call(t, runGlob, map[string]any{"pattern": "*"})
	if err != nil || !strings.Contains(out, "showing 200 of 201 (more=true)") {
		t.Fatalf("exact total missing for 201 matches: %q %v", out, err)
	}
	// Clean success stays byte-identical: no footer at or under the cap.
	dir3 := t.TempDir()
	setRegistryDir(t, r, dir3)
	for i := 0; i < 5; i++ {
		os.WriteFile(filepath.Join(dir3, fmt.Sprintf("%03d", i)), nil, 0600)
	}
	out, err = call(t, runGlob, map[string]any{"pattern": "*"})
	if err != nil || strings.Contains(out, "showing") || len(strings.Split(out, "\n")) != 5 {
		t.Fatalf("clean glob must carry no footer: %q %v", out, err)
	}
}

func TestLocalAuditRestrictionsRecheckedAfterWait(t *testing.T) {
	r := NewRegistry()
	r.Register(stubTool("write"))
	r.SetGate(func(context.Context, string, json.RawMessage) bool {
		r.Block("write", ResearchBlockedReason)
		return true
	})
	got := r.Execute(context.Background(), "write", nil)
	if !got.IsError || !strings.Contains(got.Content, ResearchBlockedReason) {
		t.Fatalf("changed restriction ignored: %+v", got)
	}
}

func TestLocalAuditEditSizeLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "large")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("before")
	f.Truncate((16 << 20) + 1)
	f.Close()
	_, err = call(t, runEdit, map[string]any{"path": p, "oldString": "before", "newString": "after"})
	if err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("unbounded edit: %v", err)
	}
	info, _ := os.Stat(p)
	if info.Size() != (16<<20)+1 {
		t.Fatal("rejected edit changed source")
	}
}

func TestLocalAuditGrepWhitespaceAndDirectoryAlias(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "note"), []byte("two words\n"), 0600)
	alias := filepath.Join(t.TempDir(), "alias")
	os.Symlink(dir, alias)
	out, err := call(t, runGrep, map[string]any{"path": alias, "pattern": " "})
	if err != nil || !strings.Contains(out, "two words") {
		t.Fatalf("explicit alias/whitespace search failed: %q %v", out, err)
	}
}
