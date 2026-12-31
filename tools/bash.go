package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// No default wall-clock cutoff: builds and analysis can legitimately run long.
var bashTimeout time.Duration

const bashOutputLimit = 1 << 20
const bashFooterPrefix = "[bash exit="

type bashArgs struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	Background     bool   `json:"background"`
	Action         string `json:"action"`
	JobID          string `json:"job_id"`
	WaitSeconds    *int64 `json:"wait_seconds"`
	Offset         *int64 `json:"offset"`
	TailLines      *int   `json:"tail_lines"`
}

func BashTool() Tool {
	return Tool{
		Name: "bash",
		Description: "Run a shell command with bash and return stdout and stderr combined. Foreground commands retain the first 1 MiB and report truncation. " +
			"There is no default time limit; use timeout_seconds only for an intentional deadline. " +
			"For foreground commands, check the [bash exit=N truncated=...] footer for a non-zero exit code or incomplete output. " +
			"Pipelines use pipefail. Chain required checks with && so a later success cannot mask an earlier failure. " +
			"A successful foreground command with complete output has no footer. " +
			"Use background=true for servers, GUI apps, or other ongoing jobs: run the command directly, without &, nohup or disown. The sandbox then survives this call and turn cancellation. " +
			"Each command has its own PID namespace. ps cannot see other calls' processes. Use action=list to find this session's jobs, then action=output or action=stop with job_id to inspect or stop one. Jobs stop when Arken exits. Ordinary foreground calls cannot leave background children alive. " +
			"Jobs keep the latest 1 MiB. action=output shows the latest 16 KiB by default. For progress checks, pass next_offset back as offset to read only new output. If more=true, continue from next_offset. Use tail_lines instead for recent lines. " +
			"Set wait_seconds to wait for completion before reading. On expiry the job keeps running. Omit for an immediate check. " +
			"Prefer glob/grep/read for finding and reading files. " +
			"Commands run in a restricted filesystem view without the provider API key. Arken checks approval for each bash call.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"command": {"type": "string", "description": "The bash command to run (required for launch)"},
				"background": {"type":"boolean","description":"Launch a persistent sandboxed job and return its job_id immediately"},
				"action": {"type":"string","enum":["run","list","output","stop"],"description":"Default run; list/output inspect existing jobs; stop cancels one"},
				"job_id": {"type":"string","description":"Job ID for output or stop"},
				"offset": {"type":"integer","minimum":0,"description":"Output only. Read up to 16 KiB from this byte position (0 for the beginning). Omit tail_lines."},
				"tail_lines": {"type":"integer","minimum":1,"description":"Output only. Show the last N lines within 16 KiB. Omit offset."},
				"wait_seconds": {"type":"integer","minimum":0,"description":"Maximum seconds to wait for job completion (output only). Zero or omitted returns immediately."},
				"timeout_seconds": {"type":"integer","description":"Optional deliberate deadline in seconds (1-86400); omit for no time limit"}
			}
		}`),
		Run: runBash,
	}
}

func runBash(ctx context.Context, raw json.RawMessage) (string, error) {
	var a bashArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	if a.Background || (a.Action != "" && a.Action != "run") || a.JobID != "" || a.WaitSeconds != nil || a.Offset != nil || a.TailLines != nil {
		return "", errors.New("job operations require the managed bash tool")
	}
	if strings.TrimSpace(a.Command) == "" {
		return "", errors.New("command is required")
	}

	if a.TimeoutSeconds < 0 || a.TimeoutSeconds > 86400 {
		return "", errors.New("timeout_seconds must be between 0 (no time limit) and 86400")
	}
	timeout := bashTimeout
	if a.TimeoutSeconds > 0 {
		timeout = time.Duration(a.TimeoutSeconds) * time.Second
	}
	cctx, cancel := ctx, func() {}
	if timeout > 0 {
		cctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd, err := sandboxedBashCommand(cctx, a.Command)
	if err != nil {
		return "", err
	}
	configureBashCommand(cmd)
	var buf boundedCombinedBuffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	runErr := cmd.Run()
	return bashResult(ctx, cctx, timeout, &buf, runErr)
}

func configureBashCommand(cmd *exec.Cmd) {
	cmd.Dir = execDir()
	// The shell works for the model, not the provider client. File masking
	// alone cannot protect a credential exported in the parent's environment.
	cmd.Env = []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "OPENROUTER_API_KEY=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	// The user manager's PID is invisible inside Bubblewrap's PID namespace.
	// Use D-Bus so systemctl --user can identify it without a direct socket.
	if _, set := os.LookupEnv("SYSTEMCTL_FORCE_BUS"); !set {
		cmd.Env = append(cmd.Env, "SYSTEMCTL_FORCE_BUS=1")
	}
	// A separate process group alone lets helpers reopen the TUI via /dev/tty.
	// Setsid detaches the terminal and still creates the group we kill on cancel.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}

// Screen retained output before it can enter an error, the transcript
// or a provider request. Keep ordinary terminal text and whitespace intact.
func shellText(data string) (string, bool) {
	controls := 0
	for i := 0; i < len(data); i++ {
		c := data[i]
		if c == 127 || c < 32 && c != '\n' && c != '\t' && c != '\r' {
			controls++
			if c == 0 || controls >= 4 && controls > len(data)/10 {
				return binaryNotice(len(data)), true
			}
		}
	}
	if !utf8.ValidString(data) {
		return binaryNotice(len(data)), true
	}
	return data, false
}

func binaryNotice(size int) string {
	return fmt.Sprintf("[omitted %d bytes of binary-looking shell output; request a text excerpt or a hex dump]", size)
}

func bashResult(ctx, cctx context.Context, timeout time.Duration, buf *boundedCombinedBuffer, runErr error) (string, error) {
	out, binary := shellText(buf.String())
	out = strings.TrimRight(out, "\n")
	if buf.Truncated() {
		if out != "" {
			out += "\n"
		}
		out += fmt.Sprintf("[output truncated at %d bytes]", bashOutputLimit)
	}

	if ctx.Err() != nil {
		if out != "" {
			return "", fmt.Errorf("canceled. Output so far:\n%s", out)
		}
		return "", errors.New("canceled")
	}
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		if out != "" {
			return "", fmt.Errorf("timed out after %s. Output so far:\n%s", timeout, out)
		}
		return "", fmt.Errorf("timed out after %s with no output", timeout)
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		// A non-zero exit is data, not an error (Audit T1): output stays
		// copy-pasteable in Content and the status rides in the footer.
		return withBashFooter(out, ee.ExitCode(), binary || buf.Truncated()), nil
	}
	if runErr != nil {
		return "", fmt.Errorf("could not run command: %w", runErr)
	}
	if binary || buf.Truncated() {
		return withBashFooter(out, 0, true), nil
	}
	return out, nil
}

// withBashFooter appends the machine status line `[bash exit=N
// truncated=true|false]`. The footer appears only when it carries news
// (non-zero exit or truncated output); clean success stays byte-identical,
// so no footer means exit 0 with complete output.
func withBashFooter(out string, exit int, truncated bool) string {
	footer := fmt.Sprintf("%s%d truncated=%t]", bashFooterPrefix, exit, truncated)
	if out == "" {
		return footer
	}
	return out + "\n" + footer
}

// BashExitCode reads the status footer from a recorded Bash result.
func BashExitCode(result string) (int, bool) {
	line := result[strings.LastIndexByte(result, '\n')+1:]
	fields, ok := strings.CutPrefix(line, bashFooterPrefix)
	if !ok {
		return 0, false
	}
	code, truncated, ok := strings.Cut(fields, " truncated=")
	if !ok || (truncated != "true]" && truncated != "false]") {
		return 0, false
	}
	exit, err := strconv.Atoi(code)
	return exit, err == nil
}

// boundedCombinedBuffer is shared by stdout and stderr. It always accepts the
// complete writes so os/exec keeps draining both pipes, but only retains the
// first fixed-size combined prefix.
type boundedCombinedBuffer struct {
	mu        sync.Mutex
	data      []byte
	truncated bool
}

func (b *boundedCombinedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := bashOutputLimit - len(b.data)
	if remaining > 0 {
		keep := len(p)
		if keep > remaining {
			keep = remaining
		}
		b.data = append(b.data, p[:keep]...)
	}
	if len(p) > remaining {
		b.truncated = true
	}
	return len(p), nil
}

func (b *boundedCombinedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return BytePrefix(string(b.data), bashOutputLimit)
}

func (b *boundedCombinedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// The roots are a launch-time snapshot; masking does not pin host path identities
// against concurrent renames or discover hard-link aliases outside those roots.
func sandboxedBashCommand(ctx context.Context, command string) (*exec.Cmd, error) {
	roots, err := protectedRoots()
	if err != nil {
		return nil, fmt.Errorf("bash is unavailable: %w", err)
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, errors.New("bash is unavailable: the bubblewrap sandbox is missing")
	}
	args := []string{
		"--die-with-parent",
		"--unshare-pid",
		"--bind", "/", "/",
		"--proc", "/proc",
		"--dev-bind", "/dev", "/dev",
	}
	var masks []string
	isDir := make(map[string]bool)
	for _, root := range roots {
		mask := root
		info, statErr := os.Lstat(mask)
		// Never create a placeholder on the host or leave a future path
		// writable. Hide its nearest existing directory for this launch.
		for os.IsNotExist(statErr) && mask != "/" {
			mask = filepath.Dir(mask)
			info, statErr = os.Lstat(mask)
		}
		if statErr != nil {
			return nil, fmt.Errorf("bash is unavailable: cannot safely mask protected path %s: %w", root, statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("bash is unavailable: protected path %s changed to a symbolic link", mask)
		}
		if mask != root {
			cwd, err := canonicalPath(execDir())
			if err != nil || underRoot(cwd, mask) {
				return nil, fmt.Errorf("bash is unavailable: missing protected path %s would hide the working directory; create it or correct protected_paths", root)
			}
		}
		if _, seen := isDir[mask]; !seen {
			masks = append(masks, mask)
			isDir[mask] = info.IsDir()
		}
	}
	// Parents first. A read-only mask covers every descendant and prevents
	// Bubblewrap from creating further mount points inside it.
	sort.Slice(masks, func(i, j int) bool { return len(masks[i]) < len(masks[j]) })
	var covered []string
nextMask:
	for _, root := range masks {
		for _, parent := range covered {
			if underRoot(root, parent) {
				continue nextMask
			}
		}
		if isDir[root] {
			args = append(args, "--tmpfs", root, "--remount-ro", root)
		} else {
			args = append(args, "--ro-bind", "/dev/null", root)
		}
		covered = append(covered, root)
	}
	args = append(args, "--", "bash", "-o", "pipefail", "-c", command)
	return exec.CommandContext(ctx, bwrap, args...), nil
}
