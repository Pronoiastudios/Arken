package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"harness/config"
	"harness/tools"
)

type chatMessage struct {
	imageTokens      int64 // local estimate only, never serialized
	Role             string
	Content          string
	Images           []string
	ToolCalls        []wireToolCall
	ToolCallID       string
	Reasoning        string
	ReasoningDetails []json.RawMessage
}

type contentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *wireImageURL `json:"image_url,omitempty"`
}

type wireImageURL struct {
	URL string `json:"url"`
}

type chatMessagePlain struct {
	Role             string            `json:"role"`
	Content          string            `json:"content,omitempty"`
	ToolCalls        []wireToolCall    `json:"tool_calls,omitempty"`
	ToolCallID       string            `json:"tool_call_id,omitempty"`
	Reasoning        string            `json:"reasoning,omitempty"`
	ReasoningDetails []json.RawMessage `json:"reasoning_details,omitempty"`
}

type chatMessageParts struct {
	Role             string            `json:"role"`
	Content          []contentPart     `json:"content"`
	ToolCalls        []wireToolCall    `json:"tool_calls,omitempty"`
	ToolCallID       string            `json:"tool_call_id,omitempty"`
	Reasoning        string            `json:"reasoning,omitempty"`
	ReasoningDetails []json.RawMessage `json:"reasoning_details,omitempty"`
}

func (m chatMessage) MarshalJSON() ([]byte, error) {
	if len(m.Images) == 0 {
		return json.Marshal(chatMessagePlain{
			Role: m.Role, Content: m.Content,
			ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID,
			Reasoning: m.Reasoning, ReasoningDetails: m.ReasoningDetails,
		})
	}
	parts := make([]contentPart, 0, len(m.Images)+1)
	if m.Content != "" {
		parts = append(parts, contentPart{Type: "text", Text: m.Content})
	}
	for _, u := range m.Images {
		parts = append(parts, contentPart{Type: "image_url", ImageURL: &wireImageURL{URL: u}})
	}
	return json.Marshal(chatMessageParts{
		Role: m.Role, Content: parts,
		ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID,
		Reasoning: m.Reasoning, ReasoningDetails: m.ReasoningDetails,
	})
}

