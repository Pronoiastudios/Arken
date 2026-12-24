package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

func fakeSearx(t *testing.T, status int, body string, seenPath *string) Tool {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seenPath = r.URL.String()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	t.Cleanup(stop)
	return tool
}

func fakeSearxWithService(t *testing.T, status int, body string, seenPath *string, service string) (*WebsearchTool, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seenPath = r.URL.String()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return newWebsearch(srv.URL, service, "", true), srv.URL
}

func fakeSystemctl(t *testing.T, markerPath string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "systemctl")
	content := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shQuote(filepath.Join(dir, "log")) + "\ntouch " + shQuote(markerPath) + "\n"
	os.WriteFile(script, []byte(content), 0o755)
	old := systemctlBin
	systemctlBin = script
	t.Cleanup(func() { systemctlBin = old })
	return filepath.Join(dir, "log")
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\'"'`) + "'"
}

func searchCall(t *testing.T, tool Tool, args map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Run(context.Background(), raw)
}

func TestWebsearchFormatsResults(t *testing.T) {
	var path string
	body := `{"results":[
		{"title":"Go FAQ","url":"https://go.dev/doc/faq","content":"questions about go"},
		{"title":"Second","url":"https://example.com/2","content":""}
	]}`
	tool := fakeSearx(t, http.StatusOK, body, &path)

	out, err := searchCall(t, tool, map[string]any{"query": "golang faq"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "format=json") || !strings.Contains(path, "q=golang+faq") {
		t.Fatalf("request shape wrong: %s", path)
	}
	for _, want := range []string{"-r1] Go FAQ", "https://go.dev/doc/faq", "-r2] Second", "questions about go"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestWebsearchCapsResults(t *testing.T) {
	var path string
	var sb strings.Builder
	sb.WriteString(`{"results":[`)
	for i := 0; i < 30; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"title":"r","url":"https://example.org/u` + string(rune('a'+i)) + `","content":"c"}`)
	}
	sb.WriteString(`]}`)
	tool := fakeSearx(t, http.StatusOK, sb.String(), &path)

	out, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, "\n   https://example.org/u"); got != 8 {
		t.Fatalf("default cap should be 8 results, got %d", got)
	}
	out, err = searchCall(t, tool, map[string]any{"query": "x", "results": 3})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, "\n   https://example.org/u"); got != 3 {
		t.Fatalf("explicit cap broken: %d", got)
	}
	out, err = searchCall(t, tool, map[string]any{"query": "x", "results": 15})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, "\n   https://example.org/u"); got != 10 {
		t.Fatalf("overshoot must clamp to the max, got %d", got)
	}
}

func TestWebsearchSendsPageNumber(t *testing.T) {
	var path string
	body := `{"results":[{"title":"page two","url":"https://example.org/u2","content":"c"}]}`
	tool := fakeSearx(t, http.StatusOK, body, &path)

	_, err := searchCall(t, tool, map[string]any{"query": "x", "page": 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "pageno=2") {
		t.Fatalf("pageno must ride the request: %s", path)
	}
}

func TestWebsearchUnescapesSnippets(t *testing.T) {
	var path string
	body := `{"results":[{"title":"A &amp; B","url":"https://example.org/u","content":"cats &amp; dogs"}]}`
	tool := fakeSearx(t, http.StatusOK, body, &path)

	out, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"A & B", "cats & dogs"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "&amp;") {
		t.Fatalf("entities must be unescaped:\n%s", out)
	}
}

func TestWebsearchHTTPProbeNeedsAnswers(t *testing.T) {
	var ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	up := newWebsearch(srv.URL, "", "", false)
	if !up.httpProbe() {
		t.Fatal("an answering instance must probe awake")
	}
	if ua == "" || strings.HasPrefix(ua, "Go-http-client") {
		t.Fatalf("probe must send the browser UA, got %q", ua)
	}

	down := newWebsearch("http://127.0.0.1:1", "", "", false)
	if down.httpProbe() {
		t.Fatal("a refused address must probe asleep")
	}
	bare := newWebsearch("", "", "", false)
	if bare.httpProbe() {
		t.Fatal("an unconfigured URL must probe asleep")
	}
}

