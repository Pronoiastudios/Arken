package agent

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"harness/config"
	"harness/session"
	"harness/tools"
)

const orphanResultText = "error: tool execution was interrupted before this result was recorded"

const canceledResultText = "error: not run - the turn was canceled by the user"

var ErrUnsaved = session.ErrUnsaved

// Lock ownership: operationMu excludes turns and changes to their shared model/
// registry state, including during network waits. The TUI refuses those changes
// while Service is busy, and cancellation never takes operationMu. The store
// lease serializes leaf mutations across processes. windowMu guards catalogue caches.
// Service.mu owns scheduling/dialogs, not provider or storage I/O.
type Agent struct {
	cfg            *config.Config
	sys            *streamer
	store          *session.Store
	reg            *tools.Registry
	systemPrompt   string
	builtInPrompt  string
	promptCache    map[string]instructionSnapshot // guarded by operationMu
	out            io.Writer
	pendingMu      sync.Mutex
	pending        map[string][]pendingImage
	researchMu     sync.Mutex
	researchBySess map[string]bool
	research       bool
	researchDebt   bool
	piped          bool // set before the CLI accepts input
	windowMu       sync.Mutex
	catalog        windowCacheFile
	catalogFile    os.FileInfo
	catalogSaveErr error
	windowRetry    map[string]windowFallback
	modelsCache    string
	launchDir      string
	events         func(Event)
	operationMu    sync.Mutex
	sessionLocksMu sync.Mutex
	sessionLocks   map[string]*sessionLock

	mu           sync.Mutex
	activeCancel context.CancelFunc
}

func New(cfg *config.Config, store *session.Store, systemPrompt string, reg *tools.Registry, out io.Writer) *Agent {
	launchDir := "."
	if wd, err := os.Getwd(); err == nil {
		launchDir = wd
	}
	// Provider queueing may precede headers. Turn cancellation owns the wait.
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	client := &http.Client{Transport: &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 30 * time.Second}}
	baseURL := cfg.BaseURL
	if socket := cfg.CredentialSocket; socket != "" {
		baseURL = "http://arken-key-service/api/v1"
		client.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		}}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return &Agent{
		cfg: cfg,
		sys: &streamer{
			baseURL:           baseURL,
			apiKey:            cfg.APIKey,
			client:            client,
			credentialService: cfg.CredentialSocket != "",
		},
		store:          store,
		reg:            reg,
		systemPrompt:   systemPrompt,
		builtInPrompt:  systemPrompt,
		promptCache:    make(map[string]instructionSnapshot),
		out:            out,
		launchDir:      launchDir,
		pending:        map[string][]pendingImage{},
		researchBySess: map[string]bool{},
		windowRetry:    map[string]windowFallback{},
		sessionLocks:   map[string]*sessionLock{},
	}
}

type sessionLock struct {
	mu    sync.Mutex
	users int // holders plus waiters; guarded by sessionLocksMu
}

// Queue in-process mutations as before. After reaching the front of the
// local queue, take the file lease before using the persisted branch.
func (a *Agent) lockSession(sessID string) (func(), error) {
	if sessID == "" {
		return func() {}, nil
	}
	a.sessionLocksMu.Lock()
	lock := a.sessionLocks[sessID]
	if lock == nil {
		lock = &sessionLock{}
		a.sessionLocks[sessID] = lock
	}
	lock.users++
	a.sessionLocksMu.Unlock()
	lock.mu.Lock()
	releaseLocal := func() {
		lock.mu.Unlock()
		a.sessionLocksMu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(a.sessionLocks, sessID)
		}
		a.sessionLocksMu.Unlock()
	}
	lease, err := a.store.LockSession(sessID)
	if err != nil {
		releaseLocal()
		return nil, err
	}
	return func() {
		lease()
		releaseLocal()
	}, nil
}

func (a *Agent) SetAPIKey(key string) {
	a.sys.setAPIKey(key)
	a.windowMu.Lock()
	clear(a.windowRetry)
	a.windowMu.Unlock()
}

