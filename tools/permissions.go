package tools

import (
	"encoding/json"
	"fmt"
)

// GatedTools names tools that ask the user before acting, with a predicate
// over the call arguments. Plain web searches go straight through — only
// fetches (network traffic plus a possible file on disk) ask.
var GatedTools = map[string]func(json.RawMessage) bool{
	"bash":  alwaysGate,
	"edit":  alwaysGate,
	"write": alwaysGate,
	"web":   webNeedsGate,
}

func alwaysGate(json.RawMessage) bool { return true }

func webNeedsGate(args json.RawMessage) bool {
	a, err := parseWebArgs(args)
	return err != nil || a.URL != "" || a.FetchRef != ""
}

func needsGate(tool string, args json.RawMessage) bool {
	pred, ok := GatedTools[tool]
	return ok && pred(args)
}

var flooredPathTools = map[string]bool{
	"vision": true, "read": true, "edit": true, "write": true, "grep": true,
}

func PathFloor(protected []string) FloorFunc {
	setProtectedRoots(protected)
	return func(tool string, args json.RawMessage) (blocked bool, reason string) {
		// Glob prunes protected matches during traversal. A broken
		// configuration is an error even before traversal can begin.
		if tool == "glob" {
			if err := protectionError(); err != nil {
				return true, fmt.Sprintf("glob unavailable: %v", err)
			}
			return false, ""
		}
		if !flooredPathTools[tool] {
			return false, ""
		}
		var a struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(args, &a) != nil {
			return false, ""
		}
		raw := a.Path
		if raw == "" {
			raw = execDir()
		}
		if root, blocked := protectedRoot(raw); blocked {
			return true, fmt.Sprintf("%s refuses to touch %s (protected path)", tool, root)
		}
		return false, ""
	}
}
