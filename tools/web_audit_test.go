package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAuditFetchedTextRetainsPrefixAndExactBoundary(t *testing.T) {
	for _, tc := range []struct {
		body string
		cap  int
		want string
		cut  bool
	}{
		{"éééé", 4, "éééé", false},
		{"ééééé", 4, "éééé", true},
		{"abc\ndefgh", 6, "abc\nde", true},
		{strings.Repeat("a", 2100) + "\nTAIL", 2200, "TAIL", false},
		{"{\n{\nvalue", 100, "{\n{\nvalue", false},
	} {
		out := capFetchedText(tc.body, false, tc.cap)
		if !utf8.ValidString(out) || !strings.Contains(out, tc.want) || strings.Contains(out, "[page truncated") != tc.cut {
			t.Errorf("cap=%d: wanted %q, cut=%v, got %.150q", tc.cap, tc.want, tc.cut, out)
		}
	}
}

func TestAuditFetchDecodingAndLinks(t *testing.T) {
	for _, tc := range []struct{ name, ctype, body, want string }{
		{"utf8_after_ascii", "text/plain", strings.Repeat("x", 1100) + " café 日本語", "café 日本語"},
		{"sniffed_html", "application/octet-stream", `<html><main><a href="/target">Read</a></main></html>`, "/target"},
		{"relative_base", "text/html", `<html><head><base href="/docs/"></head><main><a href="next">Next</a></main></html>`, "/docs/next"},
		{"xhtml", "application/xhtml+xml", `<html xmlns="http://www.w3.org/1999/xhtml"><main><a href="/target">Read</a></main></html>`, "/target"},
		{"attribute_gt", "text/html", `<html><main><p title="a > b">Visible</p></main></html>`, "Visible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ctype)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			tool, stop := NewWebsearchTool("", "", "", true)
			defer stop()
			out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
			if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, `b"`) {
				t.Fatalf("wanted %q: err=%v out=%.1500q", tc.want, err, out)
			}
		})
	}
}

func TestAuditOctetTextUsesTextBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, strings.Repeat("text\n", 1000)+"FORBIDDEN_TAIL")
	}))
	defer srv.Close()
	tool, stop := NewWebsearchToolWithLimits("", "", "", true, 10000, 1024, 20000)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/misleading.pdf"})
	if err != nil || strings.Contains(out, "FORBIDDEN_TAIL") || !strings.Contains(out, "download limit") {
		t.Fatalf("text budget bypass: err=%v out=%.200q", err, out)
	}
}

func TestAuditRedirectCredentialsRefused(t *testing.T) {
	hits := 0
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; io.WriteString(w, "should not arrive") }))
	defer dest.Close()
	u, _ := url.Parse(dest.URL)
	u.User = url.UserPassword("synthetic", "password")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, u.String(), http.StatusFound) }))
	defer srv.Close()
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err == nil || hits != 0 {
		t.Fatalf("credential redirect followed: hits=%d err=%v", hits, err)
	}
}

func TestAuditPDFCacheTracksSavedFileAndFolder(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(makeTextPDF("saved content"))
	}))
	defer srv.Close()
	firstDir := pdfTestDir(t)
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	args := map[string]any{"url": srv.URL}
	if _, err := searchCall(t, tool, args); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(firstDir, "webcache", "*.pdf"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := searchCall(t, tool, args); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(files[0]); err != nil {
		t.Errorf("cache reported a deleted save: %v", err)
	}
	secondDir := pdfTestDir(t)
	out, err := searchCall(t, tool, args)
	if err != nil || !strings.Contains(out, secondDir) {
		t.Errorf("stale folder: err=%v out=%q", err, out)
	}
	if hits != 3 {
		t.Errorf("need refetch on deleted save and folder switch: hits=%d", hits)
	}
}

func TestAuditSearchFailuresNotEmpty(t *testing.T) {
	var path string
	tool := fakeSearx(t, 200, `{"results":[],"unresponsive_engines":[["google","timeout"],["bing","blocked"]]}`, &path)
	out, err := searchCall(t, tool, map[string]any{"query": "test"})
	if err == nil || !strings.Contains(err.Error(), "google") || out == noResultsText {
		t.Fatalf("engine failures hidden: out=%q err=%v", out, err)
	}
}

