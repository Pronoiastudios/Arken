package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

type ModelPreferences struct {
	Temperature     *float64 `toml:"temperature"`
	ReasoningEffort string   `toml:"reasoning_effort"`
}

func (c *Config) validatePreferences() error {
	for _, setting := range []struct {
		key, value string
		allowed    []string
	}{
		{"thinking_display", c.ThinkingDisplay, []string{"unfolded", "folded", "hidden"}},
		{"tool_output_display", c.ToolOutputDisplay, []string{"compact", "expanded"}},
		{"completion_scroll", c.CompletionScroll, []string{"bottom", "preserve"}},
	} {
		if setting.value == "" {
			continue
		}
		valid := false
		for _, value := range setting.allowed {
			valid = valid || setting.value == value
		}
		if !valid {
			return fmt.Errorf("%s must be one of: %s", setting.key, strings.Join(setting.allowed, ", "))
		}
	}
	for _, setting := range []struct {
		key  string
		path *string
	}{
		{"default_working_directory", &c.DefaultWorkingDirectory},
		{"instructions_file", &c.InstructionsFile},
	} {
		dir := *setting.path
		if dir == "" {
			continue
		}
		if dir == "~" || strings.HasPrefix(dir, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("%s: %w", setting.key, err)
			}
			dir = filepath.Join(home, strings.TrimPrefix(dir, "~/"))
			if *setting.path == "~" {
				dir = home
			}
		}
		if !filepath.IsAbs(dir) {
			return fmt.Errorf("%s must be an absolute path or start with ~/", setting.key)
		}
		// Callers check existence when opening the file or entering the folder.
		*setting.path = filepath.Clean(dir)
	}
	validTemperature := func(t *float64) bool {
		return t == nil || (!math.IsNaN(*t) && !math.IsInf(*t, 0) && *t >= 0 && *t <= 2)
	}
	if !validTemperature(c.Temperature) {
		return fmt.Errorf("temperature must be a finite number between 0 and 2")
	}
	for model, prefs := range c.Models {
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("models entries need a nonempty model ID")
		}
		if !validTemperature(prefs.Temperature) {
			return fmt.Errorf("models.%s.temperature must be a finite number between 0 and 2", model)
		}
		switch prefs.ReasoningEffort {
		case "", "default", "off", "on", "none", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			return fmt.Errorf("models.%s.reasoning_effort is not a recognized effort", model)
		}
	}
	return nil
}

func (c *Config) ThinkingShown() bool            { return c == nil || c.ThinkingDisplay != "hidden" }
func (c *Config) ThinkingUnfolded() bool         { return c == nil || c.ThinkingDisplay != "folded" }
func (c *Config) ToolOutputExpanded() bool       { return c != nil && c.ToolOutputDisplay == "expanded" }
func (c *Config) PreserveCompletionScroll() bool { return c != nil && c.CompletionScroll == "preserve" }

// TemperatureFor returns the temperature to send for a model, or nil to leave
// the parameter out and let the provider apply its own default. A low
// temperature forced onto a reasoning model is a known cause of repetitive
// thinking loops, so an unset temperature stays unset rather than invented.
func (c *Config) TemperatureFor(model string) *float64 {
	if prefs, ok := c.Models[model]; ok && prefs.Temperature != nil {
		return prefs.Temperature
	}
	return c.Temperature
}

func (c *Config) ReasoningEffortFor(model string) string {
	effort := c.Models[model].ReasoningEffort
	if effort == "default" {
		return ""
	}
	return effort
}
