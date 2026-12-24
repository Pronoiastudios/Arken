package tui

import tea "charm.land/bubbletea/v2"

// There is at most one renderer in flight. While it runs, events update the
// authoritative UI state and mark another render pending; they are not queued
// behind Markdown work. A job owns copies of the item slices and only reads
// immutable cache entries. The mutable Glamour renderer is exclusively owned
// by that job until its reply arrives.
type layoutJob struct {
	epoch uint64
}

type layoutDoneMsg struct {
	job      *layoutJob
	snapshot *mainScreen
}

func (m mainScreen) expensiveLayout() bool {
	bytes := 0
	for _, items := range [][]item{m.items, m.live} {
		for _, it := range items {
			if it.kind == kindReason && (!m.showReason || !it.open) {
				continue
			}
			c, ok := m.renderCache[it.id]
			if !ok || !c.matches(it, &m) {
				bytes += len(it.text) + len(it.summary) + len(it.detail) + len(it.result)
				if bytes >= 8192 {
					return true
				}
			}
		}
	}
	return false
}

func (m *mainScreen) startLayout() tea.Cmd {
	if !m.renderPending || m.renderJob != nil || m.held != nil {
		return nil
	}
	job := &layoutJob{epoch: m.layoutEpoch}
	snapshot := *m
	snapshot.items = append([]item(nil), m.items...)
	snapshot.live = append([]item(nil), m.live...)
	for i := range snapshot.live {
		snapshot.live[i].liveText = nil
	}
	snapshot.blocks = nil
	m.renderJob, m.renderPending = job, false
	return func() tea.Msg {
		snapshot.renderBody()
		return layoutDoneMsg{job: job, snapshot: &snapshot}
	}
}

func (m *mainScreen) finishLayout(msg layoutDoneMsg) {
	if msg.job != m.renderJob {
		return // a different screen/session owns this result
	}
	m.renderJob = nil
	snapshot := msg.snapshot
	if msg.job.epoch != m.layoutEpoch || snapshot.md != m.md || snapshot.vp.Width() != m.vp.Width() || snapshot.showReason != m.showReason {
		m.renderPending = true
		return
	}
	// Install completed intermediate revisions during streaming so continuous
	// token arrival cannot starve display. A pending job then catches up to the
	// latest state. History/fold/width changes invalidate the old projection.
	anchor := m.readingAnchor()
	m.renderCache = snapshot.renderCache
	if m.held != nil {
		m.layoutDirty = true
		return
	}
	m.layout, m.blocks = snapshot.layout, snapshot.blocks
	body := m.decorateViewport(m.layout.body)
	if body != m.painted {
		m.vp.SetContent(body)
		m.painted = body
		m.restoreAnchor(anchor)
	}
	if m.searchMode && m.searchReveal {
		m.ensureSearchVisible(m.searchSpans, m.searchIndex)
		m.searchReveal = false
	}
	m.layoutDirty = m.renderPending
}
