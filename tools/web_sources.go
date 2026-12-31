package tools

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	nethtml "golang.org/x/net/html"
)

// Optional provider metadata sometimes uses numbers instead of strings or a
// scalar instead of a list. An unexpected optional field must not lose a page
// of otherwise usable search results.
type sourceText string

func (s *sourceText) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		*s = sourceText(text)
		return nil
	}
	var number json.Number
	if string(raw) != "null" && json.Unmarshal(raw, &number) == nil {
		*s = sourceText(number.String())
	}
	return nil
}

type sourceList []string

func (s *sourceList) UnmarshalJSON(raw []byte) error {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for _, item := range list {
			var text sourceText
			_ = json.Unmarshal(item, &text)
			if text != "" {
				*s = append(*s, string(text))
			}
		}
	} else {
		var text sourceText
		_ = json.Unmarshal(raw, &text)
		if text != "" {
			*s = []string{string(text)}
		}
	}
	return nil
}

type sourceMetadata struct {
	Authors   sourceList `json:"authors"`
	Author    sourceText `json:"author"`
	Journal   sourceText `json:"journal"`
	Publisher sourceText `json:"publisher"`
	Volume    sourceText `json:"volume"`
	Issue     sourceText `json:"number"`
	Pages     sourceText `json:"pages"`
	DOI       sourceText `json:"doi"`
	ISBN      sourceList `json:"isbn"`
	PDFURL    sourceText `json:"pdf_url"`
	HTMLURL   sourceText `json:"html_url"`
}

func mergeSourceResult(dst *searxResult, src searxResult) {
	// Never replace the higher-ranked record's asserted fields. Fill gaps only;
	// do not combine different papers merely because they share a DOI/title.
	for _, pair := range []struct {
		dst *sourceText
		src sourceText
	}{
		{&dst.Author, src.Author}, {&dst.Journal, src.Journal}, {&dst.Publisher, src.Publisher},
		{&dst.Volume, src.Volume}, {&dst.Issue, src.Issue}, {&dst.Pages, src.Pages},
		{&dst.DOI, src.DOI}, {&dst.PublicationDate, src.PublicationDate},
	} {
		if *pair.dst == "" {
			*pair.dst = pair.src
		}
	}
	for _, pair := range []struct {
		dst *string
		src string
	}{
		{&dst.Title, src.Title}, {&dst.Content, src.Content}, {&dst.PublishedDate, src.PublishedDate},
	} {
		if *pair.dst == "" {
			*pair.dst = pair.src
		}
	}
	if len(dst.Authors) == 0 && dst.Author == "" {
		dst.Authors = src.Authors
	}
	if len(dst.ISBN) == 0 {
		dst.ISBN = src.ISBN
	}
	base, _ := url.Parse(src.URL)
	for _, pair := range []struct {
		dst *sourceText
		src sourceText
	}{{&dst.PDFURL, src.PDFURL}, {&dst.HTMLURL, src.HTMLURL}} {
		if sourceURL(string(*pair.dst), base) == "" {
			*pair.dst = sourceText(sourceURL(string(pair.src), base))
		}
	}
	if len(dst.Engines) == 0 && dst.Engine != "" {
		dst.Engines = []string{dst.Engine}
	}
	dst.Engines = append(dst.Engines, src.Engines...)
	if len(src.Engines) == 0 && src.Engine != "" {
		dst.Engines = append(dst.Engines, src.Engine)
	}
}

const maxSourceURLBytes = 8192

// Return a usable address without changing its path/query or following it.
// Relative metadata links are resolved against the source page, not the host
// running Arken. Every later fetch still passes through permission and IP rules.
func sourceURL(raw string, base *url.URL) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxSourceURLBytes || strings.ContainsAny(raw, "\r\n\t\x00") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	// Resolving a relative address or escaping its path can expand it.
	resolved := u.String()
	if len(resolved) > maxSourceURLBytes {
		return ""
	}
	return resolved
}

var doiPattern = regexp.MustCompile(`(?i)^10\.[0-9]{4,9}/[^\s]+$`)

func normalizedDOI(raw string) string {
	raw = strings.TrimSpace(raw)
	if u, err := url.Parse(raw); err == nil && (strings.EqualFold(u.Hostname(), "doi.org") || strings.EqualFold(u.Hostname(), "dx.doi.org")) {
		raw = strings.TrimPrefix(u.Path, "/")
	} else if strings.HasPrefix(strings.ToLower(raw), "doi:") {
		raw = strings.TrimSpace(raw[4:])
	}
	if len(raw) > 2048 || !doiPattern.MatchString(raw) {
		return ""
	}
	return raw
}

