package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

type Config struct {
	CredentialSocket          string                      `toml:"credential_socket"`
	WebSearchTimeoutSeconds   *int                        `toml:"web_search_timeout_seconds"`
	WebFetchTimeoutSeconds    *int                        `toml:"web_fetch_timeout_seconds"`
	WebPDFParseTimeoutSeconds int                         `toml:"web_pdf_parse_timeout_seconds"`
	APIKey                    string                      `toml:"api_key"`
	DefaultModel              string                      `toml:"default_model"`
	InstructionsFile          string                      `toml:"instructions_file"`
	Temperature               *float64                    `toml:"temperature"`
	ThinkingDisplay           string                      `toml:"thinking_display"`
	ToolOutputDisplay         string                      `toml:"tool_output_display"`
	CompletionScroll          string                      `toml:"completion_scroll"`
	DefaultWorkingDirectory   string                      `toml:"default_working_directory"`
	Models                    map[string]ModelPreferences `toml:"models"`
	SearxngURL                string                      `toml:"searxng_url"`
	SearxngService            string                      `toml:"searxng_service"`
	WebSearchCategories       string                      `toml:"web_search_categories"`
	WebFetchPrivate           bool                        `toml:"web_fetch_private"`
	WebUserAgent              string                      `toml:"web_user_agent"`
	WebFetchMaxChars          int                         `toml:"web_fetch_max_chars"`
	WebFetchMaxBytes          int                         `toml:"web_fetch_max_bytes"`
	WebPDFMaxBytes            int                         `toml:"web_pdf_max_bytes"`
	BaseURL                   string                      `toml:"base_url"`
	CompactAtTokens           int64                       `toml:"compact_at_tokens"`
	StartInDiscussOpt         *bool                       `toml:"start_in_discuss"`
	StartInResearchOpt        *bool                       `toml:"start_in_research"` // Legacy setting; start_in_discuss takes precedence.
	DesktopNotificationsOpt   *bool                       `toml:"desktop_notifications"`
	// TrustedModels lists models allowed to run without permission prompts
	// (yolo): sessions on a listed model start with yolo armed, so gated
	// tools (bash, edit, write, web fetches) act without asking. Trust is
	// per session and re-derived whenever the active model changes —
	// switching models resets grants and re-arms or disarms yolo
	// accordingly — and `:yolo` still toggles it by hand at any time.
	// Protected paths stay refused regardless (see ProtectedPaths).
	TrustedModels []string `toml:"trusted_models"`
	// ProtectedPaths is the complete list of roots tools refuse to touch.
	// No config paths are implicitly added. The floor holds even with yolo
	// armed or a session-wide grant: matching calls are refused, and the
	// folder browser refuses to enter these directories.
	ProtectedPaths []string `toml:"protected_paths"`
	sourcePath     string
	savePath       string
}

// Defaults for the web tool caps. 128k characters is roughly 32k tokens per
// full fetch — large enough for real pages, small enough to leave context
// for the conversation. PDF text is extracted in an isolated worker up to the char cap
// and the full file is also saved under webcache/, so web_pdf_max_bytes
// bounds bytes on disk per PDF.
//
// DefaultWebSearchCategories is stock-SearXNG-safe on purpose: every
// SearXNG ships "general", while "it" only exists on instances that define
// the IT vertical. Owners whose instance has it opt in via
// web_search_categories.
const (
	DefaultWebFetchMaxChars          = 128 << 10
	DefaultWebFetchMaxBytes          = 512 << 10
	DefaultWebPDFMaxBytes            = 50 << 20
	DefaultWebPDFParseTimeoutSeconds = 300
	DefaultWebSearchTimeoutSeconds   = 0
	DefaultWebFetchTimeoutSeconds    = 0
)

const DefaultWebSearchCategories = "general"

const ServiceKeyNotice = "The credential service manages this key. Use :key in an interactive Arken session."

// CredentialServiceFailure is the response body produced by the local proxy
// when it cannot deliver an upstream response.
const CredentialServiceFailure = "credential service could not complete the OpenRouter request"

const DefaultBaseURL = "https://openrouter.ai/api/v1"

var ErrNoAPIKey = errors.New("no OpenRouter API key found")

