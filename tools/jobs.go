package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

type jobSessionKey struct{}

func WithJobSession(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, jobSessionKey{}, session)
}

// JobManager owns background sandboxes for one Arken process. Tool callers see
// only their session's jobs; user controls can inspect and stop all sessions.
// Completed jobs retain bounded output, with at most 32 completed jobs kept.
type JobManager struct {
	mu     sync.Mutex
	jobs   map[string]*shellJob
	closed bool
}

type JobInfo struct {
	ID, Session, Command, Directory, Status string
	Started, finished                       time.Time
}

func (j JobInfo) elapsed() time.Duration {
	end := j.finished
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(j.Started).Truncate(time.Second)
}

type shellJob struct {
	info     JobInfo
	cancel   context.CancelFunc
	done     chan struct{}
	buf      jobLog
	exitCode int
	failure  string
	reported bool
}

func NewJobManager() *JobManager { return &JobManager{jobs: make(map[string]*shellJob)} }

func (m *JobManager) Run(ctx context.Context, raw json.RawMessage) (string, error) {
	var a bashArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	if a.Offset != nil || a.TailLines != nil {
		switch {
		case a.Action != "output":
			return "", errors.New("offset and tail_lines are only used with output")
		case a.Offset != nil && a.TailLines != nil:
			return "", errors.New("choose either offset or tail_lines")
		case a.Offset != nil && *a.Offset < 0:
			return "", errors.New("offset must be non-negative")
		case a.TailLines != nil && *a.TailLines < 1:
			return "", errors.New("tail_lines must be positive")
		}
	}
	var wait time.Duration
	if a.WaitSeconds != nil {
		if a.Action != "output" {
			return "", errors.New("wait_seconds is only used with output")
		}
		const maxWaitSeconds = math.MaxInt64 / int64(time.Second)
		if *a.WaitSeconds < 0 || *a.WaitSeconds > maxWaitSeconds {
			return "", fmt.Errorf("wait_seconds must be between 0 and %d", maxWaitSeconds)
		}
		wait = time.Duration(*a.WaitSeconds) * time.Second
	}
	owner, _ := ctx.Value(jobSessionKey{}).(string)
	switch a.Action {
	case "", "run":
		if a.JobID != "" {
			return "", errors.New("job_id is only used with output or stop")
		}
		if !a.Background {
			return runBash(ctx, raw)
		}
		return m.start(ctx, owner, a)
	case "list", "output", "stop":
		if a.Command != "" || a.Background || a.TimeoutSeconds != 0 {
			return "", errors.New("job actions cannot include launch arguments")
		}
		if a.Action == "list" {
			if a.JobID != "" {
				return "", errors.New("list does not accept job_id")
			}
			var lines []string
			for _, j := range m.List() {
				if j.Session == owner {
					lines = append(lines, fmt.Sprintf("%s %s elapsed=%s: %s", j.ID, j.Status, j.elapsed(), j.Command))
				}
			}
			if len(lines) == 0 {
				return "(no jobs)", nil
			}
			return strings.Join(lines, "\n"), nil
		}
		if a.JobID == "" {
			return "", errors.New("job_id is required")
		}
		j := m.job(a.JobID)
		if j == nil || j.info.Session != owner {
			return "", fmt.Errorf("no job %s in this session", a.JobID)
		}
		if a.Action == "stop" {
			if err := m.Stop(a.JobID); err != nil {
				return "", err
			}
			select {
			case <-j.done:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		} else if wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-j.done:
			case <-timer.C:
			case <-ctx.Done():
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		// A job can leave the retained set as it completes. Read the job
		// this call already looked up and authorized.
		return m.output(j, a)
	default:
		return "", errors.New("action must be run, list, output or stop")
	}
}

func (m *JobManager) start(caller context.Context, owner string, a bashArgs) (string, error) {
	if strings.TrimSpace(a.Command) == "" {
		return "", errors.New("command is required")
	}
	if a.TimeoutSeconds < 0 || a.TimeoutSeconds > 86400 {
		return "", errors.New("timeout_seconds must be between 0 (no time limit) and 86400")
	}
	// Deliberately independent from the assistant turn, but owned by Close/Stop.
	ctx, cancel := context.WithCancel(context.Background())
	timeout := time.Duration(a.TimeoutSeconds) * time.Second
	runctx := ctx
	timeoutCancel := func() {}
	if timeout > 0 {
		runctx, timeoutCancel = context.WithTimeout(ctx, timeout)
	}
	cleanup := func() { timeoutCancel(); cancel() }
	cmd, err := sandboxedBashCommand(runctx, a.Command)
	if err != nil {
		cleanup()
		return "", err
	}
	configureBashCommand(cmd)
	j := &shellJob{info: JobInfo{Session: owner, Command: a.Command, Directory: cmd.Dir, Status: "running", Started: time.Now()}, cancel: cancel, done: make(chan struct{})}
	cmd.Stdout = &j.buf
	cmd.Stderr = &j.buf
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cleanup()
		return "", errors.New("Arken is shutting down")
	}
	if err = caller.Err(); err != nil {
		m.mu.Unlock()
		cleanup()
		return "", err
	}
	// Job IDs must not alias old handles saved in a resumed conversation.
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		m.mu.Unlock()
		cleanup()
		return "", err
	}
	j.info.ID = "job-" + hex.EncodeToString(token[:])
	if err = cmd.Start(); err != nil {
		m.mu.Unlock()
		cleanup()
		return "", fmt.Errorf("could not start job: %w", err)
	}
	m.jobs[j.info.ID] = j
	m.mu.Unlock()
	go func() {
		runErr := cmd.Wait()
		finished := time.Now()
		m.mu.Lock()
		var ee *exec.ExitError
		switch {
		case ctx.Err() != nil:
			j.info.Status = "stopped"
		case runctx.Err() == context.DeadlineExceeded:
			j.info.Status = "timed out"
		case runErr == nil:
			j.info.Status = "completed"
		case errors.As(runErr, &ee):
			j.info.Status = "failed"
			j.exitCode = ee.ExitCode()
		default:
			j.info.Status = "failed"
			j.failure = runErr.Error()
		}
		j.info.finished = finished
		close(j.done)
		m.pruneLocked()
		m.mu.Unlock()
		cleanup()
	}()
	return fmt.Sprintf("[job %s running]\nUse bash action=output job_id=%s to inspect; action=stop to stop. This job survives turn cancellation and stops when Arken exits.", j.info.ID, j.info.ID), nil
}

