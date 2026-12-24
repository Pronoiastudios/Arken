package tui

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/charmbracelet/x/ansi"
)

// The formatter preserves invisible provenance through Glamour's wrapping.
// These marks are stripped before painting; they never reach the terminal or
// clipboard. No source text or Markdown structure is changed.
const contentStart = "\x1b]777;arken-content-start\a"
const contentEnd = "\x1b]777;arken-content-end\a"

const codeStart = "\x1b]777;arken-code-start\a"
const codeEnd = "\x1b]777;arken-code-end\a"
const codeBreak = "\x1b]777;arken-code-break\a"

var layoutMark = regexp.MustCompile("\x1b\\]777;arken-(?:content-(?:start|end)|code-(?:start|end|break)|space=[0-9]+|prose-join=[0-9a-f]*)\x07")
var codeSpaces = regexp.MustCompile(" +")

func init() {
	native := formatters.Get("terminal256")
	formatters.Register("arken-layout", chroma.FormatterFunc(func(w io.Writer, style *chroma.Style, iterator chroma.Iterator) error {
		var out bytes.Buffer
		if err := native.Format(&out, style, iterator); err != nil {
			return err
		}
		value := codeSpaces.ReplaceAllStringFunc(out.String(), func(s string) string { return fmt.Sprintf("\x1b]777;arken-space=%d\a", len(s)) + s })
		value = strings.ReplaceAll(value, "\n", codeBreak+"\n")
		_, err := io.WriteString(w, codeStart+value+codeEnd)
		return err
	}))
}

func stripLayoutMarks(s string) string { return layoutMark.ReplaceAllString(s, "") }

func markdownRows(raw string, width int) ([]string, []bool, []string, []bool) {
	rows, soft, joins, code, _, _ := markdownRowsMapped(raw, width)
	return rows, soft, joins, code
}

func markdownRowsMapped(raw string, width int) ([]string, []bool, []string, []bool, []int, []int) {
	var insets, ends []int
	var rows []string
	var soft []bool
	var joins []string
	var code []bool
	inCode, hard := false, true
	gap := ""
	for _, line := range strings.Split(raw, "\n") {
		isCode := inCode || strings.Contains(line, codeStart)
		continuation := inCode && !hard
		join := gap
		hard = false
		gap = ""
		clean := stripLayoutMarks(line)
		end := ansi.StringWidth(strings.TrimRight(ansi.Strip(clean), " "))
		inset, rowEnd := 0, -1
		for _, loc := range layoutMark.FindAllStringIndex(line, -1) {
			mark := line[loc[0]:loc[1]]
			switch mark {
			case contentStart:
				inset = max(inset, ansi.StringWidth(ansi.Strip(line[:loc[0]])))
			case contentEnd:
				end := ansi.StringWidth(ansi.Strip(line[:loc[0]]))
				if rowEnd < 0 || end < rowEnd {
					rowEnd = end
				}
			case codeStart:
				inCode = true
			case codeEnd:
				inCode = false
			case codeBreak:
				hard = true
			default:
				if strings.HasPrefix(mark, "\x1b]777;arken-prose-join=") {
					value := strings.TrimSuffix(strings.TrimPrefix(mark, "\x1b]777;arken-prose-join="), "\a")
					if decoded, err := hex.DecodeString(value); err == nil {
						continuation, join = true, string(decoded)
					}
					continue
				}
				if ansi.StringWidth(ansi.Strip(line[:loc[0]])) == end {
					value := strings.TrimSuffix(strings.TrimPrefix(mark, "\x1b]777;arken-space="), "\a")
					if n, err := strconv.Atoi(value); err == nil && n <= len(line) {
						gap = strings.Repeat(" ", n)
					}
				}
			}
		}
		for i, row := range strings.Split(ansi.Hardwrap(clean, max(1, width), true), "\n") {
			rows = append(rows, row)
			insets = append(insets, max(0, inset-i*max(1, width)))
			if rowEnd < 0 {
				ends = append(ends, -1)
			} else {
				ends = append(ends, min(max(1, width), max(0, rowEnd-i*max(1, width))))
			}
			code = append(code, isCode)
			soft = append(soft, continuation || i > 0)
			if i == 0 && continuation {
				joins = append(joins, join)
			} else {
				joins = append(joins, "")
			}
		}
	}
	return rows, soft, joins, code, insets, ends
}