func TestWebsearchUnreachable(t *testing.T) {
	tool, stop := NewWebsearchTool("http://127.0.0.1:1", "", "", false)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err == nil || !strings.Contains(err.Error(), "is the service running?") {
		t.Fatalf("want plain unreachable error: %v", err)
	}
}

func TestWebsearchForbiddenHintsAtSettings(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusForbidden, `{"message":"format not allowed"}`, &path)
	_, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err == nil || !strings.Contains(err.Error(), "settings.yml") {
		t.Fatalf("403 must hint at json format setting: %v", err)
	}
}

func TestWebsearchEmptyAndErrors(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusOK, `{"results":[]}`, &path)
	out, err := searchCall(t, tool, map[string]any{"query": "obscure"})
	if err != nil || out != "(no results)" {
		t.Fatalf("empty result handling: %v %q", err, out)
	}

	tool = fakeSearx(t, http.StatusInternalServerError, "boom", &path)
	_, err = searchCall(t, tool, map[string]any{"query": "x"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("server error surfaced plainly: %v", err)
	}

	tool = fakeSearx(t, http.StatusOK, `<html>not json</html>`, &path)
	_, err = searchCall(t, tool, map[string]any{"query": "x"})
	if err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("bad payload surfaced plainly: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "settings.yml") {
		t.Fatalf("HTML response must hint at the json format setting: %v", err)
	}
}

func TestWebsearchShowsDateEngineAndUnresponsive(t *testing.T) {
	var path string
	body := `{"results":[
		{"title":"Dated news","url":"https://news.example/1","content":"c",
		 "publishedDate":"2026-07-23T00:00:00","engine":"brave"},
		{"title":"Plain result","url":"https://plain.example/2","content":"d","engine":"google cse"}
	], "unresponsive_engines":[["duckduckgo","CAPTCHA"],["startpage","parsing error"]]}`
	tool := fakeSearx(t, http.StatusOK, body, &path)

	out, err := searchCall(t, tool, map[string]any{"query": "news"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"-r1] Dated news — reported date 2026-07-23",
		"[brave]",
		"[google cse]",
		"[2 engine(s) silent: duckduckgo (CAPTCHA), startpage (parsing error)]",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestWebsearchShowsEngineEvenWithoutDate(t *testing.T) {
	var path string
	body := `{"results":[{"title":"Plain","url":"https://example.org/u","content":"c","engine":"google cse"}]}`
	tool := fakeSearx(t, http.StatusOK, body, &path)

	out, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[google cse]") {
		t.Fatalf("engine must show without a date:\n%s", out)
	}
}

func TestWebsearchNamedEngineDoesNotFanOutToCategories(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusOK, `{"results":[{"title":"Paper","url":"https://example.org/paper"}]}`, &path)
	for _, category := range []string{"", "general", "science"} {
		out, err := searchCall(t, tool, map[string]any{"query": "paper", "engines": "crossref", "categories": category})
		if err != nil || !strings.Contains(out, "Paper") {
			t.Fatalf("targeted search: %q %v", out, err)
		}
		if !strings.Contains(path, "engines=crossref") || strings.Contains(path, "categories=") {
			t.Fatalf("named engine request also selected categories: %s", path)
		}
	}
	a, _ := parseSearchOpts("paper", 3, 1, "crossref", "general", "", "")
	b, _ := parseSearchOpts("paper", 3, 1, "crossref", "science", "", "")
	if searchCacheKey(a) != searchCacheKey(b) {
		t.Fatal("ignored categories fragmented the targeted-search cache")
	}
}

func TestWebsearchTimeoutPreservesCause(t *testing.T) {
	old := searchTimeout
	searchTimeout = 100 * time.Millisecond
	t.Cleanup(func() { searchTimeout = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
	}))
	t.Cleanup(srv.Close)
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	defer stop()

	_, err := searchCall(t, tool, map[string]any{"query": "x"})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout must preserve its cause: %v", err)
	}
}

func TestWebsearchValidation(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusOK, `{"results":[]}`, &path)
	if _, err := searchCall(t, tool, map[string]any{}); err == nil {
		t.Fatal("missing query must error")
	}
	unconfigured, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	if _, err := searchCall(t, unconfigured, map[string]any{"query": "x"}); err == nil ||
		!strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured must error plainly: %v", err)
	}
}

