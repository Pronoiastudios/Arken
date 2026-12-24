package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"harness/tools"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// permFileChange is the risk-first model for edit/write approvals: what
// file, how much, how dangerous — then the capped removed/added blocks.
// Stats stay exact even when bodies are capped.
type permFileChange struct {
	verb          string // "Edit" or "Write"
	path          string
	oldTotal      int
	newTotal      int
	oldLines      []string
	newLines      []string
	replaceAll    bool
	fullOverwrite bool
	finalNewline  bool
	omitted       int
}

// permChangeForDialog prefers structured args (no marker collisions with
// code content) and falls back to parsing the approval text so old events,
// goldens and tests without args still render as a diff.
func permChangeForDialog(tool string, args json.RawMessage, text string) (*permFileChange, bool) {
	if c, ok := permChangeFromArgs(tool, args); ok {
		return c, true
	}
	return parsePermText(tool, text)
}

func permChangeFromArgs(tool string, args json.RawMessage) (*permFileChange, bool) {
	if tool == "write" {
		path, content, err := tools.ParseWriteArgs(args)
		if err != nil {
			return nil, false
		}
		return buildPermChange(tool, path, "", content, false, true), true
	}
	if tool != "edit" {
		return nil, false
	}
	var a struct {
		Path       string  `json:"path"`
		OldString  string  `json:"oldString"`
		NewString  *string `json:"newString"`
		ReplaceAll bool    `json:"replaceAll"`
	}
	if json.Unmarshal(args, &a) != nil || a.Path == "" || a.NewString == nil {
		return nil, false
	}
	return buildPermChange(tool, a.Path, a.OldString, *a.NewString, a.ReplaceAll, false), true
}

func buildPermChange(tool, path, oldText, newText string, replaceAll, fullOverwrite bool) *permFileChange {
	verb := "Edit"
	if tool == "write" {
		verb = "Write"
	}
	oldTotal := permCountLines(oldText)
	newTotal := permCountLines(newText)
	finalNewline := tool == "write" && strings.HasSuffix(newText, "\n")
	if finalNewline {
		newText = strings.TrimSuffix(newText, "\n")
	}
	oldCapped, omitOld := permCapLines(oldText)
	newCapped, omitNew := permCapLines(newText)
	newLines := permSplitLines(newCapped)
	if finalNewline && newText == "" {
		newLines = []string{""}
	}
	return &permFileChange{
		verb:          verb,
		path:          path,
		oldTotal:      oldTotal,
		newTotal:      newTotal,
		oldLines:      permSplitLines(oldCapped),
		newLines:      newLines,
		replaceAll:    replaceAll,
		fullOverwrite: fullOverwrite,
		finalNewline:  finalNewline,
		omitted:       omitOld + omitNew,
	}
}

// permCapLines mirrors tools capPermText so arg-backed rendering caps the
// same way as the approval text. Keep the two in sync.
func permCapLines(s string) (string, int) {
	const maxLines = 60
	const maxChars = 4000
	lines := strings.Split(s, "\n")
	omitted := 0
	if len(lines) > maxLines {
		omitted = len(lines) - maxLines
		lines = lines[:maxLines]
		s = strings.Join(lines, "\n")
	}
	if len(s) > maxChars {
		cut := s[:maxChars]
		if i := strings.LastIndex(cut, "\n"); i >= 0 {
			cut = cut[:i]
		}
		omitted += permCountLines(s[len(cut):])
		s = cut
	}
	return s, omitted
}

func permCountLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

func permSplitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// Parse current write/edit previews and the older modify headers and bodies.
func parsePermText(tool, text string) (*permFileChange, bool) {
	if tool != "edit" && tool != "write" {
		return nil, false
	}
	verb := "Edit"
	if tool == "write" {
		verb = "Write"
	}
	lines := strings.Split(text, "\n")
	header, modify := strings.CutPrefix(lines[0], "modify ")
	c := &permFileChange{verb: verb}
	if !modify {
		writeHeader, ok := strings.CutPrefix(lines[0], "write ")
		i := strings.LastIndex(writeHeader, " +")
		if tool != "write" || !ok || i < 0 {
			return nil, false
		}
		c.path = writeHeader[:i]
		flags := writeHeader[i+2:]
		if _, err := fmt.Sscanf(flags, "%d", &c.newTotal); err != nil {
			return nil, false
		}
		c.fullOverwrite = true
		c.finalNewline = strings.Contains(flags, "final newline")
	} else if i := strings.LastIndex(header, " —"); i >= 0 {
		c.path = strings.TrimSpace(header[:i])
		rest := header[i+len(" —"):]
		fmt.Sscanf(rest, "%d +%d", &c.oldTotal, &c.newTotal)
		if strings.Contains(lines[0], "replaceAll") {
			c.replaceAll = true
		}
		if strings.Contains(lines[0], "full overwrite") {
			c.fullOverwrite = true
		}
		c.finalNewline = tool == "write" && strings.Contains(rest, "final newline")
	} else {
		c.path = strings.TrimSpace(header)
	}
	body := "\n" + strings.Join(lines[1:], "\n")
	if old, added, ok := strings.Cut(body, "\n--- removed\n"); ok {
		_ = old
		rest := added
		oldBody, newBody := "", rest
		if i := strings.Index(rest, "\n+++ added\n"); i >= 0 {
			oldBody = rest[:i]
			newBody = rest[i+len("\n+++ added\n"):]
		}
		if idx := strings.LastIndex(newBody, "\n… +"); idx >= 0 {
			tail := newBody[idx+len("\n… +"):]
			if n, err := strconv.Atoi(strings.Fields(tail)[0]); err == nil {
				c.omitted = n
			}
			newBody = newBody[:idx]
		}
		c.oldLines = permSplitLines(oldBody)
		c.newLines = permSplitLines(newBody)
		if c.path == "" {
			return nil, false
		}
		// Stats in the header are authoritative (bodies may be capped).
		// When the header lacks counts (legacy), derive them here.
		if c.oldTotal == 0 && c.newTotal == 0 {
			c.oldTotal = len(c.oldLines)
			c.newTotal = len(c.newLines)
		}
		return c, true
	}
	// Legacy: full replacement dump.
	if strings.Contains(body, "Full replacement content:\n") {
		_, newBody, _ := strings.Cut(body, "Full replacement content:\n")
		c.fullOverwrite = true
		c.oldLines = nil
		c.newLines = permSplitLines(newBody)
		c.oldTotal, c.newTotal = 0, len(c.newLines)
		return c, true
	}
	// Legacy: Exact text / Replacement dump.
	if strings.Contains(body, "Exact text:\n") && strings.Contains(body, "\nReplacement:\n") {
		_, afterExact, _ := strings.Cut(body, "Exact text:\n")
		oldBody, newBody, _ := strings.Cut(afterExact, "\nReplacement:\n")
		if strings.Contains(lines[0], "modify ") || len(lines) > 1 {
			for _, l := range lines[1:] {
				if strings.Contains(l, "Replace all: true") {
					c.replaceAll = true
				}
			}
		}
		c.oldLines = permSplitLines(oldBody)
		c.newLines = permSplitLines(newBody)
		c.oldTotal, c.newTotal = len(c.oldLines), len(c.newLines)
		return c, true
	}
	// Header-only ("modify <path>"): still worth a risk header.
	if c.path != "" {
		return c, true
	}
	return nil, false
}

func permVerbLabel(tool string, change *permFileChange) string {
	if change != nil {
		return change.verb
	}
	if tool == "write" {
		return "Write"
	}
	if tool == "edit" {
		return "Edit"
	}
	if tool == "" {
		return "run"
	}
	return tool
}

