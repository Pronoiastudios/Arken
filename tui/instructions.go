package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"harness/agent"
	"harness/tools"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type instructionPicker struct {
	before               agent.InstructionChoices
	files, library       []string
	checked              map[string]bool
	find                 atState
	dir, home            string
	preview, previewPath string
	offset               int
	confirm, err         string
}

func runInstructions(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	choices, err := m.svc.A.InstructionChoices(m.sessID)
	if err != nil {
		m.setNotice(err.Error())
		return m, nil
	}
	home := userHome()
	p := &instructionPicker{before: choices, library: slices.Clone(choices.Library), checked: make(map[string]bool), home: home}
	// Keep the configured default available after switching it off.
	if path := m.cfg.InstructionsFile; path != "" && !slices.Contains(p.library, path) && slices.Contains(choices.Active.Paths, path) {
		p.library = append(p.library, path)
	}
	for _, path := range choices.Active.Paths {
		p.checked[path] = true
		p.files = append(p.files, path)
	}
	for _, path := range choices.Library {
		if !slices.Contains(p.files, path) {
			p.files = append(p.files, path)
		}
	}
	p.filter("")
	m.clearSelection()
	m.ip = p
	return m, nil
}

func (p *instructionPicker) active() []string {
	var paths []string
	for _, path := range p.files {
		if p.checked[path] {
			paths = append(paths, path)
		}
	}
	return paths
}

func (p *instructionPicker) short(path string) string {
	if p.home != "" && (path == p.home || strings.HasPrefix(path, p.home+"/")) {
		return "~" + strings.TrimPrefix(path, p.home)
	}
	return path
}

func (p *instructionPicker) browse(dir, query string) tea.Cmd {
	if tools.CheckPath(dir).Blocked() {
		p.err = "protected folder"
		return nil
	}
	p.dir = dir
	p.find = atState{}
	return p.filter(query)
}

func (p *instructionPicker) filter(query string) tea.Cmd {
	p.err = ""
	f := &p.find.finder
	old := f.query
	f.query = query
	if strings.HasPrefix(query, "~/") && p.home == "" {
		p.find = atState{finder: atFinder{query: query}}
		p.err = "Home directory unavailable · use an absolute path"
		return nil
	}
	if p.dir == "" {
		if strings.HasPrefix(query, "~/") {
			f.query = strings.TrimSuffix(p.home, "/") + query[1:]
		}
		f.apply(p.files)
		f.query = query
		f.items = append(f.items, "") // Add file
		return nil
	}
	if p.directPath() != "" {
		p.find = atState{finder: atFinder{query: query, items: []string{p.directPath()}}}
		return nil
	}
	// Only descend into subfolders when there is a search term.
	if (query == "") != (old == "") || (p.find.files == nil && p.find.scan == nil) {
		scan := &atScan{root: p.dir, dirs: []string{""}, browse: true, shallow: query == ""}
		p.find = atState{scan: scan, finder: atFinder{query: query}}
		return scan.next
	}
	f.apply(p.find.files)
	return nil
}

func (p *instructionPicker) directPath() string {
	q := p.find.finder.query
	if p.home != "" && strings.HasPrefix(q, "~/") {
		return filepath.Join(p.home, q[2:])
	}
	if filepath.IsAbs(q) {
		return filepath.Clean(q)
	}
	if strings.HasPrefix(q, "../") || strings.HasPrefix(q, "./") {
		return filepath.Join(p.dir, q)
	}
	return ""
}

func (p *instructionPicker) selected() string {
	f := p.find.finder
	if f.cursor >= len(f.items) {
		return ""
	}
	path := f.items[f.cursor]
	if p.dir != "" && !filepath.IsAbs(path) {
		return filepath.Join(p.dir, path)
	}
	return path
}

func (p *instructionPicker) choose(path string, preview bool) tea.Cmd {
	if path == "" {
		return nil
	}
	if tools.CheckPath(path).Blocked() {
		p.err = "protected path"
		return nil
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		if preview {
			return nil
		}
		return p.browse(path, "")
	}
	if preview {
		content, err := p.before.Preview(path)
		if err != nil {
			p.err = err.Error()
			return nil
		}
		p.preview = permissionText(strings.ReplaceAll(content, "\r\n", "\n"))
		p.previewPath = path
		p.offset = 0
		return nil
	}
	if _, err := agent.ReadInstruction(path); err != nil {
		p.err = err.Error()
		return nil
	}
	if !slices.Contains(p.library, path) {
		p.library = append(p.library, path)
	}
	if !slices.Contains(p.files, path) {
		p.files = append(p.files, path)
	}
	p.checked[path] = true
	p.dir = ""
	p.find = atState{}
	p.filter("")
	p.find.finder.cursor = slices.Index(p.files, path)
	return nil
}

