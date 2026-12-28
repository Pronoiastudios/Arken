# Arken's local Ultraviolet patch

The root package runtime files come from
`github.com/charmbracelet/ultraviolet v0.0.0-20260205113103-524a6607adb8`.
The original MIT licence is in [LICENSE](LICENSE).

Arken preserves a literal U+FFFD in typed and bracketed input. Go's
`utf8.DecodeRune` returns the same rune for malformed input with a size of
one byte. Only that one-byte case should take the invalid-input path.

- `decoder.go` accepts a valid three-byte U+FFFD as a key.
- `terminal_reader.go` retains it when assembling a bracketed paste.

When updating the dependency, check both paths before removing the local
replacement. The launcher probe `scripts/viewport_probe.py --tui-audit`
checks the exact text delivered to a fake provider.
