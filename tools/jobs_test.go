package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func TestBackgroundJobOutputWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, err := Default()
		if err != nil {
			t.Fatal(err)
		}
		j := &shellJob{
			info: JobInfo{ID: "job-test", Session: "owner", Status: "running"},
			done: make(chan struct{}),
		}
		_, _ = j.buf.Write([]byte("partial\n"))
		m := r.Jobs()
		m.jobs[j.info.ID] = j
		owner := WithJobSession(context.Background(), "owner")
		const instant = `{"action":"output","job_id":"job-test"}`
		const bounded = `{"action":"output","job_id":"job-test","wait_seconds":1}`
		const long = `{"action":"output","job_id":"job-test","wait_seconds":90}`
		const running = "[job job-test running]\npartial\n"
		const completed = "[job job-test completed]\npartial\nfinished"

		check := func(ctx context.Context, args string, elapsed time.Duration, want Result) {
			t.Helper()
			start := time.Now()
			res := r.Execute(ctx, "bash", json.RawMessage(args))
			if res.IsError != want.IsError || res.Content != want.Content || time.Since(start) != elapsed {
				t.Fatalf("%s returned %+v after %v, want %+v after %v", args, res, time.Since(start), want, elapsed)
			}
		}
		check(owner, instant, 0, Result{Content: running})
		check(owner, bounded, time.Second, Result{Content: running})
		check(WithJobSession(context.Background(), "other"), long, 0,
			Result{Content: "error: no job job-test in this session", IsError: true})

		turn, cancel := context.WithCancel(owner)
		defer cancel()
		time.AfterFunc(time.Second, cancel)
		check(turn, long, time.Second, Result{Content: "error: context canceled", IsError: true})
		check(owner, instant, 0, Result{Content: running})

		time.AfterFunc(2*time.Second, func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			j.result = "partial\nfinished"
			j.info.Status = "completed"
			close(j.done)
		})
		check(owner, long, 2*time.Second, Result{Content: completed})
		check(owner, long, 0, Result{Content: completed})
	})
}