func TestAuditSearchBodyTimeoutRetries(t *testing.T) {
	old := searchRetryBackoff
	searchRetryBackoff = time.Millisecond
	defer func() { searchRetryBackoff = old }()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		if hits == 1 {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		io.WriteString(w, `{"results":[{"title":"recovered","url":"https://example.org/"}]}`)
	}))
	defer srv.Close()
	w := newWebsearch(srv.URL, "", "", true)
	w.client.Timeout = 40 * time.Millisecond
	out, err := w.run(context.Background(), json.RawMessage(`{"query":"test"}`))
	if err != nil || !strings.Contains(out, "recovered") || hits != 2 {
		t.Fatalf("body timeout not retried: hits=%d out=%q err=%v", hits, out, err)
	}
}

func TestAuditSearchQueryCaseAndFallbackCache(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Query().Get("time_range") != "" {
			io.WriteString(w, `{"results":[]}`)
			return
		}
		if r.URL.Query().Get("q") == "filtered" {
			io.WriteString(w, `{"answers":[{"answer":"card only"}]}`)
			return
		}
		fmt.Fprintf(w, `{"results":[{"title":%q,"url":"https://example.org/"}]}`, r.URL.Query().Get("q"))
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	defer stop()
	for _, q := range []string{"site:example.org/Case", "site:example.org/case"} {
		out, err := searchCall(t, tool, map[string]any{"query": q})
		if err != nil || !strings.Contains(out, q) {
			t.Errorf("case conflated: %q %v", out, err)
		}
	}
	args := map[string]any{"query": "filtered", "time_range": "month"}
	first, err := searchCall(t, tool, args)
	if err != nil || !strings.Contains(first, "card only") {
		t.Fatalf("missing answer: %q %v", first, err)
	}
	before := hits
	second, err := searchCall(t, tool, args)
	if err != nil || searchContent(first) != searchContent(second) || hits != before {
		t.Fatalf("fallback not cached with its warning: hits=%d before=%d err=%v", hits, before, err)
	}
}

func TestAuditDialTriesNextVettedAddress(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	ctx, cancel := context.WithTimeout(withResolveCache(context.Background()), time.Second)
	defer cancel()
	ctx.Value(resolveCacheKey{}).(*resolveCache).addrs["synthetic.invalid"] = []net.IPAddr{{IP: net.ParseIP("127.0.0.2")}, {IP: net.ParseIP("127.0.0.1")}}
	w := newWebsearch("", "", "", true)
	conn, err := w.dialContext(ctx, "tcp4", net.JoinHostPort("synthetic.invalid", port))
	if err != nil {
		t.Fatalf("did not try working second address: %v", err)
	}
	conn.Close()
}

func TestAuditRestrictedFetchDoesNotDelegateDNSPolicyToProxy(t *testing.T) {
	w := newWebsearch("", "", "", false)
	if w.fetchClient.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("proxy can re-resolve target after the local policy check")
	}
}

func TestAuditPDFExtractionRetention(t *testing.T) {
	text, _, err := extractPDFText(context.Background(), makeTextPDF("first page", "second page", "third page"), 25)
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(text) != 26 || !strings.Contains(capFetchedText(text, false, 25), "[page truncated") {
		t.Fatalf("unreported or unbounded partial PDF: %q", text)
	}
}

func TestAuditCanceledSearchProbe(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-r.Context().Done() }))
	defer srv.Close()
	w := newWebsearch(srv.URL, "synthetic.service", "", true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := w.run(ctx, json.RawMessage(`{"query":"test"}`)); done <- err }()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("probe ignored cancellation")
	}
}

func TestAuditFailedWakeStillStopsStartedService(t *testing.T) {
	oldWait, oldPoll := wakeMaxWait, wakePollInterval
	wakeMaxWait = time.Millisecond
	wakePollInterval = time.Millisecond
	defer func() { wakeMaxWait, wakePollInterval = oldWait, oldPoll }()
	log := fakeSystemctl(t, filepath.Join(t.TempDir(), "marker"))
	w := newWebsearch("", "synthetic.service", "", true)
	w.probe = func() bool { return false }
	if err := w.wake(context.Background()); err == nil {
		t.Fatal("expected failed readiness")
	}
	w.stopIfWeStartedIt(context.Background())
	body, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(body), "stop synthetic.service") {
		t.Fatalf("started service leaked: %q %v", body, err)
	}
}

