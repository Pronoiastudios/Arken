package config

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveAPIKeyReplacesExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	original := "# my notes here\ndefault_model = \"test/model\"\napi_key = \"sk-or-v1-old\"\ntemperature = 0.3\n"
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveAPIKey(path, "sk-or-v1-new"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	s := string(data)
	if !strings.Contains(s, "sk-or-v1-new") || strings.Contains(s, "sk-or-v1-old") {
		t.Fatalf("key not replaced:\n%s", s)
	}
	if !strings.Contains(s, "# my notes here") || !strings.Contains(s, "temperature = 0.3") {
		t.Fatalf("file damaged:\n%s", s)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("perms too open: %v", fi.Mode().Perm())
	}
	cfg, err := Load(path)
	if err != nil || cfg.APIKey != "sk-or-v1-new" || cfg.DefaultModel != "test/model" {
		t.Fatalf("reload failed: %+v err=%v", cfg, err)
	}
}

func TestSaveAPIKeyAppendsWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("default_model = \"test/model\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveAPIKey(path, "sk-or-v1-added"); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.APIKey != "sk-or-v1-added" {
		t.Fatalf("append failed: %+v err=%v", cfg, err)
	}
}

func TestSaveAPIKeyWithModelTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("default_model = \"test/model\"\n[models.\"test/model\"]\ntemperature = 0.4\nreasoning_effort = \"high\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"synthetic-first", "synthetic-replacement"} {
		if err := SaveAPIKey(path, key); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		temp := cfg.TemperatureFor("test/model")
		if cfg.APIKey != key || temp == nil || *temp != 0.4 || cfg.ReasoningEffortFor("test/model") != "high" {
			t.Fatal("key update changed TOML table scope")
		}
	}
}

func TestLoadedConfigUpdatesItsOwnAPIKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("api_key = \"old-key\"\ndefault_model = \"test/model\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.UpdateAPIKey("  new-key  "); err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey != "new-key" {
		t.Fatal("in-memory key was not updated")
	}
	reloaded, err := Load(path)
	if err != nil || reloaded.APIKey != "new-key" {
		t.Fatal("saved key was not loaded back")
	}
}

func TestAskAndSaveEmptyCancels(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	os.WriteFile(path, []byte("default_model = \"m\"\n"), 0o644)
	var out bytes.Buffer
	key, err := AskAndSaveAPIKey(strings.NewReader("\n"), &out, path, "No OpenRouter API key found.")
	if err != nil || key != "" {
		t.Fatalf("empty input must cancel cleanly: key=%q err=%v", key, err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "api_key") {
		t.Fatal("canceled ask still wrote a key")
	}
}

func TestAskAndSavePipedInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("default_model = \"test/model\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	key, err := AskAndSaveAPIKey(strings.NewReader("  sk-or-v1-piped  \n"), &out, path, "No OpenRouter API key found.")
	if err != nil || key != "sk-or-v1-piped" {
		t.Fatalf("piped ask failed: %q %v", key, err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.APIKey != "sk-or-v1-piped" {
		t.Fatalf("piped key not persisted: %+v", cfg)
	}
}

func TestErrNoAPIKeyIsSentinel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	os.WriteFile(path, []byte("default_model = \"m\"\n"), 0o644)
	_, err := Load(path)
	if !IsNoAPIKeyError(err) {
		t.Fatalf("want ErrNoAPIKey sentinel, got: %v", err)
	}
}

func TestReadSecretDoesNotSwallowFollowingLines(t *testing.T) {
	in := strings.NewReader("sk-or-v1-first\nnext line\nanother\n")
	var out strings.Builder
	key, err := readSecret(in, &out)
	if err != nil {
		t.Fatal(err)
	}
	if key != "sk-or-v1-first" {
		t.Fatalf("key wrong: %q", key)
	}
	rest, err := io.ReadAll(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(rest) != "next line\nanother\n" {
		t.Fatalf("readSecret must not buffer away following input, got %q", rest)
	}
}

func TestNullDeviceIsNotAnInteractiveSecretPrompt(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if stdinIsInteractive(null) {
		t.Fatal("/dev/null was mistaken for an interactive terminal")
	}
}

func TestSaveAPIKeyPreservesParsedRootKeyAndSurroundings(t *testing.T) {
	for _, original := range []string{
		"# comment\n\"api_key\" = 'synthetic-old' # keep this note\n",
		"'api_key' = '''\nsynthetic-old\n''' # note\n",
		"\"api_\\u006bey\" = \"synthetic-old\"\n",
		"other = '''\n[not a table]\napi_key = 'leave this string alone'\n'''\napi_key = 'synthetic-old'\n",
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		original += "default_model = 'test/model'\n[models.\"test/model\"]\nreasoning_effort = 'max'\n"
		if err := os.WriteFile(path, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		if err := SaveAPIKey(path, "synthetic-new"); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil || cfg.APIKey != "synthetic-new" || cfg.ReasoningEffortFor("test/model") != "max" {
			t.Fatalf("reload: %v", err)
		}
		data, _ := os.ReadFile(path)
		if strings.Contains(original, "# keep this note") && !strings.Contains(string(data), "# keep this note") {
			t.Fatal("comment removed")
		}
		if strings.Contains(original, "leave this string alone") && !strings.Contains(string(data), "api_key = 'leave this string alone'") {
			t.Fatal("multiline string rewritten as a key")
		}
	}
}
