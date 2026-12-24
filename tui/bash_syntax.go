package tui

import (
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"mvdan.cc/sh/v3/syntax"
)

var bashLexer = chroma.Coalesce(lexers.Get("bash"))

// Chroma leaves external commands and options as plain Text. Use the shell
// grammar to identify their roles, including commands after assignments,
// pipes and &&, and inside substitutions. All spans refer to the original
// bytes; neither parsing nor highlighting formats or executes the command.
func highlightBash(source string) string {
	it, err := bashLexer.Tokenise(nil, source)
	if err != nil {
		return text.Render(source)
	}
	types := make([]chroma.TokenType, len(source))
	offset := 0
	for _, tok := range it.Tokens() {
		if !strings.HasPrefix(source[offset:], tok.Value) {
			return text.Render(source)
		}
		for i := offset; i < offset+len(tok.Value); i++ {
			types[i] = tok.Type
		}
		offset += len(tok.Value)
	}
	if offset != len(source) {
		return text.Render(source)
	}

	paint := func(start, end int, kind chroma.TokenType) {
		for i := max(0, start); i < min(end, len(types)); i++ {
			types[i] = kind
		}
	}
	span := func(node syntax.Node) (int, int) {
		start, end := node.Pos(), node.End()
		if !start.IsValid() || start.IsRecovered() {
			return 0, 0
		}
		if !end.IsValid() || end.IsRecovered() {
			return int(start.Offset()), len(source)
		}
		return int(start.Offset()), min(int(end.Offset()), len(source))
	}
	// A preview can end mid-quote or before its here-document body. The parser
	// returns the available tree even on error; recovered positions are clipped
	// above, so an incomplete preview still colors its complete command words.
	file, _ := syntax.NewParser(syntax.RecoverErrors(8)).Parse(strings.NewReader(source), "")
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CallExpr:
			options := true
			for i, arg := range n.Args {
				if len(arg.Parts) == 0 {
					continue
				}
				start, end := span(arg)
				if start >= end {
					continue
				}
				if i == 0 {
					for _, part := range arg.Parts {
						if lit, ok := part.(*syntax.Lit); ok {
							left, right := span(lit)
							paint(left, right, chroma.NameFunction)
						}
					}
					continue
				}
				// Builtin and keyword spellings used as arguments (go test,
				// printf done) are arguments, not additional commands.
				if arg.Lit() != "" {
					for j := start; j < end; j++ {
						if types[j] == chroma.NameBuiltin || types[j] == chroma.Keyword {
							types[j] = chroma.Text
						}
					}
				}
				lit, ok := arg.Parts[0].(*syntax.Lit)
				if !ok || !options || !strings.HasPrefix(lit.Value, "-") || len(lit.Value) < 2 {
					continue
				}
				_, optionEnd := span(lit)
				if eq := strings.IndexByte(source[start:optionEnd], '='); eq >= 0 {
					optionEnd = start + eq
					paint(optionEnd, optionEnd+1, chroma.Operator)
				}
				paint(start, optionEnd, chroma.NameAttribute)
				if arg.Lit() == "--" {
					options = false
				}
			}
		case *syntax.FuncDecl:
			if n.Name != nil {
				start, end := span(n.Name)
				paint(start, end, chroma.NameFunction)
			}
		case *syntax.Redirect:
			if n.OpPos.IsValid() && !n.OpPos.IsRecovered() {
				start := int(n.OpPos.Offset())
				paint(start, start+len(n.Op.String()), chroma.Operator)
			}
		}
		return true
	})

	var tokens []chroma.Token
	for start := 0; start < len(source); {
		end := start + 1
		for end < len(source) && types[end] == types[start] {
			end++
		}
		tokens = append(tokens, chroma.Token{Type: types[start], Value: source[start:end]})
		start = end
	}
	if highlighted, ok := renderCodeTokens(source, tokens, codeStyle); ok {
		return highlighted
	}
	return text.Render(source)
}