func TestWebsearchWakesSleepingService(t *testing.T) {
	var path string
	w, _ := fakeSearxWithService(t, http.StatusOK, `{"results":[{"title":"t","url":"https://example.org/u","content":"c"}]}`, &path,
		"searxng-test.service")

	marker := filepath.Join(t.TempDir(), "awake")
	log := fakeSystemctl(t, marker)

	w.mu.Lock()
	w.probe = func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}
	w.mu.Unlock()

	raw, _ := json.Marshal(map[string]any{"query": "hello"})
	out, err := w.run(context.Background(), raw)
	if err != nil {
		t.Fatalf("wake flow failed: %v", err)
	}
	if !strings.Contains(out, "-r1] t") {
		t.Fatalf("search after wake wrong: %q", out)
	}

	logged, _ := os.ReadFile(log)
	if !strings.Contains(string(logged), "start searxng-test.service") {
		t.Fatalf("service was never started: %q", logged)
	}

	stop := func() { w.stopIfWeStartedIt(context.Background()) }
	stop()
	logged, _ = os.ReadFile(log)
	if !strings.Contains(string(logged), "stop searxng-test.service") {
		t.Fatalf("harness did not put the service back to sleep: %q", logged)
	}
}

func TestWebsearchNoManagementWhenUnset(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "systemctl")
	os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	old := systemctlBin
	systemctlBin = script
	t.Cleanup(func() { systemctlBin = old })

	deadURL := "http://127.0.0.1:1"
	w := newWebsearch(deadURL, "", "", false)
	w.mu.Lock()
	w.probe = func() bool { return false }
	w.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"query": "x"})
	_, err := w.run(context.Background(), raw)
	if err == nil || !strings.Contains(err.Error(), "is the service running?") {
		t.Fatalf("unmanaged failure must keep old plain error: %v", err)
	}
}

func TestWebsearchWakeTimeoutReportsPlainly(t *testing.T) {
	var path string
	w, _ := fakeSearxWithService(t, http.StatusOK, `{"results":[]}`, &path, "slow.service")
	marker := filepath.Join(t.TempDir(), "never-appears")
	fakeSystemctl(t, marker)

	w.mu.Lock()
	w.probe = func() bool { return false }
	wakePollInterval = 20 * time.Millisecond
	w.mu.Unlock()
	t.Cleanup(func() { wakePollInterval = 250 * time.Millisecond })

	oldMax := wakeMaxWait
	wakeMaxWait = 150 * time.Millisecond
	t.Cleanup(func() { wakeMaxWait = oldMax })

	raw, _ := json.Marshal(map[string]any{"query": "x"})
	_, err := w.run(context.Background(), raw)
	if err == nil || !strings.Contains(err.Error(), "did not come up") {
		t.Fatalf("timeout must speak plainly: %v", err)
	}
}