func TestAuditHTMLRetainsMarkedContentAndEmptyCells(t *testing.T) {
	cleaned, _, ok := cleanHTML([]byte(`<html><body class="social"><main id="cookie-guide"><pre class="widget-example">example</pre><table><tr><td>A</td><td></td><td>C</td></tr></table></main></body></html>`))
	out := htmlToText(string(cleaned))
	if !ok || !strings.Contains(out, "example") || !strings.Contains(out, "A |  | C") {
		t.Fatalf("content lost: %q", out)
	}
}

func TestAuditContentLinkBeatsHeaderDuplicate(t *testing.T) {
	var page strings.Builder
	page.WriteString(`<html><header><a href="/target">Header label</a></header><body>`)
	for i := 0; i < maxFetchedLinks; i++ {
		fmt.Fprintf(&page, `<a href="/p%d">Page</a>`, i)
	}
	// Put the shared target first in content, before the cap is reached.
	html := strings.Replace(page.String(), "<body>", `<body><a href="/target">Content label</a>`, 1) + "</body></html>"
	base, _ := url.Parse("https://example.org/")
	out := strings.Join(extractLinks(base, []byte(html), nil), "\n")
	if !strings.Contains(out, "Content label — https://example.org/target") || strings.Contains(out, "Header label") {
		t.Fatal(out)
	}
}

func TestAuditHTMLPreservesCodeIndentation(t *testing.T) {
	out := htmlToText("<pre>if ok:\n    print(&quot;yes&quot;)\n\n    return</pre>")
	if !strings.Contains(out, "if ok:\n    print(\"yes\")\n\n    return") {
		t.Fatalf("code whitespace lost: %q", out)
	}
}

func TestAuditUTF8DownloadCutDoesNotChangeEncoding(t *testing.T) {
	prefix := strings.Repeat("x", 1100) + "café 日"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, prefix+"本語")
	}))
	defer srv.Close()
	tool, stop := NewWebsearchToolWithLimits("", "", "", true, 4096, len(prefix)+1, 0)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil || !utf8.ValidString(out) || !strings.Contains(out, "café 日") || !strings.Contains(out, "download limit") {
		t.Fatalf("cut changed encoding: err=%v out=%q", err, out)
	}
}

func TestAuditApprovalWaitDoesNotSpendFetchTimeout(t *testing.T) {
	oldTimeout := fetchTimeout
	fetchTimeout = 100 * time.Millisecond
	defer func() { fetchTimeout = oldTimeout }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "approved fetch completed") }))
	defer srv.Close()
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	reg := NewRegistry()
	if err := reg.Register(tool); err != nil {
		t.Fatal(err)
	}
	reg.SetGate(func(ctx context.Context, _ string, _ json.RawMessage) bool {
		select {
		case <-time.After(250 * time.Millisecond):
			return true
		case <-ctx.Done():
			return false
		}
	})
	raw, _ := json.Marshal(map[string]string{"url": srv.URL})
	result := reg.Execute(context.Background(), "web", raw)
	if result.IsError || !strings.Contains(result.Content, "approved fetch completed") {
		t.Fatalf("approval spent the fetch deadline: %+v", result)
	}
}

func TestAuditConfiguredDownloadDeadlineAndUnlimitedDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-time.After(80 * time.Millisecond):
			io.WriteString(w, "slow download completed")
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil || out != "slow download completed" {
		t.Fatalf("slow default fetch: %q %v", out, err)
	}
	limited, stopLimited := NewWebsearchToolWithLimitsAndCategories("", "", "", true, 0, 0, 0, nil, &WebTimeouts{Fetch: 20 * time.Millisecond}, "")
	defer stopLimited()
	if _, err := searchCall(t, limited, map[string]any{"url": srv.URL}); err == nil {
		t.Fatal("explicit fetch deadline ignored")
	}
}
