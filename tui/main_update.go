package tui

import (
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

func normalizeInput(msg tea.Msg) tea.Msg {
	// Key.String returns Text verbatim. A composed input such as "left"
	// or "enter" is text, even when it spells a shortcut.
	if k, ok := msg.(tea.KeyPressMsg); ok && utf8.RuneCountInString(k.Text) > 1 {
		msg = tea.PasteMsg{Content: k.Text}
	}
	return msg
}

func (m mainScreen) Update(msg tea.Msg) (mainScreen, tea.Cmd) {
	// ExecProcess runs after this update returns. Ignore typeahead during
	// the handoff so an early paste cannot become a conversation draft.
	if m.rotatingKey {
		switch msg.(type) {
		case tea.KeyPressMsg, tea.PasteMsg, tea.MouseMsg:
			return m, nil
		}
	}
	if tick, ok := msg.(animationTickMsg); ok && tick != m.animation {
		return m, nil
	}
	if batch, ok := msg.(readerBatch); ok {
		if batch.reader != m.reader {
			return m, nil
		}
		msg = batch.events
	}
	msg = normalizeInput(msg)
	m.expireNotice(time.Now())
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, tea.MouseWheelMsg, tea.MouseClickMsg:
		m.clearTransientOnInput()
		m.footerHoverX = 0
	}
	m.inUpdate = true
	next, cmd := m.update(msg)
	next.inUpdate = false
	// A dialog can consume the timer that would reveal a blinking cursor.
	// Leave covered editors with a visible cursor for when they return.
	if !next.editorAvailable() {
		next.cancelPaste()
		next.input.cursor.IsBlinked = false
	}
	if next.perm != nil {
		if next.queuePicker != nil {
			next.queuePicker.editor.cursor.IsBlinked = false
		}
		if next.draftPopup != nil {
			next.draftPopup.editor.cursor.IsBlinked = false
		}
	}
	switch msg.(type) {
	case animationTickMsg, noticeExpiredMsg, tea.KeyPressMsg, tea.WindowSizeMsg:
		next.showJobIssues()
	}
	next.syncGeometry()
	renderCmd := next.startLayout()
	noticeCmd := next.scheduleNoticeExpiry()
	costCmd := next.scheduleCostRefresh()
	activity := next.watchActivity()
	return next, tea.Batch(cmd, activity, renderCmd, noticeCmd, costCmd)
}

