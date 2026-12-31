package tools

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWebFetchesPageAndStripsHTML(t *testing.T) {
	page := `<!doctype html><html><head><style>body{color:red}</style></head>
<body><script>var x=1;</script><h1>Title</h1><p>First &amp; foremost.</p><div>Second line.</div></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Title", "First & foremost.", "Second line."} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "var x=1") || strings.Contains(out, "color:red") {
		t.Fatalf("script/style must be stripped:\n%s", out)
	}
}

func TestWebFetchPlainText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "just text\nsecond line")
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "just text") || !strings.Contains(out, "second line") {
		t.Fatalf("plain text must come through verbatim:\n%s", out)
	}
}

func TestWebFetchRefusesBinary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		fmt.Fprint(w, "not really a png")
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err == nil || !strings.Contains(err.Error(), "not a text page") {
		t.Fatalf("binary content must be refused plainly: %v", err)
	}
}

func TestWebFetchHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("HTTP errors must be surfaced: %v", err)
	}
}

func TestWebFetchTruncatesHugePage(t *testing.T) {
	body := strings.Repeat("word ", 40000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[page truncated") {
		t.Fatalf("huge pages must announce truncation")
	}
	if len(out) > fetchMaxChars+200 {
		t.Fatalf("output must stay near the cap, got %d chars", len(out))
	}
}

func TestWebFetchCachesRepeatFetches(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "stable page")
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	first, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	second, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if first != second || hits != 1 {
		t.Fatalf("repeat fetch must come from cache: hits=%d", hits)
	}
	if _, err := searchCall(t, tool, map[string]any{"url": srv.URL, "max_chars": 5000}); err != nil {
		t.Fatal(err)
	}
	if hits != 2 {
		t.Fatalf("a new char budget must miss the cache: hits=%d", hits)
	}
}

func TestWebFetchDoesNotCachePDFSaves(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(testPDFBytes)
	}))
	t.Cleanup(srv.Close)
	pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	first, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("re-fetch must report the same path:\n%s\n---\n%s", first, second)
	}
	if hits != 2 {
		t.Fatalf("PDF saves report disk state and must re-download: hits=%d", hits)
	}
}

func TestWebRejectsQueryAndURLTogether(t *testing.T) {
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	if _, err := searchCall(t, tool, map[string]any{"query": "x", "url": "https://a.b"}); err == nil ||
		!strings.Contains(err.Error(), "only one of") {
		t.Fatalf("query+url must be refused: %v", err)
	}
	if _, err := searchCall(t, tool, map[string]any{"max_chars": 8192, "refresh": false}); err == nil ||
		!strings.Contains(err.Error(), `{"url":"<full URL>"}`) {
		t.Fatalf("options without a target must return a minimal fetch example: %v", err)
	}
	if _, err := searchCall(t, tool, map[string]any{"url": "not a url"}); err == nil {
		t.Fatal("malformed url must be refused")
	}
}

func TestWebFetchRefusesNonHTTPScheme(t *testing.T) {
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	if _, err := searchCall(t, tool, map[string]any{"url": "file:///etc/passwd"}); err == nil {
		t.Fatal("file:// must be refused")
	}
}

func TestWebSearchStillWorksWithoutBaseURLConfig(t *testing.T) {
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("search without searxng_url must fail plainly: %v", err)
	}
}

func TestCapFetchedTextKeepsWholeSmallPages(t *testing.T) {
	out := capFetchedText("one\ntwo\nthree", false, fetchMaxChars)
	if out != "one\ntwo\nthree" {
		t.Fatalf("small pages must pass through: %q", out)
	}
}

func TestWebFetchDecodesLatin1(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		_, _ = w.Write([]byte("<html><body>caf\xe9 cr\xe8me</body></html>"))
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "café crème") {
		t.Fatalf("latin-1 must decode to UTF-8, got:\n%s", out)
	}
}

func TestWebFetchKeepsTableCellsApart(t *testing.T) {
	page := `<html><body><table><tr><td>alpha</td><td>beta</td></tr>` +
		`<tr><td>gamma</td><td>delta</td></tr></table></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "alpha | beta") || !strings.Contains(out, "gamma | delta") {
		t.Fatalf("cells must stay separated, got:\n%s", out)
	}
}

func TestWebFetchRefusesPrivateAddressByDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", false)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err == nil || !strings.Contains(err.Error(), "private address") ||
		!strings.Contains(err.Error(), "web_fetch_private") {
		t.Fatalf("loopback fetch must be refused with a plain reason: %v", err)
	}
}

func TestWebFetchRefusesRedirectIntoPrivateAddress(t *testing.T) {
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "secret local page")
	}))
	t.Cleanup(inner.Close)
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inner.URL, http.StatusFound)
	}))
	t.Cleanup(outer.Close)

	tool, stop := NewWebsearchTool("", "", "", false)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": outer.URL})
	if err == nil || !strings.Contains(err.Error(), "private address") {
		t.Fatalf("redirect into a private address must be refused: %v", err)
	}

	allowed, stopA := NewWebsearchTool("", "", "", true)
	defer stopA()
	out, err := searchCall(t, allowed, map[string]any{"url": outer.URL})
	if err != nil || !strings.Contains(out, "secret local page") {
		t.Fatalf("opt-out must allow the fetch: %v %q", err, out)
	}
}

func TestWebFetchListsPageLinks(t *testing.T) {
	page := `<html><body><p>Read the <a href="/docs/faq">FAQ</a> and` +
		` <a href="https://example.org/other">the other thing</a>.</p></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	want1 := "1. FAQ — " + srv.URL + "/docs/faq"
	want2 := "2. the other thing — https://example.org/other"
	if !strings.Contains(out, "Links on the page:") ||
		!strings.Contains(out, want1) || !strings.Contains(out, want2) {
		t.Fatalf("links must be listed with resolved addresses, got:\n%s", out)
	}
}

func TestFetchRedirectDoesNotLeakSignedURLAcrossOrigins(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ref := r.Referer(); ref != "" {
			t.Errorf("different origin received Referer %q", ref)
		}
		w.Write([]byte("redirected"))
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/signed":
			http.Redirect(w, r, "/same-origin?signature=synthetic", http.StatusFound)
		case "/same-origin":
			if ref := r.Referer(); !strings.HasSuffix(ref, "/signed?signature=synthetic") {
				t.Errorf("same origin received Referer %q", ref)
			}
			http.Redirect(w, r, target.URL, http.StatusFound)
		}
	}))
	defer source.Close()

	w := newWebsearch("", "", "", true)
	resp, err := w.fetchClient.Get(source.URL + "/signed?signature=synthetic")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Request.URL.String() != target.URL || resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch did not reach the redirected origin: %s %s", resp.Status, resp.Request.URL)
	}
}

func TestWebFetchRedirectReportsFinalURLAndResolvesLinksAgainstIt(t *testing.T) {
	var page = `<html><body><p>See the <a href="/docs/faq">FAQ</a></p></body></html>`
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page)
	}))
	t.Cleanup(inner.Close)
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inner.URL+"/final", http.StatusFound)
	}))
	t.Cleanup(outer.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": outer.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[the page redirected to "+inner.URL+"/final]") {
		t.Fatalf("the model must be told where the page landed:\n%s", out)
	}
	if !strings.Contains(out, "FAQ — "+inner.URL+"/docs/faq") {
		t.Fatalf("links must resolve against the final URL, not the requested one:\n%s", out)
	}
}

func TestWebFetchRefusesUserinfoURLs(t *testing.T) {
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	for _, u := range []string{
		"http://user:pass@example.com/",
		"https://alice@example.com/x",
		"http://u%20x:p@example.com/y",
	} {
		_, err := searchCall(t, tool, map[string]any{"url": u})
		if err == nil || !strings.Contains(err.Error(), "credentials") {
			t.Fatalf("userinfo URL %q must be refused: %v", u, err)
		}
	}
}

func TestWebFetchTimeoutPreservesCause(t *testing.T) {
	old := fetchTimeout
	fetchTimeout = 100 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout must preserve its cause: %v", err)
	}
}

func TestWebFetchPrefersMainContent(t *testing.T) {
	page := `<html><body>
		<header><nav><a href="/s">Site nav</a></nav><h1>Banner headline</h1></header>
		<div class="cookie-banner">Accept cookies now</div>
		<aside class="related">Related junk</aside>
		<main><article><h2>Real story</h2><p>Actual content.</p></article></main>
	</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Real story", "Actual content."} {
		if !strings.Contains(out, want) {
			t.Fatalf("main content lost %q:\n%s", want, out)
		}
	}
	for _, forbid := range []string{"Site nav", "Banner headline", "Accept cookies", "Related junk"} {
		if strings.Contains(out, forbid) {
			t.Fatalf("chrome survived: %q:\n%s", forbid, out)
		}
	}
}

