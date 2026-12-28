package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestCredentialDestinationAndRouteBoundary(t *testing.T) {
	const dummy = "only-a-test"
	for _, tc := range []struct {
		method, request, upstream string
		status                    int
	}{
		{"POST", "/api/v1/chat/completions?destination=invalid", "/api/v1/chat/completions", 200},
		{"GET", "/api/v1/models", "/api/v1/models", 200},
		{"GET", "/api/v1/generation?id=a%2Fb&extra=x", "/api/v1/generation?id=a%2Fb", 200},
		{"GET", "/api/v1/keys", "", 404},
		{"POST", "/api/v1/models", "", 404},
	} {
		calls := 0
		h := providerHandler(dummy, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if (r.Header.Get("X-OpenRouter-Metadata") == "enabled") != (tc.method == "POST") {
				t.Fatal("routing diagnostics must be forwarded on chat requests only")
			}
			if r.URL.String() != "https://openrouter.ai"+tc.upstream || r.Host != "openrouter.ai" ||
				r.Header.Get("Authorization") != "Bearer "+dummy || r.Header.Get("X-Forwarded-Host") != "" {
				t.Fatal("wrong upstream destination, path, or credentials")
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("result"))}, nil
		}))
		req := httptest.NewRequest(tc.method, "http://untrusted.invalid"+tc.request, nil)
		req.Header.Set("Authorization", "Bearer caller-chosen")
		req.Header.Set("X-Forwarded-Host", "untrusted.invalid")
		req.Header.Set("X-OpenRouter-Metadata", "enabled")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || (calls == 1) != (tc.upstream != "") || bytes.Contains(w.Body.Bytes(), []byte(dummy)) {
			t.Fatalf("route %s: HTTP %d, calls %d", tc.request, w.Code, calls)
		}
	}
}

func TestUpstreamRedirectDoesNotReachClient(t *testing.T) {
	h := providerHandler("synthetic", roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 307, Header: http.Header{"Location": {"https://elsewhere.invalid"}}, Body: http.NoBody}, nil
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/models", nil))
	if w.Code != 502 || w.Header().Get("Location") != "" {
		t.Fatal("upstream redirect escaped the service")
	}
}

func TestRateLimitTimingSurvivesCredentialProxy(t *testing.T) {
	headers := make(http.Header)
	headers.Set("Retry-After", "5")
	headers.Set("X-RateLimit-Reset", "1796947200000")
	headers.Set("Set-Cookie", "fixture")
	h := providerHandler("synthetic", roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: headers, Body: http.NoBody}, nil
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "5" ||
		w.Header().Get("X-RateLimit-Reset") != "1796947200000" || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("wrong rate-limit response: HTTP %d, headers %v", w.Code, w.Header())
	}
}
