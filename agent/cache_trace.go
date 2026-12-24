package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"harness/session"
)

// A comparison of client inputs, independent of the provider's cache counters.
// Only compare the preceding request on this branch, even after a restart.
type cacheTrace struct {
	MessageBytes int    `json:"message_bytes"`
	Messages     string `json:"messages"`
	Tools        string `json:"tools"`
	Settings     string `json:"settings"`
	PreviousID   string `json:"previous_id,omitempty"`
	Prefix       string `json:"prefix,omitempty"`
	Attempt      int    `json:"attempt,omitempty"`
	Region       string `json:"region,omitempty"`
	Compressed   bool   `json:"compressed,omitempty"`
}

type cacheBaseline struct {
	id    string
	Trace *cacheTrace `json:"cache_trace"`
}

func previousRequest(tr *session.Transcript) *cacheBaseline {
	// Follow the selected branch backwards through the append log, even
	// across cuts. An attempt that will be retried is saved beside its
	// parent without advancing the leaf. Ignore unrelated branches,
	// summary requests and later cost lookups.
	tip := tr.TipID()
	for i := len(tr.Entries) - 1; i >= 0 && tip != ""; i-- {
		e := &tr.Entries[i]
		if e.ID == tip {
			tip = e.ParentID
		} else if e.Type != session.EntryProviderUsage || e.ParentID != tip || e.SummaryPromptHash != "" || e.TargetID != "" {
			continue
		}
		reply := e.Type == session.EntryMessage && e.Message != nil && e.Message.Role == "assistant"
		outcome := e.Type == session.EntryCustomMessage && e.CustomType == "turn_outcome"
		if !reply && !outcome && e.Type != session.EntryProviderUsage {
			continue
		}
		// Before visible output, a failed stream saves its trace on the
		// outcome. A plain interruption note has no request of its own.
		var base cacheBaseline
		if json.Unmarshal(e.RawResponse, &base) == nil && base.Trace != nil {
			base.id = e.ID
			return &base
		}
		if reply {
			break // A legacy reply without a trace starts a new baseline.
		}
	}
	return &cacheBaseline{}
}

func fingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func (req chatRequest) traceRequest(body []byte) *cacheTrace {
	// Locate the exact encoded messages without decoding or copying the history
	// (which can include large images). Check both edges against the same
	// encoder with null messages. If the wire format changes, skip diagnostics.
	req.Messages = nil
	envelope, err := json.Marshal(req)
	head, tail, found := bytes.Cut(envelope, []byte(`"messages":null`))
	start := len(head) + len(`"messages":`)
	end := len(body) - len(tail)
	if err != nil || !found || end <= start+1 || !bytes.HasPrefix(body, envelope[:start]) ||
		!bytes.HasSuffix(body, tail) || body[start] != '[' || body[end-1] != ']' {
		return nil
	}
	// The closing bracket becomes a comma as the conversation grows.
	messages := body[start : end-1]
	tools, err := json.Marshal(req.Tools)
	if err != nil {
		return nil
	}
	req.Tools = nil
	settings, err := json.Marshal(req)
	if err != nil {
		return nil
	}
	t := &cacheTrace{MessageBytes: len(messages), Tools: fingerprint(tools), Settings: fingerprint(settings)}
	hash := sha256.New()
	prev := req.baseline.Trace
	if prev != nil && prev.MessageBytes > 0 && prev.Messages != "" && prev.Tools != "" && prev.Settings != "" {
		t.PreviousID = req.baseline.id
		var changed []string
		n := min(prev.MessageBytes, len(messages))
		hash.Write(messages[:n])
		if n != prev.MessageBytes || hex.EncodeToString(hash.Sum(nil)[:16]) != prev.Messages {
			changed = append(changed, "messages")
		}
		messages = messages[n:]
		if prev.Tools != t.Tools {
			changed = append(changed, "tools")
		}
		if prev.Settings != t.Settings {
			changed = append(changed, "settings")
		}
		t.Prefix = "same"
		if len(changed) > 0 {
			t.Prefix = strings.Join(changed, "+")
		}
	}
	hash.Write(messages)
	t.Messages = hex.EncodeToString(hash.Sum(nil)[:16])
	return t
}

// Router diagnostics are optional. Never retain free-form summaries, plugin
// data or request parameters, or let malformed metadata fail a good answer.
func (t *cacheTrace) observeRoute(data []byte) {
	var route struct {
		Attempt  int    `json:"attempt"`
		Region   string `json:"region"`
		Pipeline []struct {
			Type string `json:"type"`
		} `json:"pipeline"`
	}
	if len(data) > 64<<10 || json.Unmarshal(data, &route) != nil {
		return
	}
	if route.Attempt > 0 {
		t.Attempt = route.Attempt
	}
	if len(route.Region) > 0 && len(route.Region) <= 16 && strings.Trim(route.Region, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") == "" {
		t.Region = route.Region
	}
	for _, stage := range route.Pipeline {
		if stage.Type == "context_compression" {
			t.Compressed = true
		}
	}
}
