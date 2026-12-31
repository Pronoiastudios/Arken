package tools

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	searchTimeout       = time.Duration(0)
	fetchTimeout        = time.Duration(0)
	httpProbeTimeout    = 5 * time.Second
	searchRetryBackoff  = 500 * time.Millisecond
	wakePollInterval    = 250 * time.Millisecond
	wakeMaxWait         = time.Duration(0)
	wakeStartTimeout    = time.Duration(0)
	defaultWebUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
)

const (
	searchMaxResults = 10
	// hardCapFetchedChars bounds a single per-call max_chars override so a
	// careless value cannot stuff the whole model context in one tool result.
	hardCapFetchedChars = 512 << 10
	minFetchedChars     = 1024
	maxFetchedLinks     = 15
	linkTextMaxRunes    = 80
	// searchSnippetMaxRunes caps one result's snippet: search is triage,
	// full text comes from fetch.
	searchSnippetMaxRunes = 400
)

// WebTimeouts separates search/download deadlines from PDF parsing.
// Search and Fetch accept zero to rely on explicit cancellation.
type WebTimeouts struct{ Search, Fetch, PDF time.Duration }

type WebsearchTool struct {
	cacheDir     string
	baseURL      string
	service      string
	client       *http.Client
	fetchClient  *http.Client
	userAgent    string
	allowPrivate bool
	// Effective caps for this instance. Non-positive means "use the package
	// default"; see normalizeFetchLimits.
	maxChars                    int
	maxBytes                    int
	pdfMaxBytes                 int
	pdfParseTimeout             time.Duration
	searchTimeout, fetchTimeout time.Duration
	// Default SearXNG categories when the call omits them. Wired from
	// web_search_categories (portable default "general"); the model can
	// still override per call with categories.
	defaultCats []string
	startedByUs bool

	mu         sync.Mutex
	probe      func() bool
	awakeKnown bool

	// Cache content is shared, but references belong to a session and a
	// particular search presentation. Old IDs can expire, never change URL.
	refMu    sync.Mutex
	lastRefs map[string]searchRefs

	// Short-TTL caches for repeat questions in one session.
	cacheMu     sync.Mutex
	searchCache map[string]searchCacheEntry
	fetchCache  map[string]fetchCacheEntry
}

func newWebsearch(baseURL, service, userAgent string, allowPrivate bool) *WebsearchTool {
	return newWebsearchWithCategories(baseURL, service, userAgent, allowPrivate, nil)
}