// permHeaderRow shows the operation, complete path, counts and warnings.
// Long paths wrap onto additional paged rows.
func permHeaderRow(change *permFileChange, width int) string {
	if change == nil {
		return text.Copy().Bold(true).Render("run")
	}
	verb := amber.Copy().Bold(true).Render("! " + change.verb)
	stats := permRemoved.Render(fmt.Sprintf("—%d", change.oldTotal)) +
		" " + permAdded.Render(fmt.Sprintf("+%d", change.newTotal))
	var badges []string
	if change.replaceAll {
		badges = append(badges, amber.Render("[replaceAll]"))
	}
	if change.fullOverwrite {
		stats = permAdded.Render(fmt.Sprintf("+%d", change.newTotal))
		badges = append(badges, amber.Copy().Bold(true).Render("[overwrite if present]"))
	}
	// Keep short paths inline. A long destination must be readable in
	// full through the same pagination as the diff.
	path := change.path
	if strings.TrimSpace(path) != path || permissionText(path) != path || strings.ContainsAny(path, "\n\\\"") {
		path = strconv.Quote(path)
	}
	suffix := "  " + stats
	if len(badges) > 0 {
		suffix += "  " + strings.Join(badges, " ")
	}
	if lipgloss.Width(verb)+2+lipgloss.Width(path)+lipgloss.Width(suffix) <= width {
		return verb + "  " + text.Copy().Bold(true).Render(path) + suffix
	}
	return ansi.Hardwrap(verb+suffix, width, true) + "\n" + text.Copy().Bold(true).Render(ansi.Hardwrap(path, width, true))
}

// permDiffRows renders capped -/+ lines. Removed stays Payne's grey ghost;
// added gains syntax highlighting (foreground colors on a
// light-ink base) for both Edit and Write. Callers wrap+paginate; each
// returned row already fits width (prefix-aware) with foreground-only
// inks so no string-length background pills appear.
func permDiffRows(change *permFileChange, width int) []string {
	if change == nil {
		return nil
	}
	inner := max(8, width-2)
	var rows []string
	if change.finalNewline {
		rows = append(rows, dim.Render("Final newline present"))
	}
	for _, l := range change.oldLines {
		rows = append(rows, wrapPermCode(l, "- ", permRemoved, inner)...)
	}
	if highlighted, ok := tryHighlightPermNew(change.path, change.newLines); ok {
		for _, hl := range highlighted {
			rows = append(rows, wrapPermHighlighted(hl, "+ ", inner)...)
		}
	} else {
		for _, l := range change.newLines {
			rows = append(rows, wrapPermCode(l, "+ ", permAdded, inner)...)
		}
	}
	if change.omitted > 0 {
		rows = append(rows, dim.Render(fmt.Sprintf("… +%d lines omitted", change.omitted)))
	}
	if len(rows) == 0 {
		rows = append(rows, dim.Render("(no content preview)"))
	}
	return rows
}

func wrapPermCode(line, prefix string, style lipgloss.Style, width int) []string {
	plain := permissionText(line)
	// Preserve empty lines as a bare prefix so the diff keeps its shape.
	if strings.TrimSpace(plain) == "" {
		return []string{style.Render(prefix + " ")}
	}
	wrapped := strings.Split(ansi.Hardwrap(plain, max(1, width-lipgloss.Width(prefix)), true), "\n")
	out := make([]string, 0, len(wrapped))
	for _, w := range wrapped {
		out = append(out, style.Render(prefix+w))
		prefix = "  " // Continuation of the same source line.
	}
	return out
}

// permGenericRows is the non-diff fallback (bash/web): sanitized,
// hardwrapped, no full-bleed background.
func permGenericRows(tool, txt string, width int) []string {
	body := strings.TrimSpace(permissionText(txt))
	if body == "" {
		body = "act"
	}
	if tool == "bash" {
		// Keep the full command (audit contract) but wrapped.
		wrapped := strings.Split(ansi.Hardwrap(highlightBash(body), max(1, width), true), "\n")
		rows := make([]string, 0, len(wrapped)+1)
		rows = append(rows, dim.Render("$"))
		for _, w := range wrapped {
			rows = append(rows, "  "+w+"\x1b[0m")
		}
		return rows
	}
	return permPlainRows(body, width)
}

func permPlainRows(body string, width int) []string {
	wrapped := strings.Split(ansi.Hardwrap(body, max(1, width), true), "\n")
	rows := make([]string, 0, len(wrapped))
	for _, w := range wrapped {
		rows = append(rows, "  "+text.Render(w))
	}
	return rows
}