func TestWebsearchFetchRefRoundtrip(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("the target page"))
	}))
	t.Cleanup(page.Close)

	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"T","url":"` + page.URL + `/x?utm_source=searx","content":"c"}]}`))
	}))
	t.Cleanup(searx.Close)
	tool, stop := NewWebsearchTool(searx.URL, "", "", true)
	t.Cleanup(stop)

	out, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "-r1] T") || !strings.Contains(out, "[fetch: url or listed result ID") {
		t.Fatalf("search must print IDs and the fetch footer:\n%s", out)
	}
	out, err = searchCall(t, tool, map[string]any{"fetch_ref": listedSearchRef(t, out, "r1")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "the target page") {
		t.Fatalf("fetch_ref must fetch the remembered URL:\n%s", out)
	}
	if _, err := searchCall(t, tool, map[string]any{"fetch_ref": "r9"}); err == nil ||
		!strings.Contains(err.Error(), "unknown result") {
		t.Fatalf("stale fetch_ref must fail plainly: %v", err)
	}
	if _, err := searchCall(t, tool, map[string]any{"query": "x", "fetch_ref": "r1"}); err == nil ||
		!strings.Contains(err.Error(), "only one of") {
		t.Fatalf("query+fetch_ref must be refused: %v", err)
	}
}

func TestWebsearchDedupsRepeatAddresses(t *testing.T) {
	var path string
	body := `{"results":[
		{"title":"First","url":"https://example.com/a?utm_source=x","content":"c1","engine":"brave"},
		{"title":"Same page","url":"https://example.com/a/","content":"c2","engine":"google"},
		{"title":"Other","url":"https://example.com/b","content":"c3"}
	]}`
	tool := fakeSearx(t, http.StatusOK, body, &path)

	out, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, "example.com/a"); got != 1 {
		t.Fatalf("repeat address must print once, got %d:\n%s", got, out)
	}
	if !strings.Contains(out, "-r1] First") || !strings.Contains(out, "-r2] Other") {
		t.Fatalf("IDs must number the deduped list:\n%s", out)
	}
}

func TestWebsearchCapsSnippets(t *testing.T) {
	var path string
	body := `{"results":[{"title":"T","url":"https://example.com/x","content":"` + strings.Repeat("word ", 200) + `"}]}`
	tool := fakeSearx(t, http.StatusOK, body, &path)

	out, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	var snippet string
	for _, ln := range lines {
		if strings.HasPrefix(ln, "   word") {
			snippet = ln
		}
	}
	if snippet == "" {
		t.Fatalf("snippet line missing:\n%s", out)
	}
	if !strings.HasSuffix(snippet, "...") {
		t.Fatalf("long snippet must be capped with an ellipsis:\n%.120s", snippet)
	}
	if len([]rune(snippet)) > searchSnippetMaxRunes+20 {
		t.Fatalf("snippet must stay near the cap, got %d runes", len([]rune(snippet)))
	}
}

func TestWebsearchIDsContinueAcrossPages(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusOK, `{"results":[{"title":"T","url":"https://example.com/x","content":"c"}]}`, &path)

	out, err := searchCall(t, tool, map[string]any{"query": "x", "page": 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "-r9] T") {
		t.Fatalf("page 2 must continue IDs from r9:\n%s", out)
	}
}

func TestWebsearchSendsNativeParams(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusOK, `{"results":[{"title":"T","url":"https://example.org/u","content":"c"}]}`, &path)

	if _, err := searchCall(t, tool, map[string]any{
		"query": "x", "engines": "brave, google ", "language": "en", "time_range": "month",
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"engines=brave%2Cgoogle", "language=en", "time_range=month"} {
		if !strings.Contains(path, want) {
			t.Fatalf("native param %q must ride the request: %s", want, path)
		}
	}
}

func TestWebsearchSendsDefaultCategories(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusOK, `{"results":[{"title":"T","url":"https://example.org/u","content":"c"}]}`, &path)

	if _, err := searchCall(t, tool, map[string]any{"query": "x"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "categories=general") || strings.Contains(path, "general%2C") {
		t.Fatalf("portable default must be plain general: %s", path)
	}
	if _, err := searchCall(t, tool, map[string]any{"query": "x", "categories": "news"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "categories=news") || strings.Contains(path, "general") {
		t.Fatalf("explicit categories must replace the default: %s", path)
	}
	if _, err := searchCall(t, tool, map[string]any{"query": "x", "categories": "general,<evil>"}); err == nil ||
		!strings.Contains(err.Error(), "bad category name") {
		t.Fatalf("bad category must fail plainly: %v", err)
	}
}

func TestWebsearchHonorsConfiguredDefaultCategories(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.String()
		_, _ = w.Write([]byte(`{"results":[{"title":"T","url":"https://example.org/u","content":"c"}]}`))
	}))
	t.Cleanup(srv.Close)
	// Instances whose SearXNG defines the IT vertical keep it via config.
	tool, stop := NewWebsearchToolWithLimitsAndCategories(srv.URL, "", "", true, 0, 0, 0, []string{"general", "IT"}, nil, "")
	t.Cleanup(stop)

	if _, err := searchCall(t, tool, map[string]any{"query": "x"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "categories=general%2CIT") {
		t.Fatalf("configured default must cover general+IT: %s", path)
	}
	// The model can still narrow per call.
	if _, err := searchCall(t, tool, map[string]any{"query": "x", "categories": "general"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "categories=general") || strings.Contains(path, "%2C") {
		t.Fatalf("per-call categories must replace the configured default: %s", path)
	}
}

func TestWebsearchRejectsBadParams(t *testing.T) {
	var path string
	tool := fakeSearx(t, http.StatusOK, `{"results":[]}`, &path)

	cases := []struct {
		name string
		args map[string]any
		hint string
	}{
		{"time_range", map[string]any{"query": "x", "time_range": "decade"}, "day, month, or year"},
		{"language", map[string]any{"query": "x", "language": "english!!"}, "en or en-US"},
		{"engines", map[string]any{"query": "x", "engines": "brave, <evil>"}, "bad engine name"},
		{"too many", map[string]any{"query": "x", "engines": "a,b,c,d,e,f,g,h,i"}, "at most 8 engines"},
	}
	for _, c := range cases {
		if _, err := searchCall(t, tool, c.args); err == nil || !strings.Contains(err.Error(), c.hint) {
			t.Fatalf("%s must fail naming the rule: %v", c.name, err)
		}
	}
	if path != "" {
		t.Fatalf("invalid params must never reach the instance: %s", path)
	}
}

func TestWebsearchRetriesOverloadedInstance(t *testing.T) {
	oldBackoff := searchRetryBackoff
	searchRetryBackoff = 10 * time.Millisecond
	t.Cleanup(func() { searchRetryBackoff = oldBackoff })

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			http.Error(w, "overloaded", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"T","url":"https://example.org/u","content":"c"}]}`))
	}))
	t.Cleanup(srv.Close)
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	t.Cleanup(stop)

	out, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil || !strings.Contains(out, "-r1] T") {
		t.Fatalf("retry must recover: %v %q", err, out)
	}
	if hits != 2 {
		t.Fatalf("exactly one retry expected, got %d hits", hits)
	}
}

