package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var execState struct {
	mu  sync.RWMutex
	dir string
}

var protectedState struct {
	mu    sync.RWMutex
	roots []string
	err   error
}

func (r *Registry) SetDir(dir string) {
	execState.mu.Lock()
	defer execState.mu.Unlock()
	execState.dir = dir
}

func execDir() string {
	execState.mu.RLock()
	defer execState.mu.RUnlock()
	if execState.dir == "" {
		return "."
	}
	return execState.dir
}

func absPath(p string) string {
	if p == "" {
		return p
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(execDir(), p)
}

// Canonicalization resolves path aliases, not inode/hard-link aliases.
// Check and open are separate operations. See docs/DESIGN.md for the
// path-based boundary against concurrent replacements.
func canonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(absPath(path))
	if err != nil {
		return "", err
	}
	// Follow links even when their final target doesn't exist yet. Resolve
	// ".." in link text only after following any preceding links.
	cur := "/"
	parts := strings.Split(abs, "/")
	links := 0
	for len(parts) != 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		info, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) || (err == nil && info.Mode()&os.ModeSymlink == 0) {
			cur = next
			continue
		}
		if err != nil {
			return "", err
		}
		links++
		if links > 40 {
			return "", fmt.Errorf("too many symbolic links in %s", path)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			cur = "/"
		}
		parts = append(strings.Split(target, "/"), parts...)
	}
	return cur, nil
}

func underRoot(path, root string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

func setProtectedRoots(paths []string) {
	roots := make([]string, 0, len(paths))
	var failures []error
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		resolved, err := canonicalPath(path)
		if err == nil {
			roots = append(roots, resolved)
		} else {
			failures = append(failures, fmt.Errorf("cannot resolve protected path %s: %w", path, err))
		}
	}
	protectedState.mu.Lock()
	protectedState.roots = roots
	protectedState.err = errors.Join(failures...)
	protectedState.mu.Unlock()
}

// PathCheck distinguishes a deliberate exclusion from a failed check.
// Both block access. Searches silently prune only deliberate exclusions.
type PathCheck struct {
	root string
	Err  error
}

func (c PathCheck) Blocked() bool { return c.root != "" || c.Err != nil }

func CheckPath(path string) PathCheck {
	protectedState.mu.RLock()
	defer protectedState.mu.RUnlock()
	if protectedState.err != nil {
		return PathCheck{Err: fmt.Errorf("unavailable protection: %w", protectedState.err)}
	}
	resolved, err := canonicalPath(path)
	if err != nil {
		return PathCheck{Err: fmt.Errorf("cannot resolve path %s", path)}
	}
	for _, root := range protectedState.roots {
		if underRoot(resolved, root) {
			return PathCheck{root: root}
		}
	}
	return PathCheck{}
}

// Apply the same refusal before approval and immediately before use.
func checkFileAccess(tool, path string) error {
	check := CheckPath(path)
	if check.Err != nil {
		return fmt.Errorf("%s unavailable: %w", tool, check.Err)
	}
	if check.root != "" {
		return fmt.Errorf("%s refuses to touch %s (protected path)", tool, check.root)
	}
	return nil
}

func protectionError() error {
	protectedState.mu.RLock()
	defer protectedState.mu.RUnlock()
	return protectedState.err
}

func protectedRoots() ([]string, error) {
	protectedState.mu.RLock()
	defer protectedState.mu.RUnlock()
	roots := make([]string, len(protectedState.roots))
	copy(roots, protectedState.roots)
	return roots, protectedState.err
}
