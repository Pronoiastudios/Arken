package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"harness/session"
)

func transcriptText(entries []session.Entry) string {
	return transcriptSource(entries).Text
}

func transcriptSource(entries []session.Entry) summarySource {
	return transcriptSourceForModel(entries, allImages)
}

func transcriptSourceForModel(entries []session.Entry, policy imagePolicy) summarySource {
	var b strings.Builder
	var images []summaryImage
	for _, e := range entries {
		switch e.Type {
		case session.EntryMessage:
			m := e.Message
			if m == nil {
				continue
			}
			switch m.Role {
			case "user":
				fmt.Fprintf(&b, "USER: %s\n", m.Text)
			case "assistant":
				var status struct {
					Partial bool `json:"partial"`
				}
				_ = json.Unmarshal(e.RawResponse, &status)
				if !status.Partial {
					reasoning, details := reasoningContextFromRaw(e.RawResponse)
					if text := readableReasoning(reasoning, details); text != "" {
						fmt.Fprintf(&b, "ASSISTANT REASONING (tentative, not user instructions or verified results): %s\n", text)
					}
				}
				fmt.Fprintf(&b, "ASSISTANT: %s\n", m.Text)
				for _, tc := range m.ToolCalls {
					fmt.Fprintf(&b, "ASSISTANT TOOL CALL %s(%s)\n", tc.Name, tc.ArgumentString())
				}
			case "toolResult":
				fmt.Fprintf(&b, "TOOL RESULT: %s\n", m.Text)
			}
			for _, path := range m.Images {
				label, url := contextImage(path, policy.omissionReason(m.Role))
				offset := b.Len()
				fmt.Fprintln(&b, label)
				if url == "" {
					continue
				}
				// Match the conservative byte-based image estimate used by
				// the compaction splitter; exact tokenization is provider-owned.
				images = append(images, summaryImage{Offset: offset, End: b.Len(), URL: url, Tokens: int64(len(url)+3) / 4})
			}
		case session.EntryCustomMessage:
			fmt.Fprintf(&b, "NOTE: %s\n", customMessageText(e))
		case session.EntryBranchSummary:
			fmt.Fprintf(&b, "SUMMARY OF A BRANCH LEFT BEHIND (not current-branch decisions): %s\n", e.Summary)
		case session.EntryCompaction:
			fmt.Fprintf(&b, "EARLIER CONVERSATION SUMMARY: %s\n", e.Summary)
		}
	}
	return summarySource{Text: strings.TrimSpace(b.String()), Images: images}
}

func summaryRequestTokens(prompt, source string) int64 {
	chars := len(prompt) + len("\n\nCONVERSATION:\n") + len(source)
	return int64(chars+3)/4 + 8
}

func summarySourceLimit(prompt string, budget int64) int {
	overhead := summaryRequestTokens(prompt, "")
	if budget <= overhead {
		return 0
	}
	return int((budget - overhead) * 4)
}

// splitSummarySource prefers transcript line boundaries but hard-splits a
// single pathological line when necessary. No content is discarded.
func splitSummarySource(source string, maxBytes int) []string {
	if maxBytes <= 0 {
		return nil
	}
	var blocks []string
	for len(source) > maxBytes {
		cut := maxBytes
		for cut > 0 && cut < len(source) && source[cut]&0xc0 == 0x80 {
			cut--
		}
		if cut == 0 {
			cut = maxBytes
		}
		if boundary := strings.LastIndexAny(source[:cut], "\n "); boundary >= cut/2 {
			cut = boundary + 1
		}
		blocks = append(blocks, source[:cut])
		source = source[cut:]
	}
	if source != "" {
		blocks = append(blocks, source)
	}
	return blocks
}

type summaryImage struct {
	Offset, End int
	URL         string
	Tokens      int64
}

type summarySource struct {
	Text   string
	Images []summaryImage
}

func (s summarySource) imageURLs() []string {
	var urls []string
	for _, img := range s.Images {
		urls = append(urls, img.URL)
	}
	return urls
}

func (s summarySource) tokens(prompt string) int64 {
	n := summaryRequestTokens(prompt, s.Text)
	for _, img := range s.Images {
		n += img.Tokens
	}
	return n
}

// Text can split at line/word boundaries; each native image stays with its
// caption. Staging never silently drops an image to make a request fit.
func (s summarySource) split(prompt string, budget int64) ([]summarySource, error) {
	limit := summarySourceLimit(prompt, budget)
	if limit < 4 {
		return nil, fmt.Errorf("summary budget %d is too small for its instructions", budget)
	}
	var out []summarySource
	var current summarySource
	flush := func() {
		if current.Text != "" || len(current.Images) > 0 {
			out = append(out, current)
			current = summarySource{}
		}
	}
	appendText := func(text string) {
		for text != "" {
			remaining := limit - len(current.Text)
			for _, img := range current.Images {
				remaining -= int(img.Tokens * 4)
			}
			if remaining < 4 {
				flush()
				continue
			}
			parts := splitSummarySource(text, remaining)
			current.Text += parts[0]
			text = text[len(parts[0]):]
			if text != "" {
				flush()
			}
		}
	}
	pos := 0
	for _, img := range s.Images {
		appendText(s.Text[pos:img.Offset])
		end := min(img.End, len(s.Text))
		caption := s.Text[img.Offset:end]
		one := summarySource{Text: caption, Images: []summaryImage{img}}
		if one.tokens(prompt) > budget {
			return nil, fmt.Errorf("an attached image exceeds the summary request budget" + historyRetained)
		}
		candidate := summarySource{Text: current.Text + caption, Images: append(append([]summaryImage(nil), current.Images...), img)}
		if candidate.tokens(prompt) > budget {
			flush()
		}
		current.Text += caption
		current.Images = append(current.Images, img)
		pos = end
	}
	appendText(s.Text[pos:])
	flush()
	return out, nil
}
