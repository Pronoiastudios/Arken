package tui

import (
	"regexp"
	"strings"
	"testing"

	"charm.land/glamour/v2"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

func TestStreamMDCompleteRevisionCache(t *testing.T) {
	r, err := glamour.NewTermRenderer(glamour.WithStandardStyle("dark"))
	if err != nil {
		t.Fatal(err)
	}
	md := newStreamMD(r)

	a := "first paragraph\n\nsecond "
	ra := stripANSI(md.Render(a))
	if !strings.Contains(ra, "first paragraph") || !strings.Contains(ra, "second") {
		t.Fatalf("missing rendered text: %q", ra)
	}
	b := a + "paragraph"
	rb := stripANSI(md.Render(b))
	if !strings.Contains(rb, "second paragraph") {
		t.Fatalf("continuation lost text: %q", rb)
	}
	cached := len(md.rawStable)
	d := b + "\n\nthird paragraph"
	_ = md.Render(d)
	if len(md.rawStable) <= cached {
		t.Fatalf("complete revision cache did not advance: %d -> %d", cached, len(md.rawStable))
	}
	c := "completely different"
	rc := stripANSI(md.Render(c))
	if !strings.Contains(rc, "completely different") {
		t.Fatalf("reset render failed: %q", rc)
	}
	md.resetWid()
	rb2 := stripANSI(md.Render(b))
	if !strings.Contains(rb2, "second paragraph") {
		t.Fatalf("after width reset the render is incomplete: %q", rb2)
	}
}

func TestStreamMDCodeFenceContinuation(t *testing.T) {
	r, err := glamour.NewTermRenderer(glamour.WithStandardStyle("dark"), glamour.WithWordWrap(60))
	if err != nil {
		t.Fatal(err)
	}
	md := newStreamMD(r)

	src := "here is the code:\n\n```go\nflag.Bool"
	out := stripANSI(md.Render(src))
	if !strings.Contains(out, "flag.Bool") {
		t.Fatalf("open-fence render dropped the trailing code: %q", out)
	}
}