func TestWebFetchStripsBoilerplateWithoutMain(t *testing.T) {
	page := `<html><body>
		<nav><p>menu</p></nav>
		<div class="cookie-banner"><p>consent</p></div>
		<div id="share-bar"><p>share</p></div>
		<p>Keep this paragraph.</p>
		<span class="newsletter-signup"><p>signup</p></span>
	</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Keep this paragraph.") {
		t.Fatalf("content must survive the chrome pass:\n%s", out)
	}
	for _, forbid := range []string{"menu", "consent", "share", "signup"} {
		if strings.Contains(out, forbid) {
			t.Fatalf("boilerplate survived (%q):\n%s", forbid, out)
		}
	}
}

func TestWebFetchPreservesDuplicateLines(t *testing.T) {
	page := `<html><body>
		<div>---</div><div>---</div><div>other</div>
		<div>same</div><div>same</div>
		<p>Tail</p>
	</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "---") != 2 {
		t.Fatalf("repeated separator rows must survive:\n%s", out)
	}
	if strings.Count(out, "same") != 2 {
		t.Fatalf("repeated content lines must be kept (code/tables repeat legitimately):\n%s", out)
	}
}

func TestWebFetchStripsNULBytes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "left\x00right")
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "leftright") || strings.Contains(out, "\x00") {
		t.Fatalf("NUL bytes must be removed, got %q", out)
	}
}

func TestWebFetchHonorsBaseHref(t *testing.T) {
	page := `<html><head><base href="https://www.example.com/docs/"></head>
	<body><a href="faq">the FAQ</a></body></html>`
	base, _ := url.Parse("https://page.example.org/landing")
	links := extractLinks(base, []byte(page), nil)
	if len(links) != 1 || !strings.Contains(links[0], "https://www.example.com/docs/faq") {
		t.Fatalf("base href must win over the page URL: %v", links)
	}
}

func TestExtractLinksSkipsNonHTTPSSchemes(t *testing.T) {
	page := `<html><body>
		<a href="mailto:x@y.z">mail</a>
		<a href="tel:+12345">call</a>
		<a href="javascript:void(0)">script</a>
		<a href="/ok">fine</a>
	</body></html>`
	base, _ := url.Parse("https://a.b/")
	links := extractLinks(base, []byte(page), nil)
	if len(links) != 1 || !strings.Contains(links[0], "https://a.b/ok") {
		t.Fatalf("non-http(s) hrefs must be dropped: %v", links)
	}
}

func TestWebFetchRefusesLocalhostByName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hidden")
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	u := "http://localhost:" + port + "/"

	tool, stop := NewWebsearchTool("", "", "", false)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": u})
	if err == nil || !strings.Contains(err.Error(), "private address") {
		t.Fatalf("localhost by name must be refused as private: %v", err)
	}
}

// pdfTestDir scopes PDF saves to a throwaway session folder and resets the
// global protection state the save path consults.
func pdfTestDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	r := NewRegistry()
	old := execDir()
	r.SetDir(dir)
	setProtectedRoots(nil)
	t.Cleanup(func() {
		r.SetDir(old)
		setProtectedRoots(nil)
	})
	return dir
}

var testPDFBytes = []byte("%PDF-1.4\n% hello\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n")

func TestWebFetchSavesPDFInsteadOfReading(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(testPDFBytes)
	}))
	t.Cleanup(srv.Close)
	dir := pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Saved PDF", "webcache", ".pdf", "No PDF text was extracted"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "%PDF") {
		t.Fatalf("raw PDF bytes must not leak into the message:\n%s", out)
	}
	entries, rerr := os.ReadDir(filepath.Join(dir, "webcache"))
	if rerr != nil || len(entries) != 1 || filepath.Ext(entries[0].Name()) != ".pdf" {
		t.Fatalf("exactly one .pdf must be saved, got %v, err %v", entries, rerr)
	}
	saved, rerr := os.ReadFile(filepath.Join(dir, "webcache", entries[0].Name()))
	if rerr != nil || string(saved) != string(testPDFBytes) {
		t.Fatalf("saved PDF must match the served bytes exactly: %v", rerr)
	}
}