func (m *chatMessage) UnmarshalJSON(data []byte) error {
	var probe struct {
		Role             string            `json:"role"`
		Content          json.RawMessage   `json:"content,omitempty"`
		ToolCalls        []wireToolCall    `json:"tool_calls,omitempty"`
		ToolCallID       string            `json:"tool_call_id,omitempty"`
		Reasoning        string            `json:"reasoning,omitempty"`
		ReasoningDetails []json.RawMessage `json:"reasoning_details,omitempty"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	m.Role = probe.Role
	m.Content = ""
	m.Images = nil
	m.ToolCalls = probe.ToolCalls
	m.ToolCallID = probe.ToolCallID
	m.Reasoning = probe.Reasoning
	m.ReasoningDetails = probe.ReasoningDetails
	if len(probe.Content) == 0 {
		return nil
	}

	var s string
	if err := json.Unmarshal(probe.Content, &s); err == nil {
		m.Content = s
		return nil
	}
	var parts []contentPart
	if err := json.Unmarshal(probe.Content, &parts); err != nil {
		return fmt.Errorf("message content is neither text nor parts: %w", err)
	}
	var texts []string
	for _, p := range parts {
		switch p.Type {
		case "text":
			texts = append(texts, p.Text)
		case "image_url":
			if p.ImageURL != nil {
				m.Images = append(m.Images, p.ImageURL.URL)
			}
		}
	}
	m.Content = strings.Join(texts, "\n")
	return nil
}

type wireToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireToolSpec `json:"function"`
}

type wireToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type wireReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type chatRequest struct {
	Model         string         `json:"model"`
	Messages      []chatMessage  `json:"messages"`
	Temperature   *float64       `json:"temperature,omitempty"`
	Stream        bool           `json:"stream"`
	Tools         []wireTool     `json:"tools,omitempty"`
	Reasoning     *wireReasoning `json:"reasoning,omitempty"`
	StreamOptions *streamOptions `json:"stream_options,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	baseline      *cacheBaseline // local only, nil for summaries
}

type streamChunk struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Choices  []struct {
		Delta struct {
			Content          string            `json:"content"`
			Reasoning        string            `json:"reasoning"`
			ReasoningDetails []json.RawMessage `json:"reasoning_details"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage          *wireUsage      `json:"usage"`
	Error          *providerError  `json:"error"`
	RouterMetadata json.RawMessage `json:"openrouter_metadata"`
}

type providerError struct {
	Message  string          `json:"message"`
	Code     json.RawMessage `json:"code"`
	Metadata struct {
		ErrorType   string          `json:"error_type"`
		LimitSource string          `json:"limit_source"`
		Reason      string          `json:"reason"`
		Headers     json.RawMessage `json:"headers"`
	} `json:"metadata"`
}

type genericBadRequest struct{ error }

type contextLimitError struct{ message string }

func (e *contextLimitError) Error() string { return e.message }

func (e providerError) asError(prefix string, status int, headers http.Header) error {
	var code string
	if err := json.Unmarshal(e.Code, &code); err != nil {
		code = string(e.Code)
	}
	codeStatus, _ := strconv.Atoi(code)
	if status == 0 {
		status = codeStatus // SSE errors arrive after HTTP 200.
	}
	message := e.Message
	if message == "" {
		message = e.Metadata.ErrorType
		if message == "" {
			message = code
		}
	}
	if message == "" {
		message = strings.TrimSuffix(prefix, ": ")
	} else {
		message = prefix + errorExcerpt(message)
	}
	if status == http.StatusPaymentRequired {
		if e.Metadata.LimitSource != "openrouter_in_flight_budget" {
			return errors.New(message)
		}
		err := errors.New(prefix + "OpenRouter request budget is temporarily full")
		now := time.Now()
		if wait := e.retryTiming(headers, false, now); wait > 0 {
			return e.classifyRetry(err, wait, now, RetryBudget)
		}
		return err
	}
	// Typed classifications take precedence over message heuristics. Output
	// limits, image/body size errors, quota and rate limits are not recoverable
	// by summarizing conversation history.
	if e.Metadata.ErrorType == "context_length_exceeded" || (e.Metadata.ErrorType == "" && code == "context_length_exceeded") {
		return &contextLimitError{message}
	}
	// A generic HTTP 400 is not a semantic error type; gateways commonly put
	// the specific context rejection in its message. Explicit rate/body codes
	// still prevent that fallback.
	if e.Metadata.ErrorType == "" && (status == 0 || status == http.StatusBadRequest) && (code == "" || code == "400") {
		lower := strings.ToLower(e.Message)
		if status == http.StatusBadRequest && (strings.TrimSpace(lower) == "provider returned error" || strings.TrimSpace(lower) == "") {
			return &genericBadRequest{errors.New(message)}
		}
		for _, marker := range []string{"maximum context length", "context length exceeded", "context_length_exceeded", "exceeds the context window", "exceeds model context", "prompt is too long", "input tokens exceed"} {
			if strings.Contains(lower, marker) {
				return &contextLimitError{message}
			}
		}
	}
	err := errors.New(message)
	kind := e.Metadata.ErrorType
	if kind == "" {
		kind = code
	}
	rateLimited := status == http.StatusTooManyRequests || codeStatus == http.StatusTooManyRequests || kind == "rate_limit_exceeded"
	if rateLimited || transientStatus(status) || transientStatus(codeStatus) ||
		kind == "server_error" || kind == "overloaded_error" || kind == "provider_overloaded" || kind == "provider_unavailable" {
		now := time.Now()
		wait := e.retryTiming(headers, rateLimited, now)
		cause := RetryProvider
		if rateLimited {
			cause = RetryRateLimit
		}
		return e.classifyRetry(err, wait, now, cause)
	}
	return err
}

func (e providerError) classifyRetry(err error, wait time.Duration, now time.Time, cause RetryCause) error {
	freeDaily := e.Metadata.LimitSource == "openrouter_free_tier_daily" ||
		e.Metadata.LimitSource == "openrouter_free_tier_per_day" ||
		e.Metadata.Reason == "free-models-per-day" || e.Metadata.Reason == "free_models_per_day"
	daily := freeDaily || e.Metadata.Reason == "per_day" || e.Metadata.Reason == "per-day" || e.Metadata.Reason == "daily"
	if wait <= maxProviderRetryWait && !(cause == RetryRateLimit && daily) {
		return &transientProviderError{err: err, retryAfter: wait, cause: cause}
	}
	if freeDaily && wait == 0 {
		// The free-model quota rolls over at the start of the next UTC day.
		wait = now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(now)
	}
	if wait > 0 {
		return fmt.Errorf("%w\nRetry after %s.", err, now.Add(wait).UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	return fmt.Errorf("%w\nThe daily request limit has been reached.", err)
}

func (e providerError) retryTiming(headers http.Header, rateLimited bool, now time.Time) time.Duration {
	if wait := providerRetryAfter(headers, rateLimited, now); wait > 0 {
		return wait
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(e.Metadata.Headers, &values) != nil {
		return 0
	}
	fallback := make(http.Header)
	for name, raw := range values {
		var value string
		if json.Unmarshal(raw, &value) == nil && value != "" {
			fallback.Add(name, value)
		}
	}
	return providerRetryAfter(fallback, rateLimited, now)
}

type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	PromptTokensDet  *struct {
		CachedTokens     *int `json:"cached_tokens"`
		CacheWriteTokens int  `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDet *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	// Legacy OpenRouter responses briefly exposed cache writes at the usage
	// top level. Accept them so existing fake providers and old captures remain
	// readable while preferring the current nested field.
	LegacyCacheWriteTokens int      `json:"cache_write_tokens,omitempty"`
	Cost                   *float64 `json:"cost"`
	CostDetails            *struct {
		UpstreamInferenceCost *float64 `json:"upstream_inference_cost"`
	} `json:"cost_details"`
}

type TurnUsage struct {
	Input          int
	Output         int
	CacheRead      int
	CacheReadKnown bool
	CacheWrite     int
	Reasoning      int
	Cost           float64
	CostKnown      bool
	UpstreamCost   *float64
}

const (
	maxStreamEventBytes = 16 << 20
	// An assistant record can store a field twice (arguments or display
	// reasoning). Each copy can take up to six JSON bytes per source byte.
	// Keep room under the store's 64 MiB limit for part offsets and wrappers.
	maxResponseBytes = 4 << 20
	maxResponseParts = 65_536
	maxResponseCalls = 128
)

var errResponseLimit = errors.New("provider response exceeded Arken's output limit")

type assistantTurn struct {
	HasOutput        bool // includes incomplete tool calls and opaque reasoning
	Text             string
	Reasoning        string
	ReasoningDetails []json.RawMessage
	Finish           string
	GenerationID     string
	Model            string
	Provider         string
	ToolCalls        []ToolCallAssembled
	Usage            TurnUsage
	CacheTrace       *cacheTrace
	Raw              json.RawMessage
}

func reasoningDetailsDelta(details []json.RawMessage) string {
	var out strings.Builder
	for _, raw := range details {
		var detail struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Summary string `json:"summary"`
		}
		if json.Unmarshal(raw, &detail) != nil {
			continue
		}
		switch detail.Type {
		case "reasoning.text":
			out.WriteString(detail.Text)
		case "reasoning.summary":
			out.WriteString(detail.Summary)
		}
	}
	return out.String()
}

func compatibleReasoningDetails(a, b map[string]any) bool {
	typeA, _ := a["type"].(string)
	typeB, _ := b["type"].(string)
	if typeA != typeB || (typeA != "reasoning.text" && typeA != "reasoning.summary") {
		return false
	}
	// Index is optional. Keep supporting deltas that omit it, but never let
	// malformed JSON values panic comparison or rounded floats collapse IDs.
	var indices [2]int64
	var indexed [2]bool
	for i, block := range []map[string]any{a, b} {
		if value, exists := block["index"]; exists && value != nil {
			number, ok := value.(json.Number)
			if !ok {
				return false
			}
			index, err := number.Int64()
			if err != nil || index < 0 {
				return false
			}
			indices[i], indexed[i] = index, true
		}
	}
	if indexed[0] && indexed[1] && indices[0] != indices[1] {
		return false
	}
	for _, key := range []string{"id", "format"} {
		av, _ := a[key].(string)
		bv, _ := b[key].(string)
		if av != "" && bv != "" && av != bv {
			return false
		}
	}
	return true
}

type ToolCallAssembled struct {
	ID        string
	Name      string
	Arguments string
}

func (u wireUsage) turn() TurnUsage {
	t := TurnUsage{Input: u.PromptTokens, Output: u.CompletionTokens}
	if u.PromptTokensDet != nil {
		if u.PromptTokensDet.CachedTokens != nil {
			t.CacheRead = *u.PromptTokensDet.CachedTokens
			t.CacheReadKnown = true
		}
		t.CacheWrite = u.PromptTokensDet.CacheWriteTokens
	}
	if t.CacheWrite == 0 {
		t.CacheWrite = u.LegacyCacheWriteTokens
	}
	if u.CompletionTokensDet != nil {
		t.Reasoning = u.CompletionTokensDet.ReasoningTokens
	}
	if u.Cost != nil {
		t.Cost = *u.Cost
		t.CostKnown = true
	}
	if u.CostDetails != nil {
		t.UpstreamCost = u.CostDetails.UpstreamInferenceCost
	}
	return t
}

type streamer struct {
	mu                sync.RWMutex
	baseURL           string
	apiKey            string
	client            *http.Client
	credentialService bool
}

func (s *streamer) setAPIKey(key string) {
	s.mu.Lock()
	s.apiKey = key
	s.mu.Unlock()
}

func (s *streamer) currentAPIKey() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.apiKey
}

