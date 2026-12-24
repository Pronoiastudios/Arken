package tui

import (
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/charmbracelet/x/ansi"
)

// Removed (-) lines recede via permRemoved; added (+) lines use the same
// syntax colors as Bash calls. Foreground-only, with the diff prefixes kept
// distinct from token colors. Edit and Write both select a lexer by path.

// permLexerCache memoizes lexers.Match by path base: Match iterates every
// registered lexer, and permissionRows() rebuilds the dialog each render.
var permLexerCache = struct {
	sync.RWMutex
	m map[string]chroma.Lexer
}{m: make(map[string]chroma.Lexer)}

func permLexerFor(path string) chroma.Lexer {
	if path == "" {
		return nil
	}
	permLexerCache.RLock()
	l, ok := permLexerCache.m[path]
	permLexerCache.RUnlock()
	if ok {
		return l
	}
	matched := lexers.Match(path)
	var out chroma.Lexer
	if matched != nil {
		switch strings.ToLower(matched.Config().Name) {
		case "plaintext", "fallback":
			// Plain text needs no token colors; keep the bare permAdded
			// ink without extra per-token SGR noise.
		default:
			out = chroma.Coalesce(matched)
		}
	}
	permLexerCache.Lock()
	permLexerCache.m[path] = out
	permLexerCache.Unlock()
	return out
}

// tryHighlightPermNew lexes the whole new block (preserving multi-line token
// state) and returns one ANSI-highlighted line per input line. Lines are
// permissionText-sanitized before lexing so tabs/controls match the display.
// The formatter is line-safe: newlines are bare separators, each segment is
// self-contained SGR, so splitting and Hardwrap never smuggle SGR-wrapped
// newlines. ok=false means fall back to plain wrapPermCode.
func tryHighlightPermNew(path string, rawLines []string) (highlighted []string, ok bool) {
	if len(rawLines) == 0 {
		return nil, false
	}
	lexer := permLexerFor(path)
	if lexer == nil {
		return nil, false
	}
	sanitized := make([]string, len(rawLines))
	for i, l := range rawLines {
		sanitized[i] = permissionText(l)
	}
	if strings.TrimSpace(strings.Join(sanitized, "\n")) == "" {
		return nil, false
	}
	source := strings.Join(sanitized, "\n")
	var highlightedText string
	ok = true
	if lexer.Config().Name == "Bash" {
		highlightedText = highlightBash(source)
	} else {
		highlightedText, ok = highlightCode(source, lexer, codeStyle)
	}
	if !ok {
		return nil, false
	}
	out := strings.Split(highlightedText, "\n")
	if len(out) != len(sanitized) {
		return nil, false
	}
	return out, true
}

// wrapPermHighlighted renders an already-highlighted new line with the "+ "
// prefix in permAdded ink. The code span keeps its token colors; the prefix
// never dissolves into them.
func wrapPermHighlighted(highlightedLine, prefix string, width int) []string {
	if isBlankVisualLine(highlightedLine) {
		return []string{permAdded.Render(prefix + " ")}
	}
	wrapped := strings.Split(ansi.Hardwrap(highlightedLine, max(1, width-lipgloss.Width(prefix)), true), "\n")
	out := make([]string, 0, len(wrapped))
	prefixRendered := permAdded.Render(prefix)
	for _, w := range wrapped {
		out = append(out, prefixRendered+w+"\x1b[0m")
		prefixRendered = "  "
	}
	return out
}
