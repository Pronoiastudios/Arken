package tui

import (
	"fmt"
	"harness/config"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type cmdEntry struct {
	verb        string
	alias       string
	display     string
	shortcut    string
	description string
	run         func(m mainScreen) (mainScreen, tea.Cmd)
}

// Handlers can read this table through editor geometry; initialize after declarations.
var cmdTable []cmdEntry

func init() {
	cmdTable = []cmdEntry{
		{verb: ":queue", description: "Manage queued messages", run: runQueue},
		{verb: ":jobs", display: ":jobs [stop <id>|all]", description: "Manage background jobs", run: runJobs},
		{verb: ":discuss", shortcut: "tab", description: "Toggle discuss mode", run: runDiscuss},
		{verb: ":new", shortcut: "ctrl+n", description: "Start a conversation", run: runNew},
		{verb: ":resume", shortcut: "ctrl+s", description: "Resume a conversation", run: runSessions},
		{verb: ":title", display: ":title <name>", shortcut: "ctrl+r", description: "Rename this conversation", run: runTitle},
		{verb: ":branch", shortcut: "ctrl+b", description: "Choose a branch point", run: runBranch},
		{verb: ":label", display: ":label <name>", description: "Label this branch point", run: runLabel},
		{verb: ":export", display: ":export [path]", description: "Save the active branch", run: runExport},
		{verb: ":copy", display: ":copy [turn]", description: "Copy conversation text", run: runCopy},
		{verb: ":search", display: ":search [words]", description: "Search the conversation", run: runSearch},
		{verb: ":compact", description: "Compact the context", run: runCompact},
		{verb: ":tokens", description: "Show token usage and cost", run: runTokens},
		{verb: ":key", description: "Set the API key", run: runKey},
		{verb: ":img", display: ":img <path>", shortcut: "ctrl+f", description: "Attach an image", run: runImage},
		{verb: ":imgs", display: ":imgs [clear]", description: "Show or clear attachments", run: runImages},
		{verb: ":reason", shortcut: "ctrl+k", description: "Show or hide reasoning", run: runReason},
		{verb: ":effort", display: ":effort [level]", description: "Choose reasoning effort", run: runEffort},
		{verb: ":open", display: ":open <id>", description: "Open a session by ID", run: runOpen},
		{verb: ":instructions", description: "Choose system instruction files", run: runInstructions},
		{verb: ":model", description: "Switch model", run: runModel},
		{verb: ":yolo", description: "Toggle tool approvals", run: runYolo},
		{verb: ":quit", alias: ":q", shortcut: "ctrl+q", description: "Quit Arken", run: runQuit},
	}
}

func (c cmdEntry) accepts(verb string) bool {
	return verb == c.verb || (c.alias != "" && verb == c.alias)
}

func (c cmdEntry) label() string {
	if c.alias != "" {
		return c.verb + " (" + c.alias + ")"
	}
	if c.display != "" {
		return c.display
	}
	return c.verb
}

// busyNotice and busyErr share one blocked-lane message across two surfaces:
// the notice line (parenthesized system voice) and picker-internal errors
// (bare, like catalogErr and folder-browser errors).
const (
	busyNotice = "(turn running)"
	busyErr    = "turn running"
)

func runDiscuss(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	_, err := m.svc.A.ToggleResearch(m.sessID)
	if err != nil {
		m.setNotice(err.Error())
	}
	m.yolo = m.svc.Yolo(m.sessID)
	return m, nil
}

func runNew(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	return m, navFromDir(screenNewflow, screenMain, m.cwd, m.model)
}

func runSessions(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	return m, navFrom(screenResume, screenMain)
}

func runTitle(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	// Keep the title on one logical row. The view scrolls it horizontally.
	m.rename = newLongPrompt(m.title, len(m.title), math.MaxInt)
	return m, nil
}

func runBranch(m mainScreen) (mainScreen, tea.Cmd) {
	return m.openBranch()
}

func runLabel(m mainScreen) (mainScreen, tea.Cmd) {
	if m.labelBusy {
		m.setTransient("(label pending)")
		return m, nil
	}
	m.labelMode = true
	m.label = ""
	if m.svc.IsBusy(m.sessID) {
		m.setNotice("label this turn (saved when it finishes):")
	} else {
		m.setNotice("label this branch point:")
	}
	return m, nil
}

func runExport(m mainScreen) (mainScreen, tea.Cmd) {
	if m.exportBusy {
		m.setTransient("(export busy)")
		return m, nil
	}
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	m.exportMode = true
	m.exportPath = exportSuggestion(m.title, m.sessID)
	m.setNotice("enter save · esc cancel · won't overwrite", "enter", "esc")
	return m, nil
}

func runSearch(m mainScreen) (mainScreen, tea.Cmd) {
	return m.openSearch("")
}

func runCopy(m mainScreen) (mainScreen, tea.Cmd) {
	return m.copyTranscript(false)
}

func runCompact(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming {
		m.setTransient(busyNotice)
		return m, nil
	}
	op := m.svc.BeginMaintenance(m.sessID)
	if op == nil {
		m.setTransient(busyNotice)
		return m, nil
	}
	m.setNotice("(compacting…)")
	m.maintenance, m.maintenanceKind, m.maintenanceStart = op, "compact", time.Now()
	ag, sessID := m.svc.A, m.sessID
	work := func() tea.Msg {
		_, err := ag.CompactNow(op.Context, sessID)
		op.Finish(err, "")
		return nil
	}
	return m, tea.Batch(work, m.pump(), m.startAnimation())
}

func runTokens(m mainScreen) (mainScreen, tea.Cmd) {
	m.setTransient(sessionUsageText(m.store, m.sessID))
	return m, nil
}

func runKey(m mainScreen) (mainScreen, tea.Cmd) {
	if m.cfg != nil && m.cfg.CredentialSocket != "" {
		m.setTransient(config.ServiceKeyNotice)
		return m, nil
	}
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	m.resetEditor()
	m.openKeyInput()
	return m, nil
}

func runImage(m mainScreen) (mainScreen, tea.Cmd) {
	m.attachMode = true
	m.attach = ""
	m.setNotice("attach path:")
	return m, nil
}

func runImages(m mainScreen) (mainScreen, tea.Cmd) {
	m.pending = pendingFrom(m.svc.A, m.sessID, false)
	if len(m.pending) == 0 {
		m.setTransient("(no pending images)")
	} else {
		noun := "images"
		if len(m.pending) == 1 {
			noun = "image"
		}
		m.setTransient(fmt.Sprintf("(%d pending %s)", len(m.pending), noun))
	}
	return m, nil
}

func runReason(m mainScreen) (mainScreen, tea.Cmd) {
	m.showReason = !m.showReason
	m.svc.SetReasoningShown(m.sessID, m.showReason)
	m.renders()
	if m.showReason {
		m.setTransient("(reasoning shown)")
	} else {
		m.setTransient("(reasoning hidden — still stored)")
	}
	return m, nil
}

func runEffort(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	m.resetEditor()
	// Validate against the authoritative session model, not the cached
	// footer copy (Audit F2): m.model refreshes only on nav/switch/branch.
	// Surface load errors instead of refusing against a fallback model.
	model, err := m.svc.A.SessionModelErr(m.sessID)
	if err != nil {
		m.setNotice(err.Error())
		return m, nil
	}
	ep, ok := newEffortPicker(m.svc.A, model, m.svc.A.SessionReasoningEffort(m.sessID))
	if !ok {
		m.setTransient("(no effort levels for this model)")
		return m, nil
	}
	m.ep = &ep
	return m, nil
}

func (m mainScreen) setEffort(argument string) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	effort := strings.ToLower(strings.TrimSpace(argument))
	// Authoritative model (Audit F2); surface load errors instead of
	// validating against the DefaultModel fallback.
	model, err := m.svc.A.SessionModelErr(m.sessID)
	if err != nil {
		m.setNotice(err.Error())
		return m, nil
	}
	if effort != "" && effort != "default" && effort != "off" {
		info, ok := m.svc.A.CachedModelInfo(model)
		_, allowed := info.EffectiveEffort(effort)
		if !ok || !info.HasActionableReasoning() || !allowed {
			m.setTransient("(not a supported effort for this model)")
			return m, nil
		}
	}
	if effort == "off" {
		info, ok := m.svc.A.CachedModelInfo(model)
		if !ok || !info.HasActionableReasoning() || !info.CanDisableReasoning() {
			m.setTransient("(can't turn reasoning off)")
			return m, nil
		}
	}
	if effort == "default" {
		effort = ""
	}
	return m.applyEffort(effort)
}

