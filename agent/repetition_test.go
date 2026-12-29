package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"testing"

	"harness/tools"
)

func TestRepetitionWatchPatternsAndChunkBoundaries(t *testing.T) {
	var records strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&records, "{\n  \"name\": \"record-%d\",\n  \"enabled\": true\n},\n", i)
	}
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"distinct JSON records", records.String(), false},
		{"repeated passage", strings.Repeat("Let me read the same file again.\n", 400), true},
		{"no newline", strings.Repeat("x", 32768), true},
		{"whitespace", strings.Repeat(" \n", 16384), false},
	} {
		for _, chunking := range []string{"single", "uneven"} {
			t.Run(tc.name+"/"+chunking, func(t *testing.T) {
				var watch repetitionWatch
				rng := rand.New(rand.NewSource(42))
				hits := 0
				for text := tc.text; len(text) > 0; {
					n := len(text)
					if chunking == "uneven" {
						n = min(n, 1+rng.Intn(200))
					}
					if watch.feed(text[:n]) {
						hits++
					}
					text = text[n:]
				}
				if (hits == 1) != tc.want || hits > 1 {
					t.Fatalf("alerts=%d, want suspicion=%v", hits, tc.want)
				}
				if len(watch.tail) > repetitionHistory+repetitionStride {
					t.Fatal("unbounded history")
				}
			})
		}
	}
}

func TestToolCycleWatchUsesResultsAndCanonicalArguments(t *testing.T) {
	for _, changed := range []bool{false, true} {
		var watch toolCycleWatch
		detected := false
		for i := 0; i < 24; i++ {
			args := `{"path":"a", "offset":0}`
			if i%2 == 0 {
				args = `{ "offset":0,"path":"a" }`
			}
			result := "unchanged"
			if changed {
				result = fmt.Sprintf("revision %d", i)
			}
			detected = watch.add(ToolCallAssembled{Name: "read", Arguments: args}, tools.Result{Content: result}) || detected
		}
		if detected == changed {
			t.Fatalf("changed=%v detected=%v", changed, detected)
		}
	}
}

func TestRunTurnAlertsOnceAndContinuesRepeatingToolsAndText(t *testing.T) {
	for _, alternating := range []bool{false, true} {
		t.Run(fmt.Sprintf("alternating=%v", alternating), func(t *testing.T) {
			var steps []string
			for i := 0; i < 20; i++ {
				path := "a"
				if alternating && i%2 == 1 {
					path = "b"
				}
				steps = append(steps, toolCallSSE(fmt.Sprintf("call-%d", i), "read", `{"path":"`+path+`"}`))
			}
			reasoning := strings.Repeat("Let me read the same file again.\n", 400)
			answer := strings.Repeat("Repeated requested sample row.\n", 400) + "FINISHED"
			steps = append(steps, `data: {"choices":[{"delta":{"reasoning":`+strconvQuote(reasoning)+`,"content":`+strconvQuote(answer)+`},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
			var reqs []chatRequest
			srv := scriptedServer(t, steps, &reqs)
			ag, st, _ := testAgent(t, srv)
			seedContextWindow(ag, "test/model", 100000)
			ag.reg = tools.NewRegistry()
			executions := 0
			if err := ag.reg.Register(tools.Tool{Name: "read", Run: func(context.Context, json.RawMessage) (string, error) { executions++; return "same result", nil }}); err != nil {
				t.Fatal(err)
			}
			alerts, done := 0, 0
			ag.SetEventHandler(func(ev Event) {
				if ev.Kind == EventLoopSuspected {
					alerts++
				}
				if ev.Kind == EventTurnDone {
					done++
				}
			})
			meta, _ := st.Create(t.TempDir(), "repeat")
			if err := ag.RunTurn(context.Background(), meta.ID, "go"); err != nil {
				t.Fatal(err)
			}
			if alerts != 1 || done != 1 || executions != 20 || len(reqs) != 21 {
				t.Fatalf("alerts=%d done=%d tools=%d requests=%d", alerts, done, executions, len(reqs))
			}
			tr, err := st.Load(meta.ID)
			if err != nil {
				t.Fatal(err)
			}
			results := 0
			for _, e := range tr.Entries {
				if e.Message == nil {
					continue
				}
				if e.Message.Role == "toolResult" {
					results++
				}
				if e.Message.Text == answer {
					var raw struct {
						Partial   bool   `json:"partial"`
						Reasoning string `json:"reasoning"`
					}
					if err := json.Unmarshal(e.RawResponse, &raw); err != nil {
						t.Fatal(err)
					}
					if raw.Partial || raw.Reasoning != reasoning {
						t.Fatal("advisory changed complete output")
					}
					if results != 20 {
						t.Fatalf("recorded tool results=%d", results)
					}
					return
				}
			}
			t.Fatal("final answer missing")
		})
	}
}

func TestRunTurnTextAlertStillAllowsUserCancellation(t *testing.T) {
	reasoning := strings.Repeat("Let me read the same file again.\n", 400)
	payload := `data: {"choices":[{"delta":{"reasoning":` + strconvQuote(reasoning) + `}}]}` + "\n\n" +
		toolCallSSE("not-executed", "read", `{"path":"a"}`)
	srv := fakeOpenRouter(t, http.StatusOK, payload)
	ag, st, _ := testAgent(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	alerts := 0
	ag.SetEventHandler(func(ev Event) {
		if ev.Kind == EventLoopSuspected {
			alerts++
			cancel()
		}
	})
	meta, _ := st.Create(t.TempDir(), "manual cancel")
	if err := ag.RunTurn(ctx, meta.ID, "go"); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.Load(meta.ID)
	interrupted := false
	for _, e := range tr.Entries {
		if e.Message != nil && (len(e.Message.ToolCalls) > 0 || e.Message.Role == "toolResult") {
			t.Fatal("buffered tool call survived cancellation")
		}
		if e.CustomType == "turn_outcome" && strings.Contains(e.Content, "interrupted by user") {
			interrupted = true
		}
	}
	if alerts != 1 || !interrupted {
		t.Fatalf("alerts=%d interrupted=%v", alerts, interrupted)
	}
}
