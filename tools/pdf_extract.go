package tools

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// pdfExtractMaxPages bounds CPU on pathological PDFs (e.g. 100k empty
// pages). Normal documents never approach it; the character cap stops the
// loop long before for text-heavy files.
const pdfExtractMaxPages = 2000

// The parent enforces this deadline by killing and reaping the parser worker.
const pdfExtractTimeout = 5 * time.Minute

type pdfDocument interface {
	NumPage() int
	Text(int) (string, error)
	Close() error
}

type pdfOpener func([]byte) (pdfDocument, error)

// extractPDFText renders a PDF's embedded text in an internal MuPDF worker.
// It remains part of web fetch, available with bash blocked. PDFs only in
// this iteration — EPUB/MOBI/Office formats stay on the save-to-disk path.
//
// data must be the complete downloaded body; callers refuse truncated
// downloads before invoking this. charCap bounds how much text is kept
// plus one sentinel rune for truncation detection; extraction stops there.
// doc.Text still materializes one whole page inside MuPDF.
//
// Returns the joined page text and the page count. An empty (whitespace
// only) text with a nil error means the PDF parsed but holds no embedded
// text — typically scanned images — and the caller should say so plainly
// rather than report success. A non-nil error means parse failure
// (corrupt, encrypted, not actually a PDF) and the caller falls back to
// the save-to-disk message.
func extractPDFText(ctx context.Context, data []byte, charCap int) (text string, numPages int, err error) {
	return extractPDFTextWithBudget(ctx, data, charCap, pdfExtractTimeout)
}

func extractPDFTextWithBudget(ctx context.Context, data []byte, charCap int, budget time.Duration) (string, int, error) {
	return extractPDFInWorker(ctx, data, charCap, budget, pdfWorkerCommand)
}

// Inside the worker, keep the document lifecycle on this goroutine. The parent
// can terminate the entire process; it never races a native operation with Close.
func extractPDFTextWithOpener(parent context.Context, data []byte, charCap int, budget time.Duration, open pdfOpener) (text string, numPages int, err error) {
	if budget <= 0 {
		budget = pdfExtractTimeout
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	if len(data) == 0 {
		return "", 0, fmt.Errorf("empty PDF body")
	}
	if charCap <= 0 {
		charCap = fetchMaxChars
	}

	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	// Recover Go panics locally. Native crashes and a blocked C call cannot
	// be contained by recover or context cancellation in this process.
	defer func() {
		if p := recover(); p != nil {
			text, numPages, err = "", 0, fmt.Errorf("PDF text extraction failed: %v", p)
		}
	}()

	doc, err := open(data)
	if err != nil {
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		return "", 0, fmt.Errorf("PDF text extraction failed: %w", err)
	}
	defer func() {
		closeErr := doc.Close()
		if ctx.Err() != nil {
			text, err = "", ctx.Err()
		} else if closeErr != nil && err == nil {
			text, err = "", fmt.Errorf("PDF cleanup failed: %w", closeErr)
		}
	}()
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	numPages = doc.NumPage()
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if numPages <= 0 {
		return "", 0, fmt.Errorf("PDF has no pages")
	}
	if numPages > pdfExtractMaxPages {
		return "", 0, fmt.Errorf("PDF has %d pages (limit %d) — download it outside arken for full reading", numPages, pdfExtractMaxPages)
	}

	var b strings.Builder
	totalRunes := 0
	for n := 0; n < numPages; n++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", 0, ctxErr
		}
		pageText, perr := doc.Text(n)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", 0, ctxErr
		}
		if perr != nil {
			return "", 0, fmt.Errorf("PDF text extraction failed on page %d: %w", n+1, perr)
		}
		pageText = strings.TrimSpace(pageText)
		if pageText == "" {
			continue
		}
		prefix := ""
		if b.Len() > 0 {
			prefix = "\n\n"
		}
		if numPages > 1 {
			prefix += fmt.Sprintf("--- page %d/%d ---\n", n+1, numPages)
		}
		for _, part := range []string{prefix, pageText} {
			remaining := charCap + 1 - totalRunes
			count, end := 0, len(part)
			for i := range part {
				if count == remaining {
					end = i
					break
				}
				count++
			}
			b.WriteString(part[:end])
			totalRunes += utf8.RuneCountInString(part[:end])
		}
		if totalRunes > charCap {
			break
		}
	}

	return b.String(), numPages, nil
}
