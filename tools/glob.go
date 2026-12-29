package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	globMaxResults = 200
	// Emergency hang guard only: exact totals are collected up to this
	// many matches, then reported as "N+". Normal repos never hit it;
	// directory traversal stays pruned (.git/node_modules skip, no dir
	// symlink follow, protected-path prune) and ctx-checked per entry.
	globMaxScan = 100000
)

type globArgs struct {
	Pattern string `json:"pattern"`
}

func GlobTool() Tool {
	return Tool{
		Name:        "glob",
		Description: "Find files by name pattern. Supports * and ? within one path segment and ** to match any number of directories. Relative patterns are matched from the working directory. Broad searches skip .git and node_modules; name one explicitly in the pattern to include it. Shows up to 200 matches; truncated output ends with a [showing 200 of N (more=true) — narrow pattern] footer, clean success carries no footer.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"pattern": {"type": "string", "description": "Glob pattern, e.g. \"src/**/*.go\" or \"*.md\""}
			},
			"required": ["pattern"]
		}`),
		Run: runGlob,
	}
}

func runGlob(ctx context.Context, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var a globArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	if strings.TrimSpace(a.Pattern) == "" {
		return "", errors.New("pattern is required")
	}

	if err := protectionError(); err != nil {
		return "", fmt.Errorf("glob unavailable: %w", err)
	}
	root, segs := splitGlobPattern(a.Pattern)
	for _, seg := range segs {
		if seg != "**" {
			if _, err := filepath.Match(seg, ""); err != nil {
				return "", fmt.Errorf("invalid glob pattern: %w", err)
			}
		}
	}
	base := root
	literalDepth := 0
	for _, seg := range segs {
		if !explicitSeg(seg) {
			break
		}
		base = filepath.Join(base, seg)
		literalDepth++
	}
	w := globWalk{
		root: base, literalDepth: literalDepth, ctx: ctx,
		skipped: map[string]bool{}, seen: map[string]bool{}, visited: map[globVisit]bool{},
	}
	if err := w.walk(root, segs, 0); err != nil {
		return "", err
	}
	out := w.out
	sort.Strings(out)

	note := ""
	if len(w.skipped) > 0 {
		note = fmt.Sprintf("\n[glob incomplete: unreadable paths skipped=%d]", len(w.skipped))
	}
	if len(out) == 0 {
		return "(no matches)" + note, nil
	}
	if len(out) > globMaxResults || w.capped {
		total := fmt.Sprintf("%d", len(out))
		if w.capped {
			total += "+"
		}
		note += fmt.Sprintf("\n[showing %d of %s (more=true) — narrow pattern]", globMaxResults, total)
		out = out[:globMaxResults]
	}
	return strings.Join(out, "\n") + note, nil
}

func splitGlobPattern(pattern string) (root string, segs []string) {
	clean := filepath.Clean(pattern)
	parts := strings.Split(clean, string(filepath.Separator))
	if filepath.IsAbs(clean) {
		root = string(filepath.Separator)
		if len(parts) > 0 && parts[0] == "" {
			parts = parts[1:]
		}
	} else {
		root = execDir()
	}
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		segs = append(segs, p)
	}
	return root, segs
}

// DefaultSkippedDir reports whether broad file discovery skips a directory
// by default. Only noise/performance traps are skipped (.git internals and
// node_modules); every other dot-directory is traversed normally. An
// explicitly named path still works, and protected paths stay hard refusals.
func DefaultSkippedDir(name string) bool {
	return name == ".git" || name == "node_modules"
}

func skippableDir(name string) bool {
	return DefaultSkippedDir(name)
}

// explicitSeg reports whether a non-"**" pattern segment names its match
// literally, opting back into a directory broad traversal would skip.
func explicitSeg(seg string) bool {
	return !strings.ContainsAny(seg, "*?[\\")
}

type globVisit struct {
	path  string
	depth int
}
type globWalk struct {
	root         string
	literalDepth int
	ctx          context.Context
	out          []string
	seen         map[string]bool
	visited      map[globVisit]bool
	capped       bool
	skipped      map[string]bool
}

// Only failures in the literal search root abort the whole search.
// Descendants can appear more than once in a recursive pattern.
func (w *globWalk) skip(path string, required bool) (bool, error) {
	check := CheckPath(path)
	if check.Err != nil {
		if required {
			return true, check.Err
		}
		w.skipped[path] = true
	}
	return check.Blocked(), nil
}

func (w *globWalk) walk(dir string, segs []string, depth int) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if w.capped || w.skipped[dir] || depth >= len(segs) {
		return nil
	}
	visit := globVisit{dir, depth}
	if w.visited[visit] {
		return nil
	}
	w.visited[visit] = true
	if skip, err := w.skip(dir, depth <= w.literalDepth); skip {
		return err
	}
	seg := segs[depth]
	// Literal prefixes support parents and explicitly named symlink directories.
	// Recursive/wildcard traversal never follows directory links.
	if explicitSeg(seg) {
		full := filepath.Join(dir, seg)
		if skip, err := w.skip(full, depth < w.literalDepth); skip {
			return err
		}
		info, err := os.Stat(full)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if depth == len(segs)-1 {
			if info.Mode().IsRegular() {
				w.add(full)
			}
			return nil
		}
		if info.IsDir() {
			return w.walk(full, segs, depth+1)
		}
		return nil
	}
	if seg == "**" && depth+1 < len(segs) {
		if err := w.walk(dir, segs, depth+1); err != nil {
			return err
		}
	}
	if w.capped {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if dir != w.root {
			w.skipped[dir] = true
			return nil
		}
		return err
	}
	for _, e := range entries {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if w.capped {
			break
		}
		full := filepath.Join(dir, e.Name())
		if seg != "**" {
			if ok, _ := filepath.Match(seg, e.Name()); !ok {
				continue
			}
		}
		if skip, _ := w.skip(full, false); skip {
			continue
		}
		if seg == "**" {
			if e.IsDir() && !skippableDir(e.Name()) {
				if err := w.walk(full, segs, depth); err != nil {
					return err
				}
			}
			if !e.IsDir() && depth == len(segs)-1 {
				w.addRegular(full, e)
			}
			continue
		}
		if depth == len(segs)-1 {
			if !e.IsDir() {
				w.addRegular(full, e)
			}
		} else if e.IsDir() && !skippableDir(e.Name()) {
			if err := w.walk(full, segs, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *globWalk) addRegular(path string, e os.DirEntry) {
	if e.Type().IsRegular() {
		w.add(path)
		return
	}
	if e.Type()&os.ModeSymlink != 0 {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			w.add(path)
		}
	}
}
func (w *globWalk) add(path string) {
	if w.capped || w.seen[path] {
		return
	}
	if len(w.out) >= globMaxScan {
		w.capped = true
		return
	}
	w.seen[path] = true
	w.out = append(w.out, path)
}
