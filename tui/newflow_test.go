package tui

import (
	"strings"
	"testing"

	"harness/agent"

	tea "charm.land/bubbletea/v2"
)

func TestModelPickerPinsConfiguredModelsAndSearchesCatalog(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.scr = newmodel
	n.mergeCatalog([]agent.ModelInfo{
		{ID: "vendor/paid", Name: "Paid Model", PromptPrice: "0.1", CompletionPrice: "0.2"},
		{ID: "vendor/free:free", Name: "Free Model", PromptPrice: "0", CompletionPrice: "0", SupportedParameters: []string{"tools"}},
		{ID: "stealth/ox-alpha", Name: "Old Default", PromptPrice: "0", CompletionPrice: "0"},
	})
	if len(n.lists) != 3 || n.lists[0].name != "stealth/ox-alpha" || n.lists[1].name != "vendor/free:free" {
		t.Fatalf("model ordering = %+v", n.lists)
	}
	n.filter.SetValue("free")
	visible := n.visibleModels()
	if len(visible) != 2 || visible[1].name != "vendor/free:free" {
		t.Fatalf("free search = %+v", visible)
	}
	n.filter.SetValue("")
	n, _ = n.updateModelKey(tea.KeyPressMsg(tea.Key{Code: 'k', Text: "k"}))
	if !strings.Contains(n.filter.Value(), "k") {
		t.Fatalf("letter k navigated instead of entering search: %q", n.filter.Value())
	}
}

func TestTrustedDefaultStillShowsModelPicker(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.dir = n.fb.displayPath()
	next, cmd := n.finish(tea.KeyPressMsg{Code: tea.KeyEnter})
	if next.scr != newmodel || next.loading == nil || cmd == nil {
		t.Fatalf("trusted default bypassed model picker: screen=%v loading=%v cmd=%v", next.scr, next.loading, cmd)
	}
}

