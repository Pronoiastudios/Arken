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
				desc := fmt.Sprintf("read output for %q", a.JobID)
				if a.Offset != nil {
					desc += fmt.Sprintf(" from byte %d", *a.Offset)
				}
				if a.TailLines != nil {
					desc += fmt.Sprintf(" (last %d lines)", *a.TailLines)
				}
				if a.WaitSeconds == nil || *a.WaitSeconds == 0 {
					return desc + " immediately"
				}
				return desc + fmt.Sprintf(" (wait up to %ds)", *a.WaitSeconds)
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
	permMaxBytes = 4000
)

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

// PermissionLines counts physical lines once. A clipped first line is
// visibly marked and only completely hidden lines count as omitted.
func PermissionLines(s string) (lines []string, omitted int) {
	total := countLines(s)
	if total == 0 {
		return nil, 0
	}
	left := permMaxBytes
	for line := range strings.SplitSeq(strings.TrimSuffix(s, "\n"), "\n") {
		if len(lines) == permMaxLines || len(line) > left {
			if len(lines) == 0 {
				lines = append(lines, BytePrefix(line, left-len("…"))+"…")
			}
			break
		}
		lines = append(lines, line)
		left -= len(line) + 1
	}
	return lines, total - len(lines)
}

// describeFileChange renders the approval text for edit/write as a
// risk-first header plus capped removed/added blocks. The TUI parses the
// --- removed / +++ added sections back into a brick/accent diff; older
// Exact text:/Replacement: bodies still parse via fallback.
func describeFileChange(path, oldText, newText string, replaceAll, fullOverwrite bool) string {
	cappedOld, omitOld := PermissionLines(oldText)
	cappedNew, omitNew := PermissionLines(newText)
	oldN, newN := len(cappedOld)+omitOld, len(cappedNew)+omitNew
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
		}
	}
	if !fullOverwrite {
		if strings.HasSuffix(oldText, "\n") {
			flags = append(flags, "match ends in newline")
		}
		if strings.HasSuffix(newText, "\n") {
			flags = append(flags, "replacement ends in newline")
		}
	}
	if len(flags) > 0 {
		fmt.Fprintf(&b, " [%s]", strings.Join(flags, " · "))
	}
	b.WriteString("\n--- removed\n")
	b.WriteString(strings.Join(cappedOld, "\n"))
	b.WriteString("\n+++ added\n")
	b.WriteString(strings.Join(cappedNew, "\n"))
	if omitOld+omitNew > 0 {
		fmt.Fprintf(&b, "\n… +%d lines omitted", omitOld+omitNew)
	}
	return b.String()
}
