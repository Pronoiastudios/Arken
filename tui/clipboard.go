package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

type clipboardRead struct {
	cancel context.CancelFunc
}

type clipboardResult struct {
	read *clipboardRead
	data []byte
	path string
	err  error
}

func (m *mainScreen) cancelPaste() {
	if m.paste != nil {
		m.paste.cancel()
		m.paste = nil
	}
}

func (m mainScreen) pasteClipboard() (mainScreen, tea.Cmd) {
	m.cancelPaste()
	ctx, cancel := context.WithCancel(context.Background())
	read := &clipboardRead{cancel: cancel}
	m.paste = read
	return m, func() tea.Msg {
		defer cancel()
		data, err := clipboardImageBytes(ctx)
		result := clipboardResult{read: read, data: data, err: err}
		if err == errNoClipboardImage && ctx.Err() == nil {
			result.path = clipboardImagePath(ctx)
		}
		return result
	}
}

// A clipboard path is optional. Only read a single bounded line of text,
// never the default clipboard format (which can itself be binary).
func clipboardImagePath(ctx context.Context) string {
	data, err := readClipboard(ctx, "text", "UTF8_STRING", 4096)
	if err != nil || !utf8.Valid(data) {
		return ""
	}
	path := strings.TrimSpace(string(data))
	if strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return ""
	}
	return path
}

// clipboardImageBytes captures PNG bytes from Wayland or the X clipboard
// without writing anything to disk. Naming happens later, at attach time,
// so the user-confirmed filename — not a random temp name — is what the
// model reads in its [attached image: name] caption.
func clipboardImageBytes(ctx context.Context) ([]byte, error) {
	out, err := readClipboard(ctx, "image/png", "image/png", tools.MaxImageBytes)
	if errors.Is(err, errClipboardTooLarge) {
		return nil, tools.ErrImageTooLarge
	}
	if err != nil || len(out) < 8 || string(out[:8]) != "\x89PNG\r\n\x1a\n" {
		return nil, errNoClipboardImage
	}
	return out, nil
}

var (
	errNoClipboardImage  = errors.New("clipboard holds no image")
	errClipboardTooLarge = errors.New("clipboard data exceeds limit")
)

func readClipboard(parent context.Context, waylandType, xType string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-t", xType, "-o")
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if _, err := exec.LookPath("wl-paste"); err == nil {
			cmd = exec.CommandContext(ctx, "wl-paste", "--no-newline", "--type", waylandType)
		}
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// A helper child can keep stdout open after the command is killed.
	stop := context.AfterFunc(ctx, func() { _ = pipe.Close() })
	defer stop()
	out, readErr := io.ReadAll(io.LimitReader(pipe, limit+1))
	if readErr != nil || int64(len(out)) > limit {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	if int64(len(out)) > limit {
		return nil, errClipboardTooLarge
	}
	if readErr != nil {
		return nil, readErr
	}
	return out, err
}

// defaultClipName prefills the paste-naming prompt. Timestamps keep rapid
// successive pastes distinct before the -2/-3 disambiguation kicks in.
func defaultClipName() string {
	return fmt.Sprintf("clip-%s.png", time.Now().Format("20060102-150405"))
}

// sanitizeClipName forces pasted-image names into a single safe .png
// basename. Separators become dashes so no path can escape the temp dir,
// the extension is normalized, and an empty result falls back to the
// timestamped default — Enter-only pasting stays predictable.
func sanitizeClipName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, "/", "-")
	name = strings.ReplaceAll(name, "\\", "-")
	name = strings.Trim(name, ".")
	if name == "" {
		return defaultClipName()
	}
	if i := strings.LastIndex(name, "."); i < 0 || !strings.EqualFold(name[i:], ".png") {
		name += ".png"
	} else {
		name = name[:i] + ".png"
	}
	return name
}

// writeClipFile stores pasted bytes under dir with the user-confirmed name,
// disambiguating with -2/-3 instead of random suffixes so the on-disk name
// stays identical to what the user typed and the model reads.
func writeClipFile(dir, name string, data []byte) (string, os.FileInfo, error) {
	base := sanitizeClipName(name)
	stem := strings.TrimSuffix(base, ".png")
	path := filepath.Join(dir, base)
	for n := 2; ; n++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			if _, werr := f.Write(data); werr != nil {
				_ = f.Close()
				_ = os.Remove(path)
				return "", nil, werr
			}
			info, statErr := f.Stat()
			if cerr := f.Close(); cerr != nil || statErr != nil {
				if statErr != nil {
					cerr = statErr
				}
				_ = os.Remove(path)
				return "", nil, cerr
			}
			return path, info, nil
		}
		if !os.IsExist(err) {
			return "", nil, err
		}
		path = filepath.Join(dir, fmt.Sprintf("%s-%d.png", stem, n))
	}
}
