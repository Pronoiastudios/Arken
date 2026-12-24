package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScholarlyResultsPreserveMetadataAndFullTextRefs(t *testing.T) {
	var searchHits, fetchHits int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			fetchHits++
			fmt.Fprint(w, "Full text verified")
			return
		}
		searchHits++
		fmt.Fprintf(w, `{"results":[
		{"title":"Paper café","url":%q,"content":"Abstract","engine":"crossref","authors":["Alice","Bob"],"doi":"https://doi.org/10.1234/a(b)","volume":7,"journal":"Journal","publisher":"Publisher","number":"2","pages":"10-20","isbn":"9781234567890","date_of_publication":"2025-04-03T00:00:00"},
		{"title":"Duplicate","url":%q,"engines":["google scholar"],"pdf_url":"/full.pdf","html_url":"/full.html"},
		{"title":"Unsafe","url":"javascript:alert(1)"}
		]}`, srv.URL+"/paper?utm_source=a", srv.URL+"/paper")
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	defer stop()
	for i := 0; i < 2; i++ {
		out, err := searchCall(t, tool, map[string]any{"query": "paper"})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"-r1] Paper café", "2025-04-03", "crossref; google scholar", "Authors: Alice; Bob", "Journal", "publisher Publisher", "vol. 7", "issue 2", "pp. 10-20", "DOI: https://doi.org/10.1234/a%28b%29", "ISBN: 9781234567890", "-r1.pdf] PDF: " + srv.URL + "/full.pdf", "-r1.html] Full text:"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in %s", want, out)
			}
		}
		if strings.Contains(out, "-r2]") || strings.Contains(out, "javascript:") || strings.Contains(out, "Duplicate") {
			t.Fatal(out)
		}
		if fetchHits != i {
			t.Fatal("metadata was fetched automatically")
		}
		reg := NewRegistry()
		if err := reg.Register(tool); err != nil {
			t.Fatal(err)
		}
		gateCalls := 0
		reg.SetGate(func(context.Context, string, json.RawMessage) bool { gateCalls++; return true })
		result := reg.Execute(context.Background(), "web", json.RawMessage(fmt.Sprintf(`{"fetch_ref":%q,"refresh":true}`, listedSearchRef(t, out, "r1.pdf"))))
		if result.IsError || result.Content != "Full text verified" || gateCalls != 1 {
			t.Fatalf("PDF reference must use the ordinary permission flow: %+v gates=%d", result, gateCalls)
		}
	}
	if searchHits != 1 || fetchHits != 2 {
		t.Fatalf("cached refs lost: searches=%d fetches=%d", searchHits, fetchHits)
	}
}

