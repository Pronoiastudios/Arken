package agent

import (
	"context"
	"fmt"
	"harness/config"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestContextLookupCancellationKeepsUIReadableAndAllowsRetry(t *testing.T) {
	entered := make(chan struct{})
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			close(entered)
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"test/model","context_length":4321}]}`)
	}))
	defer srv.Close()
	ag := New(&config.Config{DefaultModel: "test/model", BaseURL: srv.URL}, nil, "", nil, io.Discard)
	ag.SetModelsCachePath(filepath.Join(t.TempDir(), "models.json"))
	transport := ag.sys.client.Transport.(*http.Transport)
	if ag.sys.client.Timeout != 0 || transport.ResponseHeaderTimeout != 0 {
		t.Fatal("provider work has an implicit cutoff")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int64, 1)
	go func() { done <- ag.contextWindow(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("metadata request did not start")
	}
	readable := make(chan struct{})
	go func() { ag.CachedModelInfo("test/model"); close(readable) }()
	select {
	case <-readable:
	case <-time.After(time.Second):
		t.Fatal("metadata network wait blocked UI cache reads")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("turn cancellation did not stop metadata")
	}
	if _, ok := ag.CachedModelInfo("test/model"); ok {
		t.Fatal("cancellation cached a guessed context window")
	}
	if got := ag.contextWindow(context.Background()); got != 4321 {
		t.Fatalf("retry failed: got %d", got)
	}
}