func TestWebsearchCachesRepeatSearches(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		hits++
		json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{{"title": "T", "url": "http://" + r.Host + "/x", "content": "c"}}})
	}))
	t.Cleanup(srv.Close)
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	t.Cleanup(stop)

	first, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := searchCall(t, tool, map[string]any{"query": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if searchContent(first) != searchContent(second) || hits != 1 {
		t.Fatalf("repeat search must come from cache: hits=%d", hits)
	}
	page, err := searchCall(t, tool, map[string]any{"query": "x", "page": 2})
	if err != nil {
		t.Fatal(err)
	}
	if hits != 2 {
		t.Fatalf("a new page must miss the cache: hits=%d", hits)
	}
	if _, err := searchCall(t, tool, map[string]any{"fetch_ref": listedSearchRef(t, page, "r9")}); err == nil ||
		!strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("cached search must restore fetch IDs (ref resolves, fetch itself 404s): %v", err)
	}
}

func TestWebsearchDoesNotCacheEmptySearches(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	t.Cleanup(stop)

	for i := 0; i < 2; i++ {
		if out, err := searchCall(t, tool, map[string]any{"query": "x"}); err != nil || out != "(no results)" {
			t.Fatalf("empty search: %v %q", err, out)
		}
	}
	if hits != 2 {
		t.Fatalf("empty searches must always re-query: hits=%d", hits)
	}
}

