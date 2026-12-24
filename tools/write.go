package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type writeArgs struct {
	Path               string  `json:"path"`
	Content            *string `json:"content"`
	EnsureFinalNewline bool    `json:"ensureFinalNewline"`
}

func WriteTool() Tool {
	return Tool{
		Name:        "write",
		Description: "Create a file or overwrite it with the given content. Set ensureFinalNewline=true when the user asks for a final newline. The result reports whether the file ends in LF. Parent directories are created if needed. Overwriting replaces the whole file — prefer edit for small changes to an existing file.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path":               {"type": "string", "description": "Path to the file"},
				"content":            {"type": "string", "description": "Full replacement content, including any literal newlines. An empty string writes an empty file unless ensureFinalNewline is true."},
				"ensureFinalNewline": {"type": "boolean", "description": "Append one LF if content does not already end in LF. Set true when a trailing newline is requested. Default false writes the content exactly."}
			},
			"required": ["path", "content"]
		}`),
		Run: runWrite,
	}
}

// ParseWriteArgs returns the effective content for execution and approval.
func ParseWriteArgs(raw json.RawMessage) (path, content string, err error) {
	var a writeArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", "", fmt.Errorf("bad arguments: %w", err)
	}
	if strings.TrimSpace(a.Path) == "" {
		return "", "", errors.New("path is required")
	}
	if a.Content == nil {
		return "", "", errors.New("content is required (use an empty string to write an empty file)")
	}
	content = *a.Content
	if a.EnsureFinalNewline && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return a.Path, content, nil
}

func runWrite(ctx context.Context, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, content, err := ParseWriteArgs(raw)
	if err != nil {
		return "", err
	}
	path = absPath(path)
	// Preserve a symlink and update the same target read follows. Refuse dangling links.
	if _, err := os.Lstat(path); err == nil {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		path = resolved
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if root, blocked := protectedRoot(path); blocked {
		return "", fmt.Errorf("write refuses to touch %s (protected path)", root)
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("cannot write non-regular file: %s", path)
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ensureParentDir(path); err != nil {
		return "", err
	}
	if err := writeFileAtomicContext(ctx, path, []byte(content), mode); err != nil {
		return "", fmt.Errorf("could not write %s: %w", path, err)
	}
	return fmt.Sprintf("wrote %d bytes to %s (final_newline=%t)", len(content), path, strings.HasSuffix(content, "\n")), nil
}
