package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"harness/agent"
	"harness/config"
	"harness/tools"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const folderRowLimit = 10

type newflowScreen int

const (
	newfold newflowScreen = iota
	newmodel
)

type newflow struct {
	from screenID
	fb   folderBrowser
	modelPicker
	scr    newflowScreen
	dir    string
	mod    string
	width  int
	height int
}

func trust(cfg *config.Config, name string) bool {
	for _, t := range cfg.TrustedModels {
		if t == name {
			return true
		}
	}
	return false
}

func newNewflow(cfg *config.Config, ag *agent.Agent, from screenID, startDir, seedModel string) newflow {
	if from != screenMain {
		seedModel = ""
		if startDir == "" {
			startDir = cfg.DefaultWorkingDirectory
		}
	}
	return newflow{from: from, fb: newFolderBrowser(startDir), scr: newfold, modelPicker: newModelPicker(cfg, ag, seedModel)}
}

func (n newflow) Update(msg tea.Msg) (newflow, tea.Cmd) {
	switch msg := msg.(type) {
	case catalogMsg:
		n.applyCatalog(msg)
	case tea.WindowSizeMsg:
		n.width = msg.Width
		n.height = msg.Height
	case tea.KeyPressMsg:
		if n.scr == newmodel {
			return n.updateModelKey(msg)
		}
		switch msg.String() {
		case "ctrl+q":
			return n, tea.Quit
		case "esc":
			// Two-stage escape: first clear an active filter, then leave.
			if n.fb.filter.Value() != "" {
				n.fb.clearFilter()
				return n, nil
			}
			return n, nav(n.from)
		case "up":
			n.fb.move(-1)
		case "down":
			n.fb.move(1)
		case "left":
			n.fb.clearFilter()
			n.fb.parent()
		case "right":
			if n.fb.cursor > 0 {
				n.fb.openSelected()
			}
		case "backspace":
			// Backspace edits the filter while one is typed; with an empty
			// filter it goes up a folder like the left arrow.
			if n.fb.filter.Value() != "" {
				var cmd tea.Cmd
				n.fb.filter, cmd = n.fb.filter.Update(msg)
				n.fb.cursor = 0
				return n, cmd
			}
			n.fb.parent()
		case "enter":
			return n.finish(msg)
		default:
			// Any other key types into the filter; arrows never reach here.
			before := n.fb.filter.Value()
			var cmd tea.Cmd
			n.fb.filter, cmd = n.fb.filter.Update(msg)
			if n.fb.filter.Value() != before {
				n.fb.cursor = 0
			} else {
				n.fb.cursor = clampInt(n.fb.cursor, 0, len(n.fb.visible()))
			}
			return n, cmd
		}
	default:
		if n.scr == newfold {
			before := n.fb.filter.Value()
			var cmd tea.Cmd
			n.fb.filter, cmd = n.fb.filter.Update(msg)
			if n.fb.filter.Value() != before {
				n.fb.cursor = 0
			}
			n.fb.cursor = clampInt(n.fb.cursor, 0, len(n.fb.visible()))
			return n, cmd
		}
		if n.scr == newmodel {
			var cmd tea.Cmd
			n.modelPicker, cmd = n.modelPicker.updateFilter(msg)
			return n, cmd
		}
	}
	return n, nil
}

func (n newflow) updateModelKey(msg tea.KeyPressMsg) (newflow, tea.Cmd) {
	var cmd tea.Cmd
	var act pickerAction
	n.modelPicker, cmd, act = n.modelPicker.updateModelKey(msg)
	switch act {
	case pickerDismiss:
		n.scr = newfold
		return n, nil
	case pickerConfirm:
		return n.finish(msg)
	}
	return n, cmd
}

func (n newflow) finish(msg tea.KeyPressMsg) (newflow, tea.Cmd) {
	switch n.scr {
	case newfold:
		if _, blocked := tools.IsPathProtected(n.fb.current); blocked {
			n.fb.err = "protected folder — can't select"
			return n, nil
		}
		if n.fb.err != "" {
			return n, nil
		}
		if n.fb.cursor == 0 {
			n.dir = n.fb.displayPath()
		} else if !n.fb.openSelected() {
			n.dir = n.fb.displayPath()
		} else {
			return n, nil
		}
		n.scr = newmodel
		n.loading = true
		return n, n.loadCatalog()
	case newmodel:
		full := n.resolvedPath()
		if n.loading || full == "" || n.cur < 0 || n.cur >= len(n.visibleModels()) {
			return n, nil
		}
		return n, n.created(full)
	}
	return n, nil
}

func (n newflow) resolvedPath() string {
	full := n.dir
	if strings.HasPrefix(full, "~") {
		home := userHome()
		if home == "" {
			return ""
		}
		full = filepath.Join(home, strings.TrimPrefix(full, "~"))
	}
	return filepath.Clean(full)
}

func (n newflow) done() tea.Cmd {
	return func() tea.Msg {
		return navMsg{to: screenMain, from: n.from, dir: n.resolvedPath()}
	}
}

func (n newflow) created(path string) tea.Cmd {
	visible := n.visibleModels()
	if n.cur < 0 || n.cur >= len(visible) {
		return nil
	}
	selected := visible[n.cur].name
	from := n.from
	return func() tea.Msg {
		return navMsg{to: screenMain, from: from, dir: path, model: selected}
	}
}

func (n newflow) View() string {
	switch n.scr {
	case newfold:
		return n.renderFolder()
	case newmodel:
		return n.renderModel()
	}
	return ""
}

