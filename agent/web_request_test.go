package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"harness/tools"
)

// Inspect the actual request serializer without contacting a model or server.
func TestWebRequestKeepsOneCompactDefinition(t *testing.T) {
	a, st := repairAgent(t)
	web, stop := tools.NewWebsearchTool("", "", "", false)
	t.Cleanup(stop)
	if err := a.reg.Register(web); err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "synthetic web request")
	if err != nil {
		t.Fatal(err)
	}
	req, err := a.buildRequest(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
		Messages []chatMessage `json:"messages"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	count := 0
	for i, tool := range wire.Tools {
		if tool.Function.Name != "web" {
			continue
		}
		count++
		definition, err := json.Marshal(req.Tools[i])
		if err != nil {
			t.Fatal(err)
		}
		if len(definition) > 1400 {
			t.Fatalf("web definition grew into a tutorial: %d bytes", len(definition))
		}
		for _, needed := range []string{"PDF text", "exactly one", "Copy the listed ID exactly. After another search or restart, use url.", "overrides categories", "refresh"} {
			if !strings.Contains(string(definition), needed) {
				t.Fatalf("Arken-specific guidance missing: %q", needed)
			}
		}
		t.Logf("Serialized web tool definition: %d bytes", len(definition))
	}
	if count != 1 {
		t.Fatalf("wanted one web definition, got %d", count)
	}
	// Ordinary requests carry one system message plus the stable working-
	// directory fact; no generated workflow instructions.
	if len(wire.Messages) != 2 || wire.Messages[0].Content != "system" {
		t.Fatalf("unexpected generated prompt instructions: %+v", wire.Messages)
	}
	if wire.Messages[1].Role != "user" || !strings.HasPrefix(wire.Messages[1].Content, "[Working directory: ") {
		t.Fatalf("working directory fact missing from stable prefix: %+v", wire.Messages)
	}
}
