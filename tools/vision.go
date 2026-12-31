package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	_ "golang.org/x/image/webp"
)

const MaxImageBytes = 5 << 20
const maxImageBytes = MaxImageBytes

var ErrImageTooLarge = fmt.Errorf("image is larger than %d MiB — shrink it first", MaxImageBytes>>20)

var sendableImageTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true,
}

func VisionTool() Tool {
	return Tool{
		Name:        "vision",
		Description: "Open a local image to inspect its visual contents. Use for images relevant to the user's task, with the same read-only access as read. Supports PNG, JPEG, WebP and GIF up to 5 MiB. Relative paths use the session working directory. The image is supplied after the tool results.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Path to the image file"}},"required":["path"]}`),
		RunResult: func(ctx context.Context, raw json.RawMessage) (Result, error) {
			var args struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return Result{}, fmt.Errorf("bad arguments: %w", err)
			}
			if strings.TrimSpace(args.Path) == "" {
				return Result{}, errors.New("path is required")
			}
			path, err := filepath.Abs(absPath(args.Path))
			if err != nil {
				return Result{}, err
			}
			if _, err := ReadImage(path); err != nil {
				return Result{}, err
			}
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			return Result{Content: "Opened image: " + path, Images: []string{path}}, nil
		},
	}
}

// Every image read, including old transcript references, uses the same floor
// and bounded payload validation as a new attachment.
func openImage(path string) (*os.File, error) {
	// Resolve legacy relative references before applying the tool floor: the
	// file read and the check must not use different working directories.
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := checkFileAccess("image", path); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("no such file: %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular image file", path)
	}
	if info.Size() > maxImageBytes {
		return nil, fmt.Errorf("%s: %w", path, ErrImageTooLarge)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err = f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular image file", path)
	}
	if info.Size() > maxImageBytes {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, ErrImageTooLarge)
	}
	return f, nil
}

// ImageDimensions reads just the header through the same path and size
// checks as replay. Budgeting never needs to decode pixels.
func ImageDimensions(path string) (int, int, error) {
	f, err := openImage(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(io.LimitReader(f, maxImageBytes))
	return cfg.Width, cfg.Height, err
}

func ReadImage(path string) ([]byte, error) {
	f, err := openImage(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("could not read image %s: %w", path, err)
	}
	if len(data) > maxImageBytes {
		return nil, fmt.Errorf("%s: %w", path, ErrImageTooLarge)
	}
	mime := http.DetectContentType(firstChunk(data))
	if !sendableImageTypes[mime] {
		return nil, fmt.Errorf("%s is not a picture the harness can send (png, jpeg, webp or gif)", path)
	}
	return data, nil
}

func firstChunk(data []byte) []byte {
	if len(data) > 512 {
		return data[:512]
	}
	return data
}
