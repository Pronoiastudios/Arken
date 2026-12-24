package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// Paths separates durable user work from settings and disposable caches.
// Resolution never creates directories or reads configuration contents.
type Paths struct {
	ConfigDir  string   `json:"config"`
	DataDir    string   `json:"data"`
	CacheDir   string   `json:"cache"`
	ConfigDirs []string `json:"config_search"`
	Portable   bool     `json:"portable"`
}

func ResolvePaths() (Paths, error) {
	if root := os.Getenv("ARKEN_HOME"); root != "" {
		root, err := filepath.Abs(root)
		if err != nil {
			return Paths{}, err
		}
		return Paths{ConfigDir: root, DataDir: root, CacheDir: root, ConfigDirs: []string{root}, Portable: true}, nil
	}
	home, _ := os.UserHomeDir()
	base := func(key, fallback string) (string, error) {
		if value := os.Getenv(key); filepath.IsAbs(value) {
			return filepath.Join(value, "arken"), nil
		}
		if !filepath.IsAbs(home) {
			return "", fmt.Errorf("%s needs an absolute path or an absolute HOME", key)
		}
		return filepath.Join(home, fallback, "arken"), nil
	}
	var p Paths
	var err error
	if p.ConfigDir, err = base("XDG_CONFIG_HOME", ".config"); err != nil {
		return p, err
	}
	if p.DataDir, err = base("XDG_DATA_HOME", ".local/share"); err != nil {
		return p, err
	}
	if p.CacheDir, err = base("XDG_CACHE_HOME", ".cache"); err != nil {
		return p, err
	}
	p.ConfigDirs = []string{p.ConfigDir}
	dirs := os.Getenv("XDG_CONFIG_DIRS")
	if dirs == "" {
		dirs = "/etc/xdg"
	}
	for _, dir := range filepath.SplitList(dirs) {
		if filepath.IsAbs(dir) {
			p.ConfigDirs = append(p.ConfigDirs, filepath.Join(dir, "arken"))
		}
	}
	return p, nil
}

func (p Paths) Sessions() string    { return filepath.Join(p.DataDir, "sessions") }
func (p Paths) ModelsCache() string { return filepath.Join(p.CacheDir, "models-cache.json") }
func (p Paths) WebCache() string {
	if p.Portable {
		return filepath.Join(p.CacheDir, "webcache")
	}
	return filepath.Join(p.CacheDir, "web")
}
func (p Paths) UserConfig() string { return filepath.Join(p.ConfigDir, "config.toml") }

// ConfigFile uses the first readable regular file, without merging files.
// Missing files return the user location, allowing callers to explain setup.
func (p Paths) ConfigFile(name string) string {
	for _, dir := range p.ConfigDirs {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(path)
		if err == nil {
			f.Close()
			return path
		}
	}
	return filepath.Join(p.ConfigDir, name)
}
