package tui

import (
	"image/color"
	"strings"

	"github.com/alecthomas/chroma/v2"
	chromastyles "github.com/alecthomas/chroma/v2/styles"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
	glamourstyles "charm.land/glamour/v2/styles"
	"charm.land/lipgloss/v2"
)

// Payne's Arken is arken's default palette: Tokyo Night as the
// underpainting, glazed over in warm earth-gray — thinking prose in
// Payne's grey `#8a8178`, chrome in `#6f695f`, highlights in warm sand
// `#c8a97e`. Two heirlooms stay from the old night: the model name's
// pink and the effort badge's purple, still pairing in the footer.
// Lemon marks the yolo asterisk and query labels in the branch picker.
var (
	canvasBackground = color.RGBA{R: 0x27, G: 0x2c, B: 0x36, A: 0xff}
	accent           = lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2f7")).Bold(true)
	identityPink     = lipgloss.NewStyle().Foreground(lipgloss.Color("#ff85c8")).Bold(true)
	text             = lipgloss.NewStyle().Foreground(lipgloss.Color("#dcdfe7"))
	dim              = lipgloss.NewStyle().Foreground(lipgloss.Color("#6f695f"))
	// Keys in action hints use light warm gray above the dim descriptions.
	hintKey = lipgloss.NewStyle().Foreground(lipgloss.Color("#aaa294"))
	dimmer  = lipgloss.NewStyle().Foreground(lipgloss.Color("#57514a"))
	// System notices above the prompt (e.g. "type session id · enter open"): a discreet
	// cold slate blue-grey. Passive metadata such as the per-turn token line
	// stays warm dim, so the actionable system voice reads apart without
	// competing with accent blue, amber, identity pink, or green.
	notice     = lipgloss.NewStyle().Foreground(lipgloss.Color("#8b93b8"))
	popupFrame = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(notice.GetForeground()).
			Padding(0, 1)
	// Branch roles retain their own ink; the arrow follows their indentation.
	branchQuery     = lipgloss.NewStyle().Foreground(lipgloss.Color("#fff44f")).Bold(true)
	branchReply     = lipgloss.NewStyle().Foreground(lipgloss.Color("#ff85c8"))
	branchReplyText = lipgloss.NewStyle().Foreground(lipgloss.Color("#aaa294"))
	branchTool      = lipgloss.NewStyle().Foreground(lipgloss.Color("#8b93b8"))
	branchArrow     = lipgloss.NewStyle().Foreground(lipgloss.Color("#7aa2f7")).Bold(true)
	// The footer's return-to-bottom arrow is a lighter shade of hint blue.
	scrollArrow = lipgloss.NewStyle().Foreground(lipgloss.Color("#c3cbf1"))
	jobCount    = lipgloss.NewStyle().Foreground(lipgloss.Color("#7dcfff"))
	amber       = lipgloss.NewStyle().Foreground(lipgloss.Color("#e0af68"))
	// The yolo badge uses a lemon background with dark ink. Branch query
	// labels share its hue as foreground text. The glyph is a footnote
	// asterisk, not a star — it points at the model's trust standing,
	// and the fine print is the permissions the user waived.
	starBadge = lipgloss.NewStyle().
			Background(lipgloss.Color("#fff44f")).
			Foreground(lipgloss.Color("#1a1b26")).
			Bold(true)
	green = lipgloss.NewStyle().Foreground(lipgloss.Color("#9ece6a"))
	// Plain tool argument previews (paths, search queries): a lightened
	// Payne's grey, between thinking prose `#8a8178` and body ink `#dcdfe7`
	// — brighter than thinking, dimmer than speaking. Foreground-only like
	// the rest of the tool row.
	toolSummary = lipgloss.NewStyle().Foreground(lipgloss.Color("#aaa294"))
	toolName    = text.Bold(true)
	// Permission diff inks: manuscript contrast, not hue opposition.
	// Removed recedes as Payne's grey ghost; added reads as plain light
	// ink. Foreground-only so lines read as dialog text without
	// string-length background pills. Added code gains syntax colors within
	// this light base; removed lines stay uniformly muted.
	// No strikethrough: lipgloss renders it per-rune, which
	// fragments lines and bloats goldens for little extra signal.
	permRemoved = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#8a8178"))
	permAdded = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#dcdfe7"))
	// The footer effort badge keeps its purple: it pairs with the model
	// name's pink, and at one word wide it never drags the viewport back
	// toward purple. Deliberately independent from the warm sand used for
	// thinking highlights.
	thinkingPurple = lipgloss.NewStyle().Foreground(lipgloss.Color("#c678dd")).Bold(true)

	searchMatch = lipgloss.NewStyle().
			Background(lipgloss.Color("#3b3424"))

	searchSelected = lipgloss.NewStyle().
			Background(lipgloss.Color("#7aa2f7")).
			Foreground(lipgloss.Color("#1a1b26")).
			Bold(true)

	selectionHighlight = lipgloss.NewStyle().
				Background(lipgloss.Color("#5c5148"))

	// Keep the terminal's standard white cursor for short prompts.
	promptCursor = lipgloss.NewStyle().Foreground(lipgloss.Color("7"))

	promptBubble = lipgloss.NewStyle().
			Background(lipgloss.Color("#3a3f52")).
			Foreground(lipgloss.Color("#e2e8f0"))
)

