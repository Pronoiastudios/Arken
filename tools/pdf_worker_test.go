package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == PDFWorkerArgument {
		os.Exit(RunPDFWorker(os.Stdin, os.Stdout))
	}
	if len(os.Args) >= 3 && os.Args[1] == "--pdf-worker-test" {
		os.Exit(pdfWorkerTestChild(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// Test-only subprocess behavior; no fault injection is compiled into Arken.
func pdfWorkerTestChild(args []string) int {
	mode := args[0]
	if err := limitPDFWorker(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		return 3
	}
	switch mode {
	case "blocked-open", "blocked-page", "blocked-close":
		block := func() {
			if err := os.WriteFile(args[1], []byte("ready"), 0600); err != nil {
				os.Exit(4)
			}
			for {
				time.Sleep(time.Hour) // never cooperates with a context
			}
		}
		doc := &lifecyclePDF{
			pages: func() int { return 1 },
			text: func(int) (string, error) {
				if mode == "blocked-page" {
					block()
				}
				return "partial text must not escape", nil
			},
			close: func() error {
				if mode == "blocked-close" {
					block()
				}
				return nil
			},
		}
		_, _, _ = extractPDFTextWithOpener(context.Background(), []byte("fixture"), 100, time.Hour, func([]byte) (pdfDocument, error) {
			if mode == "blocked-open" {
				block()
			}
			return doc, nil
		})
	case "crash":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "limits":
		var core, data syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_CORE, &core)
		_ = syscall.Getrlimit(syscall.RLIMIT_DATA, &data)
		if core.Cur != 0 || data.Cur == ^uint64(0) {
			return 5
		}
		// An anonymous writable allocation larger than the limit must fail
		// without touching pages or placing memory pressure on the machine.
		mapping, err := syscall.Mmap(-1, 0, int(data.Cur)+4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
		if err == nil {
			_ = syscall.Munmap(mapping)
			return 6
		}
		if !errors.Is(err, syscall.ENOMEM) {
			return 7
		}
		for _, name := range []string{"OPENROUTER_API_KEY", "ARKEN_HOME", "HOME", "LD_PRELOAD"} {
			if os.Getenv(name) != "" {
				return 8
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(pdfWorkerResponse{Text: "limits enforced", Pages: 1})
	case "overflow":
		for i := 0; i < 1000; i++ {
			if _, err := io.WriteString(os.Stdout, strings.Repeat("x", 8192)); err != nil {
				break
			}
		}
	case "truncated":
		_, _ = io.WriteString(os.Stdout, `{"text":"partial`)
	case "bad-pages":
		_, _ = io.WriteString(os.Stdout, `{"text":"invalid","pages":0}`)
	case "too-much-text":
		_ = json.NewEncoder(os.Stdout).Encode(pdfWorkerResponse{Text: strings.Repeat("x", 500), Pages: 1})
	}
	return 0
}

func pdfTestCommand(mode string, extra ...string) (pdfCommandFactory, **exec.Cmd) {
	var started *exec.Cmd
	return func(ctx context.Context) (*exec.Cmd, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		args := append([]string{"--pdf-worker-test", mode}, extra...)
		started = exec.CommandContext(ctx, exe, args...)
		return started, nil
	}, &started
}

func assertPDFWorkerReaped(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if cmd == nil || cmd.ProcessState == nil {
		t.Fatal("worker was not started and waited for")
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("worker still exists after extraction: %v", err)
	}
}

func TestPDFWorkerStopsBlockedNativeOperations(t *testing.T) {
	for _, phase := range []string{"open", "page", "close"} {
		for _, deadline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deadline=%v", phase, deadline), func(t *testing.T) {
				ready := filepath.Join(t.TempDir(), "ready")
				factory, cmd := pdfTestCommand("blocked-"+phase, ready)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				budget := 10 * time.Second
				if deadline {
					budget = time.Second
				}
				done := make(chan error, 1)
				go func() {
					text, _, err := extractPDFInWorker(ctx, []byte("synthetic"), 100, budget, factory)
					if text != "" {
						err = fmt.Errorf("partial output escaped: %q", text)
					}
					done <- err
				}()
				until := time.Now().Add(3 * time.Second)
				for {
					if _, err := os.Stat(ready); err == nil {
						break
					}
					select {
					case err := <-done:
						t.Fatalf("worker stopped before blocked operation: %v", err)
					default:
					}
					if time.Now().After(until) {
						t.Fatal("worker did not enter blocked operation")
					}
					time.Sleep(5 * time.Millisecond)
				}
				want := context.DeadlineExceeded
				if !deadline {
					cancel()
					want = context.Canceled
				}
				select {
				case err := <-done:
					if !errors.Is(err, want) {
						t.Fatalf("want %v, got %v", want, err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("blocked parser held up cancellation/deadline")
				}
				assertPDFWorkerReaped(t, *cmd)
			})
		}
	}
}

func TestPDFWorkerContainsFailuresAndRecovers(t *testing.T) {
	for _, mode := range []string{"crash", "overflow", "truncated", "bad-pages", "too-much-text"} {
		t.Run(mode, func(t *testing.T) {
			factory, cmd := pdfTestCommand(mode)
			text, _, err := extractPDFInWorker(context.Background(), []byte("synthetic"), 100, 5*time.Second, factory)
			if err == nil || text != "" || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("failure escaped or was misreported: text=%q err=%v", text, err)
			}
			assertPDFWorkerReaped(t, *cmd)
		})
	}
	text, _, err := extractPDFText(context.Background(), makeTextPDF("next extraction succeeds"), 100)
	if err != nil || !strings.Contains(text, "next extraction succeeds") {
		t.Fatalf("later work failed: %q %v", text, err)
	}
}

func TestPDFWorkerLimitsAndEnvironment(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "synthetic-do-not-inherit")
	t.Setenv("ARKEN_HOME", t.TempDir())
	factory, cmd := pdfTestCommand("limits")
	text, _, err := extractPDFInWorker(context.Background(), []byte("synthetic"), 100, 5*time.Second, factory)
	if err != nil || text != "limits enforced" {
		t.Fatalf("worker limits/environment: %q %v", text, err)
	}
	assertPDFWorkerReaped(t, *cmd)
}