func (a *Agent) SetModelsCachePath(path string) {
	a.windowMu.Lock()
	defer a.windowMu.Unlock()
	a.modelsCache = path
	clear(a.windowRetry)
	a.catalog = windowCacheFile{}
	a.catalogFile = nil
	a.catalogSaveErr = nil
}

// Interrupt cancels the executing turn or manual compaction. The service
// additionally owns pre-start cancellation, maintenance and queued submissions.
// IsBusy remains true until RunTurn has settled persistence, even after cancel.
func (a *Agent) Interrupt() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeCancel != nil {
		a.activeCancel()
	}
}

func (a *Agent) IsBusy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activeCancel != nil
}

func (a *Agent) appendEntry(sessID string, parentID string, e *session.Entry) error {
	if e.ID == "" {
		e.ID = session.NewID()
	}
	e.ParentID = parentID
	if err := a.store.AppendToBranch(sessID, *e); err != nil {
		return err
	}
	a.emitResponseCost(*e)
	return nil
}

func (a *Agent) annotateSizeError(ctx context.Context, err error, tr *session.Transcript) error {
	if err == nil || tr == nil {
		return err
	}
	var sizeErr *contextLimitError
	if !errors.As(err, &sizeErr) {
		return err
	}
	ents, cerr := session.ContextEntries(tr)
	if cerr != nil {
		return err
	}
	model := a.modelForTranscript(tr)
	policy := a.imagePolicy(model)
	measured, ok := a.pendingContextTokens(tr, policy)
	if !ok {
		measured = estimateTokens(ents, policy)
	}
	window := a.contextWindow(ctx, model)
	windowNote := ""
	if window > 0 {
		windowNote = fmt.Sprintf(" This model's context window is about %d tokens.", window)
	}
	return fmt.Errorf("%w\n\nThe active history is estimated at about %d input tokens.%s Use :model to select a larger context window, or branch before the oversized turn and narrow its input. Original history remains saved.", err, measured, windowNote)
}

// A queued submission owns its snapshots until the user entry is saved.
// The service checks model trust under the same lease used by the turn.
type queuedSubmission struct {
	events    func(Event)
	images    []string
	preflight func(*session.Transcript, error) error
	steer     func(string, string) (string, error)
	accepted  bool
	completed bool
}

func (a *Agent) RunTurn(ctx context.Context, sessID, userText string) error {
	return a.runTurn(ctx, sessID, userText, nil)
}

