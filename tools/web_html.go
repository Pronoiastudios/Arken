package tools

import (
	"bytes"
	"net/url"
	"regexp"
	"strings"

	nethtml "golang.org/x/net/html"
)

func looksLikeHTML(s string) bool {
	head := s
	if len(head) > 2048 {
		head = head[:2048]
	}
	return strings.Contains(strings.ToLower(head), "<html") || strings.Contains(strings.ToLower(head), "<!doctype html")
}

const cellSeparator = "\x00"

var (
	cellSpacingRe = regexp.MustCompile(" *" + cellSeparator + "[ ]*")

	// Page builders use "widget", "social" and similar words for real
	// articles too. Match specific controls instead of stripping every
	// descendant of a container with a generic name.
	boilerplateRe = regexp.MustCompile(`(?i)(?:^|[-_ ])(cookie[-_](banner|consent|notice)|share[-_](bar|buttons|links)|newsletter[-_]signup|social[-_](buttons|links)|ad[-_]slot|related[-_]posts)(?:$|[-_ ])`)
)

// cleanHTML prunes page chrome before the text conversion. Returns ok=false
// when the page is not parseable (the caller then converts the raw bytes),
// and a <base href> override if the page declared one (the head element is
// pruned when main/article content is chosen, so the base must be read here
// while it still exists).
func cleanHTML(body []byte) ([]byte, string, bool) {
	cleaned, base, _, _, ok := cleanHTMLWithMetadata(body)
	return cleaned, base, ok
}

