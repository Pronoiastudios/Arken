package tui

import (
	"fmt"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/charmbracelet/x/ansi"
)

// highlightCode keeps newlines outside SGR spans, so callers can split and
// wrap without leaking color into adjacent rows. Refuse any lexer rewrite:
// color must never change the command or code the user reads and copies.
func highlightCode(source string, lexer chroma.Lexer, style *chroma.Style) (string, bool) {
	it, err := lexer.Tokenise(nil, source)
	if err != nil {
		return "", false
	}
	return renderCodeTokens(source, it.Tokens(), style)
}

func renderCodeTokens(source string, tokens []chroma.Token, style *chroma.Style) (string, bool) {
	var buf strings.Builder
	for _, tok := range tokens {
		entry := style.Get(tok.Type)
		parts := strings.Split(tok.Value, "\n")
		for j, part := range parts {
			if j > 0 {
				buf.WriteByte('\n')
			}
			if part == "" {
				continue
			}
			if entry.IsZero() {
				buf.WriteString(part)
				continue
			}
			if entry.Bold == chroma.Yes {
				buf.WriteString("\x1b[1m")
			}
			if entry.Underline == chroma.Yes {
				buf.WriteString("\x1b[4m")
			}
			if entry.Italic == chroma.Yes {
				buf.WriteString("\x1b[3m")
			}
			if entry.Colour.IsSet() {
				fmt.Fprintf(&buf, "\x1b[38;2;%d;%d;%dm", entry.Colour.Red(), entry.Colour.Green(), entry.Colour.Blue())
			}
			buf.WriteString(part)
			buf.WriteString("\x1b[0m")
		}
	}
	out := buf.String()
	if ansi.Strip(out) != source {
		return "", false
	}
	return out, true
}
