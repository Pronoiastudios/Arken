# Arken's local Ultraviolet patches

The root package runtime files come from
`github.com/charmbracelet/ultraviolet v0.0.0-20260205113103-524a6607adb8`.
The original MIT licence is in [LICENSE](LICENSE).

Arken preserves a literal U+FFFD in typed and bracketed input. Go's
`utf8.DecodeRune` returns the same rune for malformed input with a size of
one byte. Only that one-byte case should take the invalid-input path.

- `decoder.go` accepts a valid three-byte U+FFFD as a key.
- `terminal_reader.go` retains it when assembling a bracketed paste.

In `terminal_renderer.go`, `clearBottom` checks the full new row width
before clearing it. After a split pane grows, the spend line can sit
entirely to the right of the old screen.

When updating the dependency, run `scripts/viewport_probe.py --tui-audit`
before removing the local replacement. It checks the exact text delivered
to a fake provider and the permission dialog footer after a resize.
