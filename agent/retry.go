package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const providerRetryLimit = 2

const maxProviderRetryWait = 3 * time.Minute

const providerContinuation = "[Arken connection recovery: The response was interrupted. Unfinished tool calls were not executed. Continue from the saved reply and tool results without repeating completed work.]"

// With no provider timing, give a short throttle one quick retry and a
// per-minute limit enough time to reset before the last retry.
var rateLimitWaits = [providerRetryLimit]time.Duration{5 * time.Second, time.Minute}

type RetryCause string

const (
	RetryConnection RetryCause = "Connection interrupted"
	RetryProvider   RetryCause = "Provider unavailable"
	RetryRateLimit  RetryCause = "Rate limited"
	RetryBudget     RetryCause = "Request budget full"
)

type RetryPhase int

const (
	RetryWaiting RetryPhase = iota + 1
	RetryAttempting
	RetryRecovered
)

// RetryStatus is a snapshot. The UI counts down to the same instant the
// agent waits for, even when event delivery or painting is delayed.
type RetryStatus struct {
	Phase          RetryPhase
	Cause          RetryCause
	Attempt, Limit int
	RetryAt        time.Time
	Continuing     bool
}

func (r RetryStatus) Countdown(now time.Time) string {
	s := max(1, int((r.RetryAt.Sub(now)+time.Second-1)/time.Second))
	if s >= 60 {
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	}
	return fmt.Sprintf("%ds", s)
}

func (r RetryStatus) Action() string {
	if r.Cause == RetryRateLimit || r.Cause == RetryBudget {
		return "Retrying request"
	}
	return "Reconnecting"
}

func (r RetryStatus) Confirmation() string {
	msg := "Reconnected"
	if r.Cause == RetryRateLimit || r.Cause == RetryBudget {
		msg = "Request accepted"
	}
	if r.Continuing {
		msg += " · continuing reply"
	}
	return msg
}

type transientProviderError struct {
	err        error
	retryAfter time.Duration
	cause      RetryCause
}

func (e *transientProviderError) Error() string { return e.err.Error() }
func (e *transientProviderError) Unwrap() error { return e.err }

func transientStatus(status int) bool {
	switch status {
	case 408, 429, 500, 502, 503, 504, 529:
		return true
	}
	return false
}

func transientTransport(err error) error {
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return err
	}
	var op *net.OpError
	var timeout net.Error
	if errors.As(err, &op) || (errors.As(err, &timeout) && timeout.Timeout()) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return &transientProviderError{err: err, cause: RetryConnection}
	}
	return err
}

func retryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 32); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date.Sub(now)
	}
	return 0
}

func providerRetryAfter(headers http.Header, rateLimited bool, now time.Time) time.Duration {
	wait := retryAfter(headers.Get("Retry-After"), now)
	if rateLimited {
		// OpenRouter supplies an absolute Unix time in milliseconds.
		reset, err := strconv.ParseInt(strings.TrimSpace(headers.Get("X-RateLimit-Reset")), 10, 64)
		if err == nil && reset > now.UnixMilli() {
			wait = max(wait, time.UnixMilli(reset).Sub(now))
		}
	}
	return wait
}

func providerRetryDelay(err error, attempts int) (time.Duration, bool) {
	var temporary *transientProviderError
	if attempts >= providerRetryLimit || !errors.As(err, &temporary) {
		return 0, false
	}
	if temporary.cause == RetryRateLimit {
		if temporary.retryAfter > 0 {
			return temporary.retryAfter, true
		}
		return rateLimitWaits[attempts], true
	}
	return max(time.Second<<attempts, temporary.retryAfter), true
}

func waitProviderRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
