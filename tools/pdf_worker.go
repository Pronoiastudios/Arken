package tools

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"
	"unicode/utf8"

	fitz "github.com/gen2brain/go-fitz"
)

// PDFWorkerArgument selects a private protocol, before normal app startup.
// A worker gets one PDF on stdin and returns one bounded JSON response.
const PDFWorkerArgument = "--internal-pdf-worker"

const (
	pdfWorkerMaxInput = 1 << 30 // matches the largest configured download limit
	pdfWorkerMaxChars = 4 << 20 // matches web_fetch_max_chars
	pdfWorkerHeadroom = 1 << 30 // additional allocation/address-space allowance
)

type pdfWorkerResponse struct {
	Text  string `json:"text,omitempty"`
	Pages int    `json:"pages,omitempty"`
	Error string `json:"error,omitempty"`
}

type pdfCommandFactory func(context.Context) (*exec.Cmd, error)

func extractPDFInWorker(parent context.Context, data []byte, charCap int, budget time.Duration, command pdfCommandFactory) (string, int, error) {
	if budget <= 0 {
		budget = pdfExtractTimeout
	}
	if charCap <= 0 {
		charCap = fetchMaxChars
	}
	if len(data) == 0 || len(data) > pdfWorkerMaxInput || charCap > pdfWorkerMaxChars {
		return "", 0, errors.New("PDF extraction input exceeds worker limits or is empty")
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	cmd, err := command(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("start PDF worker: %w", err)
	}
	// No application settings, API keys, user home, or loader overrides cross
	// into the parser. An internal worker does not invoke a shell or a model tool.
	cmd.Env = []string{"LANG=C.UTF-8", "GOMAXPROCS=2", "GOMEMLIMIT=128MiB"}
	cmd.Dir = "/"
	configurePDFWorkerProcess(cmd)
	cmd.WaitDelay = time.Second
	var header [24]byte
	binary.LittleEndian.PutUint64(header[:8], uint64(len(data)))
	binary.LittleEndian.PutUint64(header[8:16], uint64(charCap))
	binary.LittleEndian.PutUint64(header[16:], uint64(budget))
	cmd.Stdin = io.MultiReader(bytes.NewReader(header[:]), bytes.NewReader(data))
	// JSON can escape each character as six bytes. Never let a broken worker
	// grow the parent's retained output without bound.
	out := &pdfWorkerOutput{limit: 6*(charCap+1) + 4096, cancel: cancel}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	err = cmd.Run() // Wait reaps the worker and joins its pipe-copy goroutines.
	if parent.Err() != nil {
		return "", 0, parent.Err()
	}
	if out.overflow {
		return "", 0, errors.New("PDF worker exceeded its output limit")
	}
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if err != nil {
		return "", 0, fmt.Errorf("PDF worker failed (sandbox startup, parser crash, or resource limit): %w", err)
	}
	var result pdfWorkerResponse
	if err := json.Unmarshal(out.buf.Bytes(), &result); err != nil {
		return "", 0, fmt.Errorf("invalid PDF worker response: %w", err)
	}
	if result.Error != "" {
		return "", 0, errors.New(result.Error)
	}
	if result.Pages < 1 || result.Pages > pdfExtractMaxPages || !utf8.ValidString(result.Text) || utf8.RuneCountInString(result.Text) > charCap+1 {
		return "", 0, errors.New("PDF worker returned invalid page count or text size")
	}
	return result.Text, result.Pages, nil
}

type pdfWorkerOutput struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (w *pdfWorkerOutput) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buf.Len() {
		w.overflow = true
		w.cancel()
		return 0, errors.New("PDF worker output limit")
	}
	return w.buf.Write(p)
}

// RunPDFWorker processes stdin only. It must be dispatched before loading any
// application state. Failure to install resource limits refuses extraction.
func RunPDFWorker(in io.Reader, out io.Writer) int {
	result := pdfWorkerResponse{}
	if err := limitPDFWorker(); err != nil {
		result.Error = fmt.Sprintf("cannot limit PDF worker: %v", err)
	} else {
		result = readAndExtractPDF(in)
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		return 1
	}
	return 0
}

func readAndExtractPDF(in io.Reader) pdfWorkerResponse {
	var header [24]byte
	if _, err := io.ReadFull(in, header[:]); err != nil {
		return pdfWorkerResponse{Error: "incomplete PDF worker request"}
	}
	size := binary.LittleEndian.Uint64(header[:8])
	chars := binary.LittleEndian.Uint64(header[8:16])
	budget := binary.LittleEndian.Uint64(header[16:])
	if size == 0 || size > pdfWorkerMaxInput || chars == 0 || chars > pdfWorkerMaxChars || budget == 0 || budget > uint64(time.Hour) {
		return pdfWorkerResponse{Error: "invalid PDF worker request limits"}
	}
	data := make([]byte, int(size))
	if _, err := io.ReadFull(in, data); err != nil {
		return pdfWorkerResponse{Error: "incomplete PDF worker input"}
	}
	text, pages, err := extractPDFTextWithOpener(context.Background(), data, int(chars), time.Duration(budget), func(data []byte) (pdfDocument, error) {
		return fitz.NewFromMemory(data)
	})
	if err != nil {
		return pdfWorkerResponse{Error: fmt.Sprintf("%.1024s", err.Error())}
	}
	return pdfWorkerResponse{Text: text, Pages: pages}
}
