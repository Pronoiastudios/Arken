package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// Explicit opt-in only; ordinary suites remain hermetic. Uses the selected
// SearXNG instance and public Go documentation, never a model provider.
func TestWebLiveSmoke(t *testing.T) {
	base := os.Getenv("ARKEN_WEB_SMOKE_URL")
	if base == "" {
		t.Skip("set ARKEN_WEB_SMOKE_URL for the explicit live check")
	}
	tool, stop := NewWebsearchToolWithLimitsAndCategories(base, os.Getenv("ARKEN_WEB_SMOKE_SERVICE"), "", false, 4096, 0, 0, strings.Split(os.Getenv("ARKEN_WEB_SMOKE_CATEGORIES"), ","), nil, "")
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	out, err := tool.Run(ctx, json.RawMessage(`{"query":"golang net http documentation","results":3}`))
	if err != nil || !strings.Contains(out, "-r1]") {
		t.Fatalf("live search: err=%v out=%q", err, out)
	}
	t.Log("live SearXNG returned ranked results")
	out, err = tool.Run(ctx, json.RawMessage(`{"url":"https://go.dev/doc/","max_chars":4096}`))
	if err != nil || !strings.Contains(out, "Go") || !strings.Contains(out, "Links on the page:") {
		t.Fatalf("live fetch: err=%v out=%.500q", err, out)
	}
	t.Log("public HTTPS fetch returned Go documentation and links under the private-address policy")
}

// Optional real publisher-page check, separate from the generic SearXNG smoke.
func TestScholarlyPageLiveSmoke(t *testing.T) {
	address := os.Getenv("ARKEN_SCHOLAR_SMOKE_URL")
	if address == "" {
		t.Skip("set ARKEN_SCHOLAR_SMOKE_URL for the explicit publisher-page check")
	}
	tool, stop := NewWebsearchTool("", "", "", false)
	defer stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"url": address, "max_chars": 4096})
	out, err := tool.Run(ctx, raw)
	if err != nil || !strings.Contains(out, "Authors:") || !strings.Contains(out, "PDF:") || !strings.Contains(out, "Title:") {
		t.Fatalf("publisher metadata: err=%v output=%.1500q", err, out)
	}
	t.Log("publisher page retained readable text, author/title metadata and a PDF link")
}