func IsNoAPIKeyError(err error) bool {
	return errors.Is(err, ErrNoAPIKey)
}

func Load(path string) (*Config, error) {
	return LoadWithDestination(path, path)
}

// LoadWithDestination keeps system defaults read-only; key updates create a user copy.
func LoadWithDestination(path, destination string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf(
				"no config file found at %s\ncreate it with at least:\n\n  default_model = \"provider/model\"\n\nand set either api_key in the file or the OPENROUTER_API_KEY environment variable",
				path,
			)
		}
		return nil, fmt.Errorf("could not read %s: %w", path, err)
	}

	var cfg Config
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("could not parse %s: %w", path, err)
	}
	cfg.sourcePath = path
	cfg.savePath = destination

	if cfg.CredentialSocket != "" {
		if !filepath.IsAbs(cfg.CredentialSocket) {
			return nil, errors.New("credential_socket requires an absolute Unix socket path")
		}
		if cfg.APIKey != "" || os.Getenv("OPENROUTER_API_KEY") != "" {
			return nil, errors.New("remove api_key and unset OPENROUTER_API_KEY before using the credential service")
		}
		if cfg.BaseURL != "" && strings.TrimRight(cfg.BaseURL, "/") != DefaultBaseURL {
			return nil, errors.New("credential_socket only supports OpenRouter")
		}
	}
	applyFallbacks(&cfg)
	if err := cfg.validatePreferences(); err != nil {
		return nil, err
	}

	if cfg.APIKey == "" && cfg.CredentialSocket == "" {
		return nil, fmt.Errorf(
			"%w\nset api_key in config.toml, export OPENROUTER_API_KEY, or run again from a terminal to be asked",
			ErrNoAPIKey,
		)
	}
	if cfg.DefaultModel == "" {
		return nil, errors.New(
			"no default model set\nset default_model in config.toml, e.g. default_model = \"deepseek/deepseek-chat\"",
		)
	}
	if cfg.WebFetchMaxChars != 0 && (cfg.WebFetchMaxChars < 4096 || cfg.WebFetchMaxChars > 4<<20) {
		return nil, fmt.Errorf(
			"web_fetch_max_chars must be between 4096 and %d (got %d)",
			4<<20, cfg.WebFetchMaxChars,
		)
	}
	if cfg.WebFetchMaxBytes != 0 && (cfg.WebFetchMaxBytes < 64<<10 || cfg.WebFetchMaxBytes > 200<<20) {
		return nil, fmt.Errorf(
			"web_fetch_max_bytes must be between %d and %d (got %d)",
			64<<10, 200<<20, cfg.WebFetchMaxBytes,
		)
	}
	if cfg.WebPDFMaxBytes != 0 && (cfg.WebPDFMaxBytes < 1<<20 || cfg.WebPDFMaxBytes > 1<<30) {
		return nil, fmt.Errorf(
			"web_pdf_max_bytes must be between %d and %d (got %d)",
			1<<20, 1<<30, cfg.WebPDFMaxBytes,
		)
	}
	for key, value := range map[string]*int{"web_search_timeout_seconds": cfg.WebSearchTimeoutSeconds, "web_fetch_timeout_seconds": cfg.WebFetchTimeoutSeconds} {
		if value != nil && (*value < 0 || *value > 86400) {
			return nil, fmt.Errorf("%s must be between 0 (no total deadline) and 86400 seconds", key)
		}
	}
	if cfg.WebPDFParseTimeoutSeconds < 1 || cfg.WebPDFParseTimeoutSeconds > 3600 {
		return nil, fmt.Errorf("web_pdf_parse_timeout_seconds must be between 1 and 3600 (got %d)", cfg.WebPDFParseTimeoutSeconds)
	}
	if cfg.WebSearchCategories != "" {
		if _, err := parseCategories(cfg.WebSearchCategories); err != nil {
			return nil, fmt.Errorf("web_search_categories: %w", err)
		}
	}

	return &cfg, nil
}

