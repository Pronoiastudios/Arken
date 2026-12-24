package tui

import (
	"time"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
)

const confirmationDuration = 4 * time.Second

type noticeExpiredMsg struct {
	session      string
	deadline, at time.Time
}

// Errors, input instructions, and operation progress have no clock. Their
// owner replaces or clears them when the interaction completes.
func (m *mainScreen) setNotice(s string, keys ...string) {
	m.notice = s
	m.noticeKeys = keys
	m.noticeTransient = false
	m.noticeInline = false
	m.noticeTurn = false
	m.noticeProvider = false
	m.noticeExpires = time.Time{}
	m.noticeScheduled = time.Time{}
}

func (m *mainScreen) setTurnNotice(s string) {
	m.setNotice(s)
	m.noticeTurn = true
}

// Routine feedback disappears on the next deliberate interaction or after a
// short reading interval, even when the user leaves the editor untouched.
func (m *mainScreen) setTransient(s string, keys ...string) {
	m.setNotice(s, keys...)
	m.noticeTransient = true
	m.noticeExpires = time.Now().Add(confirmationDuration)
}

// Short clipboard feedback replaces the copy keys in the existing gap.
// Copying the last visible line must not scroll it out of sight.
func (m *mainScreen) setClipboardFeedback(s string, keys ...string) {
	m.setTransient(s, keys...)
	m.noticeInline = true
}

func (m *mainScreen) clearNotice() { m.setNotice("") }

func (m *mainScreen) clearTransientOnInput() {
	if m.noticeTransient {
		m.clearNotice()
	}
}

func (m *mainScreen) expireNotice(now time.Time) {
	if m.noticeTransient && !m.noticeExpires.IsZero() && !now.Before(m.noticeExpires) {
		m.clearNotice()
	}
}

func (m *mainScreen) scheduleNoticeExpiry() tea.Cmd {
	if !m.noticeTransient || m.noticeExpires.IsZero() || m.noticeScheduled.Equal(m.noticeExpires) {
		return nil
	}
	deadline, session := m.noticeExpires, m.sessID
	m.noticeScheduled = deadline
	return tea.Tick(time.Until(deadline), func(at time.Time) tea.Msg {
		return noticeExpiredMsg{session: session, deadline: deadline, at: at}
	})
}

// Retry progress outlives temporary feedback in the shared hint row. A
// confirmation uses the normal four-second lifetime, including after a
// fast completion in the same event batch.
func (m *mainScreen) clearProviderProgress() {
	m.retry = nil
	if m.noticeProvider {
		m.clearNotice()
	}
}

func (m *mainScreen) providerProgress(ev agent.Event) {
	m.clearProviderProgress()
	if ev.Retry != nil && ev.Retry.Phase != agent.RetryRecovered {
		m.retry = ev.Retry
		if m.noticeTransient {
			m.clearNotice()
		}
		return
	}
	// Never overwrite a warning, an input instruction or "Stopping turn…".
	if m.notice != "" && !m.noticeTransient {
		return
	}
	if ev.Retry != nil {
		m.setTransient("✓ " + ev.Retry.Confirmation())
		m.noticeProvider = true
	} else if ev.Text != "" {
		m.setTurnNotice(ev.Text)
		m.noticeProvider = true
	}
}
