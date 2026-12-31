package tui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"harness/agent"
	"harness/config"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type modelDef struct {
	name    string
	title   string
	trusted bool
	tag     string
	info    agent.ModelInfo
}

// Each picker load owns one request. A background refresh has no owner.
type catalogRequest struct{ ag *agent.Agent }

type catalogMsg struct {
	request *catalogRequest
	models  []agent.ModelInfo
	recent  []string
	skipped int
	err     error
}

type modelPicker struct {
	cfg        *config.Config
	ag         *agent.Agent
	lists      []modelDef
	recent     []string
	cur        int
	preselect  string
	filter     textinput.Model
	loading    *catalogRequest
	catalogErr string
}

func newModelPicker(cfg *config.Config, ag *agent.Agent, preselect string) modelPicker {
	p := modelPicker{cfg: cfg, ag: ag, preselect: preselect}
	f := textinput.New()
	f.Prompt = ":"
	f.Placeholder = ""
	f.CharLimit = 80
	f.SetWidth(42)
	f.KeyMap = filterKeyMap()
	f.Focus()
	p.filter = f
	p.mergeCatalog(nil)
	return p
}

func (p *modelPicker) snapToPreselect() {
	if p.preselect == "" {
		return
	}
	for i, d := range p.visibleModels() {
		if d.name == p.preselect {
			p.cur = i
			return
		}
	}
}

func (p *modelPicker) loadCatalog() tea.Cmd {
	request := &catalogRequest{ag: p.ag}
	p.loading = request
	return func() tea.Msg {
		msg := loadCatalog(request.ag)().(catalogMsg)
		msg.request = request
		if request.ag != nil {
			msg.recent, msg.skipped = request.ag.RecentModels()
		}
		return msg
	}
}

func (p *modelPicker) receiveCatalog(msg catalogMsg) {
	if p.loading == nil || p.loading != msg.request {
		return
	}
	p.loading = nil
	p.applyCatalog(msg)
}

func loadCatalog(ag *agent.Agent) tea.Cmd {
	return func() tea.Msg {
		if ag == nil {
			return catalogMsg{}
		}
		models, err := ag.ModelCatalog(context.Background())
		return catalogMsg{models: models, err: err}
	}
}

func (p modelPicker) updateModelKey(msg tea.KeyPressMsg) (modelPicker, tea.Cmd, pickerAction) {
	switch msg.String() {
	case "esc":
		return p, nil, pickerDismiss
	case "up":
		p.cur = clampInt(p.cur-1, 0, max(0, len(p.visibleModels())-1))
		return p, nil, pickerNone
	case "down":
		p.cur = clampInt(p.cur+1, 0, max(0, len(p.visibleModels())-1))
		return p, nil, pickerNone
	case "enter":
		return p, nil, pickerConfirm
	default:
		p, cmd := p.updateFilter(msg)
		return p, cmd, pickerNone
	}
}

func (p modelPicker) updateFilter(msg tea.Msg) (modelPicker, tea.Cmd) {
	before := p.filter.Value()
	var cmd tea.Cmd
	p.filter, cmd = p.filter.Update(msg)
	if p.filter.Value() != before {
		p.cur = 0
	}
	return p, cmd
}

func (p *modelPicker) applyCatalog(msg catalogMsg) {
	p.catalogErr = ""
	p.recent = msg.recent
	p.mergeCatalog(msg.models)
	if msg.err != nil {
		if errors.Is(msg.err, agent.ErrCatalogSave) {
			p.catalogErr = "Models loaded · could not save cache"
		} else if len(msg.models) > 0 {
			p.catalogErr = "OpenRouter unavailable · showing cached models"
		} else {
			p.catalogErr = "OpenRouter unavailable · showing known model IDs"
		}
	}
	if msg.skipped > 0 {
		if p.catalogErr != "" {
			p.catalogErr += "\n"
		}
		p.catalogErr += fmt.Sprintf("Recent models incomplete · skipped %d unreadable session(s)", msg.skipped)
	}
}

