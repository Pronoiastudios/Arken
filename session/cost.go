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

// ResponseCost identifies a charge by the saved response, even when its
// amount is still unknown. A reported zero is a known amount.
type ResponseCost struct {
	EntryID, GenerationID string
	Amount                float64
	Known                 bool
}

func (e Entry) ResponseCost() ResponseCost {
	var raw costResponse
	if json.Unmarshal(e.RawResponse, &raw) != nil {
		return ResponseCost{EntryID: e.ID}
	}
	amount, known := raw.cost()
	return ResponseCost{EntryID: e.ID, GenerationID: raw.GenerationID, Amount: amount, Known: known}
}

func (a *CostAccounting) Add(c ResponseCost) {
	if c.Known {
		a.Total += c.Amount
	} else {
		a.Missing = append(a.Missing, MissingCost{EntryID: c.EntryID, GenerationID: c.GenerationID})
	}
}

func TranscriptCost(tr *Transcript) CostAccounting {
	var result CostAccounting
	WalkResponseCosts(tr, result.Add)
	return result
}

// WalkResponseCosts includes the whole tree. A recovery record supplies the
// cost of its TargetID; it is never an additional request or a second charge.
func WalkResponseCosts(tr *Transcript, visit func(ResponseCost)) {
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
	for _, e := range tr.Entries {
		if len(e.RawResponse) == 0 || (e.Type == EntryProviderUsage && e.TargetID != "") {
			continue
		}
		c := e.ResponseCost()
		if !c.Known {
			if recovery, found := recovered[e.ID]; found && c.GenerationID != "" && recovery.GenerationID == c.GenerationID {
				c.Amount, c.Known = recovery.cost()
			}
		}
		visit(c)
	}
}
