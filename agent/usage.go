package agent

import (
	"encoding/json"
	"fmt"

	"harness/session"
)

// CacheEvidence excludes missing cache measurements from the hit-rate
// denominator. Historical positive hits are evidence; legacy zeroes may have
// been synthesized when the provider omitted the field and remain unknown.
type CacheEvidence struct {
	Reported, Unknown int
	Input, Read       int64
}

func (c CacheEvidence) String() string {
	if c.Reported == 0 {
		return fmt.Sprintf("cache unreported (%d calls)", c.Unknown)
	}
	return fmt.Sprintf("cache %s of reported input (%d calls; %d unreported)", CachePercentage(c.Read, c.Input), c.Reported, c.Unknown)
}

// CachePercentage formats the cached share of input without rounding partial
// reuse to 100%. Input includes cache reads, not just fresh tokens.
func CachePercentage(read, input int64) string {
	if input < 0 || read < 0 || read > input {
		return "unreported"
	}
	if input == 0 {
		return "0.0%"
	}
	if read == input {
		return "100%"
	}
	// Compare exactly with 99.9%, without multiplying token counts or letting
	// floating-point rounding turn a nearly complete hit into a complete one.
	if input-read <= (input-1)/1000 {
		return ">99.9%"
	}
	return fmt.Sprintf("%.1f%%", float64(read)/float64(input)*100)
}

func SessionCacheEvidence(st *session.Store, sessID string) (CacheEvidence, error) {
	tr, err := st.Load(sessID)
	if err != nil {
		return CacheEvidence{}, err
	}
	var c CacheEvidence
	for _, e := range tr.Entries {
		if len(e.RawResponse) == 0 || (e.Type == session.EntryProviderUsage && e.TargetID != "") {
			continue
		}
		var raw struct {
			Usage *struct {
				Input int64 `json:"input"`
				Read  int64 `json:"cache_read"`
				Known *bool `json:"cache_read_known"`
			} `json:"usage"`
		}
		if json.Unmarshal(e.RawResponse, &raw) != nil || raw.Usage == nil {
			c.Unknown++
			continue
		}
		u := raw.Usage
		known := u.Read > 0
		if u.Known != nil {
			known = *u.Known
		}
		if !known || u.Input < 0 || u.Read < 0 || u.Read > u.Input {
			c.Unknown++
			continue
		}
		c.Reported++
		c.Input += u.Input
		c.Read += u.Read
	}
	return c, nil
}

func jsonUnmarshalUsage(data []byte, target any) error {
	return json.Unmarshal(data, target)
}

type UsageTotals struct {
	FreshInput int64
	CacheRead  int64
	CacheWrite int64
	Output     int64
	Reasoning  int64
}

func (u UsageTotals) CacheHitPct() int {
	denom := u.FreshInput + u.CacheRead
	if denom == 0 {
		return 0
	}
	return int(u.CacheRead * 100 / denom)
}

func SessionUsage(st *session.Store, sessID string) (UsageTotals, error) {
	tr, err := st.Load(sessID)
	if err != nil {
		return UsageTotals{}, err
	}
	var t UsageTotals
	for _, e := range tr.Entries {
		if len(e.RawResponse) == 0 || (e.Type == session.EntryProviderUsage && e.TargetID != "") {
			continue
		}
		var probe struct {
			Usage *struct {
				Input      int64 `json:"input"`
				Output     int64 `json:"output"`
				CacheRead  int64 `json:"cache_read"`
				CacheWrite int64 `json:"cache_write"`
				Reasoning  int64 `json:"reasoning"`
			} `json:"usage"`
		}
		if jsonUnmarshalUsage(e.RawResponse, &probe) != nil || probe.Usage == nil {
			continue
		}
		fresh := probe.Usage.Input - probe.Usage.CacheRead
		if fresh < 0 {
			fresh = 0
		}
		t.FreshInput += fresh
		t.CacheRead += probe.Usage.CacheRead
		t.CacheWrite += probe.Usage.CacheWrite
		t.Output += probe.Usage.Output
		t.Reasoning += probe.Usage.Reasoning
	}
	return t, nil
}

// SessionCost returns saved provider charges, including recovered accounting.
// Missing costs are never estimated from catalogue prices.
func (a *Agent) SessionCost(sessID string) (float64, error) {
	tr, err := a.store.Load(sessID)
	if err != nil {
		return 0, err
	}
	return session.TranscriptCost(tr).Total, nil
}

// recordProviderUsage preserves a completed intermediate provider call without
// moving the conversation leaf or exposing the record to model context.
func (a *Agent) recordProviderUsage(sessID, parentID string, raw json.RawMessage, promptHash string) error {
	if len(raw) == 0 {
		return nil
	}
	e := session.Entry{
		Type:              session.EntryProviderUsage,
		ID:                session.NewID(),
		ParentID:          parentID,
		RawResponse:       append(json.RawMessage(nil), raw...),
		SummaryPromptHash: promptHash,
	}
	if err := a.store.Append(sessID, e); err != nil {
		return fmt.Errorf("%w: could not save provider accounting: %w", ErrUnsaved, err)
	}
	a.emitResponseCost(e)
	return nil
}