func TestBackgroundJobsSurviveTurnsAndRemainControllable(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "protected")
	if err := os.WriteFile(secret, []byte("SYNTHETIC_SECRET"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "SYNTHETIC_KEY")
	r, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	setRegistryDir(t, r, dir)
	r.SetFloor(PathFloor([]string{secret}))
	t.Cleanup(r.Jobs().Close)
	r.SetGate(func(context.Context, string, json.RawMessage) bool { return true })
	run := func(ctx context.Context, args map[string]any) Result {
		b, _ := json.Marshal(args)
		return r.Execute(ctx, "bash", b)
	}
	turn, cancel := context.WithCancel(WithJobSession(context.Background(), "one"))
	defer cancel()
	for _, name := range []string{"first", "second"} {
		res := run(turn, map[string]any{"command": "printf '%s\\n' \"${OPENROUTER_API_KEY-unset}\"; cat protected; echo READY; while ! test -f " + name + "; do sleep .02; done; echo FINISHED", "background": true})
		if res.IsError {
			t.Fatal(res.Content)
		}
	}
	waitJob := func(id, want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			out, _ := r.Jobs().Output(id)
			if strings.Contains(out, want) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		out, _ := r.Jobs().Output(id)
		t.Fatalf("job %s missing %q: %s", id, want, out)
	}
	for _, j := range r.Jobs().List() {
		waitJob(j.ID, "READY")
		out, _ := r.Jobs().Output(j.ID)
		if strings.Contains(out, "SYNTHETIC_SECRET") || strings.Contains(out, "SYNTHETIC_KEY") || !strings.Contains(out, "unset") {
			t.Fatal("background protection/environment failed:", out)
		}
	}
	jobs := r.Jobs().List()
	firstID, secondID := jobs[0].ID, jobs[1].ID
	cancel()
	fresh := WithJobSession(context.Background(), "one")
	res := run(fresh, map[string]any{"command": "echo next-tool"})
	if res.IsError || res.Content != "next-tool" || r.Jobs().Active() != 2 {
		t.Fatalf("jobs did not survive turn cancellation and next tool: %+v count=%d", res, r.Jobs().Active())
	}
	for _, action := range []string{"output", "stop"} {
		res = run(WithJobSession(context.Background(), "other"), map[string]any{"action": action, "job_id": firstID})
		if !res.IsError {
			t.Fatalf("cross-session %s allowed", action)
		}
	}
	res = run(fresh, map[string]any{"action": "stop", "job_id": firstID})
	if res.IsError || !strings.Contains(res.Content, "stopped") || r.Jobs().Active() != 1 {
		t.Fatalf("individual stop failed: %+v", res)
	}
	if err := os.WriteFile(filepath.Join(dir, "second"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitJob(secondID, "completed")
	waitJob(secondID, "FINISHED")
	// Stopping a completed job must not change its outcome or affect another PID.
	_ = r.Jobs().Stop(secondID)
	waitJob(secondID, "completed")
	res = run(fresh, map[string]any{"command": "echo READY; sleep 30", "background": true})
	if res.IsError {
		t.Fatal(res.Content)
	}
	waitJob(r.Jobs().List()[2].ID, "READY")
	r.Jobs().Close()
	if r.Jobs().Active() != 0 {
		t.Fatal("shutdown left active jobs")
	}
	res = run(fresh, map[string]any{"command": "echo must-not-start", "background": true})
	if !res.IsError {
		t.Fatal("launch succeeded after shutdown")
	}
}

func TestBackgroundJobDeadlineAndStopAll(t *testing.T) {
	configureBashFloor(t)
	m := NewJobManager()
	t.Cleanup(m.Close)
	run := func(args map[string]any) {
		b, _ := json.Marshal(args)
		if _, err := m.Run(context.Background(), b); err != nil {
			t.Fatal(err)
		}
	}
	run(map[string]any{"command": "echo before-timeout; sleep 30", "background": true, "timeout_seconds": 1})
	run(map[string]any{"command": "sleep 30", "background": true})
	firstID := m.List()[0].ID
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s, _ := m.Output(firstID)
		if strings.Contains(s, "timed out") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s, _ := m.Output(firstID)
	if !strings.Contains(s, "timed out") || !strings.Contains(s, "before-timeout") {
		t.Fatal(s)
	}
	if m.Active() != 1 {
		t.Fatal("deadline stopped unrelated job")
	}
	m.StopAll()
	m.Close()
	if m.Active() != 0 {
		t.Fatal("stop all left jobs running")
	}
}

func TestEmptyProtectedListAllowsConfigButStillUsesSandbox(t *testing.T) {
	dir := t.TempDir()
	r, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	setRegistryDir(t, r, dir)
	r.SetFloor(PathFloor(nil))
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("synthetic-setting"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := runBash(context.Background(), json.RawMessage(`{"command":"cat config.toml; printf '\\n'; readlink /proc/self/ns/pid"}`))
	if err != nil || !strings.Contains(out, "synthetic-setting") {
		t.Fatalf("explicit empty list was not respected: %q %v", out, err)
	}
	host, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, host) {
		t.Fatal("empty protection list disabled process sandbox")
	}
}

func TestJobTruncationAtSplitRune(t *testing.T) {
	j := &shellJob{info: JobInfo{Status: "running"}}
	j.buf.Write([]byte(strings.Repeat("a", bashOutputLimit-1) + "\xe2"))
	j.buf.Write([]byte("\x82\xac"))
	m := NewJobManager()
	_, live := m.inspect(j)
	if !utf8.ValidString(live) || !strings.Contains(live, "retention truncated") {
		t.Fatal("broken live output or missing retention notice")
	}
	j.info.Status = "completed"
	j.result, _ = bashResult(context.Background(), context.Background(), 0, &j.buf, nil)
	_, final := m.inspect(j)
	if !utf8.ValidString(final) || strings.Count(final, "[output") != 1 || !strings.Contains(final, "[bash exit=0 truncated=true]") {
		t.Fatal("completed output split a rune or repeated the truncation warning")
	}
}
