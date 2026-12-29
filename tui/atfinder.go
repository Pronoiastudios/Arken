package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"harness/tools"

	tea "charm.land/bubbletea/v2"
)

const atMaxShown = 10

type atFinder struct {
	query   string
	items   []string // filtered relative paths
	cursor  int
	tooLong bool
}

type atState struct {
	active     bool
	finder     atFinder
	files      []string
	scan       *atScan
	incomplete bool
	blocked    bool
}

func (m mainScreen) atOpen() (mainScreen, tea.Cmd) {
	scan := &atScan{root: filepath.Clean(m.cwd), dirs: []string{""}}
	m.at = atState{active: true, scan: scan}
	return m, scan.next
}

// Only the outstanding command touches the directory queue. The UI uses
// the scan pointer to discard late batches after closing or reopening @.
type atScan struct {
	browse  bool // show navigable folders alongside regular files
	shallow bool
	root    string
	dirs    []string
	dir     string
	entries []os.DirEntry
}

type atBatchMsg struct {
	scan             *atScan
	files            []string
	done, incomplete bool
	blocked          bool
}

func (b *atBatchMsg) skip(path string) bool {
	check := tools.CheckPath(path)
	if check.Err != nil {
		b.incomplete = true
	}
	return check.Blocked()
}

// Visit folders breadth-first, so files beside the user appear before
// descendants. Yield between batches even in a tree of empty directories.
func (s *atScan) next() tea.Msg {
	batch := atBatchMsg{scan: s}
	for budget := 512; budget > 0; budget-- {
		if len(s.entries) == 0 {
			if len(s.dirs) == 0 {
				break
			}
			s.dir, s.dirs = s.dirs[0], s.dirs[1:]
			path := filepath.Join(s.root, s.dir)
			if batch.skip(path) {
				if s.dir == "" {
					batch.incomplete, batch.blocked = true, true
				}
				continue
			}
			stat := os.Lstat
			if s.browse && s.dir == "" {
				// Only the explicitly opened folder may be a directory link.
				stat = os.Stat
			}
			info, err := stat(path)
			if err != nil || !info.IsDir() {
				batch.incomplete = true
				continue
			}
			s.entries, err = os.ReadDir(path)
			if err != nil {
				batch.incomplete = true
			}
			continue
		}

		d := s.entries[0]
		s.entries = s.entries[1:]
		rel := filepath.Join(s.dir, d.Name())
		if d.IsDir() {
			if !tools.DefaultSkippedDir(d.Name()) {
				if s.browse {
					if batch.skip(filepath.Join(s.root, rel)) {
						continue
					}
					batch.files = append(batch.files, filepath.ToSlash(rel)+"/")
				}
				if !s.shallow {
					s.dirs = append(s.dirs, rel)
				}
			}
			continue
		}
		path := filepath.Join(s.root, rel)
		if batch.skip(path) {
			continue
		}
		if d.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if s.browse && info.IsDir() && !tools.DefaultSkippedDir(d.Name()) {
				// Offer navigation, but never queue the link for traversal.
				batch.files = append(batch.files, filepath.ToSlash(rel)+"/")
			}
			if !info.Mode().IsRegular() {
				continue
			}
		} else if !d.Type().IsRegular() {
			continue
		}
		batch.files = append(batch.files, filepath.ToSlash(rel))
	}
	batch.done = len(s.entries) == 0 && len(s.dirs) == 0
	return batch
}

func (m mainScreen) atBatch(batch atBatchMsg) (mainScreen, tea.Cmd) {
	if m.at.scan != batch.scan {
		return m, nil
	}
	cmd := m.at.receive(batch)
	return m, cmd
}

func (state *atState) receive(batch atBatchMsg) tea.Cmd {
	state.incomplete = state.incomplete || batch.incomplete
	state.blocked = state.blocked || batch.blocked
	state.files = append(state.files, batch.files...)
	state.finder.addMatches(batch.files)
	if batch.done {
		state.scan = nil
		return nil
	}
	return batch.scan.next
}

func (m mainScreen) atRows() int {
	return pickerRowLimit(m.height, 13, atMaxShown)
}

