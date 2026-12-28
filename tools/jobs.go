package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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
	Started                                 time.Time
}

type shellJob struct {
	info     JobInfo
	cancel   context.CancelFunc
	done     chan struct{}
	buf      boundedCombinedBuffer
	result   string
	finished time.Time // completion order, independent of launch order
	reported bool
}

func NewJobManager() *JobManager { return &JobManager{jobs: make(map[string]*shellJob)} }

func (m *JobManager) Run(ctx context.Context, raw json.RawMessage) (string, error) {
	var a bashArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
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
					lines = append(lines, fmt.Sprintf("%s %s: %s", j.ID, j.Status, j.Command))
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
		return m.output(j), nil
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
		result, resultErr := bashResult(ctx, runctx, timeout, &j.buf, runErr)
		status := "completed"
		if runErr != nil {
			status = "failed"
		}
		if runctx.Err() == context.DeadlineExceeded {
			status = "timed out"
		}
		if ctx.Err() != nil {
			status = "stopped"
		}
		if resultErr != nil {
			result = resultErr.Error()
		}
		m.mu.Lock()
		j.result = result
		j.info.Status = status
		j.finished = time.Now()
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
	return m.output(j), nil
}

func (m *JobManager) output(j *shellJob) string {
	info, output := m.inspect(j)
	return fmt.Sprintf("[job %s %s]\n%s", info.ID, info.Status, output)
}

// Inspect returns job identity and output separately so the UI can keep the
// selected job in view while its output scrolls.
func (m *JobManager) Inspect(id string) (JobInfo, string, error) {
	j := m.job(id)
	if j == nil {
		return JobInfo{}, "", fmt.Errorf("no job %s", id)
	}
	info, result := m.inspect(j)
	return info, result, nil
}

func (m *JobManager) inspect(j *shellJob) (JobInfo, string) {
	m.mu.Lock()
	info, result := j.info, j.result
	m.mu.Unlock()
	live := info.Status == "running" || info.Status == "stopping"
	if live {
		result = j.buf.String()
	}
	// UI and repeated model polls stay small. Retention is the same 1 MiB prefix
	// as foreground Bash, including a visible notice when further output is lost.
	const viewLimit = 16 << 10
	if len(result) > viewLimit {
		cut := len(result) - viewLimit
		for cut < len(result) && !utf8.RuneStart(result[cut]) {
			cut++
		}
		result = "[earlier output omitted from this view]\n" + result[cut:]
	}
	if live && j.buf.Truncated() {
		result += "\n[output retention truncated at 1 MiB]"
	}
	return info, result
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
	sort.Slice(done, func(i, j int) bool { return done[i].finished.Before(done[j].finished) })
	for len(done) > 32 {
		delete(m.jobs, done[0].info.ID)
		done = done[1:]
	}
}
