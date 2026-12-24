package tools

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DescribeCall supplies the same approval details to CLI and TUI.
func DescribeCall(tool string, args json.RawMessage) string {
	switch tool {
	case "bash":
		var a bashArgs
		if json.Unmarshal(args, &a) == nil {
			if a.Command != "" {
				if a.Background {
					return "[background job]\n" + a.Command
				}
				return a.Command
			}
			switch a.Action {
			case "list":
				return "list background jobs in this session"
			case "stop":
				return fmt.Sprintf("stop background job %q", a.JobID)
			}
			if a.Action == "output" && a.JobID != "" {
				if a.WaitSeconds == nil || *a.WaitSeconds == 0 {
					return fmt.Sprintf("read output for %q immediately", a.JobID)
				}
				return fmt.Sprintf("read output for %q (wait up to %ds)", a.JobID, *a.WaitSeconds)
			}
		}
	case "write":
		path, content, err := ParseWriteArgs(args)
		if err == nil {
			return describeFileChange(path, "", content, false, true)
		}
	case "edit":
		var a editArgs
		if json.Unmarshal(args, &a) == nil && a.Path != "" {
			oldText, newText := "", ""
			if a.NewString != nil {
				oldText, newText = a.OldString, *a.NewString
			}
			return describeFileChange(a.Path, oldText, newText, a.ReplaceAll, false)
		}
	case "web":
		if a, err := parseWebArgs(args); err == nil {
			if a.Discover {
				return "list web search sources"
			}
			if a.Save && a.URL != "" {
				return "save file to web cache: " + a.URL
			}
			if a.Query != "" {
				return "search the web for: " + shortRunes(a.Query, 120)
			}
			if a.URL != "" {
				return "fetch page: " + a.URL
			}
			if a.FetchRef != "" {
				return "fetch result: " + a.FetchRef
			}
		}
	}
	return "act"
}

func shortRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// Approval caps: the dialog paginates, but an unbounded write would still
// drown the decision. Stats stay exact; bodies are capped with an omission
// count so trust never depends on reading every line.
const (
	permMaxLines = 60
	permMaxChars = 4000
)

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

func capPermText(s string) (string, int) {
	lines := strings.Split(s, "\n")
	omitted := 0
	if len(lines) > permMaxLines {
		omitted = len(lines) - permMaxLines
		lines = lines[:permMaxLines]
		s = strings.Join(lines, "\n")
	}
	if len(s) > permMaxChars {
		cut := s[:permMaxChars]
		if i := strings.LastIndex(cut, "\n"); i >= 0 {
			cut = cut[:i]
		}
		omitted += countLines(s[len(cut):])
		s = cut
	}
	return s, omitted
}

// describeFileChange renders the approval text for edit/write as a
// risk-first header plus capped removed/added blocks. The TUI parses the
// --- removed / +++ added sections back into a brick/accent diff; older
// Exact text:/Replacement: bodies still parse via fallback.
func describeFileChange(path, oldText, newText string, replaceAll, fullOverwrite bool) string {
	oldN, newN := countLines(oldText), countLines(newText)
	var b strings.Builder
	if fullOverwrite {
		fmt.Fprintf(&b, "write %s +%d", path, newN)
	} else {
		fmt.Fprintf(&b, "modify %s —%d +%d", path, oldN, newN)
	}
	var flags []string
	if replaceAll {
		flags = append(flags, "replaceAll")
	}
	if fullOverwrite {
		flags = append(flags, "overwrite if present")
		if strings.HasSuffix(newText, "\n") {
			flags = append(flags, "final newline")
			newText = strings.TrimSuffix(newText, "\n")
		}
	}
	if len(flags) > 0 {
		fmt.Fprintf(&b, " [%s]", strings.Join(flags, " · "))
	}
	cappedOld, omitOld := capPermText(oldText)
	cappedNew, omitNew := capPermText(newText)
	b.WriteString("\n--- removed\n")
	b.WriteString(cappedOld)
	b.WriteString("\n+++ added\n")
	b.WriteString(cappedNew)
	if omitOld+omitNew > 0 {
		fmt.Fprintf(&b, "\n… +%d lines omitted", omitOld+omitNew)
	}
	return b.String()
}
