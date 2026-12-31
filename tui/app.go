package tui

import (
	"errors"
	"harness/agent"
	"harness/config"
	"harness/session"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type Model struct {
	cfg   *config.Config
	store *session.Store
	agent *agent.Agent
	svc   *agent.Service

	screen screenID
	entry  entryModel
	newf   newflow
	resume resumepicker
	main   mainScreen

	notice string

	width  int
	height int
	// Assume focus until the terminal reports otherwise, including at startup.
	terminalBlurred bool
}

func New(cfg *config.Config, store *session.Store, ag *agent.Agent) Model {
	return Model{
		cfg:    cfg,
		store:  store,
		agent:  ag,
		svc:    agent.NewService(ag),
		screen: screenEntry,
		entry:  newEntry(),
	}
}

func Run(cfg *config.Config, store *session.Store, ag *agent.Agent) error {
	m := New(cfg, store, ag)
	final, err := tea.NewProgram(m).Run()
	if app, ok := final.(Model); ok {
		app.main.cancelPaste()
		app.main.stopReader()
	}
	return errors.Join(err, m.svc.Shutdown())
}

func (m Model) Init() tea.Cmd { return nil }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok && key.Text == "" {
		switch key.String() {
		case "ctrl+c":
			// The main screen owns conversation/draft copying. Escape cancels
			// work and Ctrl+Q quits; other screens ignore Ctrl+C.
			if m.screen == screenMain {
				return m, m.updateActive(msg)
			}
			return m, nil
		case "ctrl+q":
			return m, tea.Quit
		}
	}

	switch msg := msg.(type) {
	case tea.FocusMsg:
		m.terminalBlurred = false
		return m, nil
	case tea.BlurMsg:
		m.terminalBlurred = true
		m.main.footerHoverX = 0
		m.main.clicks = selectionClicks{}
		if m.main.selArmed {
			// A release outside the window may never arrive.
			m.main.follow = m.main.pressFollow && m.main.vp.AtBottom()
			m.main.clearSelection()
			cmd := m.main.renders()
			return m, cmd
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case catalogMsg:
		return m, m.updateActive(msg)
	case navMsg:
		// The terminal renderer can retain cells from the dense entry artwork
		// when diffing it against a sparse picker. Invalidate that frame once
		// on exit; ordinary picker updates still use incremental rendering.
		var repaint tea.Cmd
		if m.screen == screenEntry && msg.to != screenEntry {
			repaint = tea.ClearScreen
		}
		m.applyNav(msg)
		var catalog tea.Cmd
		if m.screen == screenMain {
			catalog = loadCatalog(m.agent)
		}
		if m.width > 0 && m.height > 0 {
			return m, tea.Batch(m.updateActive(tea.WindowSizeMsg{Width: m.width, Height: m.height}), catalog, repaint)
		}
		var render, activity tea.Cmd
		if m.screen == screenMain {
			activity = m.main.watchActivity()
			render = m.main.startLayout()
		}
		return m, tea.Batch(activity, catalog, repaint, render)
	}
	return m, m.updateActive(msg)
}

func (m *Model) updateActive(msg tea.Msg) tea.Cmd {
	// A temporary picker keeps the main screen. Deliver an outstanding
	// render there even while the picker owns keyboard input.
	if done, ok := msg.(layoutDoneMsg); ok && m.screen != screenMain {
		m.main.finishLayout(done)
		return nil
	}
	if m.screen != screenMain {
		switch event := msg.(type) {
		case readerBatch, exportDoneMsg, labelDoneMsg, transcriptCopiedMsg, keyRotationDone, noticeExpiredMsg:
			var cmd tea.Cmd
			m.main, cmd = m.main.Update(msg)
			return cmd
		case animationTickMsg:
			// Pause while covered. Rejoining will schedule a fresh tick.
			if event == m.main.animation {
				m.main.animation = animationTickMsg{}
			}
			return nil
		}
		msg = normalizeInput(msg)
	}
	switch m.screen {
	case screenEntry:
		mm, cmd := m.entry.Update(msg)
		m.entry = mm
		return cmd
	case screenNewflow:
		mm, cmd := m.newf.Update(msg)
		m.newf = mm
		return cmd
	case screenResume:
		mm, cmd := m.resume.Update(msg)
		m.resume = mm
		return cmd
	case screenMain:
		m.main.terminalBlurred = m.terminalBlurred
		mm, cmd := m.main.Update(msg)
		m.main = mm
		return cmd
	}
	return nil
}

func (m *Model) applyNav(msg navMsg) {
	m.main.cancelPaste()
	m.screen = msg.to
	switch msg.to {
	case screenNewflow:
		m.newf = newNewflow(m.cfg, m.agent, msg.from, msg.startDir, msg.seedModel)
	case screenResume:
		m.resume = newResumePicker(m.store, msg.from)
	case screenMain:
		sess, model := msg.sess, msg.model
		if sess == "" && msg.dir == "" && m.main.sessID != "" {
			m.notice = ""
			// A cost-refresh timer may have arrived while a picker was open.
			// Rejoin accounting without rebuilding a live conversation.
			m.main.input.cursor.IsBlinked = false
			m.main.costRefreshScheduled = false
			if tr, err := m.store.Load(m.main.sessID); err == nil {
				m.main.refreshCost(tr)
			}
			m.main.costRefreshNeeded = m.main.costMissing > 0
			m.svc.ReconcileCosts(m.main.sessID)
			return
		}
		fresh := false
		if sess == "" && msg.dir != "" {
			if model == "" {
				model = m.cfg.DefaultModel
			}
			meta, err := m.store.Create(msg.dir, "", model)
			if err != nil {
				m.openFailed(err)
				return
			}
			sess, model = meta.ID, meta.Model
			fresh = true
		}
		if !fresh {
			if _, err := m.agent.EnsureSessionCWD(sess); err != nil {
				m.openFailed(err)
				return
			}
		}
		m.main.stopReader()
		m.notice = ""
		m.restoreResearch(sess, fresh)
		m.main = newMainScreen(m.cfg, m.store, m.svc, sess, model)
		if m.notice != "" {
			m.main.setNotice("Discuss mode · could not save starting mode: " + m.notice)
			m.notice = ""
		}
	}
}

func (m *Model) openFailed(err error) {
	if m.main.sessID != "" {
		m.screen = screenMain
		m.main.setNotice(permissionText(err.Error()))
	} else {
		m.notice = permissionText(err.Error())
		m.screen = screenEntry
	}
}

func (m *Model) restoreResearch(sess string, fresh bool) {
	if fresh {
		m.svc.ClearGrants(sess)
		// Entry and :new both record the starting mode for future resumes.
		on := m.cfg.StartInDiscuss()
		if err := m.agent.InitFreshResearch(sess, on); err != nil {
			m.notice = err.Error()
			m.agent.SetSessionResearch(sess, true)
		}
		return
	}
	if on, found := m.agent.RecordedResearchState(sess); found {
		m.agent.SetSessionResearch(sess, on)
		return
	}
	// Older sessions have no recorded state. The safe, documented default is
	// discuss mode on, but opening one must never toggle whatever another
	// session happened to leave in memory.
	m.agent.SetSessionResearch(sess, true)
}

func (m Model) View() tea.View {
	var content string
	title := "Arken"
	switch m.screen {
	case screenEntry:
		content = lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.entry.View())
	case screenNewflow:
		content = placePopup(m.width, m.height, m.newf.View())
		title = "Arken · new"
	case screenResume:
		content = placePopup(m.width, m.height, m.resume.View())
		title = "Arken · resume"
	case screenMain:
		content = lipgloss.Place(m.width, m.height, lipgloss.Left, lipgloss.Top, m.main.View())
		title = "Arken · " + m.main.titleOrSession()
	}
	if m.notice != "" {
		content += "\n" + amber.Render(m.notice)
	}
	v := tea.NewView(lipgloss.Place(m.width, m.height, lipgloss.Left, lipgloss.Top, content))
	v.BackgroundColor = canvasBackground
	v.AltScreen = true
	v.ReportFocus = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.screen == screenMain && m.main.editorAvailable() {
		v.MouseMode = tea.MouseModeAllMotion
	}
	v.WindowTitle = title
	return v
}