func newWebsearchWithCategories(baseURL, service, userAgent string, allowPrivate bool, defaultCats []string) *WebsearchTool {
	if len(defaultCats) == 0 {
		defaultCats = append([]string{}, defaultCategories...)
	}
	w := &WebsearchTool{
		baseURL:         strings.TrimRight(baseURL, "/"),
		service:         service,
		userAgent:       userAgent,
		allowPrivate:    allowPrivate,
		maxChars:        fetchMaxChars,
		maxBytes:        fetchMaxBytes,
		pdfMaxBytes:     pdfMaxBytes,
		pdfParseTimeout: pdfExtractTimeout,
		searchTimeout:   searchTimeout,
		fetchTimeout:    fetchTimeout,
		defaultCats:     append([]string{}, defaultCats...),
		client:          &http.Client{Timeout: searchTimeout},
		searchCache:     map[string]searchCacheEntry{},
		fetchCache:      map[string]fetchCacheEntry{},
	}
	if w.userAgent == "" {
		w.userAgent = defaultWebUserAgent
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSHandshakeTimeout = 30 * time.Second
	w.client.Transport = transport.Clone()
	transport.DialContext = w.dialContext
	// A proxy resolves the target itself, defeating our vetted-IP pin.
	if !allowPrivate {
		transport.Proxy = nil
	}
	w.fetchClient = &http.Client{
		Timeout:   fetchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			previous := via[len(via)-1].URL
			if previous.Scheme != req.URL.Scheme || !strings.EqualFold(previous.Host, req.URL.Host) {
				req.Header.Del("Referer")
			}
			if req.URL.User != nil {
				return errors.New("redirect addresses with embedded credentials are refused")
			}
			if !w.allowPrivate {
				host := req.URL.Hostname()
				if ip := net.ParseIP(host); ip != nil {
					if isPrivateIP(ip) {
						return errPrivateAddress
					}
				} else if ips, err := lookupAddrs(req.Context(), host); err == nil {
					if publicAddr(host, ips) == nil {
						return errPrivateAddress
					}
				}
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		},
	}
	return w
}

func NewWebsearchTool(baseURL, service, userAgent string, allowPrivate bool) (Tool, func()) {
	return NewWebsearchToolWithLimits(baseURL, service, userAgent, allowPrivate, 0, 0, 0)
}

// NewWebsearchToolWithLimits is NewWebsearchTool with explicit caps. Any
// non-positive limit falls back to the package default (128k chars,
// 512KiB page bytes, 50MiB PDFs); see normalizeFetchLimits.
func NewWebsearchToolWithLimits(baseURL, service, userAgent string, allowPrivate bool, maxChars, maxBytes, pdfbytes int) (Tool, func()) {
	return NewWebsearchToolWithLimitsAndCategories(baseURL, service, userAgent, allowPrivate, maxChars, maxBytes, pdfbytes, nil, nil, "")
}

// NewWebsearchToolWithLimitsAndCategories is NewWebsearchToolWithLimits
// with explicit categories and timeouts. Empty categories use "general";
// per-call categories override them. Nil timeouts use the defaults; zero
// Search/Fetch disables that deadline. PDF uses its default when nonpositive.
func NewWebsearchToolWithLimitsAndCategories(baseURL, service, userAgent string, allowPrivate bool, maxChars, maxBytes, pdfbytes int, defaultCats []string, timeouts *WebTimeouts, cacheDir string) (Tool, func()) {
	w := newWebsearchWithCategories(baseURL, service, userAgent, allowPrivate, normalizeDefaultCats(defaultCats))
	w.cacheDir = cacheDir
	w.maxChars, w.maxBytes, w.pdfMaxBytes = normalizeFetchLimits(maxChars, maxBytes, pdfbytes)
	if timeouts != nil {
		w.searchTimeout, w.fetchTimeout = timeouts.Search, timeouts.Fetch
		w.client.Timeout, w.fetchClient.Timeout = timeouts.Search, timeouts.Fetch
		if timeouts.PDF > 0 {
			w.pdfParseTimeout = timeouts.PDF
		}
	}
	return w.asTool(), func() {
		w.fetchClient.CloseIdleConnections()
		w.client.CloseIdleConnections()
		w.stopIfWeStartedIt(context.Background())
	}
}

// normalizeDefaultCats validates an instance-level category list, falling
// back to the portable default when empty. Per-call values are validated
// the same way in parseSearchOpts.
func normalizeDefaultCats(cats []string) []string {
	if len(cats) == 0 {
		return append([]string{}, defaultCategories...)
	}
	var out []string
	for _, c := range cats {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		if !categoryNameRe.MatchString(c) {
			continue
		}
		out = append(out, c)
		if len(out) >= 5 {
			break
		}
	}
	if len(out) == 0 {
		return append([]string{}, defaultCategories...)
	}
	return out
}

const webSearchProperties = `
    "discover": {"type":"boolean","const":true,"description":"List available source names."},
    "query": {"type":"string","pattern":"\\S"},
    "results": {"type":"integer","default":8,"minimum":1,"maximum":10},
    "page": {"type":"integer","minimum":1},
    "engines": {"type":"string","description":"Up to 8 comma-separated names, e.g. wikicommons.images. This overrides categories."},
    "categories": {"type":"string","description":"Comma-separated. Try a short subject for images, title or author for books."},
    "language": {"type":"string"},
    "time_range": {"type":"string","enum":["day","month","year"]},
    "refresh": {"type":"boolean","description":"Bypass cache."}
`

// WebSearchOnly advertises the part of web that works with a deny-all gate.
func WebSearchOnly(t Tool) Tool {
	t.Description = "Search SearXNG. Set exactly one of discover or query."
	t.Parameters = json.RawMessage(`{
        "type":"object","properties":{` + webSearchProperties + `},
        "oneOf":[{"required":["discover"]},{"required":["query"]}],
        "additionalProperties": false
    }`)
	return t
}

func (w *WebsearchTool) asTool() Tool {
	return Tool{
		Name:        "web",
		Description: "Set exactly one of discover, query, url, fetch_ref. Fetch page/PDF text or images with approval. For large images try a preview.",
		Parameters: json.RawMessage(`{
            "type":"object",
            "properties":{
                ` + webSearchProperties + `,
                "url":{"type":"string","pattern":"\\S"},
                "fetch_ref":{"type":"string","pattern":"\\S","description":"Copy the listed ID exactly. After another search or restart, use url."},
                "max_chars":{"type":"integer","minimum":1024,"maximum":524288},
                "license":{"type":"boolean","description":"Fetch license via Commons API with file page url or fetch_ref."},
                "save":{"type":"boolean","description":"Cache bytes only, up to 50 MiB."}
            },
            "oneOf":[{"required":["discover"]},{"required":["query"]},{"required":["url"]},{"required":["fetch_ref"]}]
        }`),
		Run:          w.run,
		RunResult:    w.runResult,
		approvalArgs: w.approvalArgs,
		expireRefs: func(owner string) {
			w.refMu.Lock()
			delete(w.lastRefs, owner)
			w.refMu.Unlock()
		},
	}
}

type webArgs struct {
	Discover   bool   `json:"discover"`
	License    bool   `json:"license"`
	Save       bool   `json:"save"`
	Query      string `json:"query"`
	URL        string `json:"url"`
	FetchRef   string `json:"fetch_ref"`
	Results    int    `json:"results"`
	Page       int    `json:"page"`
	Engines    string `json:"engines"`
	Categories string `json:"categories"`
	Language   string `json:"language"`
	TimeRange  string `json:"time_range"`
	MaxChars   int    `json:"max_chars"`
	Refresh    bool   `json:"refresh"`
}

func parseWebArgs(raw json.RawMessage) (webArgs, error) {
	var a webArgs
	if err := jsonv2.Unmarshal(raw, &a, json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false)); err != nil {
		return a, fmt.Errorf("bad arguments: %w", err)
	}
	a.Query = strings.TrimSpace(a.Query)
	a.URL = strings.TrimSpace(a.URL)
	a.FetchRef = strings.TrimSpace(a.FetchRef)
	if a.License && (a.Save || (a.URL == "" && a.FetchRef == "")) {
		return a, errors.New("license requires a Commons file page url or fetch_ref without save")
	}
	if a.Save && a.URL == "" && a.FetchRef == "" {
		return a, errors.New("save requires url or fetch_ref")
	}
	given := 0
	if a.Discover {
		given++
	}
	for _, s := range []string{a.Query, a.URL, a.FetchRef} {
		if s != "" {
			given++
		}
	}
	switch given {
	case 0:
		return a, errors.New(`missing web target. To fetch a page, retry with {"url":"<full URL>"}. Use query for search, discover:true to list sources, or fetch_ref for a listed ID.`)
	case 1:
		return a, nil
	default:
		return a, errors.New("give only one of query, url, fetch_ref, or discover")
	}
}

