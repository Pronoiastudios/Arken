package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"harness/session"
	"harness/tools"
)

const maxImageBytes = tools.MaxImageBytes

type pendingImage struct {
	path   string
	staged os.FileInfo // only set for files Arken created from pasted pixels
}

func (image pendingImage) discard() {
	if image.staged == nil {
		return
	}
	if info, err := os.Lstat(image.path); err == nil && os.SameFile(info, image.staged) && info.ModTime().Equal(image.staged.ModTime()) {
		_ = os.Remove(image.path)
	}
}

func (a *Agent) AttachImage(sessID, path string) error {
	return a.attachImage(sessID, path, nil)
}

func (a *Agent) AttachStagedImage(sessID, path string, staged os.FileInfo) error {
	if err := a.attachImage(sessID, path, staged); err != nil {
		pendingImage{path, staged}.discard()
		return err
	}
	return nil
}

func (a *Agent) attachImage(sessID, path string, staged os.FileInfo) error {
	// User-entered paths support quotes and ~/ without invoking a shell.
	path = strings.TrimSpace(path)
	if len(path) >= 2 && path[0] == '"' {
		decoded, err := strconv.Unquote(path)
		if err != nil {
			return fmt.Errorf("invalid quoted image path: %w", err)
		}
		path = decoded
	} else if len(path) >= 2 && path[0] == '\'' && path[len(path)-1] == '\'' {
		path = path[1 : len(path)-1]
	}
	if path == "" {
		return errors.New("image path is required")
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, path[2:])
	}
	if !filepath.IsAbs(path) {
		base := a.launchDir
		if sessID != "" {
			tr, err := a.store.Load(sessID)
			if err != nil {
				return fmt.Errorf("cannot resolve image against this session: %w", err)
			}
			if tr.Header.CWD != "" {
				base = tr.Header.CWD
			}
		}
		path = filepath.Join(base, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("could not resolve %s: %w", path, err)
	}
	if err := checkImage(abs); err != nil {
		return err
	}
	a.pendingMu.Lock()
	a.pending[sessID] = append(a.pending[sessID], pendingImage{abs, staged})
	a.pendingMu.Unlock()
	return nil
}

func (a *Agent) PendingImages(sessID string) []string {
	a.pendingMu.Lock()
	defer a.pendingMu.Unlock()
	out := make([]string, len(a.pending[sessID]))
	for i, image := range a.pending[sessID] {
		out[i] = image.path
	}
	return out
}

func (a *Agent) ClearImages(sessID string) {
	a.pendingMu.Lock()
	images := a.pending[sessID]
	delete(a.pending, sessID)
	a.pendingMu.Unlock()
	for _, image := range images {
		image.discard()
	}
}

func (a *Agent) discardStagedImages() {
	a.pendingMu.Lock()
	defer a.pendingMu.Unlock()
	for id, images := range a.pending {
		keep := images[:0]
		for _, image := range images {
			if image.staged == nil {
				keep = append(keep, image)
			} else {
				image.discard()
			}
		}
		a.pending[id] = keep
	}
}

func (a *Agent) snapshotImage(sessID, src string) (string, error) {
	data, err := readImage(src)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(a.store.Dir, sessID+".attachments")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("could not create attachments directory: %w", err)
	}
	dst := filepath.Join(dir, fmt.Sprintf("%s-%s", session.NewID(), filepath.Base(src)))
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return "", fmt.Errorf("could not store image into session attachments: %w", err)
	}
	return dst, nil
}

// preparePendingImages makes the next message's attachments independent of
// their original files before Service accepts or queues the message. A failed
// bundle is atomic: copies made for it are removed, the bad source is dropped,
// and still-valid sources remain pending for the user's next attempt.
func (a *Agent) preparePendingImages(sessID string) ([]string, error) {
	originals := a.takePendingImages(sessID)
	if len(originals) == 0 {
		return nil, nil
	}

	var snapshots []string
	var retry []pendingImage
	var failures []error
	for _, src := range originals {
		if err := checkImage(src.path); err != nil {
			src.discard()
			failures = append(failures, err)
			continue
		}
		retry = append(retry, src)
		snapshot, err := a.snapshotImage(sessID, src.path)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		snapshots = append(snapshots, snapshot)
	}
	if len(failures) == 0 {
		for _, image := range originals {
			image.discard()
		}
		return snapshots, nil
	}

	a.discardSnapshots(sessID, snapshots)
	if len(retry) > 0 {
		a.pendingMu.Lock()
		a.pending[sessID] = append(retry, a.pending[sessID]...)
		a.pendingMu.Unlock()
	}
	return nil, errors.Join(failures...)
}

