package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeWebcapsConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	base := "api_key = \"sk-or-v1-test\"\ndefault_model = \"test/model\"\n"
	if err := os.WriteFile(path, []byte(base+body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWebCapsDefault(t *testing.T) {
	cfg, err := Load(writeWebcapsConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebFetchMaxChars != DefaultWebFetchMaxChars ||
		cfg.WebFetchMaxBytes != DefaultWebFetchMaxBytes ||
		cfg.WebPDFMaxBytes != DefaultWebPDFMaxBytes {
		t.Fatalf("caps must default to %d/%d/%d, got %d/%d/%d",
			DefaultWebFetchMaxChars, DefaultWebFetchMaxBytes, DefaultWebPDFMaxBytes,
			cfg.WebFetchMaxChars, cfg.WebFetchMaxBytes, cfg.WebPDFMaxBytes)
	}
}

func TestWebCapsCustomValuesPassThrough(t *testing.T) {
	cfg, err := Load(writeWebcapsConfig(t,
		"web_fetch_max_chars = 65536\nweb_fetch_max_bytes = 1048576\nweb_pdf_max_bytes = 20971520\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebFetchMaxChars != 65536 || cfg.WebFetchMaxBytes != 1048576 || cfg.WebPDFMaxBytes != 20971520 {
		t.Fatalf("custom caps must pass through: %+v", cfg)
	}
}

func TestWebCapsRejectAbsurdValues(t *testing.T) {
	for _, body := range []string{
		"web_fetch_max_chars = 100\n",
		"web_fetch_max_chars = 99999999\n",
		"web_fetch_max_bytes = 100\n",
		"web_pdf_max_bytes = 100\n",
		"web_pdf_max_bytes = 99999999999\n",
	} {
		if _, err := Load(writeWebcapsConfig(t, body)); err == nil ||
			(!strings.Contains(err.Error(), "web_fetch_max") && !strings.Contains(err.Error(), "web_pdf_max")) {
			t.Fatalf("body %q must fail naming its key, err=%v", body, err)
		}
	}
}

func TestWebSearchCategoriesDefaultPortable(t *testing.T) {
	cfg, err := Load(writeWebcapsConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebSearchCategories != "general" {
		t.Fatalf("categories must default to portable general, got %q", cfg.WebSearchCategories)
	}
}

func TestWebSearchCategoriesCustomPassThrough(t *testing.T) {
	cfg, err := Load(writeWebcapsConfig(t, "web_search_categories = \"general, IT\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebSearchCategories != "general,IT" {
		t.Fatalf("custom categories must pass through normalized, got %q", cfg.WebSearchCategories)
	}
}

func TestWebSearchCategoriesRejectBadValues(t *testing.T) {
	for _, body := range []string{
		"web_search_categories = \"general,<evil>\"\n",
		"web_search_categories = \"\"\n", // empty normalizes to default, must not error — covered separately
		"web_search_categories = \"a,b,c,d,e,f\"\n",
	} {
		if body == "web_search_categories = \"\"\n" {
			cfg, err := Load(writeWebcapsConfig(t, body))
			if err != nil || cfg.WebSearchCategories != "general" {
				t.Fatalf("empty categories must fall back to general: %v %q", err, cfg.WebSearchCategories)
			}
			continue
		}
		if _, err := Load(writeWebcapsConfig(t, body)); err == nil ||
			!strings.Contains(err.Error(), "web_search_categories") {
			t.Fatalf("body %q must fail naming its key, err=%v", body, err)
		}
	}
}

func TestTimeoutConfiguration(t *testing.T) {
	cfg, err := Load(writeWebcapsConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebSearchTimeout() != 0 || cfg.WebFetchTimeout() != 0 || cfg.WebPDFParseTimeoutSeconds != 300 {
		t.Fatal("unexpected default timeout policy")
	}
	cfg, err = Load(writeWebcapsConfig(t, "web_search_timeout_seconds = 0\nweb_fetch_timeout_seconds = 600\nweb_pdf_parse_timeout_seconds = 300\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebSearchTimeout() != 0 || cfg.WebFetchTimeout() != 10*time.Minute || cfg.WebPDFParseTimeoutSeconds != 300 {
		t.Fatal("explicit timeouts did not survive loading")
	}
	for _, body := range []string{"web_search_timeout_seconds = -1", "web_fetch_timeout_seconds = 999999999", "web_pdf_parse_timeout_seconds = -2", "web_pdf_parse_timeout_seconds = 3601"} {
		if _, err := Load(writeWebcapsConfig(t, body)); err == nil {
			t.Fatalf("invalid timeout accepted: %s", body)
		}
	}
}