func (n newflow) renderFolder() string {
	rows := []string{popupHeader("Directory"), "", n.fb.filter.View(), ""}
	vis := n.fb.visible()
	if len(vis) == 0 {
		rows = append(rows, dim.Render("no folders match"))
	}
	total := len(vis) + 1 // here row + one row per visible folder
	start, end := modelWindow(n.fb.cursor, total, pickerRowLimit(n.height, 9, folderRowLimit))
	if start > 0 {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↑ %d more", start)))
	}
	for i := start; i < end; i++ {
		if i == 0 {
			herePath := pickerPathText(n.fb.displayPath())
			if n.width > 0 {
				herePath = visibleTail(herePath, max(1, n.width-13))
			}
			herePath = " · " + herePath
			row0 := "  " + dim.Italic(true).Render("here") + text.Render(herePath)
			if n.fb.cursor == 0 {
				row0 = "› " + accent.Italic(true).Render("here") + accent.Render(herePath)
			}
			rows = append(rows, row0)
			continue
		}
		name := pickerPathText(vis[i-1])
		if n.width > 0 {
			name = ansi.Truncate(name, max(1, n.width-4), "…")
		}
		p := "  "
		label := text.Render(name)
		if i == n.fb.cursor {
			p = "› "
			label = accent.Render(name)
		}
		rows = append(rows, p+label)
	}
	if end < total {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↓ %d more", total-end)))
	}
	if n.fb.err != "" {
		rows = append(rows, amber.Render(n.fb.err))
	}
	return lipglossJoinVertical(rows...) + "\n\n" + renderHint(folderPickerStatus(n.width, n.fb.cursor == 0), "↑↓", "enter", "←")
}

func folderPickerStatus(width int, here bool) string {
	action := "open folder"
	if here {
		action = "use this folder"
	}
	status := "type to narrow · ↑↓ move · enter " + action + " · ← up folder"
	if width > 0 && lipgloss.Width(status) > width {
		return "type · ↑↓ · enter · ← up"
	}
	return status
}

func (n newflow) renderModel() string {
	rows := n.renderModelRows(n.width, n.height)
	status := modelPickerStatus(n.width)
	return lipglossJoinVertical(rows...) + "\n\n" + renderHint(status, "↑↓", "enter", "esc")
}

type folderBrowser struct {
	home    string
	current string
	folders []string
	cursor  int // index into visible(): 0 is the here row, 1..N are folders
	err     string
	filter  textinput.Model
}

func newFolderFilter() textinput.Model {
	f := textinput.New()
	f.Prompt = ":"
	f.Placeholder = ""
	f.CharLimit = 64
	f.SetWidth(42)
	f.KeyMap = filterKeyMap()
	f.Focus()
	return f
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Clean(home)
}

func newFolderBrowser(startDir string) folderBrowser {
	home := userHome()
	start := home
	if start == "" {
		start = "/"
	}
	if cwd, err := os.Getwd(); err == nil {
		start = filepath.Clean(cwd)
	}
	if cleaned := filepath.Clean(startDir); startDir != "" && cleaned != "." {
		if _, blocked := tools.IsPathProtected(cleaned); !blocked {
			if st, err := os.Stat(cleaned); err == nil && st.IsDir() {
				start = cleaned
			}
		}
	}
	b := folderBrowser{home: home, current: start, filter: newFolderFilter()}
	b.refresh()
	return b
}

func (b *folderBrowser) refresh() {
	b.folders = nil
	b.err = ""
	if _, blocked := tools.IsPathProtected(b.current); blocked {
		b.err = "protected folder — can't open"
		return
	}
	entries, err := os.ReadDir(b.current)
	if err != nil {
		b.err = "folder can't be read"
		return
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		if _, blocked := tools.IsPathProtected(filepath.Join(b.current, entry.Name())); blocked {
			continue
		}
		b.folders = append(b.folders, entry.Name())
	}
	sort.Slice(b.folders, func(i, j int) bool {
		return strings.ToLower(b.folders[i]) < strings.ToLower(b.folders[j])
	})
	b.cursor = clampInt(b.cursor, 0, len(b.visible()))
}

// visible returns the folders matching the current filter, in sort order.
// An empty filter matches everything.
func (b folderBrowser) visible() []string {
	q := strings.ToLower(strings.TrimSpace(b.filter.Value()))
	if q == "" {
		return b.folders
	}
	var out []string
	for _, name := range b.folders {
		if strings.Contains(strings.ToLower(name), q) {
			out = append(out, name)
		}
	}
	return out
}

func (b *folderBrowser) clearFilter() {
	selected, ok := b.selectedName()
	b.filter.SetValue("")
	b.cursor = clampInt(b.cursor, 0, len(b.visible()))
	if ok {
		for i, name := range b.visible() {
			if name == selected {
				b.cursor = i + 1
				break
			}
		}
	}
}

func (b *folderBrowser) move(delta int) {
	b.cursor = clampInt(b.cursor+delta, 0, len(b.visible()))
}

func (b *folderBrowser) selectedName() (string, bool) {
	vis := b.visible()
	index := b.cursor - 1
	if b.cursor == 0 || index < 0 || index >= len(vis) {
		return "", false
	}
	return vis[index], true
}

func (b *folderBrowser) openSelected() bool {
	name, ok := b.selectedName()
	if !ok {
		return false
	}
	b.current = filepath.Join(b.current, name)
	b.cursor = 0
	b.clearFilter()
	b.refresh()
	return true
}

func (b *folderBrowser) parent() {
	parent := filepath.Dir(b.current)
	if parent == b.current {
		return
	}
	b.current = parent
	b.cursor = 0
	b.clearFilter()
	b.refresh()
}

func (b folderBrowser) displayPath() string {
	if b.home == "" {
		return b.current
	}
	if b.current == b.home {
		return "~"
	}
	if strings.HasPrefix(b.current, b.home+string(filepath.Separator)) {
		return "~" + strings.TrimPrefix(b.current, b.home)
	}
	return b.current
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
