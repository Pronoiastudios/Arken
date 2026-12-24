package tui

import (
	"github.com/charmbracelet/x/ansi"
	"strings"
)

func isBlankVisualLine(s string) bool { return isBlankSourceLine(ansi.Strip(s)) }
func isBlankSourceLine(s string) bool { return strings.TrimSpace(s) == "" }

// Rendered blank lines may contain ANSI styles and full-width padding.
func trimBlockEdges(s string) string { return trimBlankLines(s, isBlankVisualLine) }

// Source edges must be trimmed before adding nonblank rendered prefixes.
func trimSourceEdges(s string) string { return trimBlankLines(s, isBlankSourceLine) }

func trimBlankLines(s string, blank func(string) bool) string {
	lines := strings.Split(s, "\n")
	start, end := 0, len(lines)
	for start < end && blank(lines[start]) {
		start++
	}
	for end > start && blank(lines[end-1]) {
		end--
	}
	return strings.Join(lines[start:end], "\n")
}
