package config

import (
	"os"
	"path/filepath"
	"testing"
)

func isolatedPaths(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, key := range []string{"ARKEN_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_CONFIG_DIRS"} {
		t.Setenv(key, "")
	}
	return home
}

func TestXDGPathsDefaultsOverridesAndInvalidValues(t *testing.T) {
	home := isolatedPaths(t)
	for _, value := range []string{"", "relative/invalid"} {
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
			t.Setenv(key, value)
		}
		p, err := ResolvePaths()
		if err != nil {
			t.Fatal(err)
		}
		if p.ConfigDir != filepath.Join(home, ".config/arken") || p.DataDir != filepath.Join(home, ".local/share/arken") || p.CacheDir != filepath.Join(home, ".cache/arken") || p.Portable {
			t.Fatalf("bad defaults: %+v", p)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "settings"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "documents"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "disposable"))
	p, err := ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if p.UserConfig() != filepath.Join(home, "settings/arken/config.toml") || p.Sessions() != filepath.Join(home, "documents/arken/sessions") || p.WebCache() != filepath.Join(home, "disposable/arken/web") {
		t.Fatalf("bad overrides: %+v", p)
	}
	if _, err := os.Stat(p.ConfigDir); !os.IsNotExist(err) {
		t.Fatalf("resolution wrote storage: %v", err)
	}
}

func TestPortablePathsStayIsolated(t *testing.T) {
	home := isolatedPaths(t)
	t.Chdir(home)
	t.Setenv("ARKEN_HOME", "portable")
	t.Setenv("XDG_CONFIG_DIRS", "/system-settings")
	p, err := ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "portable")
	if !p.Portable || p.ConfigDir != root || p.DataDir != root || p.CacheDir != root || len(p.ConfigDirs) != 1 || p.WebCache() != filepath.Join(root, "webcache") {
		t.Fatalf("portable layout leaked: %+v", p)
	}
}

func TestXDGConfigSearchPrecedence(t *testing.T) {
	home := isolatedPaths(t)
	first, second := filepath.Join(home, "first"), filepath.Join(home, "second")
	t.Setenv("XDG_CONFIG_DIRS", "relative::"+first+":"+second)
	p, err := ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.ConfigDirs) != 3 {
		t.Fatalf("invalid search entries retained: %v", p.ConfigDirs)
	}
	for i := len(p.ConfigDirs) - 1; i >= 0; i-- {
		dir := p.ConfigDirs[i]
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte("synthetic"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := p.ConfigFile("config.toml"); got != path {
			t.Fatalf("selected %s, want %s", got, path)
		}
	}
}

func TestPathsWithoutHome(t *testing.T) {
	isolatedPaths(t)
	t.Setenv("HOME", "")
	if _, err := ResolvePaths(); err == nil {
		t.Fatal("missing HOME accepted with no XDG paths")
	}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}
	if _, err := ResolvePaths(); err != nil {
		t.Fatal(err)
	}
}

func TestSystemConfigKeyUpdateCreatesPrivateUserCopy(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "system.toml"), filepath.Join(root, "new-user/config.toml")
	original := []byte("# retained defaults\napi_key = \"synthetic-original\"\ndefault_model = \"test/model\"\n")
	if err := os.WriteFile(source, original, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadWithDestination(source, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateAPIKey("synthetic-replacement"); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(source); err != nil || string(raw) != string(original) {
		t.Fatal("system defaults modified")
	}
	if err := os.WriteFile(source, []byte("invalid now"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateAPIKey("synthetic-second"); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(target)
	if err != nil || loaded.APIKey != "synthetic-second" || loaded.DefaultModel != "test/model" {
		t.Fatalf("user copy lost settings: %v", err)
	}
	for path, mode := range map[string]os.FileMode{target: 0o600, filepath.Dir(target): 0o700} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("incorrect permissions at %s", path)
		}
	}
}