func (m sourceMetadata) writeText(b *strings.Builder) {
	authors := append([]string{}, m.Authors...)
	if len(authors) == 0 && m.Author != "" {
		authors = []string{string(m.Author)}
	}
	if text := sourceNames(authors, 12); text != "" {
		fmt.Fprintf(b, "\n   Authors: %s", text)
	}
	var publication []string
	for _, field := range []struct{ label, value string }{
		{"", string(m.Journal)}, {"publisher ", string(m.Publisher)},
		{"vol. ", string(m.Volume)}, {"issue ", string(m.Issue)}, {"pp. ", string(m.Pages)},
	} {
		if text := snippetText(field.value); text != "" {
			publication = append(publication, field.label+text)
		}
	}
	if len(publication) > 0 {
		fmt.Fprintf(b, "\n   Publication: %s", strings.Join(publication, "; "))
	}
	if doi := normalizedDOI(string(m.DOI)); doi != "" {
		fmt.Fprintf(b, "\n   DOI: %s", (&url.URL{Scheme: "https", Host: "doi.org", Path: doi}).String())
	}
	if isbn := sourceNames(m.ISBN, 3); isbn != "" {
		fmt.Fprintf(b, "\n   ISBN: %s", isbn)
	}
}

func sourceNames(values []string, limit int) string {
	var out []string
	seen := map[string]bool{}
	for _, value := range values {
		value = snippetText(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	if len(out) > limit {
		return strings.Join(out[:limit], "; ") + fmt.Sprintf("; [+%d more]", len(out)-limit)
	}
	return strings.Join(out, "; ")
}

type pageMetadata struct {
	sourceMetadata
	Title, Published string
}

// Read head metadata before the content selector discards the head. Prefer
// publisher citation tags, then PRISM/Dublin Core; do not infer missing values.
func readPageMetadata(root *nethtml.Node) pageMetadata {
	values := map[string][]string{}
	var title, alternatePDF string
	var walk func(*nethtml.Node)
	walk = func(n *nethtml.Node) {
		if n.Type == nethtml.ElementNode {
			attrs := map[string]string{}
			for _, a := range n.Attr {
				attrs[strings.ToLower(a.Key)] = a.Val
			}
			switch n.Data {
			case "body":
				return
			case "title":
				title = anchorText(n)
			case "meta":
				key := strings.ToLower(attrs["name"])
				if key == "" {
					key = strings.ToLower(attrs["property"])
				}
				if value := strings.TrimSpace(attrs["content"]); value != "" && len(values[key]) < 64 {
					values[key] = append(values[key], value)
				}
			case "link":
				if strings.EqualFold(attrs["type"], "application/pdf") && alternatePDF == "" {
					for _, rel := range strings.Fields(strings.ToLower(attrs["rel"])) {
						if rel == "alternate" {
							alternatePDF = attrs["href"]
						}
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	first := func(keys ...string) string {
		for _, key := range keys {
			if list := values[key]; len(list) > 0 {
				return list[0]
			}
		}
		return ""
	}
	list := func(keys ...string) []string {
		for _, key := range keys {
			if len(values[key]) > 0 {
				return values[key]
			}
		}
		return nil
	}
	m := pageMetadata{Title: first("citation_title", "bepress_citation_title", "prism.title", "dc.title", "dcterms.title", "og:title")}
	if m.Title == "" {
		m.Title = title
	}
	m.Published = first("citation_publication_date", "citation_date", "prism.publicationdate", "dc.date", "dcterms.issued", "article:published_time")
	m.Authors = list("citation_author", "bepress_citation_author", "dc.creator", "dcterms.creator", "author")
	m.Journal = sourceText(first("citation_journal_title", "citation_conference_title", "prism.publicationname", "dc.relation.ispartof"))
	m.Publisher = sourceText(first("citation_publisher", "dc.publisher", "dcterms.publisher"))
	m.Volume = sourceText(first("citation_volume", "prism.volume"))
	m.Issue = sourceText(first("citation_issue", "prism.number"))
	m.Pages = sourceText(first("citation_firstpage", "prism.startingpage"))
	if last := first("citation_lastpage", "prism.endingpage"); last != "" && m.Pages != "" && last != string(m.Pages) {
		m.Pages += sourceText("–" + last)
	}
	m.DOI = sourceText(first("citation_doi", "prism.doi"))
	if m.DOI == "" {
		for _, key := range []string{"dc.identifier", "dcterms.identifier"} {
			for _, value := range values[key] {
				if doi := normalizedDOI(value); doi != "" {
					m.DOI = sourceText(doi)
					break
				}
			}
		}
	}
	m.ISBN = list("citation_isbn", "prism.isbn")
	m.PDFURL = sourceText(first("citation_pdf_url", "bepress_citation_pdf_url"))
	if m.PDFURL == "" {
		m.PDFURL = sourceText(alternatePDF)
	}
	m.HTMLURL = sourceText(first("citation_fulltext_html_url"))
	return m
}

func (m pageMetadata) fields(base *url.URL) []string {
	var b strings.Builder
	if title := snippetText(m.Title); title != "" {
		fmt.Fprintf(&b, "\n   Title: %s", title)
	}
	if date := snippetText(m.Published); date != "" {
		fmt.Fprintf(&b, "\n   Published: %s", date)
	}
	m.writeText(&b)
	for _, field := range []struct{ label, raw string }{{"PDF", string(m.PDFURL)}, {"Full text", string(m.HTMLURL)}} {
		if link := sourceURL(field.raw, base); link != "" {
			fmt.Fprintf(&b, "\n   %s: %s", field.label, link)
		}
	}
	if b.Len() == 0 {
		return nil
	}
	return strings.Split(strings.TrimPrefix(b.String(), "\n"), "\n")
}
