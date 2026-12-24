package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"

	"harness/tools"
)

// These are suspicion signals, never reasons to stop a turn. Fixed byte
// positions make text detection independent of provider delta boundaries.
const (
	repetitionStride    = 128
	repetitionMinBytes  = 2048
	repetitionMaxPeriod = 1024
	repetitionCopies    = 6
	repetitionHistory   = repetitionMaxPeriod * repetitionCopies
	toolCycleCopies     = 8
	toolCycleMax        = 4
)

type repetitionWatch struct {
	tail    []byte
	pending int
	fired   bool
}

// feed looks for a contiguous repeated passage, not repeated individual lines.
// Each response has separate watchers for answer text and reasoning.
func (g *repetitionWatch) feed(delta string) bool {
	if g.fired {
		return false
	}
	for len(delta) > 0 {
		n := min(len(delta), repetitionStride-g.pending)
		g.tail = append(g.tail, delta[:n]...)
		g.pending += n
		delta = delta[n:]
		if g.pending < repetitionStride {
			continue
		}
		g.pending = 0
		if len(g.tail) > repetitionHistory {
			copy(g.tail, g.tail[len(g.tail)-repetitionHistory:])
			g.tail = g.tail[:repetitionHistory]
		}
		for period := 1; period <= repetitionMaxPeriod; period++ {
			span := max(repetitionMinBytes, repetitionCopies*period)
			if span > len(g.tail) {
				break
			}
			suffix := g.tail[len(g.tail)-span:]
			if bytes.Equal(suffix[period:], suffix[:len(suffix)-period]) && len(bytes.TrimSpace(suffix)) > 0 {
				g.fired = true
				g.tail = nil
				return true
			}
		}
	}
	return false
}

type toolCycleWatch struct {
	history [][sha256.Size]byte
}

// Outcome changes break a cycle. Canonical arguments affect only comparison;
// exact provider arguments and tool results remain untouched in the transcript.
func (g *toolCycleWatch) add(call ToolCallAssembled, result tools.Result) bool {
	args := json.RawMessage(call.Arguments)
	var parsed any
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.UseNumber()
	if decoder.Decode(&parsed) == nil {
		if canonical, err := json.Marshal(parsed); err == nil {
			args = canonical
		}
	}
	encoded, _ := json.Marshal(struct {
		Name   string
		Args   json.RawMessage
		Result tools.Result
	}{call.Name, args, result})
	g.history = append(g.history, sha256.Sum256(encoded))
	if len(g.history) > toolCycleCopies*toolCycleMax {
		copy(g.history, g.history[1:])
		g.history = g.history[:toolCycleCopies*toolCycleMax]
	}
	for period := 1; period <= toolCycleMax; period++ {
		span := period * toolCycleCopies
		if span > len(g.history) {
			break
		}
		start := len(g.history) - span
		matches := true
		for i := start + period; i < len(g.history); i++ {
			if g.history[i] != g.history[i-period] {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}
