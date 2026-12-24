package ansi

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"
)

const paragraphHardBreak = "\x1b]777;arken-paragraph-break\a"

// WrapWithProvenance wraps each authored line independently. Inserted line
// boundaries carry the exact omitted whitespace, and row ends precede display
// padding. Arken consumes the invisible markers before painting/copying/search.
func WrapWithProvenance(blk string, width int, breakpoints string) string {
	var out strings.Builder
	for n, line := range strings.Split(blk, "\n") {
		if n > 0 {
			out.WriteByte('\n')
		}
		source, pos := xansi.Strip(line), 0
		for i, row := range strings.Split(lipgloss.Wrap(line, width, breakpoints), "\n") {
			plain := xansi.Strip(row)
			if i > 0 {
				out.WriteByte('\n')
				remaining := source[pos:]
				gap := ""
				if !strings.HasPrefix(remaining, plain) {
					trimmed := strings.TrimLeftFunc(remaining, unicode.IsSpace)
					gap = remaining[:len(remaining)-len(trimmed)]
				}
				if strings.HasPrefix(remaining[len(gap):], plain) {
					fmt.Fprintf(&out, "\x1b]777;arken-prose-join=%s\a", hex.EncodeToString([]byte(gap)))
					pos += len(gap)
				}
			}
			out.WriteString(row)
			if row != "" {
				out.WriteString("\x1b]777;arken-content-end\a")
			}
			pos = min(len(source), pos+len(plain))
		}
	}
	return out.String()
}

// A ParagraphElement is used to render individual paragraphs.
type ParagraphElement struct {
	First bool
}

// Render renders a ParagraphElement.
func (e *ParagraphElement) Render(w io.Writer, ctx RenderContext) error {
	bs := ctx.blockStack
	rules := ctx.options.Styles.Paragraph

	if !e.First {
		_, _ = io.WriteString(w, "\n")
	}
	be := BlockElement{
		Block: &bytes.Buffer{},
		Style: cascadeStyle(bs.Current().Style, rules, false),
	}
	bs.Push(be)

	_, _ = renderText(w, bs.Parent().Style.StylePrimitive, rules.BlockPrefix)
	_, _ = renderText(bs.Current().Block, bs.Current().Style.StylePrimitive, rules.Prefix)
	return nil
}

// Finish finishes rendering a ParagraphElement.
func (e *ParagraphElement) Finish(w io.Writer, ctx RenderContext) error {
	bs := ctx.blockStack
	rules := bs.Current().Style

	mw := NewMarginWriter(ctx, w, rules)
	defer mw.Close() //nolint:errcheck
	if len(strings.TrimSpace(bs.Current().Block.String())) > 0 {
		blk := bs.Current().Block.String()
		if !ctx.options.PreserveNewLines {
			blk = strings.ReplaceAll(blk, "\n", " ")
		}
		blk = strings.ReplaceAll(blk, paragraphHardBreak, "\n")
		var flow string
		if ctx.options.ChromaFormatter == "arken-layout" {
			flow = WrapWithProvenance(blk, int(bs.Width(ctx)), "") //nolint: gosec
		} else {
			flow = lipgloss.Wrap(blk, int(bs.Width(ctx)), "") //nolint: gosec
		}

		_, err := io.WriteString(mw, flow)
		if err != nil {
			return fmt.Errorf("glamour: error writing to writer: %w", err)
		}
		_, _ = io.WriteString(mw, "\n")
	}

	_, _ = renderText(w, bs.Current().Style.StylePrimitive, rules.Suffix)
	_, _ = renderText(w, bs.Parent().Style.StylePrimitive, rules.BlockSuffix)

	bs.Current().Block.Reset()
	bs.Pop()
	return nil
}
