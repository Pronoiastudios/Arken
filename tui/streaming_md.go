package tui

import (
	"charm.land/glamour/v2"
)

// streamMD caches one complete source revision. Markdown references can affect
// earlier paragraphs, so a changed source is always rendered in full.

func newStreamMD(renderer *glamour.TermRenderer) *streamMD {
	return &streamMD{renderer: renderer}
}

type streamMD struct {
	renderer  *glamour.TermRenderer
	stable    string
	rawStable string
}

// Render returns the full rendered markdown for src using the cache. All
// leading/trailing pad lines are dropped: block spacing is owned by the transcript,
// never by the renderer.
func (s *streamMD) Render(src string) string {
	if s.renderer == nil {
		return src
	}
	if src == s.rawStable {
		return s.stable
	}
	return s.fullRender(src)
}

func (s *streamMD) fullRender(src string) string {
	out, err := s.renderer.Render(src)
	if err != nil {
		return src
	}
	s.rawStable, s.stable = src, trimBlockEdges(stripLayoutMarks(out))
	return s.stable
}

func (s *streamMD) resetWid() {
	s.stable = ""
	s.rawStable = ""
}