// UpdateAPIKey persists a replacement key to the file this configuration was
// loaded from, then makes it the active in-memory value. Keeping the path here
// lets interfaces such as the TUI change the key without knowing Arken's home
// directory layout.
func (c *Config) UpdateAPIKey(key string) error {
	if c.CredentialSocket != "" {
		return errors.New(ServiceKeyNotice)
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("API key cannot be empty")
	}
	if c.sourcePath == "" {
		return errors.New("configuration file path is unavailable")
	}
	if err := saveAPIKeyTo(c.sourcePath, c.savePath, key); err != nil {
		return err
	}
	c.sourcePath = c.savePath
	c.APIKey = key
	return nil
}

func applyFallbacks(cfg *Config) {
	if cfg.APIKey == "" && cfg.CredentialSocket == "" {
		cfg.APIKey = os.Getenv("OPENROUTER_API_KEY")
	}
	if cfg.SearxngURL == "" {
		cfg.SearxngURL = os.Getenv("SEARXNG_URL")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.WebFetchMaxChars <= 0 {
		cfg.WebFetchMaxChars = DefaultWebFetchMaxChars
	}
	if cfg.WebFetchMaxBytes <= 0 {
		cfg.WebFetchMaxBytes = DefaultWebFetchMaxBytes
	}
	if cfg.WebPDFParseTimeoutSeconds == 0 {
		cfg.WebPDFParseTimeoutSeconds = DefaultWebPDFParseTimeoutSeconds
	}
	if cfg.WebPDFMaxBytes <= 0 {
		cfg.WebPDFMaxBytes = DefaultWebPDFMaxBytes
	}
	if strings.TrimSpace(cfg.WebSearchCategories) == "" {
		cfg.WebSearchCategories = DefaultWebSearchCategories
	} else {
		// Trim whitespace but preserve case for exact SearXNG matching.
		cats, err := parseCategories(cfg.WebSearchCategories)
		if err == nil {
			cfg.WebSearchCategories = strings.Join(cats, ",")
		}
	}
}

// StartInDiscuss reports whether fresh sessions open with shell commands and
// file changes disabled. The old setting remains valid for existing configs.
func (c *Config) StartInDiscuss() bool {
	if c != nil {
		if c.StartInDiscussOpt != nil {
			return *c.StartInDiscussOpt
		}
		if c.StartInResearchOpt != nil {
			return *c.StartInResearchOpt
		}
	}
	return false
}

// DesktopNotifications defaults to enabled when the setting is omitted.
func (c *Config) DesktopNotifications() bool {
	return c == nil || c.DesktopNotificationsOpt == nil || *c.DesktopNotificationsOpt
}

func (c *Config) MaskedKey() string {
	if c.CredentialSocket != "" {
		return "managed by credential service"
	}
	n := len(c.APIKey)
	if n <= 8 {
		return "****"
	}
	return c.APIKey[:6] + "..." + c.APIKey[n-4:]
}

// parseCategories validates a comma-separated SearXNG category list with
// the same shape the web tool enforces per call: 1-5 category names.
func parseCategories(raw string) ([]string, error) {
	var out []string
	for _, c := range strings.Split(raw, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if !validCategoryName(c) {
			return nil, fmt.Errorf("bad category name %q (unsupported characters)", c)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("give at least one category")
	}
	if len(out) > 5 {
		return nil, fmt.Errorf("at most 5 categories per search (got %d)", len(out))
	}
	return out, nil
}

func validCategoryName(s string) bool {
	if len(s) == 0 || len(s) > 40 {
		return false
	}
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			continue
		}
		if r >= 'a' && r <= 'z' {
			continue
		}
		if i > 0 && (strings.ContainsRune(" &_-", r) || r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	// Must start with a letter (mirrors tools/categoryNameRe).
	c := s[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func configuredSeconds(value *int, fallback int) time.Duration {
	if value != nil {
		return time.Duration(*value) * time.Second
	}
	return time.Duration(fallback) * time.Second
}
func (c *Config) WebSearchTimeout() time.Duration {
	return configuredSeconds(c.WebSearchTimeoutSeconds, DefaultWebSearchTimeoutSeconds)
}
func (c *Config) WebFetchTimeout() time.Duration {
	return configuredSeconds(c.WebFetchTimeoutSeconds, DefaultWebFetchTimeoutSeconds)
}