func TestModelPickerCannotConfirmConfiguredFallbackWhileLoading(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.scr = newmodel
	n.dir = n.fb.displayPath()
	n.loadCatalog()
	next, cmd := n.finish(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil || next.scr != newmodel {
		t.Fatal("model confirmation escaped while provider catalogue was unresolved")
	}
	if strings.Contains(stripANSI(next.renderModel()), "stealth/ox-alpha") {
		t.Fatal("possibly retired configured model was rendered during catalogue load")
	}
}

func TestModelPickerCannotConfirmStaleCursorPastVisibleList(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.scr = newmodel
	n.dir = n.fb.displayPath()
	n.mergeCatalog([]agent.ModelInfo{
		{ID: "vendor/only", Name: "Only Model", PromptPrice: "0.1", CompletionPrice: "0.2"},
	})
	// A filter that matches nothing empties the list while the cursor still
	// points at the model it was on. Confirmation must not index past it.
	n.filter.SetValue("no-such-model")
	n.cur = 7
	next, cmd := n.finish(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil || next.scr != newmodel {
		t.Fatalf("stale cursor confirmed a session: screen=%v cmd=%v", next.scr, cmd)
	}
}

func TestModelPickerDropsConfiguredModelsMissingFromCatalog(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.scr = newmodel
	n.mergeCatalog([]agent.ModelInfo{
		{ID: "vendor/paid", PromptPrice: "0.1", CompletionPrice: "0.2"},
		{ID: "vendor/current:free", PromptPrice: "0", CompletionPrice: "0"},
	})
	if len(n.lists) != 2 {
		t.Fatalf("model list = %+v", n.lists)
	}
	if n.lists[0].name != "vendor/current:free" {
		t.Fatalf("first current model = %q", n.lists[0].name)
	}
	for _, model := range n.lists {
		if model.name == "stealth/ox-alpha" {
			t.Fatal("retired configured model survived current catalogue")
		}
	}
	if !strings.Contains(n.catalogErr, "no longer listed") {
		t.Fatalf("missing retirement explanation: %q", n.catalogErr)
	}
}

func TestModelPickerKeepsConfiguredFallbackWithoutCatalog(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.mergeCatalog(nil)
	if len(n.lists) != 1 || n.lists[0].name != "stealth/ox-alpha" {
		t.Fatalf("offline fallback = %+v", n.lists)
	}
}

func TestModelRowsSeparateIdentityFromFreeStatus(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.scr = newmodel
	n.dir = "~/work"
	n.width = 80
	n.lists = []modelDef{
		{
			name: "dots-studio/dots-3-note-preview:free",
			info: agent.ModelInfo{
				ID: "dots-studio/dots-3-note-preview:free", ContextLength: 512_000,
				PromptPrice: "0", CompletionPrice: "0",
				SupportedParameters: []string{"tools"}, InputModalities: []string{"image", "text"},
			},
		},
		{name: "minimax/minimax-m2.7", info: agent.ModelInfo{ID: "minimax/minimax-m2.7", PromptPrice: "0.1", CompletionPrice: "0.2"}},
		{name: "openrouter/free", title: "Free Models Router", info: agent.ModelInfo{ID: "openrouter/free", Name: "Free Models Router", PromptPrice: "0", CompletionPrice: "0"}},
	}

	got := stripANSI(n.renderModel())
	if !strings.Contains(got, "dots-3-note-preview  free") {
		t.Fatalf("free status was not separated from the model identity:\n%s", got)
	}
	for _, unwanted := range []string{"dots-studio/", ":free", "512k", "tools", "vision", "paid", "(default)", "2 models"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("model row retained %q:\n%s", unwanted, got)
		}
	}
	// The namespace-stripped slug of the free router is the bare word "free",
	// which would be indistinguishable from the free/paid status annotation.
	if !strings.Contains(got, "Free Models Router") {
		t.Fatalf("reserved model slug was not resolved to the provider's name:\n%s", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.TrimSpace(line) == "free" {
			t.Fatalf("model identity collapsed to a bare tier label:\n%s", got)
		}
	}
}

func TestModelRowForReservedSlugKeepsProviderHintWithoutCatalogName(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenEntry, "", "")
	n.scr = newmodel
	n.dir = "~/work"
	n.width = 80
	n.lists = []modelDef{
		{name: "openrouter/free", info: agent.ModelInfo{ID: "openrouter/free", PromptPrice: "0", CompletionPrice: "0"}},
	}

	got := stripANSI(n.renderModel())
	if !strings.Contains(got, "free  openrouter") {
		t.Fatalf("unnamed reserved slug lost its provider hint:\n%s", got)
	}
}

func TestModelLabelPrefersConciseSlugAndProviderNameOnlyWhenReserved(t *testing.T) {
	cases := []struct {
		name string
		def  modelDef
		want string
	}{
		{"plain slug", modelDef{name: "minimax/minimax-m2.7"}, "minimax-m2.7"},
		{"free variant slug", modelDef{name: "dots-studio/dots-3-note-preview:free"}, "dots-3-note-preview"},
		{"reserved with title", modelDef{name: "openrouter/free", title: "Free Models Router"}, "Free Models Router"},
		{"reserved without title", modelDef{name: "openrouter/free"}, "free"},
	}
	for _, tc := range cases {
		if got := modelLabel(tc.def); got != tc.want {
			t.Fatalf("%s: modelLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestModelLabelForFallsBackToSlugOnCatalogMiss(t *testing.T) {
	if got := modelLabelFor(nil, "openrouter/free"); got != "free" {
		t.Fatalf("catalog miss fell back to %q, want the bare slug", got)
	}
}

func TestModelProviderHintAppearsOnlyForTrueDisplayCollision(t *testing.T) {
	models := []modelDef{
		{name: "alpha/shared:free", info: agent.ModelInfo{ID: "alpha/shared:free"}},
		{name: "beta/shared:free", info: agent.ModelInfo{ID: "beta/shared:free"}},
		{name: "gamma/shared", info: agent.ModelInfo{ID: "gamma/shared", PromptPrice: "0.1", CompletionPrice: "0.2"}},
	}
	hints := modelProviderHints(models)
	if !hints["alpha/shared:free"] || !hints["beta/shared:free"] {
		t.Fatalf("same-name free models did not receive provider hints: %v", hints)
	}
	if hints["gamma/shared"] {
		t.Fatalf("paid variant received an unnecessary provider hint: %v", hints)
	}
}

func TestModelPickerStatusKeepsBackVisibleAtNarrowWidth(t *testing.T) {
	got := modelPickerStatus(48)
	if !strings.Contains(got, "esc back") {
		t.Fatalf("narrow model status lost the back action: %q", got)
	}
	if len([]rune(got)) > 48 {
		t.Fatalf("narrow model status is %d cells wide: %q", len([]rune(got)), got)
	}
}

func TestModelPickerPinsFiveUniqueRecentModelsBeforeConfiguredAndFree(t *testing.T) {
	p := newModelPicker(testConfig(), nil, "")
	p.applyCatalog(catalogMsg{
		recent: []string{"retired/model", "vendor/z", "vendor/z", "vendor/y", "vendor/x", "vendor/w", "vendor/v", "vendor/u"},
		models: []agent.ModelInfo{
			{ID: "vendor/z"}, {ID: "vendor/y"}, {ID: "vendor/x"}, {ID: "vendor/w"}, {ID: "vendor/v"}, {ID: "vendor/u"},
			{ID: "stealth/ox-alpha"}, {ID: "aaa/paid"}, {ID: "zzz/free:free"},
		},
	})
	want := []string{"vendor/z", "vendor/y", "vendor/x", "vendor/w", "vendor/v", "stealth/ox-alpha", "aaa/paid", "vendor/u", "zzz/free:free"}
	if len(p.lists) != len(want) {
		t.Fatalf("models = %+v", p.lists)
	}
	for i, id := range want {
		if p.lists[i].name != id {
			t.Fatalf("model %d = %q, want %q", i, p.lists[i].name, id)
		}
	}
	p.filter.SetValue("free")
	if visible := p.visibleModels(); len(visible) != 1 || visible[0].name != "zzz/free:free" {
		t.Fatalf("free search = %+v", visible)
	}
}
