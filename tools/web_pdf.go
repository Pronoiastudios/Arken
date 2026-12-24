package tools

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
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
	dest, rel, fname, dir, displayURL, saveErr := w.writePDFCache(u, finalURL, body)
	if saveErr != "" {
		return "", fmt.Errorf("%s", saveErr)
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
	if info, err := os.Lstat(dest); err == nil {
		w.putFetchEntry(cacheKey, fetchCacheEntry{out: out, at: time.Now(), savedPath: dest, savedDir: execDir(), savedInfo: info})
	}
	return out, nil
}

// writePDFCache stores body under webcache/<sha1-of-final-URL>.pdf and
// returns the absolute path, the execDir-relative path, the file name, the
// cache dir, and the display URL. Failures come back as a plain message
// string (empty on success) so both the save-only and hybrid paths share
// one writer without double-saving.
func (w *WebsearchTool) writePDFCache(u, finalURL *url.URL, body []byte) (dest, rel, fname, dir, displayURL, errMsg string) {
	nameSource := u.String()
	displayURL = u.String()
	if finalURL != nil {
		nameSource = finalURL.String()
		displayURL = finalURL.String()
	}
	sum := sha1.Sum([]byte(nameSource))
	fname = hex.EncodeToString(sum[:]) + ".pdf"
	dest, err := w.writeCacheFile(fname, body)
	if err != nil {
		return "", "", "", "", "", err.Error()
	}
	dir = filepath.Dir(dest)
	rel, rerr := filepath.Rel(execDir(), dest)
	if rerr != nil || rel == "" {
		rel = dest
	}
	return dest, rel, fname, dir, displayURL, ""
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
