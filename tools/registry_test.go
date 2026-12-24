package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func stubTool(name string) Tool {
	return Tool{
		Name:        name,
		Description: "stub " + name,
		Parameters:  json.RawMessage(`{"type":"object"}`),
		Run: func(context.Context, json.RawMessage) (string, error) {
			return name + " ran", nil
		},
	}
}

func TestRegistryExclusionPermission(t *testing.T) {
	r := NewRegistry()
	for _, n := range []string{"read", "bash", "edit"} {
		if err := r.Register(stubTool(n)); err != nil {
			t.Fatal(err)
		}
	}
	r.Block("edit", "discuss mode")

	defs := r.Available()
	var names []string
	for _, d := range defs {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "bash,read" {
		t.Fatalf("blocked tool must be excluded from definitions, got %v", names)
	}

	res := r.Execute(context.Background(), "edit", nil)
	if !res.IsError || !strings.Contains(res.Content, "blocked") {
		t.Fatalf("blocked execution must refuse with error result: %+v", res)
	}
	if !strings.Contains(res.Content, "in discuss mode") {
		t.Fatalf("refusal must carry the block reason: %+v", res)
	}
	res = r.Execute(context.Background(), "read", nil)
	if res.IsError || res.Content != "read ran" {
		t.Fatalf("unblocked tool must run: %+v", res)
	}
}

func TestRegistryUnknownTool(t *testing.T) {
	r := NewRegistry()
	res := r.Execute(context.Background(), "nope", nil)
	if !res.IsError || !strings.Contains(res.Content, "unknown tool") {
		t.Fatalf("want unknown-tool error result: %+v", res)
	}
}

func TestRegistryRunFailureBecomesErrorResult(t *testing.T) {
	r := NewRegistry()
	tk := stubTool("fragile")
	tk.Run = func(context.Context, json.RawMessage) (string, error) {
		return "", errors.New("file vanished")
	}
	if err := r.Register(tk); err != nil {
		t.Fatal(err)
	}
	res := r.Execute(context.Background(), "fragile", nil)
	if !res.IsError || !strings.Contains(res.Content, "file vanished") {
		t.Fatalf("run error must surface as result: %+v", res)
	}
}

func TestRegistryDuplicateRejected(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(stubTool("a")); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(stubTool("a")); err == nil {
		t.Fatal("duplicate registration must fail")
	}
}

func TestRegistryEmptySuccessGetsPlaceholder(t *testing.T) {
	r := NewRegistry()
	tk := stubTool("silent")
	tk.Run = func(context.Context, json.RawMessage) (string, error) { return "", nil }
	if err := r.Register(tk); err != nil {
		t.Fatal(err)
	}
	res := r.Execute(context.Background(), "silent", nil)
	if res.IsError || res.Content == "" {
		t.Fatalf("empty success needs placeholder output: %+v", res)
	}
}
