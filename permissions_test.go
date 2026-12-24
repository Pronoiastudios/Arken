package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"harness/tools"
)

func TestAuditPipedGateMustDenyEvenConfiguredTrust(t *testing.T) {
	gate := newPermissionGate(nil, io.Discard, false)
	gate.setYolo(true)
	for _, tool := range []string{"web", "write", "bash"} {
		if gate.Check(context.Background(), tool, nil) {
			t.Errorf("noninteractive gate allows %s when startup config marks default model trusted", tool)
		}
	}
}

func TestCLIPermissionUsesSharedFullDetails(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"bash", map[string]any{"command": strings.Repeat("echo detail\n", 30) + "echo TAIL"}},
		{"write", map[string]any{"path": "note", "content": "new content"}},
		{"edit", map[string]any{"path": "note", "oldString": "old", "newString": "new", "replaceAll": true}},
	} {
		raw, _ := json.Marshal(tc.args)
		var out strings.Builder
		gate := newPermissionGate(bufio.NewScanner(strings.NewReader("n\n")), &out, true)
		if gate.Check(context.Background(), tc.tool, raw) {
			t.Fatal("denial accepted")
		}
		if !strings.Contains(out.String(), tools.DescribeCall(tc.tool, raw)) {
			t.Fatalf("CLI lost approval detail: %s", out.String())
		}
	}
}

func TestObsoleteFolderAnswerGrantsNothing(t *testing.T) {
	var out strings.Builder
	gate := newPermissionGate(bufio.NewScanner(strings.NewReader("folder\n")), &out, true)
	args := []byte(`{"path":"/tmp/example/file.txt"}`)
	if gate.Check(context.Background(), "write", args) {
		t.Fatal("obsolete folder answer granted the current call")
	}
	if gate.Check(context.Background(), "write", args) {
		t.Fatal("obsolete folder answer left a reusable grant")
	}
	if strings.Contains(out.String(), "(f)older") {
		t.Fatalf("permission prompt still advertises folder authority: %q", out.String())
	}
}