func TestFetchHonorsPlainTextAndJSONWithHTMLLiterals(t *testing.T) {
	for _, contentType := range []string{"text/plain", "application/json", "application/xml"} {
		t.Run(contentType, func(t *testing.T) {
			body := `{"example":"<html><body>Keep &amp; literal tags</body></html>"}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", contentType)
				fmt.Fprint(w, body)
			}))
			defer srv.Close()
			tool, stop := NewWebsearchTool("", "", "", true)
			defer stop()
			out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
			if err != nil || out != body {
				t.Fatalf("literal source text was rendered as HTML: %q %v", out, err)
			}
		})
	}
}

func TestPageMetadataSurvivesMainSelection(t *testing.T) {
	page := `<html><head><base href="/edition/"><title>Repository</title>
	<meta name="citation_title" content="Paper &amp; Sources">
	<meta name="citation_author" content="Alice"><meta name="citation_author" content="Bob">
	<meta name="dc.creator" content="Duplicate schema author">
	<meta name="citation_publication_date" content="2024/05/06"><meta name="citation_journal_title" content="Journal">
	<meta name="citation_doi" content="doi:10.1234/paper"><meta name="citation_pdf_url" content="paper.pdf">
	<meta name="citation_fulltext_html_url" content="javascript:bad()">
	</head><body><nav>Chrome</nav><main><p>Readable abstract.</p><pre>  x &lt; y
    return x</pre></main></body></html>`
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Readable abstract.", "  x < y\n    return x", "Title: Paper & Sources", "Authors: Alice; Bob", "Published: 2024/05/06", "DOI: https://doi.org/10.1234/paper", "PDF: " + srv.URL + "/edition/paper.pdf"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
	if hits != 1 || strings.Contains(out, "javascript:") || strings.Contains(out, "Duplicate schema") {
		t.Fatal(out)
	}
}

func TestWebRefreshBypassesBothCaches(t *testing.T) {
	searchHits, fetchHits := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			searchHits++
			fmt.Fprintf(w, `{"results":[{"title":"Version %d","url":"https://example.org/paper"}]}`, searchHits)
		} else {
			fetchHits++
			fmt.Fprintf(w, "Version %d", fetchHits)
		}
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	defer stop()
	for _, args := range []map[string]any{{"query": "paper"}, {"url": srv.URL}} {
		for _, tc := range []struct {
			refresh bool
			want    string
		}{{false, "Version 1"}, {false, "Version 1"}, {true, "Version 2"}, {false, "Version 2"}} {
			args["refresh"] = tc.refresh
			out, err := searchCall(t, tool, args)
			if err != nil || !strings.Contains(out, tc.want) {
				t.Fatalf("%v: got %q %v", args, out, err)
			}
		}
	}
	if searchHits != 2 || fetchHits != 2 {
		t.Fatalf("search=%d fetch=%d", searchHits, fetchHits)
	}
}

func TestEmptyPageKeepsAlternateLinkAndIsNotCached(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><head><link rel="alternate" type="application/pdf" href="/paper.pdf"></head><body><script>render()</script></body></html>`)
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	for i := 0; i < 2; i++ {
		out, err := searchCall(t, tool, map[string]any{"url": srv.URL})
		if err != nil || !strings.Contains(out, "No readable text") || !strings.Contains(out, srv.URL+"/paper.pdf") {
			t.Fatalf("empty page concealed useful metadata: %q %v", out, err)
		}
	}
	if hits != 2 {
		t.Fatal("empty page was cached")
	}
}

func TestOptionalCitationTypesCannotBreakResults(t *testing.T) {
	var result searxResult
	err := json.Unmarshal([]byte(`{"url":"https://example.org","authors":["Alice",null,{}],"volume":12,"publisher":{},"isbn":null}`), &result)
	if err != nil || string(result.Volume) != "12" || len(result.Authors) != 1 || result.Publisher != "" {
		t.Fatalf("optional malformed metadata broke the record: %+v %v", result, err)
	}
	for _, address := range []string{"javascript:bad()", "file:///tmp/test", "https://user:pass@example.org/x", "https:///missing", "https://example.org/\nfalse"} {
		if sourceURL(address, nil) != "" {
			t.Fatalf("invalid source link accepted: %q", address)
		}
	}
}

func TestRefreshingFullCachesDoesNotEvictOtherEntries(t *testing.T) {
	w := newWebsearch("", "", "", true)
	for i := 0; i < searchCacheMax; i++ {
		w.putSearch(fmt.Sprint(i), searchPage{results: []searxResult{{URL: "https://example.org"}}})
	}
	w.putSearch("0", searchPage{results: []searxResult{{URL: "https://example.org/new"}}})
	for i := 0; i < fetchCacheMax; i++ {
		w.putFetch(fmt.Sprint(i), "output")
	}
	w.putFetch("0", "updated")
	if len(w.searchCache) != searchCacheMax || len(w.fetchCache) != fetchCacheMax {
		t.Fatal("refresh evicted an unrelated entry")
	}
}

func TestWebDiscoveryAndMediaFiles(t *testing.T) {
	var srv *httptest.Server
	var n int
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/config":
			fmt.Fprint(w, `{"engines":[{"name":"wikicommons.files","categories":["files"],"enabled":true},{"name":"extra","enabled":false,"categories":["files"]}]}`)
		case "/search":
			if r.URL.Query().Get("engines") != "wikicommons.files" {
				t.Error(r.URL)
			}
			fmt.Fprintf(w, `{"results":[
    {"url":%q,"title":"Collection","filename":"data.zip","size":"42 KB","mimetype":"application/zip","embedded":"/data","thumbnail":"data:image/png;base64,IGNORE"},
    {"url":%q,"title":"Collection","img_src":"/photo1","resolution":"200 x 300"},
    {"url":%q,"title":"Collection","img_src":"/photo2","latitude":0,"longitude":-9.2,"address":{"locality":"Lisbon","country":"Portugal"}},
    {"url":%q,"title":"Recording","length":125,"audio_src":"/song","iframe_src":"javascript:IGNORE"}
   ]}`, srv.URL, srv.URL, srv.URL, srv.URL+"/music")
		case "/data":
			n++
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", "attachment; filename=../../unsafe")
			w.Write([]byte("PK\x03\x04\x00archive"))
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	w := newWebsearch(srv.URL, "", "", true)
	w.cacheDir = t.TempDir()
	reg := NewRegistry()
	if err := reg.Register(w.asTool()); err != nil {
		t.Fatal(err)
	}
	approved := false
	reg.SetGate(func(_ context.Context, name string, args json.RawMessage) bool {
		if DescribeCall(name, args) != "save file to web cache: "+srv.URL+"/data" {
			t.Error(string(args))
		}
		return approved
	})
	call := func(raw string) Result { return reg.Execute(context.Background(), "web", json.RawMessage(raw)) }
	out := call(`{"query":"dataset","engines":"wikicommons.files"}`)
	for _, want := range []string{"data.zip", "42 KB", "application/zip", "200 x 300", "Coordinates: 0, -9.2", "Lisbon, Portugal", "Duration: 125 s", "-r4.audio]", "-r3.image]"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("missing %q: %s", want, out.Content)
		}
	}
	if strings.Contains(out.Content, "IGNORE") {
		t.Fatal(out)
	}
	ref := listedSearchRef(t, out.Content, "r1.file")
	sources := call(`{"discover":true}`)
	if !strings.Contains(sources.Content, "files: wikicommons.files") || !strings.Contains(sources.Content, "By name only: extra") {
		t.Fatal(sources)
	}
	raw := fmt.Sprintf(`{"save":true,"fetch_ref":%q}`, ref)
	if !call(raw).IsError || n != 0 {
		t.Fatal("download before approval")
	}
	approved = true
	res := call(raw)
	files, err := os.ReadDir(w.cacheDir)
	if res.IsError || n != 1 || err != nil || len(files) != 1 || !strings.HasSuffix(files[0].Name(), ".bin") {
		t.Fatal(res, err)
	}
	path := filepath.Join(w.cacheDir, files[0].Name())
	data, err := os.ReadFile(path)
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || string(data) != "PK\x03\x04\x00archive" || !strings.Contains(res.Content, path) {
		t.Fatal(res, err, statErr)
	}
}

func TestWebAnswersSurviveEmptyHitsAndEngineFailure(t *testing.T) {
	var path string
	tool := fakeSearx(t, 200, `{"answers":[{"answer":"10,000 m","engine":"plugin: unit_converter"}],"infoboxes":[{"infobox":"Distance","attributes":[{"label":"Unit","value":"m"}],"urls":[{"url":"https://example.org/metre"}]}],"unresponsive_engines":[["google","CAPTCHA"]]}`, &path)
	out, err := searchCall(t, tool, map[string]any{"query": "10 km to m"})
	for _, want := range []string{"10,000 m", "unit_converter", "Distance", "Unit: m", "https://example.org/metre", "CAPTCHA"} {
		if err != nil || !strings.Contains(out, want) || strings.Contains(out, "[fetch:") {
			t.Fatal(out, err)
		}
	}
}

func TestWebRejectsTruncatedImageBeforeSaving(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte("\x89PNG\r\n\x1a\n"))
		w.Write(make([]byte, MaxImageBytes))
	}))
	defer srv.Close()
	w := newWebsearch("", "", "", true)
	w.cacheDir = t.TempDir()
	res, err := w.retrieve(context.Background(), webArgs{URL: srv.URL})
	files, listErr := os.ReadDir(w.cacheDir)
	if !errors.Is(err, ErrImageTooLarge) || len(res.Images) > 0 || listErr != nil || len(files) != 0 {
		t.Fatal(res, err, files, listErr)
	}
}