func (a *Agent) runTurn(ctx context.Context, sessID, userText string, queued *queuedSubmission) (runErr error) {
	a.operationMu.Lock()
	defer a.operationMu.Unlock()
	if queued != nil {
		// Manual summaries also save responses. Only publish to the service
		// while this submission owns the turn.
		defer a.SetEventHandler(a.events)
		a.SetEventHandler(queued.events)
	}
	if err := a.store.Unsaved(sessID); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.mu.Lock()
	a.activeCancel = cancel
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.activeCancel = nil
		a.mu.Unlock()
	}()

	unlock, err := a.lockSession(sessID)
	if err != nil {
		return err
	}
	defer unlock()
	tr, err := a.store.Load(sessID)
	if err == nil {
		a.activateSessionResearch(sessID, tr)
	}
	if queued != nil {
		if checkErr := queued.preflight(tr, err); checkErr != nil {
			return checkErr
		}
	}
	if err != nil {
		return err
	}
	if _, err = a.sessionPrompt(tr.Header); err != nil {
		return err
	}
	turnID := turnIDFromContext(ctx)
	if turnID == "" {
		turnID = session.NewID()
	}
	ctx = tools.WithWebBranch(ctx, tr.BranchID)
	// Do not strand an unfit prompt as the first entry on a new branch.
	// Before acceptance the service can still keep it editable in the queue.
	if window, fresh := a.cachedWindow(a.modelForTranscript(tr)); fresh && int64(textUnits(userText))/4 >= window {
		return fmt.Errorf("prompt alone is estimated to fill the %d-token window · narrow the prompt or choose a larger window with :model", window)
	}
	tr, repaired, err := a.repairOrphans(sessID, turnID, tr)
	if err != nil {
		return err
	}
	a.setTurnDir(tr.Header.CWD)
	prevID := tr.TipID()
	if a.researchDebt {
		e := researchEntry(a.ResearchMode())
		if err := a.appendEntry(sessID, prevID, &e); err != nil {
			return err
		}
		prevID = e.ID
		a.researchDebt = false
	}

	var prepared preparedImages
	var images []string
	if queued != nil {
		images = queued.images
	} else {
		prepared, err = a.preparePendingImages(sessID)
		if err != nil {
			return err
		}
		images = prepared.snapshots
	}
	userEntry := session.Entry{
		ID: turnID, TurnID: turnID,
		Type:    session.EntryMessage,
		Message: &session.MessagePayload{Role: "user", Text: userText, Images: images, Piped: a.piped},
	}
	if err := a.appendEntry(sessID, prevID, &userEntry); err != nil {
		if queued == nil {
			// A failed flush may already have written the snapshot paths.
			if !errors.Is(err, ErrUnsaved) {
				a.discardSnapshots(sessID, prepared.snapshots)
			}
			a.restoreImages(sessID, prepared)
		}
		return err
	}
	if queued != nil {
		queued.accepted = true
	} else {
		prepared.accepted()
	}
	a.emit(Event{Kind: EventTurnStarted, MessageID: userEntry.ID, Text: userText, ImageCount: len(images)})
	if repaired > 0 {
		a.emitNotice(fmt.Sprintf("[repaired %d interrupted tool call(s) from an earlier turn]", repaired))
	}

	total := TurnUsage{CacheReadKnown: true}
	var chars int
	start := time.Now()
	var toolWatch toolCycleWatch
	loopAlerted := false
	alertLoop := func() {
		if loopAlerted || ctx.Err() != nil {
			return
		}
		loopAlerted = true
		const notice = "[possible repetition detected; turn continues — Esc to cancel]"
		if a.events != nil {
			a.emit(Event{Kind: EventLoopSuspected, Text: notice})
		} else {
			a.emitWarning(notice)
		}
	}

	parent := userEntry.ID
	completed := false
	hasOutput := false
	hasResponse := false
	interruptedTool := ""
	var outcomeRaw json.RawMessage
	var outcomeTarget string
	defer func() {
		if completed || errors.Is(runErr, ErrUnsaved) || (runErr == nil && ctx.Err() == nil) {
			return
		}
		// Durable amber outcome is the sole failure/interruption signal (the
		// TUI shows no separate hint for the same turn). It must carry the
		// provider reason and recovery advice. History maintenance alone must
		// not count as partial output from the failed turn.
		partialNote := "received output is partial"
		if !hasOutput {
			partialNote = "no output received"
		}
		var outcome, modelOutcome string
		if ctx.Err() != nil {
			if interruptedTool != "" {
				partialNote = "stopped during " + interruptedTool
			} else if hasOutput && !hasResponse {
				partialNote = "before an answer arrived"
			}
			outcome = "[turn interrupted by user — " + partialNote + "]"
		} else {
			detail := ""
			if runErr != nil {
				detail = strings.TrimSpace(strings.TrimPrefix(runErr.Error(), "turn failed: "))
			}
			if detail == "" {
				outcome = "[turn failed — " + partialNote + "]"
			} else {
				headline, advice, _ := strings.Cut(detail, "\n")
				outcome = "[turn failed — " + headline + " — " + partialNote + "]"
				var limit *contextLimitError
				if errors.As(runErr, &limit) {
					modelOutcome = "[Arken: Request exceeded the context limit — " + partialNote + "]"
				} else if advice != "" {
					modelOutcome = outcome
				}
				if advice = strings.TrimSpace(advice); advice != "" {
					outcome += "\n\n" + advice
				}
			}
		}
		e := session.Entry{Type: session.EntryCustomMessage, TurnID: turnID,
			CustomType: "turn_outcome", Content: outcome, ModelContent: modelOutcome, Display: true, RawResponse: outcomeRaw}
		if ctx.Err() != nil {
			e.TargetID = outcomeTarget
			if e.TargetID == "" {
				// An explicit boundary distinguishes a new empty attempt from
				// legacy outcomes whose interrupted reply must be inferred.
				e.ID = session.NewID()
				e.TargetID = e.ID
			}
		}
		if err := a.appendEntry(sessID, parent, &e); err != nil {
			runErr = err
		}
	}()

	// On a first turn there is no measured usage to trigger a budget check.
	// Resolve capabilities before building the first request as well.
	a.windowMu.Lock()
	useCatalog := a.modelsCache != ""
	a.windowMu.Unlock()
	if useCatalog {
		a.contextWindow(ctx, a.modelForTranscript(tr))
	}

	// Maintenance shares this execution lane. Try at most once per user turn,
	// including between completed tool batches if their results cross the
	// threshold. The splitter preserves the whole active user/tool turn.
	compactionAttempted := false
	recoveryAttempted := false
	providerRetries := 0
	rateLimitRetries := 0
	var retry RetryStatus
	contextStatus := false
	setContextStatus := func(text string) {
		contextStatus = true
		a.emitProviderStatus(text)
	}
	finishRecovery := func(resumed bool) {
		if retry.Phase == RetryAttempting && resumed && ctx.Err() == nil {
			retry.Phase = RetryRecovered
			a.emitRetry(retry)
		} else if contextStatus || retry.Phase != 0 {
			a.emitProviderStatus("")
		}
		contextStatus = false
		retry = RetryStatus{}
	}
	defer finishRecovery(false)
	for {
		outcomeTarget = ""
		// Use the same current history for the request and any size advice,
		// including tool rounds after compaction or recovery.
		tr, err = a.store.Load(sessID)
		if err != nil {
			return err
		}
		model := a.modelForTranscript(tr)
		pending, known := a.pendingContextTokens(tr, a.imagePolicy(model))
		if !compactionAttempted && known && pending >= a.compactThreshold(ctx, model) {
			compactionAttempted = true
			tr, err = a.maybeAutoCompact(ctx, sessID, tr)
			if err != nil {
				if errors.Is(err, ErrUnsaved) {
					return err
				}
				if ctx.Err() != nil {
					a.endTurn(a.summaryText(total, chars, start), total)
					return nil
				}
				return err
			}
			parent = tr.TipID()
			pending, known = a.pendingContextTokens(tr, a.imagePolicy(model))
		}
		req, err := a.requestFromTranscript(sessID, tr)
		if err != nil {
			return err
		}

		// An offline fallback is not a known model limit. Prefer measured
		// input plus new material over a fresh estimate of the entire chat.
		window, fresh := a.cachedWindow(req.Model)
		if window > 0 && !known {
			pending = ordinaryRequestTokens(req)
		}
		if fresh && pending >= window {
			return fmt.Errorf("estimated input exceeds the model window\n\nAbout %d input tokens for a %d-token window. Use :compact for older history, choose a larger window with :model, or branch before the oversized turn and narrow its input. Original history remains saved.", pending, window)
		}

		asstID := session.NewID()
		var parts []session.MessagePart
		var receivedText, receivedReason strings.Builder
		emitPart := func(kind string, value string) {
			if (retry.Phase != 0 || contextStatus) && strings.TrimSpace(value) != "" {
				finishRecovery(true)
			}
			buf, eventKind := &receivedText, EventChunk
			if kind == "reasoning" {
				buf, eventKind = &receivedReason, EventReasoning
			}
			start := buf.Len()
			buf.WriteString(value)
			if len(parts) > 0 && parts[len(parts)-1].Kind == kind {
				parts[len(parts)-1].End = buf.Len()
			} else {
				parts = append(parts, session.MessagePart{Kind: kind, Start: start, End: buf.Len()})
			}
			if a.events != nil {
				a.emit(Event{Kind: eventKind, Text: value, MessageID: asstID, Part: len(parts) - 1})
			} else if kind == "text" {
				a.emitText(value)
			}
		}
		var textWatch, reasoningWatch repetitionWatch
		turn, streamErr := a.sys.stream(ctx, req,
			func(s string) {
				emitPart("text", s)
				if !loopAlerted && textWatch.feed(s) {
					alertLoop()
				}
			},
			func(s string) {
				emitPart("reasoning", s)
				if !loopAlerted && reasoningWatch.feed(s) {
					alertLoop()
				}
			})
		if streamErr == nil {
			// Tool-only and empty completed responses need no visible text delta.
			finishRecovery(true)
		}
		if turn == nil {
			turn = &assistantTurn{}
		}
		total.Input += turn.Usage.Input
		total.Output += turn.Usage.Output
		total.CacheRead += turn.Usage.CacheRead
		// Early failures without evidence of a generation contribute no usage
		// to the turn's cache calculation.
		if streamErr == nil || turn.HasOutput || turn.GenerationID != "" || turn.Usage != (TurnUsage{}) {
			total.CacheReadKnown = total.CacheReadKnown && turn.Usage.CacheReadKnown
		}
		total.CacheWrite += turn.Usage.CacheWrite
		total.Reasoning += turn.Usage.Reasoning
		if turn.Usage.CostKnown {
			total.Cost += turn.Usage.Cost
			total.CostKnown = true
		}
		if turn.Usage.UpstreamCost != nil {
			if total.UpstreamCost == nil {
				total.UpstreamCost = new(float64)
			}
			*total.UpstreamCost += *turn.Usage.UpstreamCost
		}
		var badRequest *genericBadRequest
		if window > 0 && pending >= window-window/5 && errors.As(streamErr, &badRequest) {
			streamErr = fmt.Errorf("%w\n\nThe request may be too large (about %d input tokens for a %d-token window). Use :model to choose a larger window or branch before the oversized turn and narrow its input.", streamErr, pending, window)
		}
		var sizeErr *contextLimitError
		if !recoveryAttempted && ctx.Err() == nil && errors.As(streamErr, &sizeErr) && !turn.HasOutput {
			recoveryAttempted, compactionAttempted = true, true
			// Keep accounting from a rejected request without creating an empty
			// assistant or replaying the user's prompt/tool executions a second time.
			if err := a.recordProviderUsage(sessID, parent, turn.Raw, ""); err != nil {
				return errors.Join(streamErr, err)
			}
			tr, err = a.store.Load(sessID)
			if err != nil {
				return err
			}
			setContextStatus("[context limit reached; summarizing older turns before one retry]")
			_, err = a.compactHistory(ctx, sessID, tr, compactRecovery)
			if err != nil {
				return errors.Join(streamErr, err)
			}
			tr, err = a.store.Load(sessID)
			if err != nil {
				return err
			}
			parent = tr.TipID()
			a.emit(Event{Kind: EventHistoryChanged})
			setContextStatus("[context summarized; retrying provider request]")
			continue
		}
		// Display offsets address exactly the visible stream, including detail-only
		// reasoning. Provider replay metadata remains separately preserved.
		if receivedReason.String() != turn.Reasoning {
			var raw map[string]any
			_ = json.Unmarshal(turn.Raw, &raw)
			if raw == nil {
				raw = map[string]any{}
			}
			raw["display_reasoning"] = receivedReason.String()
			turn.Raw, _ = json.Marshal(raw)
		}
		if a.events == nil {
			fmt.Fprintln(a.out)
		}
		chars += len(turn.Text)

		calls := make([]session.ToolCall, 0, len(turn.ToolCalls))
		for _, c := range turn.ToolCalls {
			calls = append(calls, session.ToolCall{
				ID:            c.ID,
				Name:          c.Name,
				Arguments:     json.RawMessage(c.Arguments),
				ArgumentsText: c.Arguments,
			})
		}
		asst := session.Entry{
			ID: asstID, TurnID: turnID, Parts: parts, Model: req.Model,
			Type:              session.EntryMessage,
			Message:           &session.MessagePayload{Role: "assistant", Text: turn.Text, ToolCalls: calls},
			SystemPromptBytes: len(req.Messages[0].Content),
			RawResponse:       turn.Raw,
		}
		if streamErr == nil || turn.Text != "" || receivedReason.Len() > 0 {
			if err := a.appendEntry(sessID, parent, &asst); err != nil {
				return err
			}
			parent = asst.ID
			outcomeTarget = asst.ID
			hasResponse = hasResponse || turn.Text != "" || receivedReason.Len() > 0
			hasOutput = hasResponse || hasOutput || len(calls) > 0
		} else {
			// A connected stream may end before any visible text. Retain its
			// partial/usage metadata on the outcome, not a fake empty answer.
			outcomeRaw = turn.Raw
		}
		if streamErr != nil {
			if ctx.Err() != nil {
				a.emitNotice("[turn canceled]")
				a.endTurn(a.summaryText(total, chars, start), total)
				return nil
			}
			attempts := &providerRetries
			var temporary *transientProviderError
			if errors.As(streamErr, &temporary) && temporary.cause == RetryRateLimit {
				attempts = &rateLimitRetries
			}
			if delay, ok := providerRetryDelay(streamErr, *attempts); ok {
				// Persist received text before reconnecting. No tool from an unfinished
				// response executes, and existing tool results stay in the active path.
				partial := parent == asst.ID
				if partial {
					note := session.Entry{Type: session.EntryCustomMessage, TurnID: turnID, CustomType: "provider_recovery", Content: providerContinuation}
					if err := a.appendEntry(sessID, parent, &note); err != nil {
						return err
					}
					parent = note.ID
				} else if err := a.recordProviderUsage(sessID, parent, turn.Raw, ""); err != nil {
					return errors.Join(streamErr, err)
				}
				outcomeRaw = nil // accounting is now attached to the partial or usage entry
				(*attempts)++
				retry = RetryStatus{
					Phase: RetryWaiting, Cause: temporary.cause, Attempt: *attempts, Limit: providerRetryLimit,
					RetryAt: time.Now().Add(delay), Continuing: retry.Continuing || partial,
				}
				a.emitRetry(retry)
				if err := waitProviderRetry(ctx, time.Until(retry.RetryAt)); err != nil {
					a.endTurn(a.summaryText(total, chars, start), total)
					return nil
				}
				retry.Phase = RetryAttempting
				a.emitRetry(retry)
				continue
			}
			if temporary != nil && *attempts == providerRetryLimit {
				streamErr = fmt.Errorf("automatic retries exhausted: %w", streamErr)
			}
			return fmt.Errorf("turn failed: %w", a.annotateSizeError(ctx, streamErr, tr))
		}
		rateLimitRetries = 0

		if turn.Finish != "tool_calls" || len(turn.ToolCalls) == 0 {
			completed = true
			if queued != nil {
				queued.completed = true
			}
			a.endTurn(a.summaryText(total, chars, start), total)
			return nil
		}

		canceled := false
		batchCtx := ctx
		if len(turn.ToolCalls) > 1 {
			batchCtx = tools.WithSearchBatch(ctx)
		}
		for i, call := range turn.ToolCalls {
			if ctx.Err() != nil {
				if err := a.appendSyntheticResults(sessID, turnID, &parent, callIDs(turn.ToolCalls[i:])); err != nil {
					return err
				}
				canceled = true
				break
			}
			a.emit(Event{Kind: EventToolCall, MessageID: asstID, Tool: call.Name, CallID: call.ID, Arguments: json.RawMessage(call.Arguments)})
			res := a.executeTool(batchCtx, sessID, req.Model, call.Name, json.RawMessage(call.Arguments))
			if ctx.Err() != nil && res.IsError {
				interruptedTool = interruptedToolLabel(call)
			}
			a.emit(Event{Kind: EventToolResult, MessageID: asstID, Tool: call.Name, CallID: call.ID, Text: res.Content, Summary: firstLine(res.Content), IsError: res.IsError})
			if a.events == nil {
				fmt.Fprintf(a.out, "[tool %s -> %s]\n", call.Name, firstLine(res.Content))
			}

			result := session.Entry{
				TurnID: turnID,
				Type:   session.EntryMessage,
				Message: &session.MessagePayload{
					Role:       "toolResult",
					Text:       res.Content,
					Images:     res.Images,
					ToolCallID: call.ID,
					IsError:    res.IsError,
				},
			}
			if err := a.appendEntry(sessID, parent, &result); err != nil {
				return err
			}
			parent = result.ID

			if !loopAlerted && toolWatch.add(call, res) {
				alertLoop()
			}
			if ctx.Err() != nil && i+1 < len(turn.ToolCalls) {
				if err := a.appendSyntheticResults(sessID, turnID, &parent, callIDs(turn.ToolCalls[i+1:])); err != nil {
					return err
				}
				canceled = true
				break
			}
		}

		if canceled || ctx.Err() != nil {
			a.emitNotice("[turn canceled]")
			a.endTurn(a.summaryText(total, chars, start), total)
			return nil
		}
		if queued != nil {
			parent, err = queued.steer(parent, turnID)
			if err != nil {
				return err
			}
		}
	}
}