type searchRefs struct {
	branch string
	urls   map[string]string
}

type webBranchKey struct{}

// WithWebBranch scopes result IDs independently of session-owned jobs.
func WithWebBranch(ctx context.Context, branch string) context.Context {
	return context.WithValue(ctx, webBranchKey{}, branch)
}

func (w *WebsearchTool) resolveFetchRef(ctx context.Context, ref string) (string, error) {
	owner, _ := ctx.Value(jobSessionKey{}).(string)
	w.refMu.Lock()
	branch, _ := ctx.Value(webBranchKey{}).(string)
	refs := w.lastRefs[owner]
	var target string
	if refs.branch == branch {
		target = refs.urls[strings.ToLower(ref)]
	}
	w.refMu.Unlock()
	if target == "" {
		return "", fmt.Errorf("unknown result %q in this session (or expired) — use its URL or search again and copy the listed result ID", ref)
	}
	return target, nil
}

func (w *WebsearchTool) fetchTarget(ctx context.Context, a webArgs) (string, error) {
	target := a.URL
	if a.FetchRef != "" {
		var err error
		target, err = w.resolveFetchRef(ctx, a.FetchRef)
		if err != nil {
			return "", err
		}
	}
	if a.License {
		return commonsLicenseURL(target)
	}
	return target, nil
}

