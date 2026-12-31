package tui

import (
	"fmt"
	"strings"
	"time"

	"harness/session"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type resumepicker struct {
	store  *session.Store
	from   screenID
	items  []session.SessionMeta
	names  map[string]string
	cursor int
	filter textinput.Model
	err    string
	width  int
	height int
}

const (
	resumeRowLimit      = 10
	resumePanelMaxWidth = 72
	resumeLeaderMinimum = 4
)

func newResumePicker(store *session.Store, from screenID) resumepicker {
	r := resumepicker{store: store, from: from, names: map[string]string{}}
	list, err := store.List()
	if err != nil {
		first, _, _ := strings.Cut(err.Error(), "\n")
		if count := strings.Count(err.Error(), "\n") + 1; count > 1 {
			r.err = fmt.Sprintf("%d unreadable session files skipped", count)
		} else {
			r.err = permissionText(first)
		}
	}
	r.items = list
	for _, meta := range list {
		r.names[meta.ID] = resumeName(store, meta)
	}
	f := textinput.New()
	f.Prompt = ":"
	f.Placeholder = ""
	f.CharLimit = 64
	f.SetWidth(42)
	f.KeyMap = filterKeyMap()
	f.Focus()
	r.filter = f
	return r
}

func filterKeyMap() textinput.KeyMap {
	km := textinput.DefaultKeyMap()
	km.NextSuggestion = key.NewBinding(key.WithDisabled())
	km.PrevSuggestion = key.NewBinding(key.WithDisabled())
	km.AcceptSuggestion = key.NewBinding(key.WithDisabled())
	return km
}

func (r resumepicker) labeledName(meta session.SessionMeta) string {
	if name, ok := r.names[meta.ID]; ok {
		return name
	}
	return meta.Title
}

func resumeName(store *session.Store, meta session.SessionMeta) string {
	// The saved title is the session identity, including legacy :title renames.
	// Branch labels only supply a fallback for sessions without a title.
	if strings.TrimSpace(meta.Title) != "" {
		return meta.Title
	}
	tr, err := store.Load(meta.ID)
	if err != nil {
		return meta.Title
	}
	// most recent label on the active path
	var label string
	var firstPrompt string
	// Display identity follows the full active branch. Compaction only
	// shortens model context; it must not rename the session in this list.
	if ents, err := tr.PathToLeaf(); err == nil {
		for _, e := range ents {
			if e.Type == session.EntryLabel {
				label = e.Label
			}
			if firstPrompt == "" && e.Type == session.EntryMessage && e.Message != nil && e.Message.Role == "user" {
				firstPrompt = session.TruncateTitle(strings.TrimSpace(e.Message.Text))
			}
		}
	}
	if label != "" {
		return label
	}
	return firstPrompt
}

func (r resumepicker) visible() []session.SessionMeta {
	q := strings.ToLower(strings.TrimSpace(r.filter.Value()))
	if q == "" {
		return r.items
	}
	var out []session.SessionMeta
	for _, s := range r.items {
		hay := strings.ToLower(r.labeledName(s) + " " + s.Title + " " + s.ID + " " + s.Timestamp + " " + s.CWD)
		if strings.Contains(hay, q) {
			out = append(out, s)
		}
	}
	return out
}

func (r resumepicker) Update(msg tea.Msg) (resumepicker, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		r.width = msg.Width
		r.height = msg.Height
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+q":
			return r, tea.Quit
		case "esc":
			return r, nav(r.from)
		case "up":
			if r.cursor > 0 {
				r.cursor--
			}
		case "down":
			if r.cursor < len(r.visible())-1 {
				r.cursor++
			}
		case "enter":
			v := r.visible()
			if len(v) > 0 && r.cursor >= 0 && r.cursor < len(v) {
				return r, func() tea.Msg {
					return navMsg{to: screenMain, sess: v[r.cursor].ID}
				}
			}
		default:
			return r.updateFilter(msg)
		}
	default:
		return r.updateFilter(msg)
	}
	return r, nil
}

func (r resumepicker) updateFilter(msg tea.Msg) (resumepicker, tea.Cmd) {
	before := r.filter.Value()
	var cmd tea.Cmd
	r.filter, cmd = r.filter.Update(msg)
	if r.filter.Value() != before {
		r.cursor = 0
	}
	r.cursor = clampInt(r.cursor, 0, max(0, len(r.visible())-1))
	return r, cmd
}

func resumeRow(r resumepicker, meta session.SessionMeta, selected bool, width int) string {
	name := session.TruncateTitle(strings.TrimSpace(r.labeledName(meta)))
	if name == "" {
		name = "untitled session"
	}
	stamp := resumeTime(meta.Timestamp)
	nameWidth := max(1, width-2-(resumeLeaderMinimum+2)-lipgloss.Width(stamp))
	name = clipModelID(name, nameWidth)
	leaderWidth := max(resumeLeaderMinimum, width-2-lipgloss.Width(name)-lipgloss.Width(stamp)-2)
	mark := "  "
	label := text.Render(name)
	if selected {
		mark = "› "
		label = accent.Render(name)
	}
	return mark + label + " " + dimmer.Render(strings.Repeat(".", leaderWidth)) + " " + dim.Render(stamp)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func dimDate(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func resumeTime(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return dimDate(ts)
	}
	return t.Local().Format("Jan 02 · 15:04")
}

func resumePanelWidth(width int) int {
	if width <= 0 {
		return resumePanelMaxWidth
	}
	return min(resumePanelMaxWidth, max(1, width-4))
}

func resumePickerStatus(width int) string {
	return pickerStatus(width, "type to search · ↑↓ choose · enter resume · esc back")
}

func (r resumepicker) View() string {
	rows := []string{popupHeader("Session"), "", pickerFilterView(r.filter, r.width-4), ""}
	visible := r.visible()
	fixed := filteredPickerFixedRows
	if r.err != "" {
		fixed++
		rows = append(rows, amber.Render(ansi.Truncate(r.err, resumePanelWidth(r.width), "…")))
	} else if len(visible) == 0 {
		rows = append(rows, dim.Render("no sessions match"))
	}
	start, end := modelWindow(r.cursor, len(visible), pickerRowLimit(r.height, fixed, resumeRowLimit))
	if start > 0 {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↑ %d more", start)))
	}
	rowWidth := resumePanelWidth(r.width)
	for i := start; i < end; i++ {
		rows = append(rows, resumeRow(r, visible[i], i == r.cursor, rowWidth))
	}
	if end < len(visible) {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↓ %d more", len(visible)-end)))
	}
	return lipglossJoinVertical(rows...) + "\n\n" + renderHint(resumePickerStatus(r.width-4), "↑↓", "enter", "esc")
}