func interruptedToolLabel(call ToolCallAssembled) string {
	if call.Name == "web" {
		var args struct {
			URL string `json:"url"`
			Ref string `json:"fetch_ref"`
		}
		if jsonv2.Unmarshal([]byte(call.Arguments), &args, json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false)) == nil &&
			(strings.TrimSpace(args.URL) != "" || strings.TrimSpace(args.Ref) != "") {
			u, _ := url.Parse(strings.TrimSpace(args.URL))
			if strings.HasSuffix(strings.ToLower(args.Ref), ".pdf") ||
				u != nil && strings.HasSuffix(strings.ToLower(u.Path), ".pdf") {
				return "PDF fetch"
			}
			return "web fetch"
		}
	}
	return "the " + call.Name + " tool"
}

func callIDs(calls []ToolCallAssembled) []string {
	ids := make([]string, 0, len(calls))
	for _, c := range calls {
		ids = append(ids, c.ID)
	}
	return ids
}

func (a *Agent) appendSyntheticResults(sessID, turnID string, parent *string, callIDs []string) error {
	for _, id := range callIDs {
		e := session.Entry{
			Type: session.EntryMessage, TurnID: turnID,
			Message: &session.MessagePayload{
				Role:       "toolResult",
				Text:       canceledResultText,
				ToolCallID: id,
				IsError:    true,
			},
		}
		if err := a.appendEntry(sessID, *parent, &e); err != nil {
			return err
		}
		*parent = e.ID
	}
	return nil
}

