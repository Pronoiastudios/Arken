package tui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"harness/session"
)

func exportSuggestion(title, sessID string) string {
	var slug []rune
	dash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			slug = append(slug, r)
			dash = false
		case len(slug) > 0 && !dash:
			slug = append(slug, '-')
			dash = true
		}
		if len(slug) >= 40 {
			break
		}
	}
	name := strings.Trim(string(slug), "-")
	if name == "" {
		name = sessID
		if len(name) > 8 {
			name = name[:8]
		}
	}
	if name == "" {
		name = "conversation"
	}
	return "arken-" + name + ".md"
}

// resolveExportPath accepts a destination explicitly chosen by the user.
// Export is exempt from model-tool path protection (docs/DESIGN.md, Tools and permissions);
// it still refuses overwrites and creates private files.
func resolveExportPath(cwd, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("export path is empty")
	}
	if value == "~" || strings.HasPrefix(value, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("could not resolve home directory: %w", err)
		}
		if value == "~" {
			value = home
		} else {
			value = filepath.Join(home, strings.TrimPrefix(value, "~/"))
		}
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(cwd, value)
	}
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("could not resolve export path: %w", err)
	}
	if filepath.Ext(abs) == "" {
		abs += ".md"
	}
	return filepath.Clean(abs), nil
}

func prepareExport(store *session.Store, sessID, cwd, value string) (string, []byte, error) {
	path, err := resolveExportPath(cwd, value)
	if err != nil {
		return "", nil, err
	}
	tr, err := store.Load(sessID)
	if err != nil {
		return "", nil, err
	}
	markdown, err := exportMarkdown(tr)
	if err != nil {
		return "", nil, err
	}
	return path, []byte(markdown), nil
}

func writeExport(path string, data []byte) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("export refused to overwrite existing file %s", path)
		}
		return fmt.Errorf("could not create export %s: %w", path, err)
	}
	complete := false
	defer func() {
		if closeErr := f.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("could not close export: %w", closeErr)
		}
		if !complete || err != nil {
			_ = os.Remove(path)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return fmt.Errorf("could not write export: %w", err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("could not flush export: %w", err)
	}
	complete = true
	return nil
}

func exportMarkdown(tr *session.Transcript) (string, error) {
	path, err := tr.PathToLeaf()
	if err != nil {
		return "", err
	}
	title := strings.TrimSpace(firstLine(tr.Header.Title))
	if title == "" {
		title = "Arken conversation"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "# %s\n\n", title)
	out.WriteString("_Active branch exported from Arken._\n\n")
	if tr.Header.Model != "" {
		fmt.Fprintf(&out, "- Model: `%s`\n", tr.Header.Model)
	}
	if tr.Header.ID != "" {
		fmt.Fprintf(&out, "- Session: `%s`\n", tr.Header.ID)
	}
	if tr.Header.Model != "" || tr.Header.ID != "" {
		out.WriteString("\n")
	}

	toolNames := map[string]string{}
	turns := 0
	for _, entry := range path {
		switch entry.Type {
		case session.EntryMessage:
			if entry.Message == nil {
				continue
			}
			message := entry.Message
			switch message.Role {
			case "user":
				turns++
				writeExportSection(&out, "You", message.Text)
			case "assistant":
				if strings.TrimSpace(message.Text) != "" {
					turns++
					writeExportSection(&out, "Assistant", message.Text)
				}
				for _, call := range message.ToolCalls {
					toolNames[call.ID] = call.Name
					fmt.Fprintf(&out, "### Tool: `%s`\n\n", call.Name)
					if len(call.Arguments) > 0 {
						out.WriteString(markdownFence(prettyJSON(call.Arguments), "json"))
					}
				}
			case "toolResult":
				name := toolNames[message.ToolCallID]
				if name == "" {
					name = "result"
				}
				status := ""
				if message.IsError {
					status = " (error)"
				}
				fmt.Fprintf(&out, "### Tool result: `%s`%s\n\n", name, status)
				out.WriteString(markdownFence(message.Text, "text"))
			}
			if len(message.Images) > 0 {
				out.WriteString("Attachments:\n\n")
				for _, image := range message.Images {
					fmt.Fprintf(&out, "- `%s`\n", strings.ReplaceAll(image, "`", "\\`"))
				}
				out.WriteString("\n")
			}
		case session.EntryCompaction:
			if strings.TrimSpace(entry.Summary) != "" {
				out.WriteString("### Compacted context\n\n")
				out.WriteString(markdownQuote(entry.Summary))
			}
		case session.EntryBranchSummary:
			if strings.TrimSpace(entry.Summary) != "" {
				out.WriteString("### Branch context\n\n")
				out.WriteString(markdownQuote(entry.Summary))
			}
		case session.EntryCustomMessage:
			if entry.Display && strings.TrimSpace(entry.Content) != "" {
				writeExportSection(&out, "Arken", entry.Content)
			}
		case session.EntryModelChange:
			if entry.Model != "" {
				fmt.Fprintf(&out, "_Model changed to `%s`._\n\n", entry.Model)
			}
		case session.EntryReasoningChange:
			label := entry.Effort
			if label == "" {
				label = "default"
			}
			fmt.Fprintf(&out, "_Reasoning effort set to `%s`._\n\n", label)
		}
	}
	if turns == 0 {
		out.WriteString("_No conversation turns yet._\n")
	}
	return out.String(), nil
}

func writeExportSection(out *strings.Builder, heading, body string) {
	fmt.Fprintf(out, "## %s\n\n", heading)
	out.WriteString(body)
	out.WriteString("\n\n")
}

func prettyJSON(raw json.RawMessage) string {
	var out bytes.Buffer
	if json.Indent(&out, raw, "", "  ") == nil {
		return out.String()
	}
	return string(raw)
}

func markdownFence(body, language string) string {
	body = strings.TrimRight(body, "\n")
	longest := 0
	for _, part := range strings.FieldsFunc(body, func(r rune) bool { return r != '`' }) {
		if len(part) > longest {
			longest = len(part)
		}
	}
	if longest < 3 {
		longest = 3
	} else {
		longest++
	}
	fence := strings.Repeat("`", longest)
	return fence + language + "\n" + body + "\n" + fence + "\n\n"
}

func markdownQuote(value string) string {
	lines := strings.Split(strings.TrimSpace(value), "\n")
	for i := range lines {
		lines[i] = "> " + lines[i]
	}
	return strings.Join(lines, "\n") + "\n\n"
}
