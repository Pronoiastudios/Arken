package tools

import "unicode/utf8"

// BytePrefix caps UTF-8 text without including an incomplete final rune.
// The input itself may end mid-rune when a streaming buffer filled up.
func BytePrefix[T string | []byte](s T, limit int) T {
	s = s[:min(limit, len(s))]
	if len(s) == 0 {
		return s
	}
	i := len(s) - 1
	for i > 0 && !utf8.RuneStart(s[i]) && len(s)-i < utf8.UTFMax {
		i--
	}
	if !utf8.FullRuneInString(string(s[i:])) {
		return s[:i]
	}
	return s
}

// Grep matches and ambiguous edits show the same verbatim line preview.
func matchPreview[T string | []byte](line T) string {
	if len(line) <= grepMaxLineLen {
		return string(line)
	}
	return string(BytePrefix(line, grepMaxLineLen)) + " [...line truncated]"
}