func (a *Agent) repairOrphans(sessID, turnID string, tr *session.Transcript) (*session.Transcript, int, error) {
	ents, err := session.ContextEntries(tr)
	if err != nil {
		return tr, 0, err
	}
	orphans := collectOrphanedCalls(ents)
	if len(orphans) == 0 {
		return tr, 0, nil
	}
	tip := tr.TipID()
	for _, id := range orphans {
		e := session.Entry{
			Type: session.EntryMessage, TurnID: turnID,
			Message: &session.MessagePayload{
				Role:       "toolResult",
				Text:       orphanResultText,
				ToolCallID: id,
				IsError:    true,
			},
		}
		if err := a.appendEntry(sessID, tip, &e); err != nil {
			return tr, 0, err
		}
		tip = e.ID
	}
	tr, err = a.store.Load(sessID)
	return tr, len(orphans), err
}

func (a *Agent) setTurnDir(cwd string) {
	if cwd == "" {
		cwd = a.launchDir
	}
	a.reg.SetDir(cwd)
}

func (a *Agent) summaryText(u TurnUsage, chars int, start time.Time) string {
	cacheNote := ""
	if u.CacheRead > 0 {
		cacheNote = fmt.Sprintf(", cache read %d", u.CacheRead)
	}
	return fmt.Sprintf("[%d chars in %.1fs | tokens in %d%s, out %d]",
		chars, time.Since(start).Seconds(), u.Input, cacheNote, u.Output)
}

func firstLine(s string) string {
	if i := indexNewline(s); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > 80 {
		s = string(r[:80]) + "..."
	}
	return s
}

func indexNewline(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return i
		}
	}
	return -1
}
