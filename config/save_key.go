package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
	"golang.org/x/term"
)

func SaveAPIKey(path, key string) error {
	return saveAPIKeyTo(path, path, key)
}

func saveAPIKeyTo(source, path, key string) error {
	data, err := os.ReadFile(source)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		data = []byte("# Harness configuration\n")
	default:
		return fmt.Errorf("could not read %s: %w", source, err)
	}
	var parsed map[string]any
	if err := toml.Unmarshal(data, &parsed); err != nil {
		return errors.New("could not update key: existing configuration is not valid TOML")
	}
	// TOML strings need TOML escaping (Go's %q can emit invalid \x escapes).
	encoded, err := toml.Marshal(map[string]string{"api_key": key})
	if err != nil {
		return errors.New("could not encode API key")
	}
	_, replacement, _ := strings.Cut(strings.TrimSpace(string(encoded)), " = ")
	content := string(data)
	var parser unstable.Parser
	parser.Reset(data)
	for parser.NextExpression() {
		node := parser.Expression()
		if node.Kind == unstable.Table || node.Kind == unstable.ArrayTable {
			break
		}
		if node.Kind != unstable.KeyValue {
			continue
		}
		keys := node.Key()
		if !keys.Next() || string(keys.Node().Data) != "api_key" || !keys.IsLast() {
			continue
		}
		value := node.Value()
		if value.Kind != unstable.String {
			return errors.New("could not update key: api_key must be a string")
		}
		r := value.Raw
		content = string(data[:r.Offset]) + replacement + string(data[r.Offset+r.Length:])
		break
	}
	if _, exists := parsed["api_key"]; !exists {
		content = string(encoded) + "\n" + content
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	var check map[string]any
	if err := toml.Unmarshal([]byte(content), &check); err != nil || check["api_key"] != key {
		return errors.New("could not update key: replacement configuration failed validation")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(path), ".arken-config-*")
	if err != nil {
		return fmt.Errorf("could not write key: %w", err)
	}
	tmp := out.Name()
	defer os.Remove(tmp)
	if _, err := out.WriteString(content); err != nil {
		out.Close()
		os.Remove(tmp)
		return fmt.Errorf("could not write key: %w", err)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("could not finalize config update: %w", err)
	}
	return nil
}

func stdinIsInteractive(f *os.File) bool {
	return f != nil && term.IsTerminal(int(f.Fd()))
}

func readSecret(in io.Reader, out io.Writer) (string, error) {
	if f, ok := in.(*os.File); ok && stdinIsInteractive(f) {
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(out)
		if err != nil {
			return "", fmt.Errorf("could not read key from terminal: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	var b strings.Builder
	one := make([]byte, 1)
	for {
		n, err := in.Read(one)
		if n > 0 {
			if one[0] == '\n' {
				break
			}
			if one[0] != '\r' {
				b.WriteByte(one[0])
			}
			continue
		}
		if err != nil {
			if b.Len() == 0 {
				return "", fmt.Errorf("could not read key: %w", err)
			}
			break
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func AskAndSaveAPIKey(in io.Reader, out io.Writer, path, intro string) (string, error) {
	return AskAndSaveAPIKeyTo(in, out, path, path, intro)
}

func AskAndSaveAPIKeyTo(in io.Reader, out io.Writer, source, path, intro string) (string, error) {
	fmt.Fprintln(out, intro)
	fmt.Fprint(out, "Paste your key (input hidden, starts with sk-or-, Enter to confirm, empty to cancel): ")
	key, err := readSecret(in, out)
	if err != nil {
		return "", err
	}
	if key == "" {
		fmt.Fprintln(out, "canceled - no key saved")
		return "", nil
	}
	if err := saveAPIKeyTo(source, path, key); err != nil {
		return "", err
	}
	fmt.Fprintln(out, "key saved to "+path+" (file locked to your user)")
	return key, nil
}