func TestWebsearchRemembersAwakeInstance(t *testing.T) {
	var path string
	w, _ := fakeSearxWithService(t, http.StatusOK, `{"results":[{"title":"t","url":"https://example.org/u","content":"c"}]}`, &path,
		"searxng-test.service")
	marker := filepath.Join(t.TempDir(), "never-there-check")
	fakeSystemctl(t, marker)

	probes := 0
	w.mu.Lock()
	w.probe = func() bool {
		probes++
		return true
	}
	w.mu.Unlock()

	raw, _ := json.Marshal(map[string]any{"query": "hello"})
	if _, err := w.run(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	raw2, _ := json.Marshal(map[string]any{"query": "other"})
	if _, err := w.run(context.Background(), raw2); err != nil {
		t.Fatal(err)
	}
	if probes != 1 {
		t.Fatalf("awake instance must be probed once, got %d", probes)
	}
}

func TestWebsearchFallsBackWhenTimeRangeEmpties(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if strings.Contains(q.Get("q"), "nothing") {
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		// Engines that ignore time_range answer nothing when it is set.
		if q.Get("time_range") != "" {
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		if q.Get("q") == "translate" {
			fmt.Fprint(w, `{"answers":[{"translations":[{"text":"bom dia"}]}]}`)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"title":"T","url":"https://example.com/x","content":"c"}]}`))
	}))
	t.Cleanup(srv.Close)
	tool, stop := NewWebsearchTool(srv.URL, "", "", true)
	t.Cleanup(stop)

	out, err := searchCall(t, tool, map[string]any{"query": "filtered", "time_range": "month"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "-r1] T") {
		t.Fatalf("fallback must show unfiltered results:\n%s", out)
	}
	if !strings.Contains(out, "[no results in the past month — showing unfiltered results]") {
		t.Fatalf("fallback must say the filter drew blank:\n%s", out)
	}

	answer, err := searchCall(t, tool, map[string]any{"query": "translate", "time_range": "month"})
	if err != nil || !strings.Contains(answer, "bom dia") || !strings.Contains(answer, "unfiltered") {
		t.Fatalf("fallback lost the answer without links: %v %q", err, answer)
	}

	plain, err := searchCall(t, tool, map[string]any{"query": "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "unfiltered results") {
		t.Fatalf("unfiltered searches must carry no fallback note:\n%s", plain)
	}

	tool2, stop2 := NewWebsearchTool(srv.URL, "", "", true)
	t.Cleanup(stop2)
	empty, err := searchCall(t, tool2, map[string]any{"query": "nothing-anywhere", "time_range": "year"})
	if err != nil || empty != "(no results)" {
		t.Fatalf("double-empty must stay empty without a note: %v %q", err, empty)
	}
}

// Read the exact issued identity; an ordinal alone is deliberately not a ref.
func listedSearchRef(t *testing.T, out, suffix string) string {
	t.Helper()
	match := regexp.MustCompile(`\[(s[a-z0-9]+-` + regexp.QuoteMeta(suffix) + `)\]`).FindStringSubmatch(out)
	if len(match) != 2 {
		t.Fatalf("missing result ID %s in %s", suffix, out)
	}
	return match[1]
}

func searchContent(out string) string {
	return regexp.MustCompile(`\[s[a-z0-9]+-(r[0-9]+(?:\.(?:pdf|html))?)\]`).ReplaceAllString(out, "[$1]")
}

func TestSearchRefsKeepSessionAndSearchOwnership(t *testing.T) {
	var origin string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			q := r.URL.Query().Get("q")
			json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{"title": q, "url": origin + "/" + q}}})
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "document for "+strings.TrimPrefix(r.URL.Path, "/"))
	}))
	defer server.Close()
	origin = server.URL
	web := newWebsearch(origin, "", "", true)
	a := WithJobSession(context.Background(), "A")
	b := WithJobSession(context.Background(), "B")
	call := func(ctx context.Context, args map[string]any) (string, error) {
		raw, _ := json.Marshal(args)
		return web.run(ctx, raw)
	}
	out, err := call(a, map[string]any{"query": "A"})
	if err != nil {
		t.Fatal(err)
	}
	ref := listedSearchRef(t, out, "r1")
	if _, err = call(b, map[string]any{"query": "B"}); err != nil {
		t.Fatal(err)
	}
	got, err := call(a, map[string]any{"fetch_ref": ref})
	if err != nil || got != "document for A" {
		t.Fatalf("cross-session alias: %q %v", got, err)
	}
	if _, err = call(b, map[string]any{"fetch_ref": ref}); err == nil {
		t.Fatal("other session accepted A's reference")
	}
	// A cache hit gets a fresh identity too. Historical IDs must never alias
	// another result after a new search or a branch returning to that history.
	out, err = call(a, map[string]any{"query": "A"})
	if err != nil {
		t.Fatal(err)
	}
	if listedSearchRef(t, out, "r1") == ref {
		t.Fatal("cache reused search identity")
	}
	if _, err = call(a, map[string]any{"fetch_ref": ref}); err == nil {
		t.Fatal("expired search identity accepted")
	}
	if _, err = call(a, map[string]any{"fetch_ref": "r1"}); err == nil {
		t.Fatal("ambiguous legacy reference accepted")
	}

	reg := NewRegistry()
	if err := reg.Register(web.asTool()); err != nil {
		t.Fatal(err)
	}
	gateCalls := 0
	reg.SetGate(func(_ context.Context, name string, args json.RawMessage) bool {
		gateCalls++
		if preview := DescribeCall(name, args); preview != "fetch page: "+origin+"/A" {
			t.Fatalf("approval showed %q, want the resolved destination", preview)
		}
		if _, err := call(a, map[string]any{"query": "B"}); err != nil {
			t.Fatal(err)
		}
		return true
	})
	expired := reg.Execute(a, "web", mustJSON(t, map[string]string{"fetch_ref": ref}))
	if gateCalls != 0 || !expired.IsError || !strings.Contains(expired.Content, "unknown result") {
		t.Fatalf("expired reference should fail before approval: gates=%d, result=%+v", gateCalls, expired)
	}
	current := listedSearchRef(t, out, "r1")
	result := reg.Execute(a, "web", mustJSON(t, map[string]string{"fetch_ref": current}))
	if gateCalls != 1 || !result.IsError || !strings.Contains(result.Content, "unknown result") {
		t.Fatalf("reference expired during approval should fail before fetching: gates=%d, result=%+v", gateCalls, result)
	}
}

func TestFailedSearchOffersUntriedEnginesWithoutResendingQuery(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		if r.URL.Path == "/config" {
			fmt.Fprint(w, `{"engines":[
    {"name":"brave","enabled":true,"categories":["general"]},
    {"name":"google","enabled":true,"categories":["general"]},
    {"name":"yandex","enabled":false,"categories":["general"]},
    {"name":"internet archive","enabled":true,"categories":["books"]}
   ]}`)
			return
		}
		fmt.Fprint(w, `{"results":[],"unresponsive_engines":[["google","access denied"]]}`)
	}))
	defer srv.Close()
	tool, stop := NewWebsearchTool(srv.URL, "", "", false)
	defer stop()
	_, err := searchCall(t, tool, map[string]any{"query": "a chronicle"})
	if err == nil || !strings.Contains(err.Error(), "access denied") || !strings.Contains(err.Error(), "yandex") || !strings.Contains(err.Error(), "internet archive") || strings.Contains(err.Error(), "brave") || strings.Count(err.Error(), "google") != 1 {
		t.Fatalf("missing alternative or repeated engine: %v", err)
	}
	if len(paths) != 2 || paths[1] != "/config" {
		t.Fatalf("unexpected requests: %v", paths)
	}
}

func TestDiscoverRecoversAfterServiceStops(t *testing.T) {
	var path string
	w, _ := fakeSearxWithService(t, 200, `{"engines":[{"name":"catalog","enabled":true,"categories":["Books"]}]}`, &path, "search.service")
	marker := filepath.Join(t.TempDir(), "awake")
	log := fakeSystemctl(t, marker)
	transport := w.client.Transport.(*http.Transport)
	transport.DisableKeepAlives = true
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			return nil, syscall.ECONNREFUSED
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	w.setAwake(true)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := w.search(ctx, webArgs{Discover: true})
	logged, _ := os.ReadFile(log)
	if err != nil || !strings.Contains(out, "Books: catalog") || string(logged) != "start search.service\n" {
		t.Fatalf("discovery after shutdown: %q, %v, service log %q", out, err, logged)
	}
}

func TestWebsearchCategoryCaseSurvivesCache(t *testing.T) {
	var path string
	tool := fakeSearx(t, 200, `{"results":[{"title":"T","url":"https://example.org/u"}]}`, &path)
	for _, category := range []string{"books", "Books"} {
		if _, err := searchCall(t, tool, map[string]any{"query": "x", "categories": category}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(path, "categories="+category) {
			t.Fatalf("wanted category %q, last request was %s", category, path)
		}
	}
}
