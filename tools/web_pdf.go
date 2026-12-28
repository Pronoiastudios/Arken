package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// hasPDFMagic reports whether b starts with a PDF header, tolerating leading
// whitespace and a UTF-8 BOM. The header itself is ASCII by spec, so this
// works on raw bytes without decoding.
func hasPDFMagic(b []byte) bool {
	i := 0
	for i < len(b) {
		c := b[i]
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' && c != '\v' && c != '\f' {
			break
		}
		i++
	}
	if i+3 <= len(b) && b[i] == 0xEF && b[i+1] == 0xBB && b[i+2] == 0xBF {
		i += 3
	}
	return bytes.HasPrefix(b[i:], []byte("%PDF-"))
}

// servePDF is the PDF fetch path: it saves the download under webcache/
// once, then tries isolated worker text extraction (MuPDF via go-fitz) so the
// result is readable with bash blocked in discuss mode.
//
// Success returns the extracted text (capped like page fetches) plus a
// short note pointing at the saved original; that text output is safe to cache.
// Parse failure or embedded-text absence falls back to a save-only message,
// which is never cached since it reports disk state.
func (w *WebsearchTool) servePDF(ctx context.Context, cacheKey string, u, finalURL *url.URL, body []byte, downloadTruncated bool, mediatype string, charCap int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	pdfLimit := w.pdfMaxBytes
	if pdfLimit <= 0 {
		pdfLimit = pdfMaxBytes
	}
	if downloadTruncated || len(body) > pdfLimit {
		return "", fmt.Errorf("%s is larger than the %dMB PDF download limit (web_pdf_max_bytes in config.toml) — download it outside arken if you need it", u, pdfLimit>>20)
	}
	dest, info, err := w.writePDFCache(body)
	if err != nil {
		return "", err
	}
	dir, fname := filepath.Dir(dest), filepath.Base(dest)
	rel, err := filepath.Rel(execDir(), dest)
	if err != nil || rel == "" {
		rel = dest
	}
	displayURL := u.String()
	if finalURL != nil {
		displayURL = finalURL.String()
	}

	// Enforce the disk budget before entering native code, which may be slow
	// to return. The complete download survives cancellation/extraction failure.
	cacheNote := ""
	if evicted := sweepWebcache(dir, fname, webcacheMaxBytes); evicted > 0 {
		cacheNote = fmt.Sprintf("\n\n[webcache exceeded its %dMB budget — removed %d old file(s) to make room]", webcacheMaxBytes>>20, evicted)
	}
	text, numPages, xerr := extractPDFTextWithBudget(ctx, body, charCap, w.pdfParseTimeout)
	if ctx.Err() != nil {
		return "", fmt.Errorf("PDF extraction stopped: %w; full file saved to %s%s", ctx.Err(), dest, cacheNote)
	}
	if errors.Is(xerr, context.DeadlineExceeded) {
		msg := buildPDFSaveMessage(displayURL, dest, rel, len(body), mediatype, u, finalURL)
		return msg + fmt.Sprintf("\n\n[PDF text extraction exceeded its %s time limit; parser worker stopped]", w.pdfParseTimeout) + cacheNote, nil
	}
	if xerr != nil {
		// Corrupt, encrypted, or otherwise unparseable: keep the file and
		// tell the model why no text was returned.
		msg := buildPDFSaveMessage(displayURL, dest, rel, len(body), mediatype, u, finalURL)
		msg += fmt.Sprintf("\n\n[PDF text extraction failed: %v]", xerr)
		return msg + cacheNote, nil
	}
	if strings.TrimSpace(text) == "" {
		msg := buildPDFSaveMessage(displayURL, dest, rel, len(body), mediatype, u, finalURL)
		msg += "\n\n[The PDF parsed but returned no embedded text. It may contain scanned images and need OCR; this tool does not perform OCR.]"
		return msg + cacheNote, nil
	}

	capped := capFetchedText(text, false, charCap)
	var b strings.Builder
	fmt.Fprintf(&b, "[Extracted PDF text follows. Document: %d page(s). Source: %s]\n\n", numPages, displayURL)
	b.WriteString(capped)
	fmt.Fprintf(&b, "\n\n[Original PDF saved to %s (relative: %s; %d bytes)]", dest, rel, len(body))
	b.WriteString(cacheNote)
	out := b.String()
	w.putFetchEntry(cacheKey, fetchCacheEntry{out: out, at: time.Now(), savedPath: dest, savedDir: execDir(), savedInfo: info})
	return out, nil
}

// A changed document at the same URL must never replace a saved original.
func (w *WebsearchTool) writePDFCache(body []byte) (string, os.FileInfo, error) {
	return w.writeCacheFile(fmt.Sprintf("%x.pdf", sha256.Sum256(body)), body)
}

// buildPDFSaveMessage distinguishes a saved download from returned text.
// servePDF adds the specific reason extraction did not produce text.
func buildPDFSaveMessage(displayURL, dest, rel string, bodyLen int, mediatype string, u, finalURL *url.URL) string {
	var b strings.Builder
	b.WriteString("[No PDF text was extracted.]\n\n")
	fmt.Fprintf(&b, "Saved PDF from %s (%d bytes", displayURL, bodyLen)
	if mediatype != "" {
		fmt.Fprintf(&b, ", %s", mediatype)
	}
	fmt.Fprintf(&b, ") to:\n  %s", dest)
	if rel != dest {
		fmt.Fprintf(&b, "\n  (relative: %s)", rel)
	}
	if !sameURL(u, finalURL) {
		fmt.Fprintf(&b, "\n\n[the page redirected to %s]", finalURL)
	}
	return b.String()
}
