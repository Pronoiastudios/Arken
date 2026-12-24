package tui

import (
	"path/filepath"
	"testing"

	"harness/config"
	"harness/session"
)

func freshModel(t *testing.T, cfg *config.Config) Model {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	ag := testAgent(t, store)
	m := New(cfg, store, ag)
	if m.cfg == nil {
		m.cfg = cfg
	}
	return m
}

func TestFreshSessionMode(t *testing.T) {
	on := true
	for _, tc := range []struct {
		name        string
		from        screenID
		setting     *bool
		wantDiscuss bool
	}{
		{"entry default", screenEntry, nil, false},
		{"seeded default", screenMain, nil, false},
		{"entry opt-in", screenEntry, &on, true},
		{"seeded opt-in", screenMain, &on, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.StartInDiscussOpt = tc.setting
			m := freshModel(t, cfg)
			m.applyNav(navMsg{to: screenMain, from: tc.from, dir: t.TempDir(), model: cfg.DefaultModel})
			if m.screen != screenMain {
				t.Fatalf("fresh session did not reach main: screen=%v notice=%q", m.screen, m.notice)
			}
			if got := m.agent.ResearchMode(); got != tc.wantDiscuss {
				t.Fatalf("fresh discuss mode = %v, want %v", got, tc.wantDiscuss)
			}
			if tc.wantDiscuss && (m.main.yolo || m.svc.Yolo(m.main.sessID)) {
				t.Fatal("trusted model enabled yolo in discuss mode")
			}
			if got, found := m.agent.RecordedResearchState(m.main.sessID); !found || got != tc.wantDiscuss {
				t.Fatalf("saved discuss mode = %v, found = %v, want %v", got, found, tc.wantDiscuss)
			}
		})
	}
}

func TestNewflowCompletionPreservesOrigin(t *testing.T) {
	n := newNewflow(testConfig(), nil, screenMain, t.TempDir(), "stealth/ox-alpha")
	n.dir = t.TempDir()
	n.modelPicker.preselect = "stealth/ox-alpha"
	n.scr = newmodel
	// created() without a catalog still needs a visible model; exercise done().
	cmd := n.done()
	msg, ok := cmd().(navMsg)
	if !ok {
		t.Fatalf("done() returned %T", cmd())
	}
	if msg.from != screenMain {
		t.Fatalf("newflow completion dropped origin: from=%v want screenMain", msg.from)
	}
	entry := newNewflow(testConfig(), nil, screenEntry, "", "")
	entry.dir = t.TempDir()
	cmd = entry.done()
	msg, ok = cmd().(navMsg)
	if !ok {
		t.Fatalf("done() returned %T", cmd())
	}
	if msg.from != screenEntry {
		t.Fatalf("entry completion origin = %v, want screenEntry", msg.from)
	}
}
