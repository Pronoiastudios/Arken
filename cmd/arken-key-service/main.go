// arken-key-service accepts Arken provider requests on a systemd-owned Unix socket.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"harness/config"
)

func providerHandler(key string, transport http.RoundTripper) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			u := &url.URL{Scheme: "https", Host: "openrouter.ai", Path: p.In.URL.Path}
			if u.Path == "/api/v1/generation" {
				u.RawQuery = url.Values{"id": {p.In.URL.Query().Get("id")}}.Encode()
			}
			p.Out.URL = u
			p.Out.Host = u.Host
			p.Out.Header = make(http.Header)
			p.Out.Trailer = nil
			p.Out.Header.Set("Authorization", "Bearer "+key)
			if p.In.Method == http.MethodPost {
				p.Out.Header.Set("Content-Type", "application/json")
				if p.In.Header.Get("X-OpenRouter-Metadata") == "enabled" {
					p.Out.Header.Set("X-OpenRouter-Metadata", "enabled")
				}
			}
		},
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode < 200 || (r.StatusCode >= 300 && r.StatusCode < 400) {
				return errors.New("unexpected provider response")
			}
			headers := make(http.Header)
			for _, name := range []string{"Content-Type", "Retry-After", "X-RateLimit-Reset"} {
				if value := r.Header.Get(name); value != "" {
					headers.Set(name, value)
				}
			}
			r.Header = headers
			r.Trailer = nil
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, config.CredentialServiceFailure, http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/chat/completions":
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/models":
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/generation" && r.URL.Query().Get("id") != "":
		default:
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

func serve() error {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return errors.New("start the service through its systemd socket")
	}
	f := os.NewFile(3, "service socket")
	l, err := net.FileListener(f)
	f.Close()
	if err != nil {
		return err
	}
	defer l.Close()
	if _, ok := l.(*net.UnixListener); !ok {
		return errors.New("expected a Unix listener")
	}
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if !filepath.IsAbs(dir) {
		return errors.New("missing systemd credential directory")
	}
	data, err := os.ReadFile(filepath.Join(dir, "openrouter-key"))
	if err != nil {
		return errors.New("cannot read the OpenRouter credential")
	}
	key := strings.TrimSpace(string(data))
	if key == "" || strings.ContainsAny(key, " \t\r\n") {
		return errors.New("invalid OpenRouter credential")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSHandshakeTimeout = 30 * time.Second
	s := &http.Server{Handler: providerHandler(key, transport), ReadHeaderTimeout: 10 * time.Second}
	return s.Serve(l)
}

func main() {
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
