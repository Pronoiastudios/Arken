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

// Canonicalization resolves path aliases, not inode/hard-link aliases. The
// EvalSymlinks -> protectedRoot -> open sequence does not pin directories against
// a concurrent process swapping them; see docs/DESIGN.md for the path-based boundary.
func canonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(absPath(path))
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	cur := abs
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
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

func protectedRoot(path string) (string, bool) {
	protectedState.mu.RLock()
	defer protectedState.mu.RUnlock()
	if protectedState.err != nil {
		return "unavailable protection: " + protectedState.err.Error(), true
	}
	resolved, err := canonicalPath(path)
	if err != nil {
		return "unresolvable path: " + path, true
	}
	for _, root := range protectedState.roots {
		if resolved == root || strings.HasPrefix(resolved, strings.TrimRight(root, string(filepath.Separator))+string(filepath.Separator)) {
			return root, true
		}
	}
	return "", false
}

// IsPathProtected exposes the same canonical hard floor used by the model
// tools to user-facing discovery surfaces. Callers must prune a protected
// directory rather than walking it and filtering the results afterward.
func IsPathProtected(path string) (root string, blocked bool) {
	return protectedRoot(path)
}

func protectedRoots() ([]string, error) {
	protectedState.mu.RLock()
	defer protectedState.mu.RUnlock()
	roots := make([]string, len(protectedState.roots))
	copy(roots, protectedState.roots)
	return roots, protectedState.err
}
