package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	grepDefaultLimit = 100
	grepMaxLimit     = 500
	grepMaxLineLen   = 500
	grepBinaryWindow = 8192
)

type grepArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitempty"`
	Include string `json:"include,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

func GrepTool() Tool {
	return Tool{
		Name: "grep",
		Description: "Search file contents with a regular expression (Go syntax; use (?i) for case-insensitive). " +
			"Returns file:line: text matches with original indentation. " +
			"Match text over 500 bytes is clipped and marked [...line truncated]. Read the source for the full line. " +
			"Broad searches skip .git and node_modules. Set path to either directory to search it. Binary and non-regular files are skipped. " +
			"If more=true, narrow the search with path or include to see other matches. " +
			"If the result says 'search incomplete', check the relevant files directly. If you still can't check them, say what remains unknown.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"pattern": {"type": "string", "description": "Regular expression to search for"},
				"path":    {"type": "string", "description": "File or directory to search (default: working directory)"},
				"include": {"type": "string", "description": "Only search files whose name matches this glob, e.g. \"*.go\""},
				"limit":   {"type": "integer", "description": "Max matches to show (default 100, max 500)"}
			},
			"required": ["pattern"]
		}`),
		Run: runGrep,
	}
}

func runGrep(ctx context.Context, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var a grepArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	if a.Pattern == "" {
		return "", errors.New("pattern is required")
	}
	re, err := regexp.Compile(a.Pattern)
	if err != nil {
		return "", fmt.Errorf("invalid regular expression: %v", err)
	}
	limit := a.Limit
	if limit <= 0 {
		limit = grepDefaultLimit
	}
	if limit > grepMaxLimit {
		return "", fmt.Errorf("limit %d exceeds the maximum of %d; narrow the search with path or include", a.Limit, grepMaxLimit)
	}
	var include string
	if a.Include != "" {
		include = a.Include
		_, err = filepath.Match(include, "")
		if err != nil {
			return "", fmt.Errorf("invalid include pattern: %v", err)
		}
	}

	target := a.Path
	if target == "" {
		target = execDir()
	} else {
		target = absPath(target)
	}
	if err := checkFileAccess("grep", target); err != nil {
		return "", err
	}
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no such file or directory: %s", target)
		}
		return "", err
	}

	// WalkDir does not follow a symlink used as its starting directory.
	if info.IsDir() {
		target, err = filepath.EvalSymlinks(target)
		if err != nil {
			return "", err
		}
	}
	var files []string
	scanLimited := false
	skipped := 0
	skipPath := func(path string) bool {
		check := CheckPath(path)
		if check.Err != nil {
			skipped++
		}
		return check.Blocked()
	}
	switch {
	case !info.IsDir():
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("cannot search non-regular file: %s", target)
		}
		files = []string{target}
	default:
		err = filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err != nil {
				skipped++
				return nil
			}
			if p != target {
				if skipPath(p) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			name := d.Name()
			if d.IsDir() {
				if p != target && skippableDir(name) {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				fi, err := os.Stat(p)
				if err != nil || !fi.Mode().IsRegular() {
					return nil
				}
			} else if !d.Type().IsRegular() {
				return nil
			}
			if include != "" {
				ok, _ := filepath.Match(include, filepath.Base(p))
				if !ok {
					return nil
				}
			}
			if len(files) >= 20000 {
				scanLimited = true
				return fs.SkipAll
			}
			files = append(files, p)
			return nil
		})
		if err != nil {
			return "", err
		}
	}

	var b strings.Builder
	shown := 0
	total := 0
	for _, f := range files {
		if skipPath(f) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if include != "" {
			ok, _ := filepath.Match(include, filepath.Base(f))
			if !ok {
				continue
			}
		}
		// Keep counting matches past the display budget so the footer can
		// report the exact total without a second scan; grepFile only stops
		// emitting once the budget is spent.
		nEmit, nMatch, isBin, err := grepFile(ctx, &b, re, f, limit-shown)
		shown += nEmit
		total += nMatch
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if !info.IsDir() {
				return "", fmt.Errorf("search incomplete for %s: %w", f, err)
			}
			skipped++
		}
		if isBin {
			continue
		}
	}

	out := strings.TrimSuffix(b.String(), "\n")
	if out == "" {
		out = "(no matches)"
	}
	if total > shown {
		out += fmt.Sprintf("\n[showing %d of %d (more=true) — narrow the search]", shown, total)
	}
	if scanLimited {
		out += "\n[search incomplete: stopped after 20000 candidate files - narrow the path or include pattern]"
	}
	if skipped > 0 {
		out += fmt.Sprintf("\n[search incomplete: %d file(s) or directories could not be fully searched]", skipped)
	}
	return out, nil
}

func grepFile(ctx context.Context, w *strings.Builder, re *regexp.Regexp, path string, budget int) (emitted, matched int, isBin bool, err error) {
	f, _, err := openRegular(path)
	if err != nil {
		return 0, 0, false, err
	}
	defer f.Close()

	br := bufio.NewReaderSize(contextReader{ctx, f}, grepBinaryWindow)
	head, perr := br.Peek(grepBinaryWindow)
	if perr != nil && !errors.Is(perr, io.EOF) {
		return 0, 0, false, perr
	}
	if containsNul(head) {
		return 0, 0, true, nil
	}

	for lineNo := 1; ; lineNo++ {
		if err := ctx.Err(); err != nil {
			return emitted, matched, false, err
		}
		if _, err := br.Peek(1); err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return emitted, matched, false, err
		}
		buf, _ := br.Peek(br.Buffered())
		var hit bool
		discard := 0
		var preview []byte
		if end := bytes.IndexByte(buf, '\n'); end >= 0 {
			preview = bytes.TrimSuffix(buf[:end], []byte{'\r'})
			hit = re.Match(preview)
			discard = end + 1
		} else {
			// Match across buffer boundaries without retaining a whole
			// minified file. MatchReader may stop before the line ends.
			line := grepLine{br: br}
			hit = re.MatchReader(&line)
			for !line.done {
				line.ReadRune()
			}
			if line.err != nil {
				return emitted, matched, false, line.err
			}
			preview = line.preview
		}
		if hit {
			matched++
			if emitted < budget {
				fmt.Fprintf(w, "%s:%d: %s\n", path, lineNo, matchPreview(preview))
				emitted++
			}
		}
		if discard > 0 {
			br.Discard(discard)
		}
	}
}

// Present one physical line to regexp, excluding its LF or CRLF terminator.
type grepLine struct {
	br      *bufio.Reader
	preview []byte
	done    bool
	err     error
}

func (l *grepLine) ReadRune() (rune, int, error) {
	if l.done {
		return 0, 0, io.EOF
	}
	r, n, err := l.br.ReadRune()
	if r == '\r' {
		next, peekErr := l.br.Peek(1)
		if peekErr == io.EOF || len(next) > 0 && next[0] == '\n' {
			if len(next) > 0 {
				l.br.Discard(1)
			}
			r = '\n'
		}
	}
	if err != nil || r == '\n' {
		l.done = true
		if err != io.EOF {
			l.err = err
		}
		return 0, 0, io.EOF
	}
	if len(l.preview) <= grepMaxLineLen {
		l.preview = utf8.AppendRune(l.preview, r)
	}
	return r, n, nil
}

func containsNul(b []byte) bool {
	for _, c := range b {
		if c == 0 {
			return true
		}
	}
	return false
}