func (m mainScreen) applyEffort(effort string) (mainScreen, tea.Cmd) {
	// Re-validate against the authoritative session model before appending
	// (Audit F3): an open picker may predate a model/catalog change, and
	// setEffort's check may predate a concurrent switch. Storage stays
	// lenient at the agent layer; the TUI refuses stale picks here.
	// HasActionableReasoning keeps the gate identical to the picker refusal
	// predicate; load errors surface instead of validating a fallback.
	model, err := m.svc.A.SessionModelErr(m.sessID)
	if err != nil {
		m.ep = nil
		m.setNotice(err.Error())
		return m, nil
	}
	if effort == "off" {
		info, ok := m.svc.A.CachedModelInfo(model)
		if !ok || !info.HasActionableReasoning() || !info.CanDisableReasoning() {
			m.ep = nil
			m.setTransient("(can't turn reasoning off)")
			return m, nil
		}
	} else if effort != "" {
		info, ok := m.svc.A.CachedModelInfo(model)
		_, allowed := info.EffectiveEffort(effort)
		if !ok || !info.HasActionableReasoning() || !allowed {
			m.ep = nil
			m.setTransient("(not a supported effort for this model)")
			return m, nil
		}
	}
	pinned, err := m.svc.A.SetSessionReasoningEffort(m.sessID, effort)
	if err != nil {
		m.setNotice(err.Error())
		return m, nil
	}
	if !pinned {
		m.setTransient("(effort unchanged)")
		return m, nil
	}
	m.refreshReasoningEffort()
	m.load()
	m.renders()
	if effort == "" {
		m.setTransient("(effort default)")
	} else {
		m.setTransient("(effort " + effort + ")")
	}
	return m, m.startAnimation()
}

