package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
)

type Result struct {
	Content string
	Images  []string // Local paths; the agent snapshots these before persisting the result.
	IsError bool
}

type RunFunc func(ctx context.Context, args json.RawMessage) (string, error)

type FloorFunc func(tool string, args json.RawMessage) (blocked bool, reason string)

type GateFunc func(ctx context.Context, tool string, args json.RawMessage) bool

type Tool struct {
	Name         string
	Description  string
	Parameters   json.RawMessage
	Run          RunFunc
	RunResult    func(context.Context, json.RawMessage) (Result, error)
	expireRefs   func(string)
	approvalArgs func(context.Context, json.RawMessage) (json.RawMessage, error)
}

type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Registry struct {
	byName  map[string]Tool
	blocked map[string]string
	floor   FloorFunc
	gate    GateFunc
	jobs    *JobManager
}

func NewRegistry() *Registry {
	return &Registry{byName: map[string]Tool{}, blocked: map[string]string{}, jobs: NewJobManager()}
}

func Default() (*Registry, error) {
	r := NewRegistry()
	for _, t := range []Tool{ReadTool(), VisionTool(), BashTool(), EditTool(), WriteTool(), GlobTool(), GrepTool()} {
		if t.Name == "bash" {
			t.Run = r.jobs.Run
		}
		if err := r.Register(t); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *Registry) Register(t Tool) error {
	if t.Name == "" {
		return fmt.Errorf("cannot register a tool without a name")
	}
	if t.Run == nil && t.RunResult == nil {
		return fmt.Errorf("tool %s has no run function", t.Name)
	}
	if _, dup := r.byName[t.Name]; dup {
		return fmt.Errorf("tool %s is already registered", t.Name)
	}
	r.byName[t.Name] = t
	return nil
}

func (r *Registry) Block(name, reason string) { r.blocked[name] = reason }

func (r *Registry) Unblock(name string) { delete(r.blocked, name) }

func (r *Registry) SetFloor(f FloorFunc) { r.floor = f }

func (r *Registry) SetGate(g GateFunc) { r.gate = g }

func (r *Registry) Available() []Definition {
	return r.definitions(false)
}

// InteractiveDefinitions keeps discuss toggles out of the provider's tool
// list. Execute checks the actual block list before and after approval.
func (r *Registry) InteractiveDefinitions() []Definition {
	return r.definitions(true)
}

func (r *Registry) definitions(includeDiscussBlocked bool) []Definition {
	names := make([]string, 0, len(r.byName))
	for n := range r.byName {
		if reason := r.blocked[n]; reason == "" || (includeDiscussBlocked && reason == ResearchBlockedReason) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := make([]Definition, 0, len(names))
	for _, n := range names {
		t := r.byName[n]
		out = append(out, Definition{Name: t.Name, Description: t.Description, Parameters: t.Parameters})
	}
	return out
}

func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage) (res Result) {
	if err := ctx.Err(); err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}
	t, ok := r.byName[name]
	if !ok {
		return Result{Content: fmt.Sprintf("error: unknown tool %q", name), IsError: true}
	}
	if r.floor != nil {
		if blocked, reason := r.floor(name, args); blocked {
			return Result{Content: fmt.Sprintf("error: %s", reason), IsError: true}
		}
	}
	if reason := r.blocked[name]; reason != "" {
		return Result{Content: fmt.Sprintf("error: tool %q is blocked in %s", name, reason), IsError: true}
	}
	if r.gate != nil && needsGate(name, args) {
		preview := args
		if t.approvalArgs != nil {
			var err error
			preview, err = t.approvalArgs(ctx, args)
			if err != nil {
				return Result{Content: "error: " + err.Error(), IsError: true}
			}
		}
		if !r.gate(ctx, name, preview) {
			return Result{Content: fmt.Sprintf("error: the user did not allow this %s call", name), IsError: true}
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}
	// Permission can wait indefinitely. Recheck the actual path before using
	// it: a symlink/configuration may have changed while the dialog was open.
	if r.floor != nil {
		if blocked, reason := r.floor(name, args); blocked {
			return Result{Content: fmt.Sprintf("error: %s", reason), IsError: true}
		}
	}
	if reason := r.blocked[name]; reason != "" {
		return Result{Content: fmt.Sprintf("error: tool %q is blocked in %s", name, reason), IsError: true}
	}
	defer func() {
		if p := recover(); p != nil {
			res = Result{Content: fmt.Sprintf("error: tool %s failed unexpectedly: %v", name, p), IsError: true}
		}
	}()
	var err error
	if t.RunResult != nil {
		res, err = t.RunResult(ctx, args)
	} else {
		res.Content, err = t.Run(ctx, args)
	}
	if err != nil {
		return Result{Content: "error: " + err.Error(), IsError: true}
	}
	if res.Content == "" {
		res.Content = "(no output)"
	}
	return res
}

func (r *Registry) ExpireWebRefs(session string) {
	if expire := r.byName["web"].expireRefs; expire != nil {
		expire(session)
	}
}

func (r *Registry) Jobs() *JobManager { return r.jobs }