func (m mainScreen) atKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	f := &m.at.finder
	n := len(f.items)
	f.tooLong = false
	switch msg.String() {
	case "esc":
		m.at = atState{}
	case "backspace":
		if r := []rune(f.query); len(r) > 0 {
			f.query = string(r[:len(r)-1])
			f.apply(m.at.files)
		} else {
			m.at = atState{}
		}
	case "up", "down":
		if n > 0 {
			delta := 1
			if msg.Code == tea.KeyUp {
				delta = -1
			}
			f.cursor = (f.cursor + n + delta) % n
		}
	case "pgup":
		f.cursor = max(0, f.cursor-m.atRows())
	case "pgdown":
		f.cursor = max(0, min(n-1, f.cursor+m.atRows()))
	case "home":
		f.cursor = 0
	case "end":
		f.cursor = max(0, n-1)
	case "enter", "tab":
		if n > 0 {
			path := f.items[f.cursor]
			if strings.HasPrefix(path, ":") || strings.ContainsFunc(path, func(r rune) bool {
				return unicode.IsSpace(r) || unicode.IsControl(r) || r == utf8.RuneError || r == '"' || r == '\\'
			}) {
				path = strings.ReplaceAll(strconv.Quote(path), "\uFFFD", `\uFFFD`)
			}
			// Check the whole path before closing the finder.
			value := path + " "
			if limit := m.input.CharLimit; limit > 0 && utf8.RuneCountInString(value) > limit-m.input.Length() {
				f.tooLong = true
				return m, nil
			}
			m.at = atState{}
			return m.updateEditor(tea.PasteMsg{Content: value}, false)
		}
	default:
		if value := printableKey(msg); value != "" {
			f.narrow(value)
		}
	}
	return m, nil
}

// Appending text can only narrow the current substring matches. Backspace
// needs the full list, but normal typing needn't revisit excluded paths.
func (f *atFinder) narrow(value string) {
	f.query += value
	f.apply(f.items)
}

func (f *atFinder) apply(files []string) {
	f.tooLong = false
	f.items = f.items[:0]
	f.cursor = 0
	f.addMatches(files)
}

// Appending matches never moves the current selection as results arrive.
func (f *atFinder) addMatches(files []string) {
	q := strings.ToLower(strings.TrimSpace(f.query))
	for _, p := range files {
		if q == "" || strings.Contains(strings.ToLower(p), q) {
			f.items = append(f.items, p)
		}
	}
}

func (m mainScreen) renderAt() string {
	pathWidth := min(max(1, m.width-12), 68)
	query := "@" + pickerPathText(m.at.finder.query)
	rows := []string{popupHeader("Reference"), "", text.Render(visibleTail(query, pathWidth+2)), ""}
	items := m.at.finder.items
	if len(items) == 0 && m.at.scan == nil && !m.at.incomplete {
		rows = append(rows, dim.Render("no files match"))
	}
	shown := m.atRows()
	start := max(0, m.at.finder.cursor-shown+1)
	// Picker paths: same family width as the other pickers; cap so wide
	// terminals keep a tight centered list.
	for i := start; i < min(len(items), start+shown); i++ {
		p := visibleTail(pickerPathText(items[i]), pathWidth)
		mark := "  "
		label := text.Render(p)
		if i == m.at.finder.cursor {
			mark = "› "
			label = accent.Render(p)
		}
		rows = append(rows, mark+label)
	}
	var status []string
	if len(items) > shown {
		status = append(status, strconv.Itoa(m.at.finder.cursor+1)+" / "+strconv.Itoa(len(items)))
	}
	if m.at.scan != nil {
		status = append(status, "searching…")
	} else if m.at.blocked {
		status = append(status, "search unavailable · check folder and protected paths")
	} else if m.at.incomplete {
		status = append(status, "search incomplete · some paths unavailable")
	}
	if m.at.finder.tooLong {
		rows = append(rows, amber.Render("File path won't fit in this draft"))
	} else if len(status) > 0 {
		rows = append(rows, dim.Render(strings.Join(status, " · ")))
	}
	rows = append(rows, "", renderHint("type to narrow · ↑↓ move · enter insert · esc close", "↑↓", "enter", "esc"))
	return lipglossJoinVertical(rows...)
}

// A filename may contain newlines. Keep each choice on one physical row
// while leaving the underlying path untouched for navigation or insertion.
func pickerPathText(path string) string {
	return strings.ReplaceAll(permissionText(path), "\n", `\n`)
}
