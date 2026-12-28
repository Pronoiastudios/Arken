package tui

import (
	"time"

	"harness/agent"
	"harness/config"
	"harness/session"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	"charm.land/glamour/v2"
)

type pendingItem struct {
	path      string
	clipboard bool
}

type mainScreen struct {
	cfg   *config.Config
	store *session.Store
	svc   *agent.Service

	sessID string
	cwd    string
	model  string
	title  string
	yolo   bool

	terminalBlurred bool

	width      int
	height     int
	items      []item
	input      promptEditor
	draftPopup *draftPopup
	vp         viewport.Model
	md         *glamour.TermRenderer
	mdThk      *glamour.TermRenderer
	stream     *streamMD
	notice     string
	noticeKeys []string
	// Hint lifecycle is centralized in notices.go; punctuation has no role
	// in deciding whether a hint expires.
	noticeTransient bool
	noticeInline    bool
	noticeTurn      bool
	loopAlertTurn   string
	noticeProvider  bool
	retry           *agent.RetryStatus
	noticeExpires   time.Time
	noticeScheduled time.Time

	streaming        bool
	reader           *eventReader
	maintenance      *agent.Maintenance
	maintenanceKind  string
	maintenanceStart time.Time
	batching         bool
	inUpdate         bool
	renderPending    bool
	renderJob        *layoutJob
	layoutEpoch      uint64
	turnID           string
	localUserID      string
	finishedTurns    map[string]bool
	folds            map[string]bool
	renderCache      map[string]cachedBlock
	layout           *transcriptLayout
	held             *transcriptLayout
	layoutDirty      bool
	painted          string
	turnStart        time.Time
	localUser        string
	localUserImages  int
	live             []item
	perTurn          string
	queue            int
	queueItems       []agent.QueuedMessage
	queuePicker      *queuePicker
	footerHoverX     int // Screen column. Zero is in the left margin, outside the footer.

	lastTurnEntries      map[string]bool
	lastTurnCost         session.CostAccounting
	lastTurnUnsaved      bool
	cost                 float64
	costMissing          int
	costRevision         uint64
	costRefreshNeeded    bool
	costRefreshScheduled bool

	// blocks maps the last renderBody output: which content lines each
	// transcript block occupies. Click hit-testing reads this map so the
	// fold target always matches what is on screen.
	blocks []blockRef

	perm    *permDialog
	yoloAsk bool
	ip      *instructionPicker
	mp      *modelPicker
	ep      *effortPicker

	pending           []pendingItem
	attachMode        bool
	attach            string
	clipNameMode      bool
	clipName          string
	clipBytes         []byte
	rename            *longPrompt
	bp                *branchPicker
	labelMode         bool
	label             string
	labelBusy         bool
	exportMode        bool
	exportPath        string
	exportBusy        bool
	searchMode        bool
	searchReady       bool
	searchQuery       string
	searchCount       int
	searchIndex       int
	searchSpans       []searchSpan
	searchBase        string
	searchCachedQuery string
	searchReveal      bool
	keyMode           bool
	keyInput          textinput.Model
	history           []string
	histIdx           int
	histDraft         string
	showReason        bool
	reasoningEffort   string
	// effortHidden hides the footer [effort] suffix when the model has no
	// actionable reasoning config (Audit F1/D3): cache miss, unsupported
	// model, or nil reasoning metadata. The stored pin is untouched — the
	// transcript row remains the record — only the claim is withheld,
	// mirroring the effort-picker refusal predicate.
	effortHidden bool
	follow       bool
	pressFollow  bool
	selAnchor    selPoint
	selCursor    selPoint
	selArmed     bool
	selActive    bool
	selSeq       uint64
	clicks       selectionClicks
	edgeScroll   *selectionScroll
	foldArmed    bool
	animation    animationTickMsg
	animFrame    int
	cp           *commandPopup
	jobs         *jobsPopup
	at           atState
}

