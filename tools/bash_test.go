package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func run(t *testing.T, cmd string) (string, error) {
	t.Helper()
	configureBashFloor(t)
	args, _ := json.Marshal(map[string]any{"command": cmd})
	return runBash(context.Background(), args)
}

func TestBashCapturesOutput(t *testing.T) {
	out, err := run(t, `echo hello; echo oops >&2`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "hello") || !strings.Contains(out, "oops") {
		t.Fatalf("stdout+stderr not combined: %q", out)
	}
}

func TestBashExitCodeReported(t *testing.T) {
	out, err := run(t, `echo partial; exit 3`)
	if err != nil {
		t.Fatalf("non-zero exit must be data, not an error, got %v", err)
	}
	if !strings.Contains(out, "partial") || !strings.Contains(out, "[bash exit=3 truncated=false]") {
		t.Fatalf("want output + exit footer, got %q", out)
	}
	if strings.Contains(out, "error:") {
		t.Fatalf("exit-as-data must not carry an error prefix: %q", out)
	}
}

func TestBashFilterPreservesProducerFailure(t *testing.T) {
	out, err := run(t, `(echo replayed; exit 7) | grep replayed`)
	if err != nil || out != "replayed\n[bash exit=7 truncated=false]" {
		t.Fatalf("filtered replay: %q, %v", out, err)
	}
}

func TestBashSuccessHasNoFooter(t *testing.T) {
	out, err := run(t, `echo hello`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "hello" {
		t.Fatalf("clean success must stay byte-identical, got %q", out)
	}
}

func TestBashEmptyNonzeroReturnsFooterOnly(t *testing.T) {
	out, err := run(t, `exit 3`)
	if err != nil {
		t.Fatalf("non-zero exit must be data, not an error, got %v", err)
	}
	if out != "[bash exit=3 truncated=false]" {
		t.Fatalf("empty failing run must return just the footer, got %q", out)
	}
}

func TestBashNonzeroViaRegistryIsNotError(t *testing.T) {
	configureBashFloor(t)
	r := NewRegistry()
	if err := r.Register(BashTool()); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"command": `echo partial; exit 3`})
	res := r.Execute(context.Background(), "bash", args)
	if res.IsError {
		t.Fatalf("non-zero exit must not be an error result: %+v", res)
	}
	if !strings.Contains(res.Content, "partial") || !strings.Contains(res.Content, "[bash exit=3 truncated=false]") {
		t.Fatalf("want output + exit footer, got %q", res.Content)
	}
}

func TestBashTimeout(t *testing.T) {
	old := bashTimeout
	bashTimeout = 80 * time.Millisecond
	t.Cleanup(func() { bashTimeout = old })

	_, err := run(t, `sleep 5; echo never`)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want timeout error, got %v", err)
	}
}

func TestBashEmptyCommandRejected(t *testing.T) {
	if _, err := run(t, "   "); err == nil {
		t.Fatal("empty command must error")
	}
}

func TestBashDoesNotInheritProviderCredential(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "synthetic-only-never-a-real-key")
	t.Setenv("ARKEN_TEST_VISIBLE", "ordinary-env")
	out, err := run(t, `printf '%s:%s' "${OPENROUTER_API_KEY-unset}" "$ARKEN_TEST_VISIBLE"`)
	if err != nil || out != "unset:ordinary-env" {
		t.Fatalf("provider credential was inherited or ordinary environment lost: %q, %v", out, err)
	}
}

func noisyCommand(tail string) string {
	return `(head -c 700000 /dev/zero | tr '\0' o); (head -c 700000 /dev/zero | tr '\0' e) >&2; ` + tail
}

func TestBashBoundsCombinedOutputOnSuccessAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tail   string
		footer string
	}{
		{name: "success", tail: `exit 0`, footer: "[bash exit=0 truncated=true]"},
		{name: "nonzero", tail: `exit 7`, footer: "[bash exit=7 truncated=true]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := run(t, noisyCommand(tc.tail))
			if err != nil {
				t.Fatalf("truncated output must be data, not an error: %v", err)
			}
			if !strings.Contains(out, "[output truncated at 1048576 bytes]") {
				t.Fatalf("missing truncation notice (len=%d)", len(out))
			}
			if !strings.Contains(out, tc.footer) {
				t.Fatalf("missing exit footer %q (len=%d)", tc.footer, len(out))
			}
			if len(out) > bashOutputLimit+160 {
				t.Fatalf("retained too much command output: %d", len(out))
			}
		})
	}
}

func TestBashBoundsOutputOnTimeout(t *testing.T) {
	old := bashTimeout
	bashTimeout = 80 * time.Millisecond
	t.Cleanup(func() { bashTimeout = old })

	_, err := run(t, noisyCommand(`sleep 5`))
	if err == nil || !strings.Contains(err.Error(), "timed out") ||
		!strings.Contains(err.Error(), "[output truncated at 1048576 bytes]") {
		t.Fatalf("timeout omitted bounded output notice: %v", err)
	}
	if len(err.Error()) > bashOutputLimit+160 {
		t.Fatalf("timeout retained too much command output: %d", len(err.Error()))
	}
}

func TestBashExplicitDeadline(t *testing.T) {
	configureBashFloor(t)
	raw := json.RawMessage(`{"command":"printf started; sleep 5", "timeout_seconds":1}`)
	_, err := runBash(context.Background(), raw)
	if err == nil || !strings.Contains(err.Error(), "timed out after 1s") || !strings.Contains(err.Error(), "started") {
		t.Fatalf("explicit deadline: %v", err)
	}
}

func TestBashCancellationRetainsReceivedOutput(t *testing.T) {
	configureBashFloor(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	marker := dir + "/ready"
	raw, _ := json.Marshal(map[string]string{"command": "printf RECEIVED_OUTPUT; touch " + marker + "; sleep 10"})
	done := make(chan error, 1)
	go func() { _, err := runBash(ctx, raw); done <- err }()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "canceled") || !strings.Contains(err.Error(), "RECEIVED_OUTPUT") {
			t.Fatalf("cancellation lost output: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not stop shell")
	}
}

// Exercise the real sandbox even in direct-Run tests, with synthetic roots only.
func configureBashFloor(t *testing.T) {
	t.Helper()
	roots, err := protectedRoots()
	setProtectedRoots([]string{t.TempDir()})
	t.Cleanup(func() {
		protectedState.mu.Lock()
		protectedState.roots, protectedState.err = roots, err
		protectedState.mu.Unlock()
	})
}

func TestBinaryShellOutputIsNotReplayed(t *testing.T) {
	for _, input := range []string{"header\n\x7fELF\x00", strings.Repeat("\xff", 1024), strings.Repeat("\x01", bashOutputLimit+1)} {
		var buf boundedCombinedBuffer
		buf.Write([]byte(input))
		out, err := bashResult(context.Background(), context.Background(), 0, &buf, nil)
		if err != nil || len(out) > 256 || !strings.Contains(out, "binary") || !strings.HasSuffix(out, "[bash exit=0 truncated=true]") {
			t.Fatalf("binary output sent or missing status: %d bytes, %v", len(out), err)
		}
	}
}
