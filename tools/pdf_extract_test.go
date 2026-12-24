package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeTextPDF builds a minimal valid multi-page PDF in memory so tests stay
// hermetic (no binary fixtures, no external generators). Each entry in
// pages becomes one page's visible text. Parentheses and backslashes are
// escaped per the PDF string syntax.
func makeTextPDF(pages ...string) []byte {
	// Object numbering: 1 catalog, 2 pages, then per page a page dict +
	// content stream, then one shared Helvetica font.
	var objs [][]byte
	objs = append(objs, []byte("<< /Type /Catalog /Pages 2 0 R >>"))
	kids := make([]string, 0, len(pages))
	pageObjNums := make([]int, len(pages))
	contentObjNums := make([]int, len(pages))
	next := 3
	for i := range pages {
		pageObjNums[i] = next
		contentObjNums[i] = next + 1
		next += 2
		kids = append(kids, fmt.Sprintf("%d 0 R", pageObjNums[i]))
	}
	fontNum := next
	next++
	objs = append(objs, []byte(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages))))
	for i, text := range pages {
		esc := strings.ReplaceAll(text, `\`, `\\`)
		esc = strings.ReplaceAll(esc, "(", `\(`)
		esc = strings.ReplaceAll(esc, ")", `\)`)
		stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", esc)
		objs = append(objs, []byte(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>", contentObjNums[i], fontNum)))
		objs = append(objs, []byte(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream)))
	}
	objs = append(objs, []byte("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"))

	var out strings.Builder
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, 0, len(objs)+1)
	for i, body := range objs {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xrefAt := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n", len(objs)+1)
	out.WriteString("0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefAt)
	return []byte(out.String())
}

func TestExtractPDFTextTwoPages(t *testing.T) {
	data := makeTextPDF("Hello arken page one", "Second page extraction check")
	text, pages, err := extractPDFText(context.Background(), data, fetchMaxChars)
	if err != nil {
		t.Fatalf("extraction failed: %v", err)
	}
	if pages != 2 {
		t.Fatalf("want 2 pages, got %d", pages)
	}
	for _, want := range []string{"Hello arken page one", "Second page extraction check", "--- page 1/2 ---", "--- page 2/2 ---"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func TestExtractPDFTextSinglePageHasNoMarker(t *testing.T) {
	data := makeTextPDF("Lone page content")
	text, pages, err := extractPDFText(context.Background(), data, fetchMaxChars)
	if err != nil {
		t.Fatalf("extraction failed: %v", err)
	}
	if pages != 1 {
		t.Fatalf("want 1 page, got %d", pages)
	}
	if !strings.Contains(text, "Lone page content") {
		t.Fatalf("content lost:\n%s", text)
	}
	if strings.Contains(text, "--- page") {
		t.Fatalf("single-page output must not carry page markers:\n%s", text)
	}
}

func TestExtractPDFTextStopsAtCharCap(t *testing.T) {
	data := makeTextPDF("alpha "+strings.Repeat("word ", 500), "beta "+strings.Repeat("word ", 500))
	text, _, err := extractPDFText(context.Background(), data, 1024)
	if err != nil {
		t.Fatalf("extraction failed: %v", err)
	}
	if !strings.Contains(text, "alpha") {
		t.Fatalf("first page must be kept:\n%.200s", text)
	}
	if strings.Contains(text, "beta") {
		t.Fatalf("second page must be cut by the char cap")
	}
}

func TestExtractPDFTextRejectsGarbage(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":   {},
		"garbage": []byte("this is not a pdf at all"),
		"minimal": testPDFBytes, // catalog-only stub with no text or xref
	} {
		text, _, err := extractPDFText(context.Background(), data, fetchMaxChars)
		if err == nil && strings.TrimSpace(text) != "" {
			t.Fatalf("%s: expected an error or empty text, got %q", name, text)
		}
	}
}

func TestPDFResponseDistinguishesExtractedTextFromSavedFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"text", makeTextPDF("PDF_READY_TO_READ"), "PDF_READY_TO_READ"},
		{"capped", makeTextPDF(strings.Repeat("word ", 1000)), "[page truncated at 1024 characters"},
		{"empty", makeTextPDF(""), "returned no embedded text"},
		{"invalid", []byte("not a PDF"), "extraction failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := pdfTestDir(t)
			w := newWebsearch("", "", "", false)
			u, _ := url.Parse("https://example.org/paper.pdf")
			out, err := w.servePDF(context.Background(), "paper", u, u, tc.data, false, "application/pdf", 1024)
			if err != nil {
				t.Fatal(err)
			}
			success := tc.name == "text" || tc.name == "capped"
			header := "[No PDF text was extracted.]"
			if success {
				header = "[Extracted PDF text follows."
			}
			if !strings.HasPrefix(out, header) || !strings.Contains(out, tc.want) {
				t.Fatalf("ambiguous PDF response: %s", out)
			}
			for _, obsolete := range []string{"pdftotext", "pdfinfo", "research mode must be OFF", "Suggested next steps"} {
				if strings.Contains(out, obsolete) {
					t.Fatalf("obsolete conversion tutorial %q in %s", obsolete, out)
				}
			}
			entries, err := os.ReadDir(filepath.Join(dir, "webcache"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("original PDF missing: %v, %v", entries, err)
			}
			saved, err := os.ReadFile(filepath.Join(dir, "webcache", entries[0].Name()))
			if err != nil || string(saved) != string(tc.data) {
				t.Fatal("saved download differs from original")
			}
			if _, cached := w.fetchCache["paper"]; cached != success {
				t.Fatal("only successful extraction should be cached")
			}
		})
	}
}

func TestWebFetchPDFReturnsExtractedText(t *testing.T) {
	data := makeTextPDF("Hello arken page one", "Second page extraction check")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	dir := pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Hello arken page one",
		"Second page extraction check",
		"Document: 2 page(s).",
		"Original PDF saved to",
		"webcache",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "does not read PDF text itself") {
		t.Fatalf("hybrid output must not carry the save-only wording:\n%s", out)
	}
	entries, rerr := os.ReadDir(filepath.Join(dir, "webcache"))
	if rerr != nil || len(entries) != 1 {
		t.Fatalf("the full file must still be saved, got %v, err %v", entries, rerr)
	}
}

func TestWebFetchPDFCachesExtractedText(t *testing.T) {
	hits := 0
	data := makeTextPDF("Cached pdf content marker")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	first, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/paper.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("repeat fetch must come from cache:\n%s\n---\n%s", first, second)
	}
	if hits != 1 {
		t.Fatalf("extracted text must be cached: hits=%d", hits)
	}
}

func TestWebFetchPDFWithoutTextFallsBackToSave(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(testPDFBytes)
	}))
	t.Cleanup(srv.Close)
	dir := pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/scan.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Saved PDF", "webcache", ".pdf", "No PDF text was extracted"} {
		if !strings.Contains(out, want) {
			t.Fatalf("fallback must keep the save-only guidance (%q):\n%s", want, out)
		}
	}
	if !strings.Contains(out, "returned no embedded text") && !strings.Contains(out, "extraction failed") {
		t.Fatalf("fallback must say why extraction did not produce text:\n%s", out)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "webcache")); len(entries) != 1 {
		t.Fatalf("fallback must still save the file: %v", entries)
	}
}

func TestWebFetchPDFRespectsMaxCharsOverride(t *testing.T) {
	data := makeTextPDF("Long content page " + strings.Repeat("word ", 2000))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	pdfTestDir(t)

	tool, stop := NewWebsearchTool("", "", "", true)
	defer stop()
	out, err := searchCall(t, tool, map[string]any{"url": srv.URL + "/long.pdf", "max_chars": 2048})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[page truncated at 2048 characters") {
		t.Fatalf("override must cap extracted text:\n%.400s", out)
	}
	if !strings.Contains(out, "[Extracted PDF text follows.") {
		t.Fatalf("capped output must stay on the hybrid path:\n%.400s", out)
	}
}
