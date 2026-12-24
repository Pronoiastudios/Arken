# Arken's local Glamour patches

Runtime sources are copied from `charm.land/glamour/v2 v2.0.0` (MIT; see
LICENSE). The root `go.mod` uses this directory only for Arken. This is not
an upstream checkout. Unmodified source files retain their upstream contents.

Local changes:

- Reserve the full display width of each indentation token when wrapping.
  Otherwise a two-cell quote prefix can wrap away from a long word and
  break selection across rows.
- Render unlabelled or unknown-language code blocks as plain text instead of
  guessing a programming language. Explicit known language labels retain syntax
  highlighting. This prevents commit lists from becoming GDScript with error
  backgrounds on arrows and other ordinary report characters.
- Forward indentation and padding text by line rather than by rune, and omit
  the unused outer margin wrap writer. ANSI state still follows every byte,
  including sequences or UTF-8 characters split across writes. Similar line
  batching is present in upstream's unreleased `main`; Arken also avoids
  retaining a width-measurement buffer when no padding is needed.
- `WithCompactPadding` lets Arken omit right padding that has no visible
  background, underline, strikethrough or inverse styling. Wrapping widths,
  indentation, paragraph boundaries, and visible backgrounds are retained.
  Upstream's default repeatedly styles each otherwise invisible padding cell;
  many short paragraphs amplify a few hundred KB into tens of MB of ANSI and
  several GB of temporary allocations per render. Default library behavior is
  unchanged unless the option is enabled.
- Close `IndentWriter`'s wrap writer before its downstream writer. Otherwise
  flushing a final style/link reset writes through a parser already returned to
  the pool. This is the same ordering fix shipped upstream in v2.0.1:
  https://github.com/charmbracelet/glamour/pull/575

Arken's rendering, selection, hyperlink and terminal probes cover the local
option. Recheck these patches when changing the upstream version; do not edit
the shared Go module cache.