func (p *modelPicker) mergeCatalog(models []agent.ModelInfo) {
	byID := make(map[string]agent.ModelInfo, len(models))
	for _, model := range models {
		byID[model.ID] = model
	}
	seen := map[string]bool{}
	var merged []modelDef
	add := func(id, tag string, trusted bool) {
		if id == "" || seen[id] {
			return
		}
		info, listed := byID[id]
		// A successful provider catalogue is the availability authority. Keep
		// configured entries only as the no-catalogue offline fallback.
		if len(models) > 0 && !listed {
			return
		}
		merged = append(merged, modelDef{
			name: id, title: info.Name, trusted: trusted, tag: tag, info: info,
		})
		seen[id] = true
	}
	for _, id := range p.recent {
		tag := "recent"
		if id == p.cfg.DefaultModel {
			tag += " default"
		}
		if trust(p.cfg, id) {
			tag += " trusted"
		}
		add(id, tag, trust(p.cfg, id))
		if len(merged) == 5 {
			break
		}
	}
	add(p.cfg.DefaultModel, "default", trust(p.cfg, p.cfg.DefaultModel))
	for _, id := range p.cfg.TrustedModels {
		add(id, "trusted", true)
	}
	if len(models) == 0 {
		// Offline switching must still offer the current session model as a
		// no-op choice, even when it is not among the configured defaults.
		add(p.preselect, "", trust(p.cfg, p.preselect))
	}
	var rest []agent.ModelInfo
	for _, model := range models {
		if !seen[model.ID] {
			rest = append(rest, model)
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		return strings.ToLower(rest[i].ID) < strings.ToLower(rest[j].ID)
	})
	for _, model := range rest {
		add(model.ID, "", trust(p.cfg, model.ID))
	}
	if len(merged) > 0 {
		p.lists = merged
	}
	if len(models) > 0 && p.cfg.DefaultModel != "" {
		if _, listed := byID[p.cfg.DefaultModel]; !listed {
			p.catalogErr = "default no longer listed · choose a current model"
		}
	}
	p.cur = clampInt(p.cur, 0, max(0, len(p.visibleModels())-1))
	p.snapToPreselect()
}

func (p modelPicker) visibleModels() []modelDef {
	q := strings.ToLower(strings.TrimSpace(p.filter.Value()))
	if q == "" {
		return p.lists
	}
	var visible []modelDef
	for _, model := range p.lists {
		tags := model.tag
		if modelIsFree(model) {
			tags += " free"
		} else {
			tags += " paid"
		}
		if model.info.Supports("tools") {
			tags += " tools"
		}
		if model.info.Accepts("image") {
			tags += " vision image"
		}
		haystack := strings.ToLower(model.name + " " + model.title + " " + tags)
		if strings.Contains(haystack, q) {
			visible = append(visible, model)
		}
	}
	return visible
}

func (p modelPicker) renderModelRows(width int, heights ...int) []string {
	if width <= 0 {
		width = 80
	}
	maxRow := max(1, width-4)
	rows := []string{
		popupHeader("Model"),
		"",
		pickerFilterView(p.filter, maxRow),
		"",
	}
	visible := p.visibleModels()
	if p.loading != nil {
		// Configured models are only the offline fallback. Do not flash a
		// possibly retired default while provider availability is unresolved.
		visible = nil
		rows = append(rows, amber.Render("loading OpenRouter models…"))
	}
	warning := ansi.Wrap(p.catalogErr, maxRow, "")
	if warning != "" {
		rows = append(rows, amber.Render(warning))
	}
	if len(visible) == 0 && p.loading == nil {
		rows = append(rows, dim.Render("no models match"))
	}
	height, chrome := 0, filteredPickerFixedRows
	if len(heights) > 0 {
		height = heights[0]
	}
	if warning != "" {
		chrome += lipgloss.Height(warning)
	}
	start, end := modelWindow(p.cur, len(visible), pickerRowLimit(height, chrome, 10))
	providerHints := modelProviderHints(p.lists)
	if start > 0 {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↑ %d more", start)))
	}
	for i := start; i < end; i++ {
		d := visible[i]
		mark := "  "
		extra := ""
		if modelNeedsFreeLabel(d) {
			extra += "  " + dim.Render("free")
		}
		if d.trusted {
			extra += "  " + identityPink.Render("trusted")
		}
		room := maxRow - lipgloss.Width(mark) - lipgloss.Width(extra)
		name := footerLabel(modelLabel(d))
		if providerHints[d.name] || modelLabelIsGeneric(d) {
			// Share the remaining space between the name and its provider.
			// Keep the free and trusted indicators intact.
			available := room - 2
			reserve := min(12, lipgloss.Width(name), available/2)
			provider := visibleTail(footerLabel(modelProvider(d.name)), available-reserve)
			extra = "  " + dim.Render(provider) + extra
			room = available - lipgloss.Width(provider)
		}
		labelText := clipModelID(name, max(1, room))
		label := labelText
		if i == p.cur {
			mark = "› "
			label = accent.Render(labelText)
		}
		rows = append(rows, mark+label+extra)
	}
	if end < len(visible) {
		rows = append(rows, dimmer.Render(fmt.Sprintf("  ↓ %d more", len(visible)-end)))
	}
	return rows
}

