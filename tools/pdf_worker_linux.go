package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func pdfWorkerCommand(ctx context.Context) (*exec.Cmd, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, errors.New("PDF extraction requires the Bubblewrap sandbox")
	}
	// The PDF and reply cross stdin/stdout. Only the executable and system
	// library directories are needed from the host filesystem.
	const worker = "/arken-pdf-worker"
	args := []string{
		"--unshare-user", "--unshare-all", "--disable-userns", "--new-session",
		"--die-with-parent", "--cap-drop", "ALL",
		"--proc", "/proc", "--dev", "/dev",
		"--ro-bind", executable, worker,
	}
	for _, dir := range []string{"/lib", "/lib64", "/usr/lib", "/usr/lib64"} {
		args = append(args, "--ro-bind-try", dir, dir)
	}
	args = append(args, "--remount-ro", "/", "--", worker, PDFWorkerArgument)
	return exec.CommandContext(ctx, bwrap, args...), nil
}

func configurePDFWorkerProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
}

func limitPDFWorker() error {
	// Go (especially the race runtime) reserves substantial virtual address
	// space at startup. Bound growth above that baseline, not the reservation.
	// RLIMIT_DATA also bounds writable allocations, including native mmap.
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	values := map[string]uint64{}
	for _, line := range strings.Split(string(status), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && (fields[0] == "VmSize:" || fields[0] == "VmData:") && fields[2] == "kB" {
			n, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil || n > (^uint64(0)-pdfWorkerHeadroom)/1024 {
				return fmt.Errorf("invalid worker memory baseline")
			}
			values[fields[0]] = n * 1024
		}
	}
	for resource, name := range map[int]string{syscall.RLIMIT_AS: "VmSize:", syscall.RLIMIT_DATA: "VmData:"} {
		baseline, ok := values[name]
		if !ok {
			return fmt.Errorf("missing worker memory baseline %s", name)
		}
		if err := lowerPDFLimit(resource, baseline+pdfWorkerHeadroom); err != nil {
			return err
		}
	}
	// A native crash must not write a core containing document contents.
	return lowerPDFLimit(syscall.RLIMIT_CORE, 0)
}

func lowerPDFLimit(resource int, limit uint64) error {
	var inherited syscall.Rlimit
	if err := syscall.Getrlimit(resource, &inherited); err != nil {
		return err
	}
	limit = min(limit, inherited.Cur, inherited.Max)
	return syscall.Setrlimit(resource, &syscall.Rlimit{Cur: limit, Max: limit})
}