func (m mainScreen) applyInstructions() (mainScreen, tea.Cmd) {
	p := m.ip
	if m.streaming || m.svc.IsAnyBusy() {
		p.confirm = ""
		p.err = busyErr
		return m, nil
	}
	paths := p.active()
	warning, err := m.svc.A.ApplyInstructions(m.sessID, p.before, paths, p.library, p.confirm)
	p.confirm = warning
	if err != nil {
		p.err = err.Error()
		return m, nil
	}
	if warning == "" {
		m.ip = nil
		switch len(paths) {
		case 0:
			m.setTransient("(instructions · built-in only)")
		case 1:
			m.setTransient("(instructions · built-in + 1 file)")
		default:
			m.setTransient(fmt.Sprintf("(instructions · built-in + %d files)", len(paths)))
		}
	}
	return m, nil
}

func (m mainScreen) instructionKey(msg tea.KeyPressMsg) (mainScreen, tea.Cmd) {
	p := m.ip
	key := msg.String()
	if p.confirm != "" {
		switch key {
		case "esc":
			m.ip = nil
		case "enter":
			return m.applyInstructions()
		}
		return m, nil
	}
	if p.preview != "" {
		page, lines := p.previewRows(m.width, m.height)
		switch key {
		case "esc", "tab":
			p.preview = ""
		default:
			p.offset = instructionMove(key, p.offset, max(1, len(lines)-page+1), page)
		}
		return m, nil
	}
	f := &p.find.finder
	if p.home == "" && strings.HasPrefix(f.query, "~/") {
		switch key {
		case "esc", "backspace":
		default:
			return m, p.filter(f.query + printableKey(msg))
		}
	}
	p.err = ""
	path := p.selected()
	switch key {
	case "esc":
		if p.dir == "" {
			m.ip = nil
		} else {
			p.dir = ""
			p.find = atState{}
			p.filter("")
		}
	case "up", "down", "home", "end", "pgup", "pgdown":
		f.cursor = instructionMove(key, f.cursor, len(f.items), pickerRowLimit(m.height, 11, 10))
	case "backspace":
		if r := []rune(f.query); len(r) > 0 {
			return m, p.filter(string(r[:len(r)-1]))
		}
		if p.dir != "" {
			return m, p.browse(filepath.Dir(p.dir), "")
		}
	case "left":
		if p.dir != "" {
			return m, p.browse(filepath.Dir(p.dir), "")
		}
	case "tab":
		return m, p.choose(path, true)
	case "delete":
		if path != "" && p.dir == "" {
			delete(p.checked, path)
			forget := func(item string) bool { return item == path }
			p.files = slices.DeleteFunc(p.files, forget)
			p.library = slices.DeleteFunc(p.library, forget)
			p.filter(f.query)
		}
	case "ctrl+s":
		if p.dir == "" {
			return m.applyInstructions()
		}
	case "enter", "right":
		if p.dir != "" {
			return m, p.choose(path, false)
		}
		if path == "" {
			return m, p.browse(m.cwd, f.query)
		}
		if key == "enter" {
			return m.applyInstructions()
		}
	default:
		if msg.Code == tea.KeySpace && p.dir == "" {
			if path == "" {
				return m, p.browse(m.cwd, f.query)
			}
			p.checked[path] = !p.checked[path]
		} else if value := printableKey(msg); value != "" {
			return m, p.filter(f.query + value)
		}
	}
	return m, nil
}

func instructionMove(key string, cur, n, page int) int {
	switch key {
	case "up":
		cur--
	case "down":
		cur++
	case "pgup":
		cur -= page
	case "pgdown":
		cur += page
	case "home":
		cur = 0
	case "end":
		cur = n - 1
	}
	return clampInt(cur, 0, max(0, n-1))
}

