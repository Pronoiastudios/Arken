package tui

import (
	"strconv"
	"strings"

	"harness/tools"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// Tool rows share the transcript's layout and source mapping. The inset keeps
// the gutter out of copying and search; -1 marks a decorative section row.
func (m mainScreen) toolBlock(it item) cachedBlock {
	w := m.vp.Width()
	if w < 1 {
		w = 80
	}
	mark, status := "✓", green
	arrow := "▸ "
	exitLabel := ""
	if it.open {
		arrow = "▾ "
	}
	if it.pending {
		mark, status, arrow = "…", dim, "  "
	} else if it.err {
		mark, status = "✗", amber
	} else if it.text == "bash" {
		if exit, ok := tools.BashExitCode(it.result); ok && exit != 0 {
			mark, status = "✗", amber
			exitLabel = "exit " + strconv.Itoa(exit)
		}
	}
	header := dim.Render(arrow) + status.Render(mark) + " " + toolName.Render(singleLineSummary(it.text))
	if exitLabel != "" {
		header += "  " + amber.Render(exitLabel)
	}
	expanded := it.open && !it.pending
	if !expanded {
		if summary := singleLineSummary(it.summary); summary != "" {
			preview := toolSummary.Render(permissionText(summary))
			if it.text == "bash" {
				preview = highlightBash(permissionText(summary))
			}
			header += "  " + preview
		}
		// Web failures often include retry instructions for the model.
		// Keep the full diagnostic with the arguments behind the arrow.
		if it.err && it.text != "web" && it.result != "" {
			detail := strings.TrimPrefix(singleLineSummary(firstLine(it.result)), "error: ")
			header += "  " + amber.Render("— "+detail)
		}
	}
	header = ansi.Truncate(header, w, "…")
	rows := []string{header}
	soft := []bool{false}
	insets := []int{0}
	chrome := func(s string) {
		rows = append(rows, dim.Render(ansi.Truncate(s, w, "")))
		soft = append(soft, false)
		insets = append(insets, -1)
	}
	// Wrap the literal content before adding the gutter, so every continuation
	// aligns and retains its original whitespace and source newline boundaries.
	section := func(label, src string, bash bool) {
		chrome("  ├─ " + label)
		inset := min(4, max(0, w-1))
		prefix := ansi.Truncate("  │ ", inset, "")
		value := permissionText(src)
		if bash {
			value = highlightBash(value)
		} else if label == "arguments" {
			if highlighted, ok := highlightCode(value, permLexerFor("arguments.json"), codeStyle); ok {
				value = highlighted
			}
		} else {
			lines := strings.Split(value, "\n")
			for i := range lines {
				lines[i] = text.Render(lines[i])
			}
			value = strings.Join(lines, "\n")
		}
		for _, line := range strings.Split(value, "\n") {
			for i, piece := range wrapToolLine(line, max(1, w-inset)) {
				rows = append(rows, dim.Render(prefix)+piece)
				soft = append(soft, i > 0)
				insets = append(insets, inset)
			}
		}
	}
	if expanded {
		detail := it.detail
		if detail == "" {
			detail = it.summary
		}
		if detail != "" {
			label := "arguments"
			if it.text == "bash" {
				label = "command"
			}
			section(label, detail, it.text == "bash")
		}
		if it.result != "" {
			section("output", it.result, false)
		} else {
			chrome("  ├─ no output")
		}
		chrome("  ╰─")
	}
	return cachedBlock{
		item: it, width: m.vp.Width(), renderer: m.md, thinking: m.mdThk,
		text: strings.Join(rows, "\n"), soft: soft, joins: make([]string, len(rows)),
		code: make([]bool, len(rows)), insets: insets,
	}
}

// Every row needs its own SGR state: painting the gutter resets the terminal
// style, including a string token that began on the preceding wrapped row.
func wrapToolLine(line string, width int) []string {
	rows := strings.Split(ansi.Hardwrap(line, width, true), "\n")
	if len(rows) == 1 {
		return rows
	}
	var pen uv.Style
	p := ansi.NewParser()
	p.SetHandler(ansi.Handler{HandleCsi: func(cmd ansi.Cmd, params ansi.Params) {
		if cmd == 'm' {
			uv.ReadStyle(params, &pen)
		}
	}})
	for i, row := range rows {
		start := pen.String()
		p.Parse([]byte(row))
		rows[i] = start + row + ansi.ResetStyle
	}
	return rows
}