func (s *streamer) authorize(req *http.Request) {
	if key := s.currentAPIKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

func (s *streamer) stream(ctx context.Context, req chatRequest, onText func(string), onReasoning func(string)) (result *assistantTurn, streamErr error) {
	req.Stream = true
	req.StreamOptions = &streamOptions{IncludeUsage: true}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("could not encode request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(s.baseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("could not build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	var trace *cacheTrace
	if req.baseline != nil {
		trace = req.traceRequest(body)
		httpReq.Header.Set("X-OpenRouter-Metadata", "enabled")
	}
	s.authorize(httpReq)

	resp, err := s.client.Do(httpReq)
	if err != nil {
		// A lost connection before headers does not establish that no work
		// was billed. Preserve the uncertainty even without a generation ID.
		turn := &assistantTurn{}
		turn.Raw = turn.raw(req.Model, true)
		return turn, transientTransport(fmt.Errorf("request to %s failed: %w", s.baseURL, err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Parse the bounded provider response before shortening it for display.
		errorBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		msg := fmt.Sprintf("provider returned HTTP %d", resp.StatusCode)
		var probe struct {
			Error *providerError `json:"error"`
			ID    string         `json:"id"`
			Usage *wireUsage     `json:"usage"`
		}
		var responseErr error
		if json.Unmarshal(errorBody, &probe) == nil && probe.Error != nil {
			responseErr = probe.Error.asError(msg+": ", resp.StatusCode, resp.Header)
		} else {
			e := providerError{Message: strings.TrimSpace(string(errorBody))}
			if e.Message != "" {
				msg += ": "
			}
			responseErr = e.asError(msg, resp.StatusCode, resp.Header)
		}
		// A proxy-generated 502 can mean the connection dropped after OpenRouter
		// received the request. Keep unknown cost just as for a direct disconnect.
		proxyFailure := s.credentialService && resp.StatusCode == http.StatusBadGateway &&
			strings.TrimSpace(string(errorBody)) == config.CredentialServiceFailure
		if probe.ID != "" || probe.Usage != nil || proxyFailure {
			turn := &assistantTurn{GenerationID: probe.ID}
			if probe.Usage != nil {
				turn.Usage = probe.Usage.turn()
			}
			turn.Raw = turn.raw(req.Model, true)
			return turn, responseErr
		}
		return nil, responseErr
	}

	turn := &assistantTurn{CacheTrace: trace}
	var text, reasoning strings.Builder
	var details reasoningAccumulator
	defer func() {
		turn.Text, turn.Reasoning = text.String(), reasoning.String()
		turn.ReasoningDetails = details.finish()
		if streamErr != nil {
			turn.ToolCalls = nil // An unfinished streamed call is never executable.
		}
		turn.Raw = turn.raw(req.Model, streamErr != nil)
		result = turn
	}()
	type callBuffer struct {
		id         string
		name, args strings.Builder
	}
	calls := map[int]*callBuffer{}
	remaining, parts := maxResponseBytes, 0
	lastPart := ""
	stopAtLimit := func() (*assistantTurn, error) {
		turn.Finish = "arken_response_limit"
		return nil, errResponseLimit
	}
	sawDone := false
	sawFinish := false

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1024*1024), maxStreamEventBytes)
	for {
		// Cancellation must also stop events already buffered by the scanner.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		payload, err := nextStreamPayload(sc)
		if cancelErr := ctx.Err(); cancelErr != nil {
			return nil, cancelErr
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, errResponseLimit) || errors.Is(err, bufio.ErrTooLong) {
			return stopAtLimit()
		}
		if err != nil {
			return nil, transientTransport(fmt.Errorf("stream interrupted: %w", err))
		}
		if bytes.Equal(payload, []byte("[DONE]")) {
			sawDone = true
			break
		}
		var chunk streamChunk
		if err := json.Unmarshal(payload, &chunk); err != nil {
			return nil, fmt.Errorf("could not decode stream chunk: %w", err)
		}
		if chunk.Usage != nil {
			turn.Usage = chunk.Usage.turn()
		}
		if trace != nil && len(chunk.RouterMetadata) > 0 {
			trace.observeRoute(chunk.RouterMetadata)
		}
		for _, value := range [][2]string{{chunk.ID, turn.GenerationID}, {chunk.Model, turn.Model}, {chunk.Provider, turn.Provider}} {
			if value[0] != "" {
				remaining -= len(value[0]) - len(value[1])
			}
		}
		if remaining < 0 {
			return stopAtLimit()
		}
		if chunk.ID != "" {
			turn.GenerationID = chunk.ID
		}
		if chunk.Model != "" {
			turn.Model = chunk.Model
		}
		if chunk.Provider != "" {
			turn.Provider = chunk.Provider
		}
		for _, ch := range chunk.Choices {
			d := ch.Delta
			remaining -= len(d.Content) + len(d.Reasoning)
			if ch.FinishReason != nil {
				remaining -= len(*ch.FinishReason) - len(turn.Finish)
			}
			for _, detail := range d.ReasoningDetails {
				remaining -= len(detail) + 64
			}
			for _, tc := range d.ToolCalls {
				remaining -= len(tc.ID) + len(tc.Function.Name) + len(tc.Function.Arguments) + 64
			}
			if remaining < 0 {
				return stopAtLimit()
			}
			turn.HasOutput = turn.HasOutput || d.Content != "" || d.Reasoning != "" || len(d.ReasoningDetails) > 0 || len(d.ToolCalls) > 0
			visibleReasoning := ""
			if onReasoning != nil {
				visibleReasoning = d.Reasoning
				if visibleReasoning == "" {
					visibleReasoning = reasoningDetailsDelta(d.ReasoningDetails)
				}
			}
			// A choice can emit two parts. Count switches before either
			// callback so a stopped choice never appears live but unsaved.
			for _, part := range []struct{ kind, value string }{{"reasoning", visibleReasoning}, {"text", d.Content}} {
				if part.value != "" && lastPart != part.kind {
					parts++
					lastPart = part.kind
				}
			}
			if parts > maxResponseParts {
				return stopAtLimit()
			}
			if visibleReasoning != "" {
				onReasoning(visibleReasoning)
			}
			if d.Content != "" && onText != nil {
				onText(d.Content)
			}
			text.WriteString(d.Content)
			reasoning.WriteString(d.Reasoning)
			for _, detail := range d.ReasoningDetails {
				details.add(detail)
			}
			for _, tc := range d.ToolCalls {
				if tc.Index < 0 {
					return nil, errors.New("provider returned a negative tool call index")
				}
				call := calls[tc.Index]
				if call == nil {
					if len(calls) >= maxResponseCalls {
						return stopAtLimit()
					}
					call = &callBuffer{}
					calls[tc.Index] = call
				}
				if tc.ID != "" {
					call.id = tc.ID
				}
				call.name.WriteString(tc.Function.Name)
				call.args.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != nil {
				turn.Finish = *ch.FinishReason
				sawFinish = true
			}
		}
		if chunk.Error != nil {
			return nil, chunk.Error.asError("provider error: ", 0, resp.Header)
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, transientTransport(fmt.Errorf("stream interrupted: %w", err))
	}
	// A known output limit/refusal is not a lost connection, even if the
	// provider also omitted its final transport marker.
	if sawFinish && turn.Finish != "stop" && turn.Finish != "tool_calls" && turn.Finish != "error" {
		return nil, fmt.Errorf("provider did not complete the response (finish_reason=%q)", errorExcerpt(turn.Finish))
	}
	if !sawDone {
		return nil, &transientProviderError{cause: RetryConnection, err: errors.New("stream interrupted: provider closed the response before [DONE]")}
	}
	if !sawFinish {
		return nil, &transientProviderError{cause: RetryConnection, err: errors.New("stream interrupted: provider ended without a finish reason")}
	}
	if turn.Finish == "error" {
		return nil, &transientProviderError{cause: RetryProvider, err: errors.New("provider ended the response with an error")}
	}
	if (turn.Finish == "tool_calls") != (len(calls) > 0) {
		return nil, errors.New("provider finish reason does not match its tool calls")
	}
	indices := make([]int, 0, len(calls))
	for index := range calls {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	seenIDs := map[string]bool{}
	for _, i := range indices {
		buf := calls[i]
		c := ToolCallAssembled{ID: buf.id, Name: buf.name.String(), Arguments: buf.args.String()}
		if c.ID == "" || c.Name == "" || seenIDs[c.ID] {
			return nil, errors.New("provider returned a tool call with missing or duplicate identity")
		}
		seenIDs[c.ID] = true
		if !json.Valid([]byte(c.Arguments)) || !strings.HasPrefix(strings.TrimSpace(c.Arguments), "{") {
			return nil, fmt.Errorf("provider returned invalid JSON object arguments for tool %q", errorExcerpt(c.Name))
		}
		turn.ToolCalls = append(turn.ToolCalls, c)
	}

	return turn, nil
}

func (turn *assistantTurn) raw(model string, partial bool) json.RawMessage {
	raw := map[string]any{
		"provider":      "openrouter",
		"model":         model,
		"finish_reason": turn.Finish,
	}
	if partial {
		if turn.Finish == "" {
			delete(raw, "finish_reason")
		}
		raw["partial"] = true
	}
	if turn.GenerationID != "" {
		raw["generation_id"] = turn.GenerationID
	}
	if turn.Model != "" {
		raw["model"] = turn.Model
	}
	if turn.Provider != "" {
		raw["provider_name"] = turn.Provider
	}
	if turn.CacheTrace != nil {
		raw["cache_trace"] = turn.CacheTrace
	}
	if turn.Reasoning != "" {
		raw["reasoning"] = turn.Reasoning
	}
	if len(turn.ReasoningDetails) > 0 {
		raw["reasoning_details"] = turn.ReasoningDetails
	}
	if turn.Usage.Input > 0 || turn.Usage.Output > 0 || turn.Usage.CostKnown {
		usage := map[string]any{
			"input": turn.Usage.Input, "output": turn.Usage.Output,
			"cache_read": turn.Usage.CacheRead, "cache_write": turn.Usage.CacheWrite,
			"cache_read_known": turn.Usage.CacheReadKnown,
		}
		if turn.Usage.Reasoning > 0 {
			usage["reasoning"] = turn.Usage.Reasoning
		}
		if turn.Usage.CostKnown {
			usage["cost"] = turn.Usage.Cost
		}
		if turn.Usage.UpstreamCost != nil {
			usage["cost_details"] = map[string]any{"upstream_inference_cost": *turn.Usage.UpstreamCost}
		}
		raw["usage"] = usage
	}
	rb, _ := json.Marshal(raw)
	return rb
}

// Accept standard multiline SSE data as well as the gateway's usual single
// JSON line. Complete JSON is emitted immediately, retaining compatibility
// with gateways that omit the empty separator between single-line events.
func nextStreamPayload(sc *bufio.Scanner) ([]byte, error) {
	var data []byte
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 && len(data) > 0 {
			return data, nil
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		value := bytes.TrimSpace(line[len("data:"):])
		if len(value) == 0 && len(data) == 0 {
			continue
		}
		if len(data) > 0 {
			data = append(data, '\n')
		}
		data = append(data, value...)
		if len(data) > maxStreamEventBytes {
			return nil, errResponseLimit
		}
		if bytes.Equal(data, []byte("[DONE]")) || json.Valid(data) {
			return data, nil
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(data) > 0 {
		// A clean transport EOF can still cut an unterminated SSE event
		// in half. Use the missing-DONE path for a partial JSON value,
		// preserving any earlier output limit or refusal.
		var raw json.RawMessage
		err := json.NewDecoder(bytes.NewReader(data)).Decode(&raw)
		if bytes.HasPrefix([]byte("[DONE]"), data) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, io.EOF
		}
		return data, nil
	}
	return nil, io.EOF
}

func errorExcerpt(excerpt string) string {
	if len(excerpt) > 1024 {
		excerpt = tools.BytePrefix(excerpt, 1024) + "..."
	}
	return excerpt
}