func modelPickerStatus(width int) string {
	return pickerStatus(width, "type to search · ↑↓ choose · enter confirm · esc back")
}

func modelDisplayName(id string) string {
	if slash := strings.LastIndex(id, "/"); slash >= 0 {
		id = id[slash+1:]
	}
	return strings.TrimSuffix(id, ":free")
}

// reservedModelSlugs are ID slugs that name a routing tier rather than a
// model. modelDisplayName drops the namespace, so openrouter/free — the real
// OpenRouter Free Models Router — would otherwise render as a bare "free",
// indistinguishable from the free/paid status annotation.
var reservedModelSlugs = map[string]bool{"free": true}

// modelLabel is the identity shown for a model. The concise slug stays the
// default; a reserved slug defers to the provider's own name so the row says
// what the model is instead of what tier it sits in.
func modelLabel(d modelDef) string {
	name := modelDisplayName(d.name)
	if !reservedModelSlugs[strings.ToLower(name)] {
		return name
	}
	if title := strings.TrimSpace(d.title); title != "" {
		return title
	}
	return name
}

// modelLabelIsGeneric reports that the resolved label is still a reserved
// placeholder, which happens when the catalogue is unavailable. Such a row must
// carry its provider hint even though nothing else collides with it.
func modelLabelIsGeneric(d modelDef) bool {
	return reservedModelSlugs[strings.ToLower(modelLabel(d))]
}

// modelLabelFor resolves an identity for display outside the picker, where only
// the full model ID is at hand. The catalogue name wins when the slug is
// reserved; a cache miss falls back to the slug.
func modelLabelFor(ag *agent.Agent, id string) string {
	d := modelDef{name: id}
	if ag != nil {
		if info, ok := ag.CachedModelInfo(id); ok {
			d.info, d.title = info, info.Name
		}
	}
	return modelLabel(d)
}

func modelProvider(id string) string {
	provider, _, found := strings.Cut(id, "/")
	if !found {
		return ""
	}
	return provider
}

func modelIsFree(model modelDef) bool {
	return strings.HasSuffix(model.name, ":free") || model.info.IsFree()
}

func modelNeedsFreeLabel(model modelDef) bool {
	return modelIsFree(model) && !strings.Contains(strings.ToLower(modelLabel(model)), "free")
}

func modelProviderHints(models []modelDef) map[string]bool {
	counts := make(map[string]int, len(models))
	for _, model := range models {
		key := fmt.Sprintf("%s\x00%t", modelLabel(model), modelIsFree(model))
		counts[key]++
	}
	hints := make(map[string]bool)
	for _, model := range models {
		key := fmt.Sprintf("%s\x00%t", modelLabel(model), modelIsFree(model))
		if counts[key] > 1 && modelProvider(model.name) != "" {
			hints[model.name] = true
		}
	}
	return hints
}

func clipModelID(id string, width int) string {
	if width <= 0 || lipgloss.Width(id) <= width {
		return id
	}
	if width == 1 {
		return "…"
	}
	runes := []rune(id)
	for len(runes) > 0 && lipgloss.Width(string(runes)+"…") > width {
		runes = runes[:len(runes)-1]
	}
	return string(runes) + "…"
}

func modelWindow(cursor, count, height int) (int, int) {
	if count <= height {
		return 0, count
	}
	start := cursor - height/2
	if start < 0 {
		start = 0
	}
	if start+height > count {
		start = count - height
	}
	return start, start + height
}
