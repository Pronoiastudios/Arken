package agent

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Only the last detail may merge with the next delta. Keep its text in an
// owned buffer and encode once at the block boundary, rather than decoding
// and re-encoding a growing prefix on every token. Unmerged raw blocks stay
// byte-exact, including opaque details and unknown provider fields.
type reasoningAccumulator struct {
	blocks []json.RawMessage
	raw    json.RawMessage
	meta   map[string]any
	text   strings.Builder
	field  string
	merged bool
}

func (a *reasoningAccumulator) add(raw json.RawMessage) {
	var meta map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	_ = d.Decode(&meta)
	if a.raw != nil && compatibleReasoningDetails(a.meta, meta) {
		text, _ := meta[a.field].(string)
		a.text.WriteString(text)
		for key, value := range meta {
			if key != a.field && value != nil {
				a.meta[key] = value
			}
		}
		a.merged = true
		return
	}
	a.flush()
	a.raw = append(json.RawMessage(nil), raw...)
	a.meta = meta
	a.field = "text"
	if meta["type"] == "reasoning.summary" {
		a.field = "summary"
	}
	text, _ := meta[a.field].(string)
	a.text.WriteString(text)
}

func (a *reasoningAccumulator) flush() {
	if a.raw == nil {
		return
	}
	raw := a.raw
	if a.merged {
		a.meta[a.field] = a.text.String()
		raw, _ = json.Marshal(a.meta) // decoded JSON plus strings is encodable
	}
	a.blocks = append(a.blocks, raw)
	a.raw, a.meta, a.merged = nil, nil, false
	a.text.Reset()
}

func (a *reasoningAccumulator) finish() []json.RawMessage {
	a.flush()
	return a.blocks
}
