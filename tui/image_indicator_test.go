package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"harness/agent"
	"harness/session"
)

func TestImageIndicatorFromStoredMessage(t *testing.T) {
	for _, tc := range []struct {
		images []string
		want   string
	}{
		{[]string{"/synthetic/one.png"}, "1 image attached"},
		{[]string{"/synthetic/one.png", "/synthetic/two.png"}, "2 images attached"},
	} {
		tr := &session.Transcript{Entries: []session.Entry{{Type: session.EntryMessage, ID: "user", Message: &session.MessagePayload{Role: "user", Text: "Look at this", Images: tc.images}}}, LeafID: "user", HasLeaf: true}
		root, _, _ := routedMain(t)
		items := buildItems(tr)
		got := ansi.Strip(root.main.renderItem(items[0]))
		if !strings.Contains(got, tc.want) {
			t.Fatalf("stored image message silently renders: %q", got)
		}
		if items[0].text != "Look at this" || tr.Entries[0].Message.Text != "Look at this" {
			t.Fatal("display metadata changed user text")
		}
	}
}

func TestImageIndicatorLiveTurnAndNextPlainMessage(t *testing.T) {
	root, _, _ := routedMain(t)
	m := root.main
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnStarted, TurnID: "image-turn", MessageID: "image-turn", Text: "Look", ImageCount: 2})
	got := ansi.Strip(m.renderBody())
	if !strings.Contains(got, "2 images attached") {
		t.Fatalf("live turn lost attachments: %q", got)
	}
	// A history refresh must not duplicate the live message or its indicator.
	m.items = []item{{id: "image-turn", messageID: "image-turn", kind: kindUser, text: "Look", imageCount: 2}}
	if got := ansi.Strip(m.renderBody()); strings.Count(got, "2 images attached") != 1 {
		t.Fatalf("history/live duplication: %q", got)
	}
	m.items = nil
	m, _ = m.handleEvent(agent.Event{Kind: agent.EventTurnStarted, TurnID: "plain-turn", MessageID: "plain-turn", Text: "Next"})
	if got := ansi.Strip(m.renderBody()); strings.Contains(got, "image") {
		t.Fatalf("plain message inherited previous attachments: %q", got)
	}
}

func TestImageIndicatorFitsMessageAtSupportedWidths(t *testing.T) {
	root, _, _ := routedMain(t)
	for _, width := range []int{55, 80, 100} {
		m := root.main
		m.resize(width, 24)
		got := ansi.Strip(m.renderItem(item{kind: kindUser, text: "A picture", imageCount: 1}))
		if !strings.Contains(got, "1 image attached") || lipgloss.Width(got) > m.vp.Width() {
			t.Fatalf("indicator does not fit %d: %q", width, got)
		}
	}
}