func (w *WebsearchTool) approvalArgs(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	a, err := parseWebArgs(raw)
	if err != nil {
		return nil, err
	}
	if a.FetchRef == "" && !a.License {
		return raw, nil
	}
	target, err := w.fetchTarget(ctx, a)
	if err != nil {
		return nil, err
	}
	// The dialog shows the URL. Run still receives the original reference
	// and checks it again after approval.
	return json.Marshal(struct {
		URL  string `json:"url"`
		Save bool   `json:"save,omitempty"`
	}{URL: target, Save: a.Save})
}

func (w *WebsearchTool) run(ctx context.Context, raw json.RawMessage) (string, error) {
	res, err := w.runResult(ctx, raw)
	return res.Content, err
}

func (w *WebsearchTool) runResult(ctx context.Context, raw json.RawMessage) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	a, err := parseWebArgs(raw)
	if err != nil {
		return Result{}, err
	}
	if a.FetchRef != "" || a.License {
		a.URL, err = w.fetchTarget(ctx, a)
		if err != nil {
			return Result{}, err
		}
	}
	if a.URL != "" {
		return w.retrieve(ctx, a)
	}
	out, err := w.search(ctx, a)
	return Result{Content: out}, err
}

func (w *WebsearchTool) search(ctx context.Context, a webArgs) (string, error) {
	if w.baseURL == "" {
		return "", errors.New("web search is not configured — set searxng_url in config.toml")
	}
	var opts searchOpts
	var key string
	if !a.Discover {
		var err error
		opts, err = parseSearchOptsWithDefaults(a.Query, a.Results, a.Page, a.Engines, a.Categories, a.Language, a.TimeRange, w.defaultCats)
		if err != nil {
			return "", err
		}
		key = searchCacheKey(opts)
		if page, ok := w.getSearch(key); ok && !a.Refresh {
			return w.presentSearch(ctx, page, opts), nil
		}
	}
	if w.service != "" {
		w.mu.Lock()
		awake := w.awakeKnown
		w.mu.Unlock()
		if !awake {
			if !w.ready(ctx) {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				if err := w.wake(ctx); err != nil {
					return "", err
				}
			}
			w.setAwake(true)
		}
	}

	// Either endpoint can be the first call after an external shutdown.
	request := func() (searchPage, error) {
		if a.Discover {
			out, err := w.discover(ctx)
			return searchPage{cards: out}, err
		}
		return w.searchWithRetry(ctx, opts)
	}
	page, err := request()
	if w.service != "" && isConnRefused(err) && ctx.Err() == nil {
		w.setAwake(false)
		if wakeErr := w.wake(ctx); wakeErr != nil {
			return "", wakeErr
		}
		page, err = request()
		w.setAwake(!isConnRefused(err))
	}
	if err != nil || a.Discover {
		return page.cards, err
	}
	// Keep the fallback warning with the filtered cache entry. Reuse a
	// cached unfiltered query without turning it into a filtered result.
	if page.empty() && opts.timeRange != "" {
		unfiltered := opts
		unfiltered.timeRange = ""
		plainKey := searchCacheKey(unfiltered)
		plain, hit := w.getSearch(plainKey)
		if a.Refresh {
			hit = false
		}
		var err2 error
		if !hit {
			plain, err2 = w.searchWithRetry(ctx, unfiltered)
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err2 == nil && !plain.empty() {
			page = plain
			if !hit {
				w.putSearch(plainKey, plain)
			}
			page.note = fmt.Sprintf("\n\n[no results in the past %s — showing unfiltered results]", opts.timeRange)
		} else if err2 != nil {
			page.note = fmt.Sprintf("\n\n[unfiltered fallback failed: %v]", err2)
		}
	}
	w.setAwake(true)
	w.putSearch(key, page)
	return w.presentSearch(ctx, page, opts), nil
}