func (p *instructionPicker) previewRows(width, height int) (int, []string) {
	w := max(1, min(72, width-6))
	lines := strings.Split(ansi.Hardwrap(p.preview, w, true), "\n")
	return max(1, height-8), lines
}

func (p *instructionPicker) view(width, height int) string {
	w := max(1, min(72, width-6))
	if p.confirm != "" {
		return lipglossJoinVertical(popupHeader("Change active instructions?"), "",
			text.Render("This may invalidate the prompt cache and"),
			text.Render("increase the cost of the next request."), "",
			renderHint("enter apply · esc cancel", "enter", "esc"))
	}
	if p.preview != "" {
		page, lines := p.previewRows(width, height)
		start := min(p.offset, max(0, len(lines)-page))
		return lipglossJoinVertical(popupHeader("Preview"), dim.Render(visibleTail(pickerPathText(p.short(p.previewPath)), w)), "",
			text.Render(strings.Join(lines[start:min(len(lines), start+page)], "\n")), "",
			renderHint("↑↓ scroll · pgup/pgdown page · esc back", "↑↓", "pgup/pgdown", "esc"))
	}
	f := p.find.finder
	header := fmt.Sprintf("Instructions · %d selected", len(p.active()))
	if p.dir != "" {
		header = "Add file"
	}
	rows := []string{popupHeader(header), ""}
	if p.dir != "" {
		rows = append(rows, dim.Render(visibleTail(pickerPathText(p.short(p.dir)), w)))
	}
	rows = append(rows, text.Render(":"+visibleTail(pickerPathText(f.query), w-1)), "")
	n := len(f.items)
	start, end := modelWindow(f.cursor, n, pickerRowLimit(height, 11, 10))
	for i := start; i < end; i++ {
		item := f.items[i]
		row := p.row(item, i == f.cursor, w)
		rows = append(rows, row)
	}
	var status []string
	if n > end-start {
		status = append(status, fmt.Sprintf("%d / %d", f.cursor+1, n))
	}
	if p.find.scan != nil {
		status = append(status, "searching…")
	} else if n == 0 && !p.find.incomplete {
		status = append(status, "no matches")
	}
	if p.find.blocked {
		status = append(status, "search unavailable")
	} else if p.find.incomplete {
		status = append(status, "search incomplete · some paths unavailable")
	}
	if p.err != "" {
		rows = append(rows, amber.Render(ansi.Truncate(pickerPathText(p.err), w, "…")))
	} else if p.before.LibraryUnavailable && p.dir == "" {
		rows = append(rows, amber.Render(ansi.Truncate("Shared list unavailable · conversation only", w, "…")))
	} else if len(status) > 0 {
		rows = append(rows, dim.Render(strings.Join(status, " · ")))
	}
	rows = append(rows, "")
	if p.dir == "" {
		if p.selected() == "" {
			rows = append(rows, renderHint("↑↓ move · enter add file · esc cancel", "↑↓", "enter", "esc"), renderHint("ctrl+s apply selection", "ctrl+s"))
		} else {
			rows = append(rows, renderHint("↑↓ move · space toggle · enter apply · esc cancel", "↑↓", "space", "enter", "esc"),
				renderHint("tab preview · del forget", "tab", "del"))
		}
	} else {
		rows = append(rows, renderHint("search or paste a path · ← parent · tab preview", "←", "tab"),
			renderHint("↑↓ move · enter open or add · esc back", "↑↓", "enter", "esc"))
	}
	return lipglossJoinVertical(rows...)
}

func (p *instructionPicker) row(item string, selected bool, w int) string {
	mark, style := "  ", text
	if selected {
		mark, style = "› ", accent
	}
	if p.dir != "" {
		return mark + style.Render(visibleTail(pickerPathText(p.short(item)), w-2))
	}
	if item == "" {
		return mark + style.Render("+ Add file")
	}
	check := "  "
	if p.checked[item] {
		check = "✓ "
	}
	name := ansi.Truncate(pickerPathText(filepath.Base(item)), max(1, w*3/5), "…")
	dir := visibleTail(pickerPathText(p.short(filepath.Dir(item))), max(1, w-10-ansi.StringWidth(name)))
	dots := strings.Repeat(".", max(0, w-6-ansi.StringWidth(name)-ansi.StringWidth(dir)))
	return mark + style.Render(check+name) + " " + dimmer.Render(dots) + " " + dim.Render(dir)
}
