package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/config"
)

func TestStartupPromptEmbeddedDefault(t *testing.T) {
	for _, interactive := range []bool{true, false} {
		base, err := builtInPrompt(interactive)
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := startupPrompt(base, "")
		if err != nil || prompt != base || prompt == "" {
			t.Fatalf("missing built-in prompt: %v", err)
		}
		if strings.Contains(prompt, "Arken announces the current mode") != interactive ||
			strings.Contains(prompt, "Discuss mode omits") == interactive {
			t.Fatalf("wrong tool guidance for interactive=%t: %s", interactive, prompt)
		}
	}
}

func TestStartupPromptAppendsConfiguredFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	instructions := filepath.Join(home, "Mama's pizza recipe.md")
	const extension = "  Keep the original whitespace.\r\n\r\n"
	if err := os.WriteFile(instructions, []byte(extension), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	configPath := filepath.Join(root, "config.toml")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("api_key = 'synthetic'\ndefault_model = 'test/model'\ninstructions_file = %q\n", "~/Mama's pizza recipe.md")), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.InstructionsFile != instructions {
		t.Fatalf("instructions path not expanded: %q", cfg.InstructionsFile)
	}
	const base = "Built-in instructions."
	prompt, err := startupPrompt(base, cfg.InstructionsFile)
	if err != nil {
		t.Fatal(err)
	}
	if want := base + "\n\n" + extension; prompt != want {
		t.Fatalf("expected the built-in prompt followed by the configured file verbatim, got %q", prompt)
	}
}

func TestStartupPromptRejectsInvalidConfiguredFile(t *testing.T) {
	root := t.TempDir()
	// Explicitly selected instructions must never disappear silently.
	path := filepath.Join(root, "selected.md")
	for _, contents := range []string{"missing", "", " \n\t", "abc\x00", "\xff", strings.Repeat("x", (1<<20)+1)} {
		if contents != "missing" {
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := startupPrompt("Built-in instructions.", path); err == nil || !strings.Contains(err.Error(), "instructions_file") {
			t.Fatalf("invalid explicit instructions accepted (%.30q): %v", contents, err)
		}
	}
	if _, err := startupPrompt("Built-in instructions.", root); err == nil {
		t.Fatal("directory accepted as instructions")
	}
	badConfig := filepath.Join(root, "config.toml")
	if err := os.WriteFile(badConfig, []byte("api_key = 'synthetic'\ndefault_model = 'test/model'\ninstructions_file = 'relative.md'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(badConfig); err == nil || !strings.Contains(err.Error(), "instructions_file") {
		t.Fatalf("relative instructions path accepted: %v", err)
	}
}

func TestCharacterDeviceIsNotAutomaticallyInteractive(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if stdinIsInteractive(null) {
		t.Fatal("/dev/null was mistaken for an interactive terminal")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if stdinIsInteractive(reader) {
		t.Fatal("a pipe was mistaken for an interactive terminal")
	}
}
