package tui

import (
	"net/url"
	"os/exec"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type linkSpan struct {
	start, end int
	url        string
}

// Keep the terminal's actual hyperlink targets in the same immutable layout
// used for drawing and selection, including links continued across wrap rows.
func transcriptLinks(lines []string) [][]linkSpan {
	var rows [][]linkSpan
	target := ""
	for row, line := range lines {
		if target == "" && !strings.Contains(line, "\x1b]8;") {
			continue
		}
		if rows == nil {
			rows = make([][]linkSpan, len(lines))
		}
		cell, state := 0, byte(0)
		for len(line) > 0 {
			seq, width, n, next := ansi.DecodeSequence(line, state, nil)
			line, state = line[n:], next
			if strings.HasPrefix(seq, "\x1b]8;") {
				data := strings.TrimSuffix(strings.TrimSuffix(seq[4:], "\a"), "\x1b\\")
				_, target, _ = strings.Cut(data, ";")
			} else if width > 0 && target != "" {
				spans := rows[row]
				if last := len(spans) - 1; last >= 0 && spans[last].end == cell && spans[last].url == target {
					spans[last].end += width
				} else {
					spans = append(spans, linkSpan{start: cell, end: cell + width, url: target})
				}
				rows[row] = spans
			}
			cell += width
		}
	}
	return rows
}

func (l *transcriptLayout) linkAt(p selPoint) string {
	if l == nil || p.line < 0 || p.line >= len(l.links) {
		return ""
	}
	for _, span := range l.links[p.line] {
		if p.cell >= span.start && p.cell < span.end && isWebURL(span.url) {
			return span.url
		}
	}
	return ""
}

func isWebURL(target string) bool {
	u, err := url.Parse(target)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		!strings.ContainsFunc(target, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) })
}

type linkOpenedMsg struct {
	session string
	err     error
}

func openWebLink(session, target string) tea.Cmd {
	return func() tea.Msg {
		// Pass the address as one argument, never as shell text. xdg-open
		// delegates to the user's desktop default URL handler.
		return linkOpenedMsg{session: session, err: exec.Command("xdg-open", target).Run()}
	}
}