func runOpen(m mainScreen) (mainScreen, tea.Cmd) {
	m.setEditorValue(":open ")
	m.setNotice("type session id · enter open", "enter")
	return m, nil
}

func runModel(m mainScreen) (mainScreen, tea.Cmd) {
	if m.streaming || m.svc.IsAnyBusy() {
		m.setTransient(busyNotice)
		return m, nil
	}
	m.resetEditor()
	mp := newModelPicker(m.cfg, m.svc.A, m.model)
	m.mp = &mp
	m.mp.loading = true
	return m, m.mp.loadCatalog()
}

func runYolo(m mainScreen) (mainScreen, tea.Cmd) {
	if m.yolo {
		m.yolo = false
		m.svc.SetYolo(m.sessID, false)
		m.setTransient("(yolo off)")
		return m, nil
	}
	m.yoloAsk = true
	return m, nil
}

func runQuit(m mainScreen) (mainScreen, tea.Cmd) {
	return m, tea.Quit
}

// The prompt is the command filter; the popup owns only its selection.
type commandPopup struct {
	query  string
	cursor int
}

func (cp commandPopup) matches() []cmdEntry {
	var matches []cmdEntry
	for _, c := range cmdTable {
		if c.accepts(cp.query) {
			matches = slices.Insert(matches, 0, c)
		} else if strings.HasPrefix(c.verb, cp.query) {
			matches = append(matches, c)
		}
	}
	return matches
}

func (cp *commandPopup) move(delta int) {
	if n := len(cp.matches()); n > 0 {
		cp.cursor = (cp.cursor + delta%n + n) % n
	}
}

func (cp commandPopup) View(width, height int) string {
	matches := cp.matches()
	rows := []string{identityPink.Render("Commands") + " " + dim.Render(strings.Repeat("─", popupHeaderRuleWidth))}
	// Leave the conversation and prompt visible, even on short terminals.
	limit := min(7, max(1, height/2-4))
	start, end := modelWindow(cp.cursor, len(matches), limit)
	if start > 0 {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↑ %d more", start)))
	}
	for i := start; i < end; i++ {
		c := matches[i]
		mark, style := "  ", text
		if i == cp.cursor {
			mark, style = "› ", accent
		}
		row := mark + style.Render(c.label())
		if c.shortcut != "" {
			row += "  " + hintKey.Render(c.shortcut)
		}
		row += "  " + dim.Render(c.description)
		rows = append(rows, ansi.Truncate(row, max(1, width), "…"))
	}
	if end < len(matches) {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↓ %d more", len(matches)-end)))
	}
	if len(matches) == 0 {
		rows = append(rows, dim.Render("  No matching commands"))
	}
	rows = append(rows, renderHint("↑↓ move · enter run · esc close", "↑↓", "enter", "esc"))
	return lipglossJoinVertical(rows...)
}

func (m mainScreen) commandPanel() string {
	if m.cp == nil || !m.editorAvailable() {
		return ""
	}
	return m.cp.View(max(1, m.vp.Width()), m.height)
}

func (m *mainScreen) syncCommandPopup() {
	value := m.input.Value()
	m.cp = nil
	if !m.input.preview() && strings.HasPrefix(value, ":") && !strings.ContainsAny(value, " \t\r\n") {
		m.cp = &commandPopup{query: value}
	}
}

func (m mainScreen) commandUsage() string {
	if !m.editorAvailable() || !strings.HasPrefix(m.input.Value(), ":") ||
		!strings.ContainsAny(m.input.Value(), " \t\r\n") {
		return ""
	}
	verb, _ := commandParts(m.input.Value())
	for _, c := range cmdTable {
		if c.accepts(verb) {
			return c.label() + " · " + c.description
		}
	}
	return ""
}