func TestWebStructuredAnswersWithoutHits(t *testing.T) {
	for _, tc := range []struct {
		card string
		want []string
	}{
		{`{"translations":[{"text":"bom dia"},{"text":"boa manhã"}],"engine":"translator","url":"https://example.org/pt"}`, []string{"bom dia", "boa manhã", "[translator]", "https://example.org/pt"}},
		{`{"current":{"summary":"Lisbon: 15 °C, Clear"},"forecasts":[{"datetime":{"datetime":"2026-12-19T12:00:00Z"},"summary":"Lisbon: 16 °C, Rain"}],"service":"forecast service"}`, []string{"Lisbon: 15 °C, Clear", "2026-12-19", "16 °C, Rain", "forecast service"}},
	} {
		var path string
		tool := fakeSearx(t, 200, `{"answers":[`+tc.card+`]}`, &path)
		out, err := searchCall(t, tool, map[string]any{"query": "x"})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in %q", want, out)
			}
		}
	}
}

func TestWebSearchBatchPreservesEvidenceAndFreshReferences(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text := "Original passage"
		if r.URL.Query().Get("q") == "next" {
			text = "Another passage"
		}
		fmt.Fprintf(w, `{"results":[{"title":"History","url":"https://example.org/book","content":%q,"pdf_url":"/book.pdf"}]}`, text)
	}))
	defer srv.Close()
	w := newWebsearch(srv.URL, "", "", true)
	ctx := WithSearchBatch(context.Background())
	search := func(ctx context.Context, q string) string {
		out, err := w.search(ctx, webArgs{Query: q})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := search(ctx, "one")
	second := search(ctx, "two")
	if !strings.Contains(first, "Original passage") || strings.Contains(second, "Original passage") || !strings.Contains(second, "Repeated URL") {
		t.Fatal(first, second)
	}
	if u, e := w.resolveFetchRef(ctx, listedSearchRef(t, second, "r1.pdf")); e != nil || u != "https://example.org/book.pdf" {
		t.Fatal(u, e)
	}
	if out := search(ctx, "next"); !strings.Contains(out, "Another passage") {
		t.Fatal(out)
	}
	if out := search(WithSearchBatch(context.Background()), "two"); !strings.Contains(out, "Original passage") {
		t.Fatal("cache retained abbreviated result", out)
	}
}

