package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStartInDiscussDefaultsFalse(t *testing.T) {
	cfg, err := Load(writeWebcapsConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StartInDiscuss() {
		t.Fatal("omitted start_in_discuss must default to false")
	}
	var nilCfg *Config
	if nilCfg.StartInDiscuss() {
		t.Fatal("nil config must default to false")
	}
}

func TestPreferencesLoadAndValidate(t *testing.T) {
	cfg, err := Load(writeWebcapsConfig(t, `thinking_display = "folded"
tool_output_display = "expanded"
completion_scroll = "preserve"
default_working_directory = "~/Projects"
[models."test/model"]
temperature = 0.0
reasoning_effort = "high"
`))
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	temp := cfg.TemperatureFor("test/model")
	if cfg.ThinkingUnfolded() || !cfg.ThinkingShown() || !cfg.ToolOutputExpanded() || !cfg.PreserveCompletionScroll() || cfg.DefaultWorkingDirectory != filepath.Join(home, "Projects") || temp == nil || *temp != 0 || cfg.ReasoningEffortFor("test/model") != "high" {
		t.Fatal("TOML preferences did not load")
	}
	for _, setting := range []string{
		`thinking_display = "foldded"`, `tool_output_display = "hidden"`,
		`completion_scroll = "top"`, `default_working_directory = "relative/path"`,
		"[models.\"test/model\"]\ntemperature = nan", "[models.\"test/model\"]\nreasoning_effort = \"hgh\"",
	} {
		if _, err := Load(writeWebcapsConfig(t, setting)); err == nil {
			t.Fatalf("accepted invalid preference: %s", setting)
		}
	}
}

func TestStartInDiscussExplicitAndLegacy(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		want          bool
	}{
		{"discuss off", "start_in_discuss = false\n", false},
		{"discuss on", "start_in_discuss = true\n", true},
		{"legacy off", "start_in_research = false\n", false},
		{"legacy on", "start_in_research = true\n", true},
		{"discuss off wins", "start_in_discuss = false\nstart_in_research = true\n", false},
		{"discuss on wins", "start_in_discuss = true\nstart_in_research = false\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeWebcapsConfig(t, tc.setting))
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.StartInDiscuss(); got != tc.want {
				t.Fatalf("StartInDiscuss() = %v, want %v", got, tc.want)
			}
		})
	}
}
