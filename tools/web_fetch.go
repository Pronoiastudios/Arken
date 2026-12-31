package tools

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

// Download and text caps. Package-level defaults so existing tests and the
// plain constructor keep working; per-instance values on WebsearchTool
// (wired from config.toml, overridable per call with max_chars) take
// precedence at runtime.
var (
	fetchMaxBytes = 512 << 10
	fetchMaxChars = 128 << 10
	pdfMaxBytes   = 50 << 20
)

// normalizeFetchLimits resolves non-positive overrides to the package
// defaults. Positive values are trusted as-is: the config loader validates
// file ranges and max_chars is clamped per call in run().
func normalizeFetchLimits(chars, nbytes, pdfbytes int) (int, int, int) {
	if chars <= 0 {
		chars = fetchMaxChars
	}
	if nbytes <= 0 {
		nbytes = fetchMaxBytes
	}
	if pdfbytes <= 0 {
		pdfbytes = pdfMaxBytes
	}
	return chars, nbytes, pdfbytes
}

func (w *WebsearchTool) fetchPage(ctx context.Context, rawURL string, maxCharsOverride int) (string, error) {
	res, err := w.retrieve(ctx, webArgs{URL: rawURL, MaxChars: maxCharsOverride})
	return res.Content, err
}

func (w *WebsearchTool) retrieve(ctx context.Context, a webArgs) (Result, error) {
	rawURL, maxCharsOverride := a.URL, a.MaxChars
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	parentCtx := ctx
	cancel := func() {}
	if w.fetchTimeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, w.fetchTimeout)
	}
	defer cancel()
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return Result{}, fmt.Errorf("%q is not a valid web address", rawURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Result{}, fmt.Errorf("only http and https addresses can be fetched, not %q", u.Scheme)
	}
	if u.User != nil {
		return Result{}, errors.New("addresses with embedded credentials (user:pass@) are refused")
	}
	// Character cap for text output: instance default, optionally narrowed
	// or widened per call within a hard bound.
	charCap := w.maxChars
	if charCap <= 0 {
		charCap = fetchMaxChars
	}
	if maxCharsOverride > 0 {
		charCap = maxCharsOverride
		if charCap < minFetchedChars {
			charCap = minFetchedChars
		}
		if charCap > hardCapFetchedChars {
			charCap = hardCapFetchedChars
		}
	}

	u.Fragment, u.RawFragment = "", ""
	fckey := fetchCacheKey(u.String(), charCap)
	if a.License {
		fckey += "\x00license"
	}
	if a.Save {
		fckey = fetchCacheKey(u.String(), -1)
	}
	if hit, ok := w.getFetch(fckey); ok && !a.Refresh {
		return hit, nil
	}
	// Seed the per-fetch DNS cache here so the pre-flight check below,
	// the redirect guard, and the dial pin all share one lookup per host.
	ctx = withResolveCache(ctx)
	if !w.allowPrivate {
		host := u.Hostname()
		if ip := net.ParseIP(host); ip != nil {
			if isPrivateIP(ip) {
				return Result{}, fmt.Errorf("%s is a private address and the web tool will not fetch it (set web_fetch_private = true in config.toml to allow)", rawURL)
			}
		} else {
			ips, lookupErr := lookupAddrs(ctx, host)
			if lookupErr != nil {
				return Result{}, fmt.Errorf("could not resolve %s: %v", host, lookupErr)
			}
			if publicAddr(host, ips) == nil {
				return Result{}, fmt.Errorf("%s is a private address and the web tool will not fetch it (set web_fetch_private = true in config.toml to allow)", rawURL)
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("User-Agent", w.userAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := w.fetchClient.Do(req)
	if err != nil {
		if parentCtx.Err() != nil {
			return Result{}, parentCtx.Err()
		}
		if errors.Is(err, errPrivateAddress) {
			return Result{}, fmt.Errorf("%s redirected to a private address and the web tool will not follow it (set web_fetch_private = true in config.toml to allow)", rawURL)
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return Result{}, fmt.Errorf("fetch of %s timed out: %w", rawURL, err)
		}
		return Result{}, fmt.Errorf("could not fetch %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	if strings.EqualFold(resp.Header.Get("Cf-Mitigated"), "challenge") {
		return Result{}, fmt.Errorf("fetch of %s blocked by bot protection (Cloudflare, HTTP %d)", rawURL, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("fetching %s returned HTTP %d", rawURL, resp.StatusCode)
	}

	ctype := resp.Header.Get("Content-Type")
	mediatype, params, _ := mime.ParseMediaType(ctype)
	isHTML := mediatype == "text/html" || mediatype == "application/xhtml+xml"
	declaredPDF := mediatype == "application/pdf" || mediatype == "application/x-pdf"
	isTextual := isHTML || strings.HasPrefix(mediatype, "text/") ||
		strings.HasSuffix(mediatype, "+xml") || mediatype == "application/xml" || mediatype == "application/json"
	// application/octet-stream was refused outright before; let it through so
	// the bytes can be sniffed (PDF magic, HTML, or plain text). An empty
	// media type keeps its old lenient behavior.
	sniffCandidate := mediatype == "application/octet-stream"
	if !a.Save && mediatype != "" && !isTextual && !declaredPDF && !sniffCandidate && !sendableImageTypes[mediatype] {
		return Result{}, fmt.Errorf("%s is a %s document, not a text page. Use save:true to cache the file without reading it", rawURL, mediatype)
	}

	finalURL := resp.Request.URL
	if finalURL == nil {
		finalURL = u
	}
	finalURL.Fragment = ""

	// Ordinary reads use the text budget unless the response is a PDF or
	// has a supported image signature. Explicit saves never return the body.
	readLimit := w.maxBytes
	if readLimit <= 0 {
		readLimit = fetchMaxBytes
	}
	pdfLimit := w.pdfMaxBytes
	if pdfLimit <= 0 {
		pdfLimit = pdfMaxBytes
	}
	// Sniff before choosing the budget: opaque text and misleading .pdf
	// paths must not consume the much larger PDF allowance.
	reader := bufio.NewReaderSize(resp.Body, 2048)
	headBytes, peekErr := reader.Peek(2048)
	if peekErr != nil && peekErr != io.EOF {
		return Result{}, fmt.Errorf("fetch of %s cut short: %w", rawURL, peekErr)
	}
	imageType := http.DetectContentType(firstChunk(headBytes))
	isImage := sendableImageTypes[imageType] && !declaredPDF
	htmlResponse := isHTML || ((sniffCandidate || declaredPDF || mediatype == "") && looksLikeHTML(string(headBytes)))
	if a.License && (isImage || declaredPDF || hasPDFMagic(headBytes)) && !htmlResponse {
		return Result{}, errors.New("expected Commons metadata but received an image or PDF")
	}
	if a.Save {
		readLimit = 50 << 20
		if declaredPDF || hasPDFMagic(headBytes) {
			readLimit = min(readLimit, pdfLimit)
		}
	} else if isImage {
		readLimit = MaxImageBytes
	} else if sendableImageTypes[mediatype] {
		return Result{}, fmt.Errorf("%s is not a text page or a recognized image", rawURL)
	} else if declaredPDF || hasPDFMagic(headBytes) {
		readLimit = pdfLimit
	}
	body, downloadTruncated, err := readBounded(reader, int64(readLimit))
	if err != nil {
		return Result{}, fmt.Errorf("fetch of %s cut short: %w", rawURL, err)
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}

	// Even PDF links and explicit saves can receive an HTTP 200 challenge.
	if !isImage && !hasPDFMagic(body) && htmlResponse {
		if name := htmlChallenge(body[:min(len(body), 64<<10)]); name != "" {
			return Result{}, fmt.Errorf("fetch of %s blocked by bot protection (%s)", rawURL, name)
		}
	}
	if a.License {
		if downloadTruncated {
			return Result{}, errors.New("Commons license metadata exceeds the download limit")
		}
		text, err := commonsLicenseText(body)
		if err != nil {
			return Result{}, err
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		out := capFetchedText(text, false, charCap)
		w.putFetch(fckey, out)
		return Result{Content: out}, nil
	}
	if a.Save || isImage {
		if downloadTruncated {
			if !a.Save {
				return Result{}, fmt.Errorf("%w. Try a preview or save:true", ErrImageTooLarge)
			}
			return Result{}, fmt.Errorf("file exceeds %d bytes, nothing saved", readLimit)
		}
		return w.storeDownload(fckey, finalURL, body, mediatype, imageType, isImage && !a.Save)
	}
	if declaredPDF || hasPDFMagic(body) {
		out, err := w.servePDF(parentCtx, fckey, u, finalURL, body, downloadTruncated, mediatype, charCap)
		return Result{Content: out}, err
	}

	// A sniffed octet-stream that is neither PDF nor HTML nor mostly-text is
	// still a binary document; refuse it with the same plain message as before.
	if (sniffCandidate || mediatype == "") && !htmlResponse && looksBinary(body) {
		label := mediatype
		if label == "" {
			label = "binary"
		}
		return Result{}, fmt.Errorf("%s is a %s document, not a text page. Use save:true to cache the file without reading it", rawURL, label)
	}

	// Honor explicit plain-text/JSON/XML types: source code can contain HTML
	// literals without being an HTML document to render.
	isHTML = htmlResponse
	decoded := body
	// HTML sniffing defaults to Windows-1252 after an ASCII-only preview.
	// Plain UTF-8 (including JSON) must not inherit that HTML fallback.
	decodeType := ctype
	decodeBody := body
	if !isHTML && params["charset"] == "" {
		candidate := body
		// A byte-budget cut can split the last UTF-8 rune. Judge the
		// complete prefix, not that incomplete suffix, when choosing UTF-8.
		if downloadTruncated {
			candidate = BytePrefix(body, len(body))
		}
		if utf8.Valid(candidate) {
			decodeBody = candidate
			decodeType = "text/plain; charset=utf-8"
		}
	}
	if cr, cerr := charset.NewReader(bytes.NewReader(decodeBody), decodeType); cerr == nil {
		if d, rerr := io.ReadAll(cr); rerr == nil {
			decoded = d
		}
	}
	decoded = bytes.ReplaceAll(decoded, []byte{0}, nil)
	text := string(decoded)
	cleaned, baseHref, ok := []byte{}, "", false
	var metadata pageMetadata
	var noBody bool
	if isHTML {
		cleaned, baseHref, metadata, noBody, ok = cleanHTMLWithMetadata(decoded)
		if ok {
			text = string(cleaned)
		}
		text = htmlToText(text)
	}
	out := capFetchedText(text, downloadTruncated, charCap)
	if strings.TrimSpace(text) == "" {
		out = capFetchedText("[No readable text was returned. This fetch does not execute JavaScript or perform OCR.]", downloadTruncated, charCap)
	} else if noBody {
		out += "\n[No body text extracted beyond headings, headers or footers.]"
	}
	redirect := ""
	if !sameURL(u, finalURL) {
		if address := finalURL.String(); len(address) <= min(charCap, maxSourceURLBytes) {
			redirect = fmt.Sprintf("\n\n[the page redirected to %s]", address)
		} else {
			redirect = "\n\n[the page redirected to an address too long to display]"
		}
	}
	if isHTML {
		linkSource := decoded
		if ok {
			linkSource = cleaned
		}
		baseRef := pageBaseURL(finalURL, baseHref)
		metadataBase := finalURL
		if baseRef != nil {
			metadataBase = baseRef
		}
		// Keep the requested page text intact. Supplementary fields get a
		// separate bounded allowance and cannot push it out of the cache.
		if budget := min(charCap, 16<<10, fetchCacheMaxOut-len(out)-len(redirect)); budget > 0 {
			out += pageDetails(metadata.fields(metadataBase), extractLinks(finalURL, linkSource, baseRef), budget)
		}
	}
	out += redirect
	// Page text is safe to reuse until the TTL expires; PDF entries above
	// additionally validate the saved file and session folder.
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(text) != "" && !noBody {
		w.putFetch(fckey, out)
	}
	return Result{Content: out}, nil
}

// Keep whole fields and URLs. A long link must not hide shorter ones.
func pageDetails(fields, links []string, budget int) string {
	var b strings.Builder
	const omitted = "\n[some page metadata or links omitted]"
	skipped := false
	add := func(line string) bool {
		if b.Len()+len(line) > budget {
			skipped = true
			return false
		}
		b.WriteString(line)
		return true
	}
	header := "\n\nPage metadata (supplied by the site):"
	for _, field := range fields {
		if add(header + "\n" + field) {
			header = ""
		}
	}
	header = "\n\nLinks on the page:"
	n := 1
	for _, link := range links {
		if add(fmt.Sprintf("%s\n%d. %s", header, n, link)) {
			header = ""
			n++
		}
	}
	if skipped && b.Len()+len(omitted) <= budget {
		b.WriteString(omitted)
	}
	return b.String()
}

func sameURL(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host && a.Path == b.Path && a.RawQuery == b.RawQuery
}

// capFetchedText retains a Unicode prefix, including partial final lines.
// Repeated punctuation and long lines can be meaningful code/table data.
func capFetchedText(text string, bodyTruncated bool, limit int) string {
	if limit <= 0 {
		limit = fetchMaxChars
	}
	count, end := 0, len(text)
	cut := false
	for i := range text {
		if count == limit {
			end, cut = i, true
			break
		}
		count++
	}
	out := text[:end]
	if cut {
		out += fmt.Sprintf("\n[page truncated at %d characters — remaining text omitted]", limit)
	}
	if bodyTruncated {
		out += "\n[page longer than the download limit — the rest was not read]"
	}
	return out
}

// readBounded reads at most limit+1 bytes so the caller can tell a complete
// body from a truncated one without ambiguity. The returned body never
// exceeds limit bytes.
func readBounded(r io.Reader, limit int64) (body []byte, truncated bool, err error) {
	if limit < 0 {
		limit = 0
	}
	body, err = io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(body)) > limit {
		return body[:limit], true, nil
	}
	return body, false, nil
}

// looksBinary guesses whether body is a binary document rather than text.
// NUL bytes decide immediately; otherwise a sample of runes is checked for
// decoding errors and unexpected control characters. It is only applied to
// sniffed application/octet-stream payloads (which were refused outright
// before), so plain-text edge cases keep their old lenient path.
func looksBinary(body []byte) bool {
	if bytes.IndexByte(body, 0) >= 0 {
		return true
	}
	sample := body
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	runes, bad := 0, 0
	for len(sample) > 0 {
		r, size := utf8.DecodeRune(sample)
		if r == utf8.RuneError && size <= 1 {
			bad++
		} else if r != '\n' && r != '\r' && r != '\t' && unicode.IsControl(r) {
			bad++
		}
		runes++
		sample = sample[size:]
	}
	return runes > 0 && float64(bad)/float64(runes) > 0.15
}

func excerptSuffix(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}

func outputSuffix(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}
