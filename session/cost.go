package session

import (
	"encoding/json"
	"math"
)

// MissingCost identifies a saved provider response without a reported charge.
// An empty GenerationID means it cannot be looked up automatically.
type MissingCost struct {
	EntryID      string
	GenerationID string
}

type CostAccounting struct {
	Total   float64
	Missing []MissingCost
}

type costResponse struct {
	GenerationID string `json:"generation_id"`
	Usage        *struct {
		Cost *float64 `json:"cost"`
	} `json:"usage"`
}

func (r costResponse) cost() (float64, bool) {
	if r.Usage == nil || r.Usage.Cost == nil {
		return 0, false
	}
	cost := *r.Usage.Cost
	return cost, cost >= 0 && !math.IsNaN(cost) && !math.IsInf(cost, 0)
}

// TranscriptCost includes the whole tree. A recovery record supplies the cost
// of its TargetID; it is never an additional request or a second charge.
func TranscriptCost(tr *Transcript) CostAccounting {
	recovered := map[string]costResponse{}
	for _, e := range tr.Entries {
		if e.Type != EntryProviderUsage || e.TargetID == "" {
			continue
		}
		var raw costResponse
		if json.Unmarshal(e.RawResponse, &raw) == nil {
			if _, known := raw.cost(); known {
				recovered[e.TargetID] = raw
			}
		}
	}
	var result CostAccounting
	for _, e := range tr.Entries {
		if len(e.RawResponse) == 0 || (e.Type == EntryProviderUsage && e.TargetID != "") {
			continue
		}
		var raw costResponse
		if json.Unmarshal(e.RawResponse, &raw) != nil {
			raw = costResponse{}
		}
		cost, known := raw.cost()
		if !known {
			if recovery, found := recovered[e.ID]; found && raw.GenerationID != "" && recovery.GenerationID == raw.GenerationID {
				cost, known = recovery.cost()
			}
		}
		if known {
			result.Total += cost
		} else {
			result.Missing = append(result.Missing, MissingCost{EntryID: e.ID, GenerationID: raw.GenerationID})
		}
	}
	return result
}