func (m *JobManager) List() []JobInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]JobInfo, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, j.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

func (m *JobManager) Active() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, j := range m.jobs {
		if j.info.Status == "running" || j.info.Status == "stopping" {
			n++
		}
	}
	return n
}

func (m *JobManager) job(id string) *shellJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id]
}

func (m *JobManager) Output(id string) (string, error) {
	j := m.job(id)
	if j == nil {
		return "", fmt.Errorf("no job %s", id)
	}
	return m.output(j, bashArgs{})
}

func (m *JobManager) output(j *shellJob, a bashArgs) (string, error) {
	info, page, err := m.inspect(j, a)
	if err != nil {
		return "", err
	}
	header := fmt.Sprintf("[job %s %s elapsed=%s next_offset=%d more=%t]", info.ID, info.Status, info.elapsed(), page.next, page.more)
	if page.text == "" {
		return header, nil
	}
	return header + "\n" + page.text, nil
}

// Inspect returns job identity and output separately so the UI can keep the
// selected job in view while its output scrolls.
func (m *JobManager) Inspect(id string) (JobInfo, string, error) {
	j := m.job(id)
	if j == nil {
		return JobInfo{}, "", fmt.Errorf("no job %s", id)
	}
	info, page, err := m.inspect(j, bashArgs{})
	return info, page.text, err
}

func (m *JobManager) inspect(j *shellJob, a bashArgs) (JobInfo, jobPage, error) {
	m.mu.Lock()
	info, exit, failure := j.info, j.exitCode, j.failure
	m.mu.Unlock()
	live := info.Status == "running" || info.Status == "stopping"
	page, err := j.buf.page(a.Offset, a.TailLines, live)
	if err != nil {
		return info, jobPage{}, err
	}
	switch {
	case failure != "":
		page.text = "could not run command: " + failure + "\n" + page.text
	case info.Status == "completed" || info.Status == "failed":
		if exit != 0 || page.truncated {
			page.text = withBashFooter(strings.TrimSuffix(page.text, "\n"), exit, page.truncated)
		}
	}
	return info, page, nil
}

// TakeIssues reports retained failures and timeouts once per process, even
// when the user changes sessions while a job is running.
func (m *JobManager) TakeIssues() []JobInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	var issues []JobInfo
	for _, j := range m.jobs {
		if !j.reported && (j.info.Status == "failed" || j.info.Status == "timed out") {
			issues = append(issues, j.info)
			j.reported = true
		}
	}
	return issues
}

// Stop only requests cancellation. Callers that need settlement wait on done;
// the interface stays responsive while the sandbox and its children are reaped.
func (m *JobManager) Stop(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[id]
	if j == nil {
		return fmt.Errorf("no job %s", id)
	}
	if j.info.Status == "running" {
		j.info.Status = "stopping"
		j.cancel()
	}
	return nil
}

func (m *JobManager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.info.Status == "running" {
			j.info.Status = "stopping"
			j.cancel()
		}
	}
}

func (m *JobManager) Close() {
	m.mu.Lock()
	m.closed = true
	var wait []chan struct{}
	for _, j := range m.jobs {
		j.cancel()
		wait = append(wait, j.done)
	}
	m.mu.Unlock()
	for _, done := range wait {
		<-done
	}
}

func (m *JobManager) pruneLocked() {
	var done []*shellJob
	for _, j := range m.jobs {
		if j.info.Status != "running" && j.info.Status != "stopping" {
			done = append(done, j)
		}
	}
	sort.Slice(done, func(i, j int) bool { return done[i].info.finished.Before(done[j].info.finished) })
	for len(done) > 32 {
		delete(m.jobs, done[0].info.ID)
		done = done[1:]
	}
}
