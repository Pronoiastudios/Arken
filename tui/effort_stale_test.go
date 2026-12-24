package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/agent"
	"harness/session"
)

// Two-model catalogue for stale-model tests: ox-alpha offers
// high/medium/low (+off); vendor/beta offers only minimal (no off).
func seedTwoModelEffortCatalog(t *testing.T, ag *agent.Agent) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(path)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	payload := `{"models":{` +
		`"stealth/ox-alpha":{"model":"stealth/ox-alpha","contextLength":100000,` +
		`"supportedParameters":["reasoning","tools"],` +
		`"reasoning":{"supported_efforts":["high","medium","low"],"default_effort":"medium","default_enabled":true,"mandatory":false},` +
		`"fetchedAt":"` + now + `"},` +
		`"vendor/beta":{"model":"vendor/beta","contextLength":100000,` +
		`"supportedParameters":["reasoning","tools"],` +
		`"reasoning":{"supported_efforts":["minimal"],"default_effort":"minimal","default_enabled":false,"mandatory":false},` +
		`"fetchedAt":"` + now + `"}},"catalogFetchedAt":"` + now + `"}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
}

// F2: :effort must validate against the authoritative session model, not the
// cached footer copy m.model, which refreshes only on nav/switch/branch.
func TestEffortCommandValidatesAgainstSessionModel(t *testing.T) {
	root, ag, id := routedMain(t)
	seedTwoModelEffortCatalog(t, ag)
	m := root.main

	// Switch behind the footer's back: m.model stays stale on ox-alpha.
	if _, err := ag.SwitchModel(id, "vendor/beta"); err != nil {
		t.Fatal(err)
	}
	if m.model != "stealth/ox-alpha" {
		t.Fatalf("setup did not leave a stale footer model: %q", m.model)
	}

	// "minimal" is illegal for the stale model but legal for the session.
	m, _ = typeCommand(m, ":effort minimal")
	if got := ag.SessionReasoningEffort(id); got != "minimal" {
		t.Fatalf("effort validated against stale model: stored %q notice %q", got, m.notice)
	}

	// "high" is legal for the stale model but illegal for the session.
	m, _ = typeCommand(m, ":effort high")
	if !strings.Contains(m.notice, "not a supported effort") {
		t.Fatalf("stale-model level accepted: notice %q", m.notice)
	}
	if got := ag.SessionReasoningEffort(id); got != "minimal" {
		t.Fatalf("stale-model level overwrote the pin: %q", got)
	}
}

// F2: same-model detection in confirmModelSwitch must use the session model.
func TestConfirmModelSwitchDetectsSameSessionModel(t *testing.T) {
	root, ag, id := routedMain(t)
	seedTwoModelEffortCatalog(t, ag)
	m := root.main

	if _, err := ag.SwitchModel(id, "vendor/beta"); err != nil {
		t.Fatal(err)
	}
	m.mp = switchFixturePicker(m).mp
	// Point the picker at the actual session model, not the stale footer one.
	for i, v := range m.mp.visibleModels() {
		if v.name == "vendor/beta" {
			m.mp.cur = i
		}
	}
	before, err := m.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = m.confirmModelSwitch()
	after, err := m.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.notice, "already on") {
		t.Fatalf("same-session-model switch not detected: %q", m.notice)
	}
	if len(after.Entries) != len(before.Entries) {
		t.Fatal("same-model confirmation wrote a transcript entry")
	}
}

// F3 backstop: confirming a picker snapshot taken before a model switch must
// re-validate instead of pinning a level the new model cannot act on.
func TestEffortConfirmRevalidatesAfterModelSwitch(t *testing.T) {
	root, ag, id := routedMain(t)
	seedTwoModelEffortCatalog(t, ag)
	m := root.main

	stale, ok := newEffortPicker(ag, "stealth/ox-alpha", "")
	if !ok {
		t.Fatal("setup picker did not open")
	}
	high := -1
	for i, l := range stale.levels {
		if l.value == "high" {
			high = i
		}
	}
	if high < 0 {
		t.Fatal("setup levels lack high")
	}
	stale.cur = high
	m.ep = &stale

	if _, err := ag.SwitchModel(id, "vendor/beta"); err != nil {
		t.Fatal(err)
	}
	before, err := m.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = m.confirmEffort()
	if !strings.Contains(m.notice, "not a supported effort") {
		t.Fatalf("stale pick confirmed: notice %q", m.notice)
	}
	if m.ep != nil {
		t.Fatal("refused pick left the picker open")
	}
	after, err := m.store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Entries) != len(before.Entries) {
		t.Fatal("stale pick appended a transcript entry")
	}
	if got := ag.SessionReasoningEffort(id); got != "" {
		t.Fatalf("stale pick pinned %q", got)
	}
}

// F3 live vector: a catalog refresh while the picker is open rebuilds the
// levels; a refresh that removes all reasoning config closes it.
func TestEffortPickerRebuiltOnCatalogRefresh(t *testing.T) {
	root, ag, _ := routedMain(t)
	seedTwoModelEffortCatalog(t, ag)
	m := root.main

	m, _ = typeCommand(m, ":effort")
	if m.ep == nil {
		t.Fatal(":effort did not open the picker")
	}
	has := func(value string) bool {
		for _, l := range m.ep.levels {
			if l.value == value {
				return true
			}
		}
		return false
	}
	if !has("high") {
		t.Fatal("setup picker lacks high")
	}

	// Rewrite the disk cache (a real refresh writes it before catalogMsg is
	// dispatched) dropping high, then deliver the refresh.
	path := filepath.Join(t.TempDir(), "models-cache.json")
	ag.SetModelsCachePath(path)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	reduced := `{"models":{"stealth/ox-alpha":{"model":"stealth/ox-alpha","contextLength":100000,` +
		`"supportedParameters":["reasoning","tools"],` +
		`"reasoning":{"supported_efforts":["low"],"default_effort":"low","default_enabled":true,"mandatory":false},` +
		`"fetchedAt":"` + now + `"}},"catalogFetchedAt":"` + now + `"}`
	if err := os.WriteFile(path, []byte(reduced), 0o600); err != nil {
		t.Fatal(err)
	}
	m, _ = m.Update(catalogMsg{models: []agent.ModelInfo{{ID: "stealth/ox-alpha"}}})
	if m.ep == nil {
		t.Fatal("picker closed on a refresh that still offers levels")
	}
	if has("high") {
		t.Fatalf("picker kept a retired level: %+v", m.ep.levels)
	}
	if !has("low") {
		t.Fatalf("picker lost a live level: %+v", m.ep.levels)
	}

	// A refresh with no actionable reasoning config closes the picker with a
	// notice instead of leaving a stale snapshot open.
	plain := `{"models":{"stealth/ox-alpha":{"model":"stealth/ox-alpha","contextLength":100000,` +
		`"supportedParameters":["tools"],` +
		`"fetchedAt":"` + now + `"}},"catalogFetchedAt":"` + now + `"}`
	if err := os.WriteFile(path, []byte(plain), 0o600); err != nil {
		t.Fatal(err)
	}
	m, _ = m.Update(catalogMsg{models: []agent.ModelInfo{{ID: "stealth/ox-alpha"}}})
	if m.ep != nil {
		t.Fatal("picker stayed open after reasoning config vanished")
	}
	if !strings.Contains(m.notice, "picker closed") {
		t.Fatalf("picker dismissal without notice: %q", m.notice)
	}
}

// F1-residual: a stored pin the wire drops must not reach the footer.
// The footer falls back to the model's default (what an omitted field
// means) instead of claiming the illegal pin.
func TestFooterShowsDefaultForIllegalPin(t *testing.T) {
	m := footerFixture(t)
	seedEffortCatalog(t, m.svc.A)
	if _, err := m.svc.A.SetSessionReasoningEffort(m.sessID, "ultra"); err != nil {
		t.Fatal(err)
	}
	m.refreshReasoningEffort()
	got := stripANSI(m.footer())
	if strings.Contains(got, "[ultra]") {
		t.Fatalf("footer claims an illegal pin the wire drops: %q", got)
	}
	if !strings.Contains(got, "ox-alpha [medium]") {
		t.Fatalf("illegal pin should fall back to model default, got %q", got)
	}
}

// F2: refreshReasoningEffort must read the authoritative session model, not
// the cached footer copy m.model.
func TestRefreshReasoningEffortUsesSessionModel(t *testing.T) {
	root, ag, id := routedMain(t)
	seedTwoModelEffortCatalog(t, ag)
	m := root.main

	// Switch behind the footer's back: m.model stays stale on ox-alpha
	// (default medium) while the session runs vendor/beta (default none).
	if _, err := ag.SwitchModel(id, "vendor/beta"); err != nil {
		t.Fatal(err)
	}
	if m.model != "stealth/ox-alpha" {
		t.Fatalf("setup did not leave a stale footer model: %q", m.model)
	}
	m.refreshReasoningEffort()
	if m.reasoningEffort != "none" {
		t.Fatalf("footer used stale m.model: effort %q, want none (vendor/beta default)", m.reasoningEffort)
	}
	if got := stripANSI(m.footer()); !strings.Contains(got, "[none]") {
		t.Fatalf("footer shows stale-model default: %q", got)
	}
}

// F2: effort commands surface load errors instead of validating against the
// DefaultModel fallback.
func TestSetEffortSurfacesLoadError(t *testing.T) {
	root, _, id := routedMain(t)
	seedEffortCatalog(t, root.svc.A)
	m := root.main
	path := filepath.Join(root.store.Dir, id+".jsonl")
	if err := os.Rename(path, path+".preserved"); err != nil {
		t.Fatal(err)
	}
	m, _ = typeCommand(m, ":effort high")
	if strings.Contains(m.notice, "not a supported effort") || strings.Contains(m.notice, "no effort levels") {
		t.Fatalf("load error hidden behind blanket refusal: %q", m.notice)
	}
	if m.notice == "" {
		t.Fatal("unreadable session left no notice")
	}
}

// F7: after compaction the old pin vanishes from the viewport (which renders
// the spliced ContextEntries) but still drives SessionReasoningEffort and the
// footer + wire (which replay the full PathToLeaf branch). The footer pin is
// the visible signal of the surviving setting.
func TestPostCompactionViewportHidesPinButFooterKeepsIt(t *testing.T) {
	m := footerFixture(t)
	seedEffortCatalog(t, m.svc.A)
	if _, err := m.svc.A.SetSessionReasoningEffort(m.sessID, "high"); err != nil {
		t.Fatal(err)
	}
	appendUserMsg := func(text string) string {
		t.Helper()
		tr, err := m.store.Load(m.sessID)
		if err != nil {
			t.Fatal(err)
		}
		e := session.Entry{
			Type:     session.EntryMessage,
			ID:       session.NewID(),
			ParentID: tr.TipID(),
			Message:  &session.MessagePayload{Role: "user", Text: text},
		}
		if err := m.store.AppendToBranch(m.sessID, e); err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	appendUserMsg("before compaction")
	keepID := appendUserMsg("keep this")
	tr, err := m.store.Load(m.sessID)
	if err != nil {
		t.Fatal(err)
	}
	compaction := session.Entry{
		Type:             session.EntryCompaction,
		ID:               session.NewID(),
		ParentID:         tr.TipID(),
		Summary:          "brief",
		FirstKeptEntryID: keepID,
		Model:            "stealth/ox-alpha",
	}
	if err := m.store.AppendToBranch(m.sessID, compaction); err != nil {
		t.Fatal(err)
	}
	appendUserMsg("after compaction")

	// The full branch still carries the pin (footer + wire source of truth).
	if got := m.svc.A.SessionReasoningEffort(m.sessID); got != "high" {
		t.Fatalf("compaction dropped the pin: effort %q, want high", got)
	}
	tr, err = m.store.Load(m.sessID)
	if err != nil {
		t.Fatal(err)
	}
	path, err := tr.PathToLeaf()
	if err != nil {
		t.Fatal(err)
	}
	foundPin := false
	for _, e := range path {
		if e.Type == session.EntryReasoningChange && e.Effort == "high" {
			foundPin = true
		}
	}
	if !foundPin {
		t.Fatal("full branch lost the pre-compaction reasoning entry")
	}

	// The spliced context (viewport source) omits it by design.
	ctx, err := session.ContextEntries(tr)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ctx {
		if e.Type == session.EntryReasoningChange {
			t.Fatalf("spliced context leaked a pre-compaction reasoning entry: %+v", e)
		}
	}
	for _, it := range buildItems(tr) {
		if strings.Contains(it.text, "reasoning → high") {
			t.Fatalf("viewport shows a compacted-away pin row: %+v", it)
		}
	}

	// The footer still signals the surviving pin.
	m.refreshReasoningEffort()
	if got := stripANSI(m.footer()); !strings.Contains(got, "ox-alpha [high]") {
		t.Fatalf("footer lost the surviving pin after compaction: %q", got)
	}
}

// F2: an unreadable session must keep the passed model identity for the
// footer and surface the error instead of rendering empty with a blanket
// effort refusal.
func TestMainScreenKeepsModelIdentityOnUnreadableSession(t *testing.T) {
	root, _, id := routedMain(t)
	path := filepath.Join(root.store.Dir, id+".jsonl")
	if err := os.Rename(path, path+".preserved"); err != nil {
		t.Fatal(err)
	}
	m := newMainScreen(testConfig(), root.store, root.svc, id, "stealth/ox-alpha")
	if m.model != "stealth/ox-alpha" {
		t.Fatalf("unreadable session emptied the footer model: %q", m.model)
	}
	if m.notice == "" {
		t.Fatal("unreadable session left no notice")
	}
}
