package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type searxResponse struct {
	Answers             []json.RawMessage `json:"answers"`
	Infoboxes           []json.RawMessage `json:"infoboxes"`
	Results             []searxResult     `json:"results"`
	Error               *string           `json:"error,omitempty"`
	UnresponsiveEngines [][]string        `json:"unresponsive_engines"`
}

type searxResult struct {
	braveLink bool
	mediaMetadata
	sourceMetadata
	Title           string     `json:"title"`
	URL             string     `json:"url"`
	Content         string     `json:"content"`
	PublishedDate   string     `json:"publishedDate"`
	Engine          string     `json:"engine"`
	Engines         sourceList `json:"engines"`
	PublicationDate sourceText `json:"date_of_publication"`
}

func shortDate(iso string) string {
	iso = strings.TrimSpace(iso)
	if len(iso) >= 10 && iso[4] == '-' && iso[7] == '-' && (len(iso) == 10 || iso[10] == 'T') {
		return iso[:10]
	}
	return iso
}

type searchPage struct {
	results     []searxResult
	cards, note string
	silent      engineFailures
}

func (p searchPage) empty() bool { return len(p.results) == 0 && p.cards == "" }

// Search calls from one assistant message execute in order. Only suppress
// a snippet if that exact text already appeared for this URL in the batch.
type searchBatchKey struct{}
type seenSnippets struct {
	mu    sync.Mutex
	byURL map[string]map[string]bool
}

func WithSearchBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, searchBatchKey{}, &seenSnippets{byURL: make(map[string]map[string]bool)})
}

func (batch *seenSnippets) write(b *strings.Builder, r searxResult) {
	text := snippetText(r.Content)
	if batch != nil {
		batch.mu.Lock()
		defer batch.mu.Unlock()
		seen := batch.byURL
		key := resultKey(r)
		if seen[key] == nil {
			seen[key] = make(map[string]bool)
		} else if seen[key][text] && text != "" {
			b.WriteString("\n   [Repeated URL and snippet]")
			return
		} else {
			b.WriteString("\n   [Repeated URL]")
		}
		seen[key][text] = true
	}
	if text != "" {
		fmt.Fprintf(b, "\n   %s", text)
	}
}

const noResultsText = "(no results)"

// searchOpts is a validated search request.
type searchOpts struct {
	query      string
	n, page    int
	engines    []string
	categories []string
	language   string
	timeRange  string
}

// defaultCategories is the portable stock-SearXNG default: every instance
// ships "general". Owners whose SearXNG defines the IT vertical opt in via
// web_search_categories (e.g. "general,it") or per call with categories.
var defaultCategories = []string{"general"}

