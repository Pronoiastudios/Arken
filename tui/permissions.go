package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"harness/agent"

	"charm.land/lipgloss/v2"
)

type permDialog struct {
	turnID string
	done   <-chan struct{}
	tool   string
	text   string
	args   json.RawMessage
	reply  chan bool
	cursor int
	offset int
}

// Keep each displayed choice paired with the authority it requests.
type permOption struct {
	label string
	scope agent.PermissionScope
}

func (p *permDialog) options() [3]permOption {
	var session permOption
	switch p.tool {
	case "bash":
		session = permOption{"Enable YOLO for this session (all tools)", agent.EnableYolo}
	case "edit":
		session = permOption{"Allow Edit for this session", agent.AllowToolForSession}
	case "write":
		session = permOption{"Allow Write for this session", agent.AllowToolForSession}
	case "web":
		session = permOption{"Allow web fetches for this session (both modes)", agent.AllowToolForSession}
	default:
		session = permOption{"Allow this tool for this session", agent.AllowToolForSession}
	}
	return [3]permOption{{label: "Deny"}, {"Allow once", agent.AllowOnce}, session}
}

func (m mainScreen) permChange() *permFileChange {
	if m.perm == nil {
		return nil
	}
	change, ok := permChangeForDialog(m.perm.tool, m.perm.args, m.perm.text)
	if !ok {
		return nil
	}
	return change
}

func (m mainScreen) renderPermDialog() string {
	rows, page := m.permissionRows()
	offset := min(max(0, m.perm.offset), max(0, len(rows)-page))
	title := "Permission"
	if m.perm.tool == "web" && m.svc.SessionResearch(m.sessID) {
		title = "Permission · Discuss mode"
	}
	inner := []string{
		popupHeader(title),
		"",
	}
	if offset > 0 {
		inner = append(inner, dimmer.Render(fmt.Sprintf("  ↑ %d more", offset)))
	}
	if len(rows) == 0 {
		inner = append(inner, dim.Render("(no details)"))
	} else {
		details := strings.Join(rows[offset:min(len(rows), offset+page)], "\n")
		inner = append(inner, details)
	}
	if remaining := len(rows) - (offset + min(page, len(rows)-offset)); remaining > 0 {
		inner = append(inner, dimmer.Render(fmt.Sprintf("  ↓ %d more", remaining)))
	}
	inner = append(inner, "")
	for i, o := range m.perm.options() {
		mark := "  "
		label := text.Render(o.label)
		// Session-wide authority is the dangerous grant: keep it dim unless
		// focused so the eye defaults to Deny / Allow once.
		if i == 2 {
			label = dim.Render(o.label)
		}
		if i == m.perm.cursor {
			mark = "› "
			label = accent.Render(o.label)
		}
		inner = append(inner, mark+label)
	}
	inner = append(inner, "",
		lipgloss.JoinHorizontal(lipgloss.Left,
			renderHint("↑/↓ choose · enter confirm · esc ", "↑/↓", "enter", "esc"),
			amber.Render("deny"),
			dim.Render(" (default)"),
		),
	)
	if len(rows) > page {
		inner = append(inner, renderHint(fmt.Sprintf("PgUp/PgDn details · lines %d–%d/%d", offset+1, min(len(rows), offset+page), len(rows)), "PgUp/PgDn"))
	}

	return lipglossJoinVertical(inner...)
}

// Escape control characters instead of letting a requested command redraw its
// own approval dialog. All lines remain available, without an approval timer.
func permissionText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case r == '\t':
			b.WriteString("    ")
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			b.WriteString(strconv.QuoteRune(r))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
func (m mainScreen) permissionRows() ([]string, int) {
	// The diff is the only popup showing code: give it more room than the
	// pickers (which cap at 72) but bound line length so wide terminals do
	// not produce unreadable 190-char rows.
	// Leave room for the command indent, frame, padding and outer margins.
	width := max(1, m.width-8)
	if m.width == 0 {
		width = 80
	}
	width = min(width, 88)
	// At most 12 rows of controls, gaps and indicators, two frame rows,
	// the spend line and one spare row.
	page := max(1, m.height-16)
	change, ok := permChangeForDialog(m.perm.tool, m.perm.args, m.perm.text)
	if ok {
		rows := append(strings.Split(permHeaderRow(change, width), "\n"), "")
		rows = append(rows, permDiffRows(change, width)...)
		return rows, page
	}
	if m.perm.tool == "bash" {
		var args struct {
			Action  string `json:"action"`
			Command string `json:"command"`
		}
		if json.Unmarshal(m.perm.args, &args) == nil && args.Command == "" && (args.Action == "output" || args.Action == "list" || args.Action == "stop") {
			return permPlainRows(permissionText(m.perm.text), width), page
		}
	}
	return permGenericRows(m.perm.tool, m.perm.text, width), page
}
