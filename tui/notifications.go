package tui

import (
	"context"
	"os/exec"
	"runtime"
	"time"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
)

func (m mainScreen) turnNotification(ev agent.Event) tea.Cmd {
	if runtime.GOOS != "linux" || !m.cfg.DesktopNotifications() || ev.TurnID == "" || ev.Canceled {
		return nil
	}
	if ev.Kind != agent.EventLoopSuspected && !m.terminalBlurred {
		return nil
	}
	body := "Turn complete."
	if ev.Kind == agent.EventLoopSuspected {
		body = "Possible repetition detected. Turn continues; check Arken and press Esc to cancel if needed."
	}
	if ev.Kind == agent.EventError {
		body = "Turn failed. Check Arken for details."
	}
	return func() tea.Msg {
		// notify-send uses the desktop's notification service. Keep conversation
		// content out of desktop history and leave display policy to the daemon.
		// This optional delivery runs outside Update and cannot hold up a turn.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "notify-send", "--app-name=Arken", "--urgency=normal", "--", "Arken", body).Run()
		return nil
	}
}