// styleHint renders each key and description with its own foreground. Styling
// the whole line around nested keys would let their ANSI resets erase the base
// color after the first key. Explicit keys keep ordinary notices untouched.
func styleHint(line string, base lipgloss.Style, keys ...string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		space := line[i] == ' ' || line[i] == '\t' || line[i] == '\n'
		j := i + 1
		for j < len(line) && (line[j] == ' ' || line[j] == '\t' || line[j] == '\n') == space {
			j++
		}
		token := line[i:j]
		key := strings.Trim(token, "()")
		rendered := base.Render(token)
		for _, candidate := range keys {
			if !space && key == candidate {
				start := strings.Index(token, key)
				rendered = base.Render(token[:start]) + hintKey.Render(key) + base.Render(token[start+len(key):])
				break
			}
		}
		b.WriteString(rendered)
		i = j
	}
	return b.String()
}

func renderHint(line string, keys ...string) string {
	return styleHint(line, dim, keys...)
}

// arkenMarkdownRenderer builds the reply renderer: the dark style with its
// document margin removed, so model paragraphs start at the same left edge
// as the rest of the transcript column. Code-block and list structure keep
// their own indentation.
func arkenMarkdownRenderer(wrap int) (*glamour.TermRenderer, error) {
	cfg := arkenMarkdownStyle()
	return glamour.NewTermRenderer(
		glamour.WithStyles(cfg),
		glamour.WithCompactPadding(),
		glamour.WithWordWrap(max(1, wrap)),
		glamour.WithChromaFormatter("arken-layout"),
	)
}

func arkenMarkdownStyle() ansi.StyleConfig {
	cfg := glamourstyles.DarkStyleConfig
	var margin uint
	cfg.Document.Margin = &margin
	cfg.Code.Color = stringPtr("#c8a97e")
	cfg.Code.BackgroundColor = nil
	cfg.CodeBlock.Chroma = nil
	cfg.CodeBlock.Theme = codeStyle.Name
	return cfg
}

// arkenThinkingRenderer builds the thinking-block renderer: the same
// goldmark formatting as replies, silk-screened onto Payne's grey. One muted
// channel — prose, headings and links all `#8a8178`, inline code warm sand,
// fenced code the light foreground — with no italics baked into the base
// text. Emphasis and strong stay genuine SGR attributes, so a model's
// `*italics*`/`**bold**` (and `_underlines_`) read on the viewport instead
// of dissolving or leaking into the terminal's default color.
func arkenThinkingRenderer(wrap int) (*glamour.TermRenderer, error) {
	cfg := glamourstyles.DarkStyleConfig
	var margin uint
	cfg.Document.Margin = &margin
	cfg.Document.Color = stringPtr("#8a8178")
	cfg.Document.Italic = boolPtr(false)

	cfg.Emph = ansi.StylePrimitive{Italic: boolPtr(true)}
	cfg.Strong = ansi.StylePrimitive{Bold: boolPtr(true)}

	grey := stringPtr("#8a8178")
	cfg.Heading.Color = grey
	cfg.Heading.Bold = boolPtr(true)
	for _, h := range []*ansi.StyleBlock{&cfg.H1, &cfg.H2, &cfg.H3, &cfg.H4, &cfg.H5, &cfg.H6} {
		h.Prefix = ""
		h.Suffix = ""
		h.BackgroundColor = nil
		h.Color = grey
		h.Bold = boolPtr(true)
	}

	cfg.Link.Color = grey
	cfg.LinkText.Color = grey
	cfg.LinkText.Bold = boolPtr(false)
	cfg.Image.Color = grey
	cfg.ImageText.Color = grey

	cfg.Code.Color = stringPtr("#c8a97e")
	cfg.Code.BackgroundColor = nil

	cfg.CodeBlock.Chroma = nil
	cfg.CodeBlock.Color = stringPtr("#dcdfe7")
	cfg.CodeBlock.Margin = &margin

	return glamour.NewTermRenderer(
		glamour.WithStyles(cfg),
		glamour.WithCompactPadding(),
		glamour.WithWordWrap(max(1, wrap)),
		glamour.WithChromaFormatter("arken-layout"),
	)
}

func stringPtr(s string) *string { return &s }
func boolPtr(b bool) *bool       { return &b }

// Code in replies, Bash calls and Edit/Write approvals uses one syntax palette.
// These hues identify language roles within code; the tool marker and dialog
// controls carry execution status and permission state separately.
var codeStyle = chroma.MustNewStyle("arken-code", chroma.StyleEntries{
	chroma.Background:     "#dcdfe7",
	chroma.Text:           "#dcdfe7",
	chroma.Whitespace:     "#dcdfe7",
	chroma.Error:          "#dcdfe7",
	chroma.Keyword:        "#bb9af7 bold",
	chroma.KeywordType:    "#7dcfff",
	chroma.Name:           "#dcdfe7",
	chroma.NameAttribute:  "#e0af68",
	chroma.NameBuiltin:    "#7aa2f7 bold",
	chroma.NameClass:      "#7dcfff",
	chroma.NameDecorator:  "#e0af68",
	chroma.NameFunction:   "#7aa2f7 bold",
	chroma.NameTag:        "#bb9af7",
	chroma.NameVariable:   "#7dcfff",
	chroma.Literal:        "#ff9e64",
	chroma.String:         "#9ece6a",
	chroma.StringEscape:   "#ff9e64",
	chroma.StringInterpol: "#7dcfff",
	chroma.Number:         "#ff9e64",
	chroma.Comment:        "#8b93b8",
	chroma.Operator:       "#bb9af7 bold",
	chroma.OperatorWord:   "#bb9af7 bold",
	chroma.Punctuation:    "#bb9af7",
	chroma.Generic:        "#dcdfe7",
})

func init() {
	chromastyles.Register(codeStyle)
}
