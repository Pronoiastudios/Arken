package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDescribeFileChangeStatsAndCaps(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"path":      "src/foo.go",
		"oldString": "a\nb\nc",
		"newString": "a\nB\nc\nd",
	})
	got := DescribeCall("edit", raw)
	for _, want := range []string{"modify src/foo.go", "—3", "+4", "--- removed", "+++ added"} {
		if !strings.Contains(got, want) {
			t.Fatalf("edit approval missing %q: %q", want, got)
		}
	}

	big := strings.Repeat("line\n", 400)
	raw, _ = json.Marshal(map[string]any{"path": "big.txt", "content": big})
	got = DescribeCall("write", raw)
	if !strings.Contains(got, "overwrite if present · final newline") || !strings.Contains(got, "lines omitted") {
		t.Fatalf("large write must cap with count: %q", got[len(got)-200:])
	}
	if !strings.Contains(got, "write big.txt +400") {
		t.Fatalf("write stats must stay exact: %q", got[:120])
	}
}

func TestPermissionPreviewCountsOnlyHiddenLines(t *testing.T) {
	for _, tc := range []struct {
		input           string
		visible, hidden int
	}{
		{strings.Repeat("x\n", 60), 60, 0},
		{strings.Repeat("x\n", 61), 60, 1},
		{"shown\n" + strings.Repeat("x", 4000) + "\nlast\n", 1, 2},
		{strings.Repeat("界", 1500), 1, 0},
	} {
		lines, hidden := PermissionLines(tc.input)
		if len(lines) != tc.visible || hidden != tc.hidden || !utf8.ValidString(strings.Join(lines, "\n")) {
			t.Fatalf("invalid preview with %d shown, %d omitted", len(lines), hidden)
		}
	}
}