var (
	// Some versions of the Brave adapter turn /go/v1/... into a hostless
	// HTTP URL. Only this known path belongs on Brave's confirmation page.
	bravePath      = regexp.MustCompile(`^(?:https?://)?/go/v1/[a-zA-Z0-9_-]+$`)
	engineNameRe   = regexp.MustCompile(`^[A-Za-z0-9 _.-]{1,64}$`)
	categoryNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 &_-]{0,39}$`)
	languageRe     = regexp.MustCompile(`^[A-Za-z]{2,3}([-_][A-Za-z]{2,4})?$`)
)

func parseSearchOpts(query string, results, page int, engines, categories, language, timeRange string) (searchOpts, error) {
	return parseSearchOptsWithDefaults(query, results, page, engines, categories, language, timeRange, defaultCategories)
}

func parseSearchOptsWithDefaults(query string, results, page int, engines, categories, language, timeRange string, defaults []string) (searchOpts, error) {
	opts := searchOpts{query: strings.TrimSpace(query)}
	opts.n = results
	if opts.n <= 0 {
		opts.n = 8
	}
	if opts.n > searchMaxResults {
		opts.n = searchMaxResults
	}
	opts.page = page
	if opts.page < 1 {
		opts.page = 1
	}
	if opts.page > int(^uint(0)>>1)/searchMaxResults {
		return searchOpts{}, errors.New("page number is too large")
	}
	if engines = strings.TrimSpace(engines); engines != "" {
		for _, e := range strings.Split(engines, ",") {
			if e = strings.TrimSpace(e); e == "" {
				continue
			}
			if !engineNameRe.MatchString(e) {
				return searchOpts{}, fmt.Errorf("bad engine name %q (letters, digits, spaces, dot, - and _ only)", e)
			}
			opts.engines = append(opts.engines, strings.ToLower(e))
		}
		if len(opts.engines) > 8 {
			return searchOpts{}, fmt.Errorf("at most 8 engines per search (got %d)", len(opts.engines))
		}
	}
	if categories = strings.TrimSpace(categories); categories == "" {
		if len(defaults) == 0 {
			defaults = defaultCategories
		}
		opts.categories = append([]string{}, defaults...)
	} else {
		for _, c := range strings.Split(categories, ",") {
			if c = strings.TrimSpace(c); c == "" {
				continue
			}
			if !categoryNameRe.MatchString(c) {
				return searchOpts{}, fmt.Errorf("bad category name %q (unsupported characters)", c)
			}
			opts.categories = append(opts.categories, c)
		}
		if len(opts.categories) == 0 {
			return searchOpts{}, errors.New("give at least one category")
		}
		if len(opts.categories) > 5 {
			return searchOpts{}, fmt.Errorf("at most 5 categories per search (got %d)", len(opts.categories))
		}
	}
	if opts.language = strings.TrimSpace(language); opts.language != "" && !languageRe.MatchString(opts.language) {
		return searchOpts{}, fmt.Errorf("language must look like en or en-US (got %q)", language)
	}
	if opts.timeRange = strings.ToLower(strings.TrimSpace(timeRange)); opts.timeRange != "" {
		switch opts.timeRange {
		case "day", "month", "year":
		default:
			return searchOpts{}, fmt.Errorf("time_range must be day, month, or year (got %q)", timeRange)
		}
	}
	// SearXNG unions explicitly supplied categories with named engines.
	// A targeted engine request must not also fan out to default categories.
	if len(opts.engines) > 0 {
		opts.categories = nil
	}
	return opts, nil
}

func searchCacheKey(opts searchOpts) string {
	return strings.Join([]string{
		opts.query,
		strconv.Itoa(opts.n),
		strconv.Itoa(opts.page),
		strings.ToLower(strings.Join(opts.engines, ",")),
		strings.Join(opts.categories, ","),
		strings.ToLower(opts.language),
		opts.timeRange,
	}, "\x00")
}

// searchWithRetry runs one search, retrying once after a short backoff when
// the instance answers too slowly or reports itself overloaded (429/502/503/504).
func (w *WebsearchTool) searchWithRetry(ctx context.Context, opts searchOpts) (searchPage, error) {
	body, status, timedOut, err := w.fetchSearchBody(ctx, opts)
	if err == nil && retryableSearchStatus(status) {
		if sleepForRetry(ctx) {
			body, status, timedOut, err = w.fetchSearchBody(ctx, opts)
		}
	} else if timedOut && ctx.Err() == nil {
		if sleepForRetry(ctx) {
			body, status, timedOut, err = w.fetchSearchBody(ctx, opts)
		}
	}
	if ctx.Err() != nil {
		return searchPage{}, ctx.Err()
	}
	if err != nil {
		if timedOut {
			return searchPage{}, fmt.Errorf("search request timed out: %w", err)
		}
		return searchPage{}, fmt.Errorf("could not reach SearXNG at %s (is the service running?): %w", w.baseURL, err)
	}
	return w.parseSearchResults(ctx, body, status, opts)
}

func sleepForRetry(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(searchRetryBackoff):
		return true
	}
}

func retryableSearchStatus(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusGatewayTimeout
}

// fetchSearchBody runs one SearXNG request and returns the raw payload.
// Transport failures come back as err (with timedOut set for timeouts);
// HTTP statuses — including errors — come back for the caller to interpret.
func (w *WebsearchTool) fetchSearchBody(ctx context.Context, opts searchOpts) (body []byte, status int, timedOut bool, err error) {
	q := url.Values{}
	q.Set("q", opts.query)
	q.Set("format", "json")
	q.Set("pageno", strconv.Itoa(opts.page))
	if len(opts.engines) > 0 {
		q.Set("engines", strings.Join(opts.engines, ","))
	} else if len(opts.categories) > 0 {
		q.Set("categories", strings.Join(opts.categories, ","))
	}
	if opts.language != "" {
		q.Set("language", opts.language)
	}
	if opts.timeRange != "" {
		q.Set("time_range", opts.timeRange)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		w.baseURL+"/search?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, false, err
	}
	req.Header.Set("User-Agent", w.userAgent)
	resp, err := w.client.Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, 0, true, err
		}
		return nil, 0, false, err
	}
	defer resp.Body.Close()

	var truncated bool
	body, truncated, err = readBounded(resp.Body, 4<<20)
	if err != nil {
		var ne net.Error
		return nil, resp.StatusCode, errors.As(err, &ne) && ne.Timeout(), fmt.Errorf("search response cut short: %w", err)
	}
	if truncated && resp.StatusCode == http.StatusOK {
		return nil, resp.StatusCode, false, errors.New("search response exceeds the 4MiB download limit")
	}
	return body, resp.StatusCode, false, nil
}

func (w *WebsearchTool) parseSearchResults(ctx context.Context, body []byte, status int, opts searchOpts) (searchPage, error) {
	if status == http.StatusForbidden {
		return searchPage{}, errors.New("SearXNG refused the machine query (HTTP 403) — the JSON format is likely disabled; add \"json\" to search: formats: in its settings.yml")
	}
	if status != http.StatusOK {
		excerpt := strings.TrimSpace(string(body))
		if len(excerpt) > 300 {
			excerpt = BytePrefix(excerpt, 300) + "..."
		}
		return searchPage{}, fmt.Errorf("search failed with HTTP %d%s", status, excerptSuffix(excerpt))
	}

	var sr searxResponse
	if err := json.Unmarshal(body, &sr); err != nil {
		if looksLikeHTML(string(body)) {
			return searchPage{}, fmt.Errorf("could not parse search results: %w (SearXNG returned an HTML page — the JSON format is likely disabled; add \"json\" to search: formats: in its settings.yml)", err)
		}
		return searchPage{}, fmt.Errorf("could not parse search results: %w", err)
	}
	if sr.Error != nil && *sr.Error != "" {
		return searchPage{}, fmt.Errorf("search error: %s", *sr.Error)
	}
	var usable, indirect []searxResult
	for _, result := range sr.Results {
		if result.Engine == "brave" && bravePath.MatchString(result.URL) {
			_, token, _ := strings.Cut(result.URL, "/go/v1/")
			result.URL = sourceURL("https://search.brave.com/go/v1/"+token, nil)
			if result.URL != "" {
				result.braveLink = true
				if len(opts.engines) == 1 && opts.engines[0] == "brave" {
					usable = append(usable, result)
				} else {
					indirect = append(indirect, result)
				}
			}
			continue
		}
		link := sourceURL(result.URL, nil)
		if link == "" && result.URL == "" {
			for _, asset := range []sourceText{result.Image, result.File, result.Audio, result.Player} {
				if link = mediaURL(asset, nil); link != "" {
					break
				}
			}
		}
		if link != "" {
			result.URL = link
			usable = append(usable, result)
		}
	}
	// Prefer direct sources in mixed searches. For Brave alone keep the
	// engine's order, including confirmation pages before video extras.
	results := dedupResults(append(usable, indirect...))
	cards := sr.cards()
	if len(results) == 0 && cards == "" {
		if failures := silentEngines(sr.UnresponsiveEngines); failures.count > 0 {
			hint := w.otherSearchEngines(ctx, opts, sr.UnresponsiveEngines)
			if ctx.Err() != nil {
				return searchPage{}, ctx.Err()
			}
			return searchPage{}, fmt.Errorf("no results while engines failed: %s. Change engines or categories before searching again. Repeating the query won't clear a block.%s", failures.description(), hint)
		}
		if len(sr.Results) > 0 {
			return searchPage{}, errors.New("search returned results but none had usable HTTP(S) addresses")
		}
		return searchPage{}, nil
	}
	return searchPage{results: slices.Clone(results[:min(len(results), opts.n)]), cards: cards, silent: silentEngines(sr.UnresponsiveEngines)}, nil
}

func (w *WebsearchTool) presentSearch(ctx context.Context, page searchPage, opts searchOpts) string {
	prefix := "s" + strings.ToLower(rand.Text()) + "-"
	refs := make(map[string]string, len(page.results))
	batch, _ := ctx.Value(searchBatchKey{}).(*seenSnippets)
	var b strings.Builder
	if page.empty() {
		b.WriteString(noResultsText)
	} else {
		b.WriteString(page.cards)
	}
	for i, r := range page.results {
		id := fmt.Sprintf("%sr%d", prefix, (opts.page-1)*opts.n+i+1)
		refs[id] = r.URL
		title := snippetText(r.Title)
		if title == "" {
			title = strings.TrimSpace(r.URL)
		}
		fmt.Fprintf(&b, "[%s] %s", id, title)
		date := r.PublishedDate
		if r.PublicationDate != "" {
			date = string(r.PublicationDate)
		}
		if d := snippetText(shortDate(date)); d != "" {
			fmt.Fprintf(&b, " — reported date %s", d)
		}
		engines := append([]string{}, r.Engines...)
		if len(engines) == 0 && r.Engine != "" {
			engines = []string{r.Engine}
		}
		if eng := sourceNames(engines, 8); eng != "" {
			fmt.Fprintf(&b, " [%s]", eng)
		}
		if r.braveLink {
			b.WriteString(" [Brave confirmation page]")
		}
		fmt.Fprintf(&b, "\n   %s", r.URL)
		batch.write(&b, r)
		r.writeText(&b)
		base, _ := url.Parse(r.URL)
		if details := r.details(); details != "" {
			fmt.Fprintf(&b, "\n   %s", details)
		}
		links := []resultLink{
			{"pdf", "PDF", string(r.PDFURL)}, {"html", "Full text", string(r.HTMLURL)},
		}
		seen := map[string]bool{r.URL: true}
		for _, extra := range append(links, r.links(base)...) {
			if link := sourceURL(extra.raw, base); link != "" && !seen[link] {
				seen[link] = true
				ref := id + "." + extra.suffix
				refs[ref] = link
				fmt.Fprintf(&b, "\n   [%s] %s: %s", ref, extra.label, link)
			}
		}
		b.WriteString("\n")
	}
	if failures := page.silent; failures.count > 0 {
		fmt.Fprintf(&b, "\n[%d engine(s) silent: %s]", failures.count, failures.description())
	}
	if len(page.results) > 0 {
		charCap := w.maxChars
		if charCap <= 0 {
			charCap = fetchMaxChars
		}
		fmt.Fprintf(&b, "\n[fetch: url or listed result ID (max_chars overrides the %d-char cap)]", charCap)
	}
	owner, _ := ctx.Value(jobSessionKey{}).(string)
	w.refMu.Lock()
	if w.lastRefs == nil {
		w.lastRefs = make(map[string]searchRefs)
	}
	branch, _ := ctx.Value(webBranchKey{}).(string)
	w.lastRefs[owner] = searchRefs{branch, refs}
	w.refMu.Unlock()
	return strings.TrimSpace(b.String()) + page.note
}

// On failure, show untried choices from this instance. A disabled engine
// can be requested by name. Never send the query to another engine here.
func (w *WebsearchTool) otherSearchEngines(parent context.Context, opts searchOpts, failed [][]string) string {
	engines, err := w.searchEngines(parent)
	if err != nil {
		return ""
	}
	tried := make(map[string]bool)
	for _, name := range opts.engines {
		tried[name] = true
	}
	for _, f := range failed {
		if len(f) > 0 {
			tried[f[0]] = true
		}
	}
	var choices []searchEngine
	for _, e := range engines {
		if tried[e.Name] || !engineNameRe.MatchString(e.Name) {
			continue
		}
		if e.Enabled && slices.ContainsFunc(e.Categories, func(c string) bool { return slices.Contains(opts.categories, c) }) {
			continue
		}
		choices = append(choices, e)
	}
	if len(choices) == 0 {
		return ""
	}
	return " Set engines to a relevant untried source from the list below.\n" + formatSources(choices)
}

func resultKey(r searxResult) string {
	key := normalizeResultURL(r.URL)
	// Different assets on one collection page need separate references.
	if r.Image != "" || r.File != "" || r.Audio != "" || r.Player != "" {
		base, _ := url.Parse(r.URL)
		for _, link := range r.links(base) {
			if link.suffix != "preview" && link.raw != "" {
				key += "\x00" + link.raw
			}
		}
	}
	return key
}

// dedupResults merges repeat hits for one address without losing alternate
// full-text links or citation fields, keeping first-ranked. Comparison normalizes case, fragments,
// trailing slashes, and utm_* parameters.
func dedupResults(in []searxResult) []searxResult {
	seen := make(map[string]int, len(in))
	out := make([]searxResult, 0, len(in))
	for _, r := range in {
		key := resultKey(r)
		if index, exists := seen[key]; exists {
			mergeSourceResult(&out[index], r)
			continue
		}
		seen[key] = len(out)
		out = append(out, r)
	}
	return out
}

func normalizeResultURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	u.Fragment = ""
	u.Host = strings.ToLower(u.Host)
	if len(u.Path) > 1 {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	if q, err := url.ParseQuery(u.RawQuery); err == nil {
		for k := range q {
			if strings.HasPrefix(strings.ToLower(k), "utm_") {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// snippetText flattens a result snippet to one line and caps its length.
func snippetText(s string) string {
	s = strings.Join(strings.Fields(html.UnescapeString(strings.TrimSpace(s))), " ")
	s = strings.ReplaceAll(s, "\x00", "")
	if r := []rune(s); len(r) > searchSnippetMaxRunes {
		s = string(r[:searchSnippetMaxRunes]) + "..."
	}
	return s
}

// Preserve reasons: a rate limit, parser failure and timeout require different
// follow-ups. Bound external diagnostics just like snippets.
type engineFailures struct {
	count int
	names []string
}

func (f engineFailures) description() string {
	desc := strings.Join(f.names, ", ")
	if f.count > len(f.names) {
		desc += fmt.Sprintf(" [%d more omitted]", f.count-len(f.names))
	}
	return desc
}

func silentEngines(ues [][]string) engineFailures {
	var names []string
	seen := map[string]bool{}
	for _, ue := range ues {
		if len(ue) == 0 || strings.TrimSpace(ue[0]) == "" {
			continue
		}
		name := snippetText(ue[0])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if len(names) >= 32 {
			continue
		}
		if len(ue) > 1 {
			if reason := snippetText(strings.Join(ue[1:], "; ")); reason != "" {
				name += " (" + reason + ")"
			}
		}
		names = append(names, name)
	}
	return engineFailures{len(seen), names}
}

type searchEngine struct {
	Name       string
	Enabled    bool
	Categories []string
}

func (w *WebsearchTool) searchEngines(parent context.Context) ([]searchEngine, error) {
	ctx, cancel := context.WithTimeout(parent, httpProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.baseURL+"/config", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", w.userAgent)
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("SearXNG /config returned HTTP %d", resp.StatusCode)
	}
	var config struct{ Engines []searchEngine }
	body, truncated, err := readBounded(resp.Body, 1<<20)
	if err != nil {
		return nil, err
	}
	if truncated || json.Unmarshal(body, &config) != nil || len(config.Engines) == 0 {
		return nil, errors.New("no usable SearXNG engine list at /config")
	}
	return config.Engines, nil
}

func (w *WebsearchTool) discover(ctx context.Context) (string, error) {
	engines, err := w.searchEngines(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Default categories: %s. Set categories for a group or engines for specific sources. Use the exact names below. Availability varies.\n%s", strings.Join(w.defaultCats, ","), formatSources(engines)), nil
}

func formatSources(engines []searchEngine) string {
	groups := map[string][]string{}
	var named []string
	for _, e := range engines {
		if !engineNameRe.MatchString(e.Name) {
			continue
		}
		grouped := false
		for _, c := range e.Categories {
			if e.Enabled && categoryNameRe.MatchString(c) {
				groups[c] = append(groups[c], e.Name)
				grouped = true
			}
		}
		if !grouped {
			named = append(named, e.Name)
		}
	}
	var cats []string
	for c := range groups {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	var b strings.Builder

	for _, c := range cats {
		sort.Strings(groups[c])
		fmt.Fprintf(&b, "%s: %s\n", c, strings.Join(groups[c], ", "))
		if b.Len() > 12000 {
			return BytePrefix(b.String(), 12000) + " [list clipped]"
		}
	}
	if len(named) > 0 {
		sort.Strings(named)
		fmt.Fprintf(&b, "By name only: %s", strings.Join(named, ", "))
	}
	if b.Len() > 12000 {
		return BytePrefix(b.String(), 12000) + " [list clipped]"
	}
	return strings.TrimSpace(b.String())
}