func TestWebFetchSniffsPDFServedAsOctetStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(testPDFBytes)
	}))
	t.Cleanup(srv.Close)
	pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Saved PDF") {
		t.Fatalf("magic-sniffed PDF must be saved, got:\n%s", out)
	}
}

func TestWebFetchRefusesOversizePDF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(testPDFBytes)
	}))
	t.Cleanup(srv.Close)
	dir := pdfTestDir(t)

	tool, stop := NewWebsearchToolWithLimits("", "", "", true, 0, 0, 16)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/big.pdf"})
	if err == nil || !strings.Contains(err.Error(), "PDF download limit") {
		t.Fatalf("oversize PDF must be refused plainly: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "webcache")); len(entries) != 0 {
		t.Fatalf("oversize PDF must leave nothing behind: %v", entries)
	}
}

func TestWebFetchStillRefusesOpaqueBinary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte{0x00, 0x01, 0x02, 0xff, 0xfe, 0x89, 'P', 'N', 'G', 0x00})
	}))
	t.Cleanup(srv.Close)
	pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/blob"})
	if err == nil || !strings.Contains(err.Error(), "not a text page") {
		t.Fatalf("opaque binary must be refused plainly: %v", err)
	}
}

func TestWebFetchIdenticalPDFReusesPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(testPDFBytes)
	}))
	t.Cleanup(srv.Close)
	dir := pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	first, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("re-fetch must report the same path:\n%s\n---\n%s", first, second)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "webcache"))
	if len(entries) != 1 {
		t.Fatalf("identical content must reuse its path: %v", entries)
	}
}