func (a *Agent) discardSnapshots(sessID string, paths []string) {
	dir := filepath.Clean(filepath.Join(a.store.Dir, sessID+".attachments"))
	for _, path := range paths {
		path = filepath.Clean(path)
		if filepath.Dir(path) == dir {
			_ = os.Remove(path)
		}
	}
	// Remove only an empty directory. Other messages may already own files in it.
	_ = os.Remove(dir)
}

func (a *Agent) takePendingImages(sessID string) []pendingImage {
	a.pendingMu.Lock()
	defer a.pendingMu.Unlock()
	images := a.pending[sessID]
	delete(a.pending, sessID)
	if len(images) == 0 && sessID != "" {
		images = a.pending[""]
		delete(a.pending, "")
	}
	return images
}

func checkImage(path string) error {
	_, err := readImage(path)
	return err
}

func readImage(path string) ([]byte, error) {
	return tools.ReadImage(path)
}

func imageDataURL(path string) (string, error) {
	data, err := readImage(path)
	if err != nil {
		return "", err
	}
	mime := http.DetectContentType(firstChunk(data))
	var buf bytes.Buffer
	buf.WriteString("data:")
	buf.WriteString(mime)
	buf.WriteString(";base64,")
	enc := base64.NewEncoder(base64.StdEncoding, &buf)
	if _, err := enc.Write(data); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func firstChunk(data []byte) []byte {
	if len(data) > 512 {
		return data[:512]
	}
	return data
}

// originalImageName recovers the user-visible filename for wire captions.
// Snapshots are stored as <hex-id>-<original> inside a .attachments directory;
// replay only sees the snapshot path, so strip that prefix. Ordinary paths
// keep their base name.
func originalImageName(path string) string {
	base := filepath.Base(path)
	if !strings.HasSuffix(filepath.Dir(path), ".attachments") {
		return base
	}
	if len(base) > 33 && base[32] == '-' {
		prefix := base[:32]
		isHex := true
		for _, c := range prefix {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				isHex = false
				break
			}
		}
		if isHex && base[33:] != "" {
			return base[33:]
		}
	}
	return base
}

type imagePolicy uint8

const (
	userImagesOnly imagePolicy = iota
	allImages
	noImages
)

// Missing catalogue metadata preserves explicit user attachments. Tool
// images require confirmed support on every request, including summaries.
func (a *Agent) imagePolicy(model string) imagePolicy {
	info, ok := a.CachedModelInfo(model)
	if !ok || len(info.InputModalities) == 0 {
		return userImagesOnly
	}
	if info.Accepts("image") {
		return allImages
	}
	return noImages
}

func (a *Agent) supportsVision(model string) bool {
	return a.imagePolicy(model) == allImages
}

func (p imagePolicy) omissionReason(role string) string {
	switch {
	case p == noImages:
		return "for text-only model"
	case p == userImagesOnly && role != "user":
		return "because image input is unconfirmed"
	default:
		return ""
	}
}

func (a *Agent) executeTool(ctx context.Context, sessID, model, name string, args json.RawMessage) tools.Result {
	if name == "vision" && !a.supportsVision(model) {
		return tools.Result{Content: "error: vision requires a model with confirmed image input support", IsError: true}
	}
	res := a.reg.Execute(tools.WithJobSession(ctx, sessID), name, args)
	if res.IsError || len(res.Images) == 0 {
		return res
	}
	if name == "web" && !a.supportsVision(model) {
		res.Images = nil
		res.Content += "\nImage saved only. Image input is unconfirmed or unavailable for this model."
		return res
	}
	var snapshots []string
	for _, path := range res.Images {
		snapshot, err := a.snapshotImage(sessID, path)
		if err == nil {
			err = ctx.Err()
		}
		if snapshot != "" {
			snapshots = append(snapshots, snapshot)
		}
		if err != nil {
			a.discardSnapshots(sessID, snapshots)
			return tools.Result{Content: "error: " + err.Error(), IsError: true}
		}
	}
	res.Images = snapshots
	return res
}