func cleanHTMLWithMetadata(body []byte) ([]byte, string, pageMetadata, bool, bool) {
	root, err := nethtml.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, "", pageMetadata{}, false, false
	}
	metadata := readPageMetadata(root)
	var contents []*nethtml.Node
	baseHref := ""
	var walk func(*nethtml.Node)
	walk = func(n *nethtml.Node) {
		if n.Type == nethtml.ElementNode {
			if n.Data == "main" || n.Data == "article" {
				// Nested articles (e.g. an article inside main) count
				// once: keep only outermost candidates so a single
				// article page still prunes to exactly one scope.
				contents = append(contents, n)
				return
			}
			if n.Data == "base" && baseHref == "" {
				for _, a := range n.Attr {
					if strings.EqualFold(a.Key, "href") {
						baseHref = strings.TrimSpace(a.Val)
						break
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	// A lone article can be a teaser, or the page can put its heading
	// inside main and its paragraphs next to it. Widen the link and
	// text scope together when almost all the prose is outside.
	scope := root
	if len(contents) == 1 {
		scope = contents[0]
	}
	dropChrome(scope)
	bodySize := proseSize(scope)
	if scope != root && bodySize < 256 {
		dropChrome(root)
		if size := proseSize(root); size > 4*bodySize && (bodySize == 0 || size >= 128) {
			scope, bodySize = root, size
		}
	}
	var buf bytes.Buffer
	if err := nethtml.Render(&buf, scope); err != nil {
		return nil, "", metadata, false, false
	}
	return buf.Bytes(), baseHref, metadata, bodySize == 0, true
}

// Count non-heading text, ignoring site furniture. A short paragraph
// is still a valid body. The count never changes the rendered text.
func proseSize(n *nethtml.Node) int {
	if n.Type == nethtml.TextNode {
		return len(strings.TrimSpace(n.Data))
	}
	if n.Type == nethtml.ElementNode {
		switch n.Data {
		case "head", "header", "footer", "nav", "aside", "script", "style", "noscript", "template",
			"h1", "h2", "h3", "h4", "h5", "h6":
			return 0
		}
	}
	size := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		size += proseSize(c)
	}
	return size
}

// dropChrome removes nav/aside elements and elements whose class or id
// matches the boilerplate list, anywhere in the scope's subtree.
func dropChrome(scope *nethtml.Node) {
	var walk func(*nethtml.Node)
	walk = func(n *nethtml.Node) {
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			if c.Type == nethtml.ElementNode && isChrome(c) {
				n.RemoveChild(c)
			} else {
				walk(c)
			}
			c = next
		}
	}
	walk(scope)
}

func isChrome(n *nethtml.Node) bool {
	if n.Data == "main" || n.Data == "article" || n.Data == "pre" {
		return false
	}
	if n.Data == "head" || n.Data == "template" || n.Data == "nav" || n.Data == "aside" {
		return true
	}
	for _, a := range n.Attr {
		if a.Key != "class" && a.Key != "id" && a.Key != "role" {
			continue
		}
		if a.Key == "role" {
			if a.Val == "navigation" || a.Val == "complementary" {
				return true
			}
			continue
		}
		if boilerplateRe.MatchString(a.Val) {
			return true
		}
	}
	return false
}

// htmlBlockTags separate rendered blocks; preformatted text has its own
// whitespace-preserving handling before this policy is applied.
var htmlBlockTags = map[string]bool{
	"p": true, "div": true, "br": true, "li": true, "tr": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"section": true, "article": true, "main": true, "header": true, "footer": true,
	"blockquote": true, "pre": true, "ul": true, "ol": true, "table": true,
	"hr": true, "caption": true, "dt": true, "dd": true,
}

func htmlToText(s string) string {
	z := nethtml.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	preLines := map[int]bool{}
	line, preDepth := 0, 0
	write := func(text string) {
		if preDepth > 0 {
			preLines[line] = true
		}
		for _, r := range text {
			if r == '\n' {
				line++
				if preDepth > 0 {
					preLines[line] = true
				}
			}
		}
		b.WriteString(text)
	}
	skip := ""
	for {
		typ := z.Next()
		if typ == nethtml.ErrorToken {
			break
		}
		if typ == nethtml.TextToken {
			if skip == "" {
				write(string(z.Text()))
			}
			continue
		}
		if typ != nethtml.StartTagToken && typ != nethtml.EndTagToken && typ != nethtml.SelfClosingTagToken {
			continue
		}
		name, _ := z.TagName()
		tag := string(name)
		if skip != "" {
			if typ == nethtml.EndTagToken && tag == skip {
				skip = ""
			}
			continue
		}
		if tag == "script" || tag == "style" || tag == "noscript" {
			if typ == nethtml.StartTagToken {
				skip = tag
			}
			continue
		}
		if tag == "pre" {
			if typ == nethtml.StartTagToken {
				write("\n")
				preDepth++
			} else if typ == nethtml.EndTagToken {
				if preDepth > 0 {
					preDepth--
				}
				write("\n")
			}
			continue
		}
		switch {
		case tag == "td" || tag == "th":
			if typ == nethtml.EndTagToken {
				write(cellSeparator)
			}
		case htmlBlockTags[tag]:
			write("\n")
		}
	}
	lines := strings.Split(b.String(), "\n")
	out := make([]string, 0, len(lines))
	for i, ln := range lines {
		if preLines[i] {
			out = append(out, strings.TrimSuffix(ln, "\r"))
			continue
		}
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		ln = strings.TrimRight(strings.TrimSuffix(ln, cellSeparator), " ")
		ln = cellSpacingRe.ReplaceAllString(ln, cellSeparator)
		ln = strings.ReplaceAll(ln, cellSeparator, " | ")
		if ln != "" {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

func anchorText(n *nethtml.Node) string {
	var sb strings.Builder
	var walk func(*nethtml.Node)
	walk = func(x *nethtml.Node) {
		if x.Type == nethtml.TextNode {
			sb.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(sb.String()), " ")
}

func extractLinks(baseURL *url.URL, body []byte, baseRef *url.URL) []string {
	root, err := nethtml.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	base := *baseURL
	base.Fragment = ""
	if baseRef != nil {
		base = *baseRef
	} else {
		foundBase := false
		var locBase func(*nethtml.Node)
		locBase = func(n *nethtml.Node) {
			if foundBase || n.Type != nethtml.ElementNode || n.Data != "base" {
				return
			}
			for _, a := range n.Attr {
				if strings.EqualFold(a.Key, "href") {
					if ref, perr := url.Parse(strings.TrimSpace(a.Val)); perr == nil {
						abs := base.ResolveReference(ref)
						if abs.Scheme == "http" || abs.Scheme == "https" {
							base = *abs
							base.Fragment = ""
						}
					}
				}
			}
			foundBase = true
		}
		var walkLoc func(*nethtml.Node)
		walkLoc = func(n *nethtml.Node) {
			if foundBase {
				return
			}
			if n.Type == nethtml.ElementNode && n.Data == "base" {
				locBase(n)
				return
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walkLoc(c)
			}
		}
		walkLoc(root)
	}

	seed := base
	seen := map[string]bool{seed.String(): true}
	deferredSeen := map[string]bool{}
	var primary, deferred []string
	addLink := func(dst *[]string, seen map[string]bool, n *nethtml.Node, href string) {
		if len(*dst) >= maxFetchedLinks {
			return
		}
		if ref, perr := url.Parse(href); perr == nil {
			abs := base.ResolveReference(ref)
			abs.Fragment = ""
			if (abs.Scheme == "http" || abs.Scheme == "https") && abs.User == nil && !seen[abs.String()] {
				seen[abs.String()] = true
				text := anchorText(n)
				if r := []rune(text); len(r) > linkTextMaxRunes {
					text = string(r[:linkTextMaxRunes]) + "..."
				}
				if text == "" {
					*dst = append(*dst, abs.String())
				} else {
					*dst = append(*dst, text+" — "+abs.String())
				}
			}
		}
	}
	// Content links first: header/footer leftovers (kept deliberately for
	// bylines and dates) go last so nav boilerplate can't fill the cap
	// before the page's own links.
	var walk func(*nethtml.Node, bool)
	walk = func(n *nethtml.Node, inLandmark bool) {
		if n.Type == nethtml.ElementNode && n.Data == "a" {
			href := ""
			for _, a := range n.Attr {
				if strings.EqualFold(a.Key, "href") {
					href = strings.TrimSpace(a.Val)
				}
			}
			if href != "" {
				if inLandmark {
					addLink(&deferred, deferredSeen, n, href)
				} else {
					addLink(&primary, seen, n, href)
				}
			}
		}
		next := inLandmark
		if n.Type == nethtml.ElementNode && (n.Data == "header" || n.Data == "footer") {
			next = true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, next)
		}
	}
	walk(root, false)
	out := append([]string{}, primary...)
	for _, link := range deferred {
		parts := strings.Split(link, " — ")
		key := parts[len(parts)-1]
		if !seen[key] {
			seen[key] = true
			out = append(out, link)
		}
	}
	if len(out) > maxFetchedLinks {
		out = out[:maxFetchedLinks]
	}
	return out
}

// Identify interstitials by their markup, never by a mention of the
// product in article text or a CAPTCHA embedded in an ordinary form.
func htmlChallenge(body []byte) string {
	z := nethtml.NewTokenizer(bytes.NewReader(body))
	announcement := false
	for {
		switch z.Next() {
		case nethtml.ErrorToken:
			return ""
		case nethtml.StartTagToken:
			tag := z.Token()
			for _, a := range tag.Attr {
				if a.Key != "id" {
					continue
				}
				if tag.Data == "script" && a.Val == "anubis_challenge" {
					return "Anubis"
				}
				if tag.Data == "div" && a.Val == "announcement-page" {
					announcement = true
				}
			}
		case nethtml.TextToken:
			if announcement && strings.EqualFold(strings.TrimSpace(string(z.Text())), "This resource is protected by altcha") {
				return "Altcha"
			}
		}
	}
}
