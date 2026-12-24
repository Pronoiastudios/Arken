package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type editArgs struct {
	Path       string  `json:"path"`
	OldString  string  `json:"oldString"`
	NewString  *string `json:"newString"`
	ReplaceAll bool    `json:"replaceAll,omitempty"`
}

const editMatchGuidance = "To change just one match, include enough nearby text in oldString to identify it. Keep that text in newString too. Use replaceAll to change every match."

func EditTool() Tool {
	return Tool{
		Name: "edit",
		Description: "Replace an exact string inside an existing text file (input and result up to 16 MiB). " +
			editMatchGuidance,
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path":       {"type": "string",  "description": "Path to the file to edit"},
				"oldString":  {"type": "string",  "description": "Exact text to find (must appear exactly once unless replaceAll)"},
				"newString":  {"type": "string",  "description": "Replacement text (may be empty to delete)"},
				"replaceAll": {"type": "boolean", "description": "Replace every occurrence instead of requiring a unique match"}
			},
			"required": ["path", "oldString", "newString"]
		}`),
		Run: runEdit,
	}
}

func runEdit(ctx context.Context, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var a editArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	if strings.TrimSpace(a.Path) == "" {
		return "", errors.New("path is required")
	}
	if a.OldString == "" {
		return "", errors.New("oldString is required and must not be empty")
	}
	if a.NewString == nil {
		return "", errors.New("newString is required (use an empty string to delete)")
	}
	a.Path = absPath(a.Path)
	resolved, err := filepath.EvalSymlinks(a.Path)
	if err != nil {
		return "", err
	}
	a.Path = resolved
	if root, blocked := protectedRoot(a.Path); blocked {
		return "", fmt.Errorf("edit refuses to touch %s (protected path)", root)
	}
	f, info, err := openRegular(a.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no such file: %s", a.Path)
		}
		return "", err
	}
	defer f.Close()
	const maxEditBytes = 16 << 20
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx, f}, maxEditBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxEditBytes {
		return "", errors.New("file exceeds the 16 MiB edit limit; use a deliberate shell operation")
	}
	content := string(data)
	count := strings.Count(content, a.OldString)
	switch {
	case count == 0:
		return "", fmt.Errorf("the text to replace was not found in %s — read the file again and copy the exact text, including whitespace", a.Path)
	case count > 1 && !a.ReplaceAll:
		return "", errors.New(editAmbiguityError(a.Path, content, a.OldString, count))
	}

	if len(*a.NewString) > len(a.OldString) && count > (maxEditBytes-len(content))/(len(*a.NewString)-len(a.OldString)) {
		return "", errors.New("replacement exceeds the 16 MiB edit limit")
	}
	updated := strings.ReplaceAll(content, a.OldString, *a.NewString)
	if err := writeFileAtomicContext(ctx, a.Path, []byte(updated), info.Mode().Perm()); err != nil {
		return "", fmt.Errorf("could not write %s: %w", a.Path, err)
	}
	return fmt.Sprintf("replaced %d occurrence(s) in %s", count, a.Path), nil
}

// editAmbiguityError reports the first few match locations so one edit
// round-trip disambiguates without an extra grep. Previews are verbatim
// (indentation preserved) but clipped preview-only lines: read the file for
// exact text before copying into oldString.
func editAmbiguityError(path, content, oldString string, count int) string {
	const maxShown = 5
	shown := min(count, maxShown)
	var b strings.Builder
	fmt.Fprintf(&b, "%d matches found in %s. %s\n", count, path, editMatchGuidance)
	fmt.Fprintf(&b, "first %d of %d matches (preview-only, read file for exact text):", shown, count)
	off := 0
	for i := 0; i < shown; i++ {
		idx := strings.Index(content[off:], oldString)
		if idx < 0 {
			break
		}
		abs := off + idx
		off = abs + len(oldString)
		// Empty oldString is rejected earlier; guard the advance anyway.
		if len(oldString) == 0 {
			off = abs + 1
		}
		lineNo := strings.Count(content[:abs], "\n") + 1
		start := strings.LastIndexByte(content[:abs], '\n') + 1
		endRel := strings.IndexByte(content[abs:], '\n')
		end := len(content)
		if endRel >= 0 {
			end = abs + endRel
		}
		preview := clipEditPreview(content[start:end])
		fmt.Fprintf(&b, "\n%s:%d: %s", path, lineNo, preview)
	}
	return b.String()
}

// clipEditPreview truncates a preview line to the shared grep budget without
// splitting a UTF-8 sequence. Verbatim: no whitespace trimming.
func clipEditPreview(line string) string {
	if len(line) <= grepMaxLineLen {
		return line
	}
	end := grepMaxLineLen
	for end > 0 && !utf8.RuneStart(line[end]) {
		end--
	}
	return line[:end] + " [...line truncated]"
}