func newMainScreen(cfg *config.Config, store *session.Store, svc *agent.Service, sessID string, model string) mainScreen {
	m := mainScreen{
		cfg:        cfg,
		store:      store,
		svc:        svc,
		sessID:     sessID,
		model:      model,
		showReason: svc.ReasoningShown(sessID),
		follow:     true,
	}
	if model, yolo, err := svc.SyncModelTrustErr(sessID); err != nil {
		// Keep the constructor's model identity so the footer never renders
		// empty with a blanket effort refusal (Audit F2); the error is the
		// notice instead of a silent "".
		if m.model == "" {
			m.model = svc.A.SessionModel(sessID)
		}
		m.setNotice(err.Error())
	} else {
		m.model, m.yolo = model, yolo
	}
	m.pending = pendingFrom(svc.A, sessID, false)
	m.refreshReasoningEffort()
	m.refreshQueue()
	m.load()
	m.md, _ = arkenMarkdownRenderer(78)
	m.mdThk, _ = arkenThinkingRenderer(76)
	m.stream = newStreamMD(m.md)
	m.input = newPromptEditor(true)
	m.vp = viewport.New()
	m.vp.SetWidth(78)
	// A resumed conversation can be just as expensive as live output. The
	// first Update schedules its layout at the actual terminal width.
	if m.expensiveLayout() {
		m.renderPending, m.layoutDirty = true, true
	} else {
		m.painted = m.renderBody()
		m.vp.SetContent(m.painted)
		m.vp.GotoBottom()
	}
	return m
}

func (m *mainScreen) load() {
	m.layoutEpoch++
	tr, err := m.store.Load(m.sessID)
	if err != nil {
		m.setNotice(err.Error())
		return
	}
	m.cwd = tr.Header.CWD
	m.title = tr.Header.Title
	m.items = buildItems(tr)
	m.refreshCost(tr)
	m.svc.ReconcileCosts(m.sessID)
	m.costRefreshNeeded = m.costMissing > 0
	for i := range m.items {
		m.items[i].open = m.defaultBlockOpen(m.items[i].kind)
		if open, ok := m.folds[m.items[i].id]; ok {
			m.items[i].open = open
		}
	}
	m.layoutDirty = true
}

func (m *mainScreen) refreshCost(tr *session.Transcript) {
	accounting := session.TranscriptCost(tr)
	m.cost, m.costMissing = accounting.Total, len(accounting.Missing)
	if m.lastTurnEntries != nil {
		var turn session.Transcript
		for _, e := range tr.Entries {
			if m.lastTurnEntries[e.ID] || (e.Type == session.EntryProviderUsage && m.lastTurnEntries[e.TargetID]) {
				turn.Entries = append(turn.Entries, e)
			}
		}
		m.lastTurnCost = session.TranscriptCost(&turn)
	}
}

func (m mainScreen) defaultBlockOpen(kind itemKind) bool {
	if kind == kindReason {
		return m.cfg.ThinkingUnfolded()
	}
	if kind == kindTool {
		return m.cfg.ToolOutputExpanded()
	}
	return true
}

// hasTurnOutcome reports whether the durable transcript already carries a
// golden turn_outcome for turnID. Callers use it to enforce the rule that a
// persisted outcome needs no ephemeral grey hint for the same turn.
func hasTurnOutcome(store *session.Store, sessID, turnID string) bool {
	if store == nil || sessID == "" || turnID == "" {
		return false
	}
	tr, err := store.Load(sessID)
	if err != nil {
		return false
	}
	for _, e := range tr.Entries {
		if e.Type == session.EntryCustomMessage && e.CustomType == "turn_outcome" && e.TurnID == turnID {
			return true
		}
	}
	return false
}

func pendingFrom(ag *agent.Agent, sessID string, clip bool) []pendingItem {
	paths := ag.PendingImages(sessID)
	out := make([]pendingItem, 0, len(paths))
	for _, p := range paths {
		out = append(out, pendingItem{path: p, clipboard: clip})
	}
	return out
}