func (m mainScreen) update(msg tea.Msg) (mainScreen, tea.Cmd) {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, tea.MouseWheelMsg, tea.WindowSizeMsg:
		m.clicks = selectionClicks{}
	}
	switch msg := msg.(type) {
	case keyRotationDone:
		m.rotatingKey = false
		m.showKeyRotationResult(msg.err)
		return m, nil
	case *selectionScroll:
		if m.edgeScroll != msg {
			return m, nil
		}
		if !m.selArmed || !m.editorAvailable() {
			m.edgeScroll = nil
			return m, nil
		}
		m.vp.SetYOffset(m.vp.YOffset() + msg.step)
		m.selCursor = m.selectionEdge(msg.step)
		cmd := m.scheduleScroll(msg.step)
		return m, cmd
	case atBatchMsg:
		if m.ip != nil && m.ip.find.scan == msg.scan {
			cmd := m.ip.find.receive(msg)
			return m, cmd
		}
		return m.atBatch(msg)
	case costRefreshMsg:
		if msg.session == m.sessID {
			m.costRefreshScheduled = false
			// Check the worker first so its final append is always followed
			// by one last refresh, even if it finishes during this read.
			active, revision, err := m.svc.CostRecoveryStatus(m.sessID)
			m.costRefreshNeeded = active
			if !active || revision != m.costRevision {
				if tr, loadErr := m.store.Load(m.sessID); loadErr == nil {
					m.refreshCost(tr)
					m.costRevision = revision
				}
			}
			if err != nil {
				m.setNotice(err.Error())
			}
		}
		return m, nil
	case noticeExpiredMsg:
		if msg.session == m.sessID && msg.deadline.Equal(m.noticeExpires) {
			m.expireNotice(msg.at)
		}
		return m, nil
	case layoutDoneMsg:
		m.finishLayout(msg)
		return m, nil
	case tea.MouseWheelMsg:
		if m.perm == nil && m.draftPopup != nil {
			return m.updateDraftPopup(msg)
		}
		if m.perm == nil && m.ip != nil {
			code := tea.KeyDown
			if msg.Button == tea.MouseWheelUp {
				code = tea.KeyUp
			}
			return m.instructionKey(tea.KeyPressMsg{Code: code})
		}
		if m.perm == nil && m.queuePicker != nil {
			if m.queuePicker.editing != "" {
				return m.updateQueueEditor(msg)
			}
			code := tea.KeyDown
			if msg.Button == tea.MouseWheelUp {
				code = tea.KeyUp
			}
			return m.queuePickerKey(tea.KeyPressMsg{Code: code})
		}
		if m.at.active && !m.popupAboveFinder() {
			switch msg.Button {
			case tea.MouseWheelUp:
				return m.atKey(tea.KeyPressMsg{Code: tea.KeyUp})
			case tea.MouseWheelDown:
				return m.atKey(tea.KeyPressMsg{Code: tea.KeyDown})
			}
		}
		if m.cp != nil && m.editorAvailable() {
			switch msg.Button {
			case tea.MouseWheelUp:
				m.cp.move(-1)
			case tea.MouseWheelDown:
				m.cp.move(1)
			}
			return m, nil
		}
		if !m.transcriptAvailable() {
			return m, nil
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		m.follow = false
		return m, cmd
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			if m.perm == nil && m.draftPopup != nil {
				m.clickDraft(msg.X, msg.Y)
				return m, nil
			}
			if m.hitPromptMarker(msg.X, msg.Y) {
				return m.openDraft()
			}
			switch m.footerTargetAt(msg.X, msg.Y) {
			case footerBottom:
				m.clearSelection()
				m.vp.GotoBottom()
				m.follow = true
				return m, nil
			case footerQueue:
				return runQueue(m)
			case footerJobs:
				return runJobs(m)
			}
		}
		if msg.Button == tea.MouseLeft && m.editorAvailable() && m.clickInViewport(msg.X, msg.Y) {
			// A press provisionally pauses follow so a chunk arriving
			// mid-gesture cannot yank the view before the drag starts.
			// A plain click without drag restores follow on release; only
			// a real drag keeps the view paused.
			wasFollow := m.follow
			m.follow = false
			m.clearSelection()
			m.pressFollow = wasFollow
			m.selSeq++
			m.held = m.layout
			m.selArmed = true
			m.foldArmed = true
			m.selAnchor = m.screenToContent(msg.X, msg.Y)
			m.selCursor = m.selAnchor
			return m, nil
		}
	case tea.MouseMotionMsg:
		if m.selArmed && m.editorAvailable() {
			cmd := m.dragTo(msg.X, msg.Y)
			return m, cmd
		}
		// A timer tick or a finished job can move the targets under a
		// stationary pointer. Resolve the cell against each new row.
		m.footerHoverX = 0
		if m.onFooter(msg.Y) {
			m.footerHoverX = msg.X
		}
		return m, nil
	case tea.MouseReleaseMsg:
		if !m.selArmed && !m.foldArmed {
			break
		}
		selWasArmed, foldWasArmed := m.selArmed, m.foldArmed
		armedFollow := m.pressFollow
		m.selArmed, m.foldArmed = false, false
		m.pressFollow = false
		m.edgeScroll = nil
		if !m.editorAvailable() {
			m.clearSelection()
			break
		}
		if foldWasArmed && m.clickInViewport(msg.X, msg.Y) && m.toggleReasonAt(msg.X, msg.Y) {
			m.clearSelection()
			if m.vp.AtBottom() {
				m.follow = armedFollow
			}
			m.renders()
			return m, nil
		}
		if foldWasArmed && !m.clickInViewport(msg.X, msg.Y) {
			// Press without drag released outside the transcript is a
			// slipped click, not a drag to the edge: drop it instead of
			// pinning an edge-clamped selection. A real drag that leaves
			// the viewport (fold already disarmed by motion) still extends
			// to the edge below.
			m.held = nil
			if m.vp.AtBottom() {
				m.follow = armedFollow
			}
			m.renders()
			return m, nil
		}
		if foldWasArmed && msg.Button == tea.MouseLeft && m.clickInViewport(msg.X, msg.Y) {
			released := m.screenToContent(msg.X, msg.Y)
			target := m.held.linkAt(m.selAnchor)
			if target != "" && nearPoint(m.selAnchor, released) && m.held.linkAt(released) == target {
				m.clearSelection()
				if m.vp.AtBottom() {
					m.follow = armedFollow
				}
				m.renders()
				return m, openWebLink(m.sessID, target)
			}
		}
		if selWasArmed {
			m.selCursor = m.clampToViewport(msg.X, msg.Y)
			if foldWasArmed && m.selCursor == m.selAnchor {
				m.selectClick(time.Now())
			} else {
				m.clicks = selectionClicks{}
			}
			m.selActive = m.selCursor != m.selAnchor
			if m.selActive {
				m.clearTransientOnInput()
			}
		}
		if !m.selActive {
			m.held = nil
			// No drag and no fold: a plain click is not an examination
			// gesture, so resume following if still at the live edge.
			if m.vp.AtBottom() {
				m.follow = armedFollow
			}
		}
		m.renders()
		return m, nil
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
	case linkOpenedMsg:
		if msg.session == m.sessID && msg.err != nil {
			m.setNotice("could not open link: " + msg.err.Error())
		}
		return m, nil
	case selectionCopiedMsg:
		if msg.session != m.sessID {
			return m, nil
		}
		if msg.err != nil {
			m.setNotice("clipboard write failed: " + msg.err.Error())
			return m, nil
		}
		// A late copy must not clear a newer selection: each press takes a
		// new sequence number, so only the matching selection is dropped.
		if msg.seq == m.selSeq && m.selActive {
			m.clearSelection()
		}
		m.setClipboardFeedback("(copied to clipboard)")
		return m, m.renders()
	case branchDoneMsg:
		return m.handleBranchDone(msg)
	case transcriptCopiedMsg:
		if msg.session == m.sessID {
			if strings.HasPrefix(msg.notice, "(") {
				m.setClipboardFeedback(msg.notice)
			} else {
				m.setNotice(msg.notice)
			}
		}
		return m, nil
	case labelDoneMsg:
		if msg.session != "" && msg.session != m.sessID {
			return m, nil
		}
		m.labelBusy = false
		if msg.err != nil {
			m.setNotice(msg.err.Error())
		} else if msg.label == "" {
			m.setTransient("(label removed)")
		} else {
			m.setTransient("(labeled the current branch point '" + msg.label + "')")
		}
		return m, m.renders()
	case exportDoneMsg:
		if msg.session != "" && msg.session != m.sessID {
			return m, nil
		}
		m.exportBusy = false
		if msg.err != nil {
			m.setNotice(msg.err.Error())
		} else {
			m.setTransient("(exported active branch to " + msg.path + ")")
		}
		return m, m.renders()
	case clipboardResult:
		return m.finishPaste(msg)
	case catalogMsg:
		if m.mp != nil {
			m.mp.receiveCatalog(msg)
		}
		m.refreshEffortPicker()
		m.refreshReasoningEffort()
		return m, nil
	case eventMsg:
		return m.handleEvent(msg.ev)
	case eventBatchMsg:
		m.reader = nil
		m.batching = true
		var commands []tea.Cmd
		for _, ev := range msg {
			var cmd tea.Cmd
			m, cmd = m.handleEvent(ev)
			commands = append(commands, cmd)
		}
		m.batching = false
		m.renders()
		return m, tea.Batch(commands...)
	case animationTickMsg:
		if !m.animationActive() {
			m.animation = animationTickMsg{}
			return m, nil
		}
		// Ticks advance motion frames only (spinner, yolo asterisk, branch
		// overlay). Transcript content arrives via events, so there is
		// nothing to rebuild here; View picks up the new frames.
		m.animFrame++
		if m.bp != nil {
			m.bp.frame = m.animFrame
		}
		return m, animationTick(m.animation)
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			// Copy held conversation text first, otherwise the visible draft.
			if m.selActive && m.transcriptAvailable() {
				return m.copySelection()
			}
			if m.editorAvailable() {
				return m.copyDraft()
			}
			return m, nil
		}
		if msg.String() == "ctrl+q" {
			return m, tea.Quit
		}
		if m.perm != nil {
			return m.permKey(msg)
		}
		if m.yoloAsk {
			return m.yoloConfirmKey(msg)
		}
		if m.jobs != nil {
			return m.jobsKey(msg)
		}
		if m.draftPopup != nil {
			return m.updateDraftPopup(msg)
		}
		if m.queuePicker != nil {
			return m.queuePickerKey(msg)
		}
		if m.ip != nil {
			return m.instructionKey(msg)
		}
		if m.mp != nil {
			return m.modelPopupKey(msg)
		}
		if m.ep != nil {
			return m.effortPopupKey(msg)
		}
		if m.bp != nil {
			return m.branchKey(msg)
		}
		if m.keyMode {
			return m.keyInputKey(msg)
		}
		if m.searchMode {
			return m.searchKey(msg)
		}
		if m.exportMode {
			return m.exportKey(msg)
		}
		if m.labelMode {
			return m.labelKey(msg)
		}
		if m.rename != nil {
			return m.renameKey(msg)
		}
		if m.attachMode {
			return m.attachKey(msg)
		}
		if m.clipNameMode {
			return m.clipNameKey(msg)
		}
		if m.at.active {
			return m.atKey(msg)
		}
		if m.cp != nil {
			switch msg.String() {
			case "up":
				m.cp.move(-1)
				return m, nil
			case "down":
				m.cp.move(1)
				return m, nil
			case "esc":
				m.cp = nil
				return m, nil
			case "enter":
				matches := m.cp.matches()
				if len(matches) == 0 {
					return m, nil
				}
				verb := matches[m.cp.cursor].verb
				m.clearSelection()
				return m.runVerb(verb)
			}
		}
		switch msg.String() {
		case "f2":
			if m.input.preview() {
				return m.openDraft()
			}
		case "ctrl+enter":
			if len(m.queueItems) == 0 {
				m.setTransient("No queued messages")
				return m, nil
			}
			item := m.queueItems[0]
			err := m.svc.ToggleQueuedSteering(m.sessID, item.ID)
			m.refreshQueue()
			if err != nil {
				m.setTransient(err.Error())
			} else if item.Steering {
				m.setTransient("Next queued message will wait for the turn to finish")
			} else {
				m.setTransient("Next queued message will be sent after tools")
			}
			return m, nil
		case "ctrl+n":
			if m.streaming || m.svc.IsAnyBusy() {
				m.setTransient(busyNotice)
				return m, nil
			}
			return m, navFromDir(screenNewflow, screenMain, m.cwd, m.model)
		case "ctrl+s":
			if m.streaming || m.svc.IsAnyBusy() {
				m.setTransient(busyNotice)
				return m, nil
			}
			return m, navFrom(screenResume, screenMain)
		case "tab":
			return runDiscuss(m)
		case "esc":
			reading := m.paste != nil
			m.cancelPaste()
			if m.selActive || m.selArmed {
				// Esc dismisses a held selection and also aborts an armed
				// press that never reached release (which otherwise falls
				// through to turn cancellation below). A gesture that never
				// became a selection leaves nothing behind; resume following
				// if still at the live edge.
				armedFollow := m.pressFollow
				m.clearSelection()
				m.clearNotice()
				if m.vp.AtBottom() {
					m.follow = armedFollow
				}
				return m, m.renders()
			}
			if m.maintenance != nil {
				if m.maintenance.Cancel() {
					m.setNotice("(canceling compaction…)")
				}
			} else if m.streaming || m.svc.IsBusy(m.sessID) {
				if m.svc.CancelTurn(m.sessID, m.turnID) {
					message := "Stopping turn…"
					if m.queue > 0 {
						message = "Stopping turn… · queued messages will run next"
					}
					m.setTurnNotice(message)
				}
			} else if reading {
				m.setTransient("(paste canceled)")
			} else {
				m.clearPendingPrompt()
			}
		case "ctrl+esc":
			if len(m.queueItems) > 0 {
				// Use the displayed identity: steering can consume the head
				// before this key arrives, leaving a different message next.
				err := m.svc.DropQueued(m.sessID, m.queueItems[0].ID)
				m.refreshQueue()
				if err != nil {
					m.setTransient(err.Error())
				} else {
					m.setTransient("(dropped the next queued message)")
				}
			}
		case "ctrl+y":
			if m.yolo {
				m.yolo = false
				m.svc.SetYolo(m.sessID, false)
				m.setTransient("(yolo off)")
			}
		case "ctrl+b":
			return m.openBranch()
		case "ctrl+k":
			m.clearSelection()
			return runReason(m)
		case "ctrl+r":
			if m.streaming {
				m.setTransient(busyNotice)
			} else {
				mm, cmd := runTitle(m)
				m = mm
				return m, cmd
			}
		case "ctrl+f":
			m.attachMode = true
			m.attach = ""
			m.setNotice("attach path:")
		case "ctrl+shift+v":
			return m.pasteClipboard()
		case "enter":
			if m.paste != nil {
				m.setClipboardFeedback("(reading clipboard · esc cancels)", "esc")
				return m, nil
			}
			m.clearSelection()
			return m.handleEnter()
		case "up":
			if m.input.canMove(-1) {
				return m.updateEditor(msg, true)
			}
			return m.historyRecall(1)
		case "down":
			if m.input.canMove(1) {
				return m.updateEditor(msg, true)
			}
			return m.historyRecall(-1)
		case "pgup":
			m.vp.PageUp()
			m.follow = false
		case "pgdown":
			m.vp.PageDown()
			m.follow = false
		case "ctrl+up":
			m.vp.ScrollUp(3)
			m.follow = false
		case "ctrl+down":
			m.vp.ScrollDown(3)
			m.follow = false
		case "end":
			m.clearSelection()
			m.renders()
			m.vp.GotoBottom()
			m.follow = true
		case "home":
			m.vp.GotoTop()
			m.follow = false
		default:
			return m.updateEditor(msg, true)
		}
	default:
		// The visible overlay owns all input, including asynchronous paste.
		if m.perm != nil || m.yoloAsk || m.jobs != nil || m.ep != nil || m.bp != nil {
			return m, nil
		}
		if m.draftPopup != nil {
			return m.updateDraftPopup(msg)
		}
		if m.queuePicker != nil {
			return m.updateQueueEditor(msg)
		}
		if m.ip != nil {
			if pasted, ok := msg.(tea.PasteMsg); ok && m.ip.confirm == "" && m.ip.preview == "" {
				return m, m.ip.filter(m.ip.find.finder.query + singleLinePaste(pasted.Content))
			}
			return m, nil
		}
		if m.mp != nil {
			var cmd tea.Cmd
			*m.mp, cmd = m.mp.updateFilter(msg)
			return m, cmd
		}
		if m.keyMode {
			var cmd tea.Cmd
			m.keyInput, cmd = m.keyInput.Update(msg)
			return m, cmd
		}
		if pasted, ok := msg.(tea.PasteMsg); ok {
			if m.rename != nil {
				m.rename.edit(pasted, flattenLines(pasted.Content), 1)
				return m, nil
			}
			value := singleLinePaste(pasted.Content)
			switch {
			case m.at.active:
				m.at.finder.narrow(value)
				return m, nil
			case m.searchMode:
				m.searchQuery += value
				if strings.TrimSpace(m.searchQuery) == "" {
					m.searchReady = false
					m.setNotice("search the viewport:")
					m.renders()
				} else {
					m.applySearch(false)
				}
				return m, nil
			case m.exportMode:
				m.exportPath += value
				return m, nil
			case m.labelMode:
				m.label += value
				return m, nil
			case m.attachMode:
				m.attach += value
				return m, nil
			case m.clipNameMode:
				m.clipName += value
				return m, nil
			}
		}
		if m.editorAvailable() {
			return m.updateEditor(msg, false)
		}
	}
	m.renders()
	return m, nil
}
