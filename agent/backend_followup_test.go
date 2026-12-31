package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/session"
)

func TestCorruptCompactionStopsProviderRequests(t *testing.T) {
	var reqs []chatRequest
	a, st, _ := compactTestAgent(t, compactScriptedServer(t, nil, &reqs), 4000)
	tr := seedHistory(t, st, 10)
	cp := session.Entry{Type: session.EntryCompaction, ID: "broken", ParentID: tr.TipID(), Summary: "brief", FirstKeptEntryID: "missing"}
	if err := st.AppendToBranch(tr.Header.ID, cp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.buildRequest(tr.Header.ID); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("corrupt request not rejected: %v", err)
	}
	if _, err := a.CompactNow(context.Background(), tr.Header.ID); err == nil {
		t.Fatal("compacted corrupt context")
	}
	paste := writeTestPNG(t, t.TempDir())
	info, err := os.Stat(paste)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.AttachStagedImage(tr.Header.ID, paste, info); err != nil {
		t.Fatal(err)
	}
	if err := a.RunTurn(context.Background(), tr.Header.ID, "continue"); err == nil {
		t.Fatal("sent corrupt context")
	}
	if got := a.PendingImages(tr.Header.ID); len(got) != 1 || got[0] != paste || checkImage(paste) != nil {
		t.Fatalf("refusal lost the pending paste: %v", got)
	}
	if len(reqs) != 0 {
		t.Fatal("provider called with silently narrowed context")
	}
	reloaded, err := st.Load(tr.Header.ID)
	if err != nil {
		t.Fatal(err)
	}
	path, err := reloaded.PathToLeaf()
	if err != nil || len(path) < len(tr.Entries)+1 {
		t.Fatalf("lost recoverable history: %v", err)
	}
	// Navigation can recover to an intact ancestor without rewriting the log.
	if _, err := a.BranchTo(context.Background(), tr.Header.ID, tr.Entries[len(tr.Entries)-1].ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.buildRequest(tr.Header.ID); err != nil {
		t.Fatalf("intact branch remains blocked: %v", err)
	}
	recovered, _ := st.Load(tr.Header.ID)
	if len(recovered.Entries) != len(reloaded.Entries) {
		t.Fatal("recovery rewrote entries")
	}
}

func TestReasoningIndicesAreOptionalExactAndNeverPanic(t *testing.T) {
	for _, tc := range []struct {
		name, left, right string
		merged            bool
	}{
		{"omitted continuation", `"index":0,`, ``, true},
		{"null continuation", `"index":0,`, `"index":null,`, true},
		{"matching", `"index":2,`, `"index":2,`, true},
		{"different", `"index":2,`, `"index":3,`, false},
		{"beyond float precision", `"index":9007199254740992,`, `"index":9007199254740993,`, false},
		{"invalid object", `"index":{},`, `"index":{},`, false},
		{"invalid array", `"index":[],`, `"index":[],`, false},
		{"invalid negative", `"index":-1,`, `"index":-1,`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left := json.RawMessage(`{` + tc.left + `"type":"reasoning.text","id":"r","text":"left","vendor_sequence":9007199254740993}`)
			right := json.RawMessage(`{` + tc.right + `"type":"reasoning.text","id":"r","text":"right"}`)
			var streamed reasoningAccumulator
			streamed.add(left)
			streamed.add(right)
			blocks := streamed.finish()
			if (len(blocks) == 1) != tc.merged {
				t.Fatalf("stream merged incompatible identity: %s", blocks)
			}
			if tc.merged && (!strings.Contains(string(blocks[0]), "leftright") || !strings.Contains(string(blocks[0]), "9007199254740993")) {
				t.Fatalf("stream lost exact metadata: %s", blocks)
			}
			if !tc.merged && (string(blocks[0]) != string(left) || string(blocks[1]) != string(right)) {
				t.Fatal("stream altered unmerged raw details")
			}

		})
	}
}

func TestEverySummaryStageRecordsItsInstructionHash(t *testing.T) {
	var reqs []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		reqs = append(reqs, req)
		fmt.Fprint(w, textSSE("brief"))
	}))
	defer srv.Close()
	a, st, _ := compactTestAgent(t, srv, viableStagingThreshold(summaryPromptText))
	assertStagingViable(t, a, summaryPromptText)
	tr := seedHistory(t, st, 100)
	if did, err := a.CompactNow(context.Background(), tr.Header.ID); err != nil || !did {
		t.Fatalf("compact: %v %v", did, err)
	}
	if len(reqs) < 2 {
		t.Fatal("fixture needs staging")
	}
	after, _ := st.Load(tr.Header.ID)
	var recorded []string
	for _, e := range after.Entries {
		if e.Type == session.EntryProviderUsage || e.Type == session.EntryCompaction {
			recorded = append(recorded, e.SummaryPromptHash)
		}
	}
	if len(recorded) != len(reqs) {
		t.Fatalf("hashes=%d calls=%d", len(recorded), len(reqs))
	}
	for i, req := range reqs {
		prompt, _, ok := strings.Cut(req.Messages[1].Content, "\n\nCONVERSATION:\n")
		if !ok {
			t.Fatal("missing source boundary")
		}
		instructions, _ := json.Marshal([]string{req.Messages[0].Content, prompt})
		want := fmt.Sprintf("%x", sha256.Sum256(instructions))
		if recorded[i] != want {
			t.Fatalf("stage %d hash=%s want %s", i, recorded[i], want)
		}
	}
}

func TestFailedSummaryAndAccountingErrorsBothSurvive(t *testing.T) {
	for _, threshold := range []int64{viableStagingThreshold(summaryPromptText), 4000} {
		t.Run(fmt.Sprint(threshold), func(t *testing.T) {
			var sessionPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Sabotage only this disposable session after the request began.
				if err := os.Rename(sessionPath, sessionPath+".preserved"); err != nil {
					t.Error(err)
					return
				}
				if err := os.Mkdir(sessionPath, 0700); err != nil {
					t.Error(err)
					return
				}
				fmt.Fprint(w, "data: {\"error\":{\"message\":\"fixture summary failure\"},\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":1,\"cost\":0.01}}\n\n")
			}))
			defer srv.Close()
			a, st, _ := compactTestAgent(t, srv, threshold)
			tr := seedHistory(t, st, 100)
			sessionPath = filepath.Join(st.Dir, tr.Header.ID+".jsonl")
			_, err := a.CompactNow(context.Background(), tr.Header.ID)
			if errors.Is(err, ErrUnsaved) || !strings.Contains(err.Error(), "could not save provider accounting") || !strings.Contains(err.Error(), "fixture summary failure") {
				t.Fatalf("lost provider or storage error: %v", err)
			}
		})
	}
}
