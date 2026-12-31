package tui

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	tea "charm.land/bubbletea/v2"
)

const (
	serviceSocket = "/run/arken-key/provider.sock"
	keyRotator    = "/usr/local/libexec/arken-key-rotate"
)

type keyRotationDone struct{ err error }

// A privileged command must never come from the checkout, PATH or config.
// Check the enclosing directories too, so another user cannot replace it.
func installedKeyRotator() bool {
	for path := keyRotator; path != "/"; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm()&0o022 != 0 {
			return false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 {
			return false
		}
		if path == keyRotator {
			if !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 {
				return false
			}
		} else if !info.IsDir() {
			return false
		}
	}
	return true
}

func (m mainScreen) rotateServiceKey() (mainScreen, tea.Cmd) {
	if m.cfg.CredentialSocket != serviceSocket {
		m.setNotice("Custom socket · change the key through its service")
		return m, nil
	}
	if !installedKeyRotator() {
		m.setNotice("Install the :key helper · see docs/CREDENTIAL-SERVICE.md")
		return m, nil
	}
	// sudo -k ignores cached credentials and does not refresh them. Both
	// prompts use the terminal directly while Bubble Tea releases input.
	cmd := exec.Command("/usr/bin/sudo", "-k", "-p", "[Arken] Linux password for %p: ", "--", keyRotator)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8"}
	m.rotatingKey = true
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return keyRotationDone{err} })
}

func (m *mainScreen) showKeyRotationResult(err error) {
	if err == nil {
		m.setTransient("(OpenRouter key updated)")
		return
	}
	// Only the installed helper's exit codes identify specific outcomes.
	// sudo itself can fail or be canceled before the helper ever starts.
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 10:
			m.setTransient("(key unchanged)")
			return
		case 11:
			m.setNotice("Invalid key · use printable ASCII without spaces")
			return
		case 12:
			m.setNotice("Could not save key · check the credential service")
			return
		case 13:
			m.setNotice("Key saved · restart of arken-key.service failed")
			return
		}
	}
	m.setNotice("Key update canceled or failed")
}
