package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

var systemctlBin = "systemctl"

func (w *WebsearchTool) setAwake(awake bool) {
	w.mu.Lock()
	w.awakeKnown = awake
	w.mu.Unlock()
}

// httpProbe reports whether the SearXNG instance answers HTTP at all. Any
// status counts — even a 500 means the process is up; only a transport
// error means it is asleep or gone.
func (w *WebsearchTool) httpProbe() bool { return w.httpProbeContext(context.Background()) }

func (w *WebsearchTool) ready(ctx context.Context) bool {
	w.mu.Lock()
	probe := w.probe
	w.mu.Unlock()
	if probe != nil {
		return probe()
	}
	return w.httpProbeContext(ctx)
}

func (w *WebsearchTool) httpProbeContext(parent context.Context) bool {
	if w.baseURL == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, httpProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.baseURL+"/", nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", w.userAgent)
	resp, err := w.client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

func (w *WebsearchTool) wake(ctx context.Context) error {
	sctx, cancel := ctx, func() {}
	if wakeStartTimeout > 0 {
		sctx, cancel = context.WithTimeout(ctx, wakeStartTimeout)
	}
	defer cancel()
	cmd := exec.CommandContext(sctx, systemctlBin, "start", w.service)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("could not wake the search service %s (%v)%s",
			w.service, err, outputSuffix(strings.TrimSpace(string(out))))
	}
	w.mu.Lock()
	w.startedByUs = true
	w.mu.Unlock()
	deadline := time.Now().Add(wakeMaxWait)
	for wakeMaxWait <= 0 || time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return errors.New("canceled while waiting for the search service")
		}
		if w.ready(ctx) {
			w.mu.Lock()
			w.startedByUs = true
			w.mu.Unlock()
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("canceled while waiting for the search service")
		case <-time.After(wakePollInterval):
		}
	}
	return fmt.Errorf("the search service %s did not come up within %s", w.service, wakeMaxWait)
}

func (w *WebsearchTool) stopIfWeStartedIt(ctx context.Context) {
	w.mu.Lock()
	started := w.startedByUs
	w.mu.Unlock()
	if !started {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(sctx, systemctlBin, "stop", w.service).Run()
	w.mu.Lock()
	w.startedByUs = false
	w.mu.Unlock()
}