func TestWebIndirectBraveLinksAreScopedAndSecondary(t *testing.T) {
	var seen string
	tool := fakeSearx(t, 200, `{"results":[
		{"title":"Indirect","engine":"brave","url":"http:///go/v1/a-B_12"},
		{"title":"Unsafe","engine":"brave","url":"http:///go/v1/../bad"},
		{"title":"Other","engine":"other","url":"http:///go/v1/xyz"},
		{"title":"Direct","engine":"yahoo","url":"https://example.org/book"}
	]}`, &seen)
	out, err := searchCall(t, tool, map[string]any{"query": "book"})
	if err != nil || !strings.Contains(out, "-r1] Direct") || !strings.Contains(out, "[Brave confirmation page]") || !strings.Contains(out, "https://search.brave.com/go/v1/a-B_12") || strings.Contains(out, "Unsafe") || strings.Contains(out, "Other") {
		t.Fatal(out, err)
	}
}

func TestCommonsLicenseApprovalUsesActualAPIAddress(t *testing.T) {
	w := newWebsearch("", "", "", false)
	reg := NewRegistry()
	if err := reg.Register(w.asTool()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	out := w.presentSearch(ctx, searchPage{results: []searxResult{{URL: "https://commons.wikimedia.org/wiki/File:City_%26_Castle.jpg?ignore=yes"}}}, searchOpts{page: 1, n: 1})
	ref := listedSearchRef(t, out, "r1")
	var preview webArgs
	reg.SetGate(func(_ context.Context, _ string, raw json.RawMessage) bool {
		if err := json.Unmarshal(raw, &preview); err != nil {
			t.Error(err)
		}
		return false
	})
	res := reg.Execute(ctx, "web", json.RawMessage(fmt.Sprintf(`{"fetch_ref":%q,"license":true}`, ref)))
	if !res.IsError || !strings.HasPrefix(preview.URL, "https://commons.wikimedia.org/w/api.php?") || !strings.Contains(preview.URL, "titles=File%3ACity_%26_Castle.jpg") || strings.Contains(preview.URL, "ignore") {
		t.Fatal(res, preview)
	}
	for _, u := range []string{"https://commons.wikimedia.org.example/wiki/File:Test.jpg", "https://commons.wikimedia.org/wiki/File:X%7CFile:Y", "https://commons.wikimedia.org/wiki/Category:Paintings"} {
		if _, err := commonsLicenseURL(u); err == nil {
			t.Fatal(u)
		}
	}
}