func TestWebFetchMaxCharsOverride(t *testing.T) {
	body := strings.Repeat("word ", 20000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "[page truncated") {
		t.Fatalf("100k chars must fit the 128k default:\n%.200s", out)
	}
	out, err = searchCall(t, tool, map[string]any{"url": srv.URL, "max_chars": 5000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[page truncated at 5000 characters") {
		t.Fatalf("override must cap at 5000:\n%.300s", out)
	}
	out, err = searchCall(t, tool, map[string]any{"url": srv.URL, "max_chars": 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[page truncated at 1024 characters") {
		t.Fatalf("tiny override must clamp to the 1024 minimum:\n%.300s", out)
	}
}

func TestHasPDFMagic(t *testing.T) {
	cases := map[string]bool{
		"%PDF-1.4\n...":        true,
		"  \n\t%PDF-2.0":       true,
		"\xef\xbb\xbf%PDF-1.7": true,
		"":                     false,
		"%PD":                  false,
		"<html><body>":         false,
		"not really a png":     false,
	}
	for in, want := range cases {
		if got := hasPDFMagic([]byte(in)); got != want {
			t.Fatalf("hasPDFMagic(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestLooksBinary(t *testing.T) {
	if looksBinary([]byte("just some plain english text with words")) {
		t.Fatal("plain text must not count as binary")
	}
	if !looksBinary([]byte{0x00, 0x01, 0x02, 0xff, 0xfe, 0x89}) {
		t.Fatal("NUL/control bytes must count as binary")
	}
}

func TestWebFetchKeepsAllArticles(t *testing.T) {
	page := `<html><body>
		<article><h2>First story</h2><p>Alpha content.</p></article>
		<article><h2>Second story</h2><p>Beta content.</p></article>
		<article><h2>Third story</h2><p>Gamma content.</p></article>
	</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"First story", "Alpha content.", "Second story", "Beta content.", "Third story", "Gamma content."} {
		if !strings.Contains(out, want) {
			t.Fatalf("listing content lost %q:\n%s", want, out)
		}
	}
}

func TestWebFetchBoilerplateMatchesWholeTokens(t *testing.T) {
	page := `<html><body>
		<div class="shared-data"><p>Keep shared data.</p></div>
		<div class="share-bar"><p>share junk</p></div>
		<div class="article-shared"><p>Keep article shared.</p></div>
	</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Keep shared data.", "Keep article shared."} {
		if !strings.Contains(out, want) {
			t.Fatalf("content class must survive %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "share junk") {
		t.Fatalf("chrome class must go:\n%s", out)
	}
}

func TestWebFetchListsContentLinksBeforeHeaderLinks(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<html><body><header>`)
	for i := 0; i < 15; i++ {
		fmt.Fprintf(&sb, `<a href="/h%d">head %d</a> `, i, i)
	}
	sb.WriteString(`</header><p>Body <a href="/content">the goods</a>.</p></body></html>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, sb.String())
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "the goods — "+srv.URL+"/content") {
		t.Fatalf("content link must win a slot over header links:\n%s", out)
	}
}

func TestWebFetchKeepsRepeatedContentWords(t *testing.T) {
	page := `<html><body><pre>else
else
endif</pre></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	t.Cleanup(srv.Close)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "else") != 2 {
		t.Fatalf("repeated code lines must survive:\n%s", out)
	}
}

func writeSizedFile(t *testing.T, dir, name string, size int, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := time.Now().Add(-age)
	if err := os.Chtimes(filepath.Join(dir, name), mt, mt); err != nil {
		t.Fatal(err)
	}
}

func TestSweepWebcacheEvictsOldestFirst(t *testing.T) {
	dir := t.TempDir()
	writeSizedFile(t, dir, "old.pdf", 60, 3*time.Hour)
	writeSizedFile(t, dir, "mid.pdf", 60, 2*time.Hour)
	writeSizedFile(t, dir, "new.pdf", 60, time.Hour)
	writeSizedFile(t, dir, "notes.txt", 1000, 4*time.Hour)

	if got := sweepWebcache(dir, "new.pdf", 100); got != 2 {
		t.Fatalf("must evict the two oldest, evicted %d", got)
	}
	for _, gone := range []string{"old.pdf", "mid.pdf"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s must be gone", gone)
		}
	}
	for _, want := range []string{"new.pdf", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(dir, want)); err != nil {
			t.Fatalf("%s must survive: %v", want, err)
		}
	}
}

func TestSweepWebcacheNeverEvictsJustWritten(t *testing.T) {
	dir := t.TempDir()
	writeSizedFile(t, dir, "keep.pdf", 100, 0)
	writeSizedFile(t, dir, "other.pdf", 100, time.Hour)

	if got := sweepWebcache(dir, "keep.pdf", 50); got != 1 {
		t.Fatalf("must evict only the other file, evicted %d", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.pdf")); err != nil {
		t.Fatalf("just-written file must survive: %v", err)
	}
}

func TestSweepWebcacheCleansStaleDownloads(t *testing.T) {
	dir := t.TempDir()
	writeSizedFile(t, dir, ".download-stale.pdf", 10, 2*time.Hour)
	writeSizedFile(t, dir, ".download-fresh.pdf", 10, 0)

	if got := sweepWebcache(dir, "", 1<<30); got != 0 {
		t.Fatalf("no budget pressure, evicted=%d", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".download-stale.pdf")); !os.IsNotExist(err) {
		t.Fatal("stale download temp must be cleaned")
	}
	if _, err := os.Stat(filepath.Join(dir, ".download-fresh.pdf")); err != nil {
		t.Fatal("a fresh temp may belong to a live fetch — leave it")
	}
}

func TestSweepWebcacheLeavesRoomyCachesAlone(t *testing.T) {
	dir := t.TempDir()
	writeSizedFile(t, dir, "a.pdf", 60, time.Hour)
	writeSizedFile(t, dir, "b.pdf", 60, 2*time.Hour)

	if got := sweepWebcache(dir, "b.pdf", 1<<20); got != 0 {
		t.Fatalf("roomy cache must lose nothing, evicted=%d", got)
	}
}

func TestWebFetchRecoversArticleAndDoesNotCacheHeadings(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><head><title>History</title></head><body><main><h1>Heading</h1>`)
		if hits == 1 {
			fmt.Fprint(w, `</main><script>load()</script>`)
			return
		}
		if r.URL.Path == "/outside" {
			fmt.Fprint(w, "</main>")
		}
		fmt.Fprint(w, `<div class="elementor-widget-text-editor"><p>`+strings.Repeat("Prose. ", 30)+`<a href="/source">Reference</a></p></div><nav>Menu</nav>`)
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil || !strings.Contains(out, "No body text") || !strings.Contains(out, "History") {
		t.Fatal(out, err)
	}
	for _, path := range []string{"", "/outside"} {
		out, err = searchCall(t, tool, map[string]any{"url": srv.URL + path})
		if err != nil || !strings.Contains(out, "Prose.") || !strings.Contains(out, srv.URL+"/source") || strings.Contains(out, "Menu") {
			t.Fatal(out, err)
		}
	}
}

func TestWebChallengeNeverBecomesPageOrDownload(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		switch hits {
		case 1:
			fmt.Fprint(w, `<html><script type="application/json" id="anubis_challenge">{}</script><body>Loading...</body></html>`)
		case 2:
			fmt.Fprint(w, `<html><div id="announcement-page"><h1>This resource is protected by altcha</h1></div></html>`)
		case 3:
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(403)
		default:
			fmt.Fprint(w, `<article><p>The history of Anubis and Altcha</p><pre>&lt;script id="anubis_challenge"&gt;</pre></article>`)
		}
	}))
	defer srv.Close()
	w := newWebsearch("", "", "", true)
	w.cacheDir = t.TempDir()
	for i, name := range []string{"Anubis", "Altcha", "Cloudflare"} {
		_, err := w.retrieve(context.Background(), webArgs{URL: srv.URL + "/paper.pdf", Save: i == 1})
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	out, err := w.fetchPage(context.Background(), srv.URL+"/paper.pdf", 0)
	if err != nil || !strings.Contains(out, "history of Anubis") || hits != 4 {
		t.Fatal(out, err, hits)
	}
}

func TestWebFetchNonPublicNetworks(t *testing.T) {
	for _, addr := range []string{"100.64.0.0", "100.127.255.255", "::ffff:100.100.100.100", "0.1.2.3", "239.255.0.1", "ff0e::1", "64:ff9b::127.0.0.1", "64:ff9b:1::1"} {
		if !isPrivateIP(net.ParseIP(addr)) {
			t.Errorf("permitted %s", addr)
		}
	}
	for _, addr := range []string{"100.63.255.255", "100.128.0.0", "2606:4700:4700::1111"} {
		if isPrivateIP(net.ParseIP(addr)) {
			t.Errorf("blocked %s", addr)
		}
	}
}

func TestWebFetchChangedPDFRetainsBothOriginals(t *testing.T) {
	pdfTestDir(t)
	w := newWebsearch("", "", "", true)
	u, _ := url.Parse("https://example.invalid/paper.pdf")
	for _, text := range []string{"first edition", "second edition"} {
		out, err := w.servePDF(context.Background(), text, u, u, makeTextPDF(text), false, "application/pdf", 10000)
		if err != nil || !strings.Contains(out, text) {
			t.Fatalf("extraction: %q %v", out, err)
		}
	}
	for _, text := range []string{"first edition", "second edition"} {
		if _, ok := w.getFetch(text); !ok {
			t.Fatalf("refresh invalidated %s", text)
		}
		body, err := os.ReadFile(w.fetchCache[text].savedPath)
		if err != nil || string(body) != string(makeTextPDF(text)) {
			t.Fatalf("original replaced: %s %v", text, err)
		}
	}
}

func TestWebFetchBoundsLinkOutputAndCachesPage(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<head><meta name="citation_title" content="Title"><meta name="citation_pdf_url" content="/%s"></head><p>Text</p>`, strings.Repeat("x", 4000))
		for i := 0; i < 15; i++ {
			fmt.Fprintf(w, `<a href="/%d/%s">big</a>`, i, strings.Repeat("z", 20000))
		}
		fmt.Fprint(w, `<a href="/short">valid</a>`)
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	for range 2 {
		out, err := searchCall(t, tool, map[string]any{"url": srv.URL, "max_chars": 1024})
		if err != nil || len(out) > 2048 || !strings.Contains(out, "Title: Title") || !strings.Contains(out, srv.URL+"/short") || strings.Contains(out, "xxxx") {
			t.Errorf("short link missing or excessive output: %d bytes, %v", len(out), err)
		}
	}
	if hits != 1 {
		t.Fatalf("uncached page: %d downloads", hits)
	}
}
