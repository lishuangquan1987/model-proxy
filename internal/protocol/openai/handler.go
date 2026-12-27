// Package openai 实现 OpenAI chat completions 的入站协议适配器。
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
)

const openAIProtocol = "openai"

// Handler 处理 OpenAI chat completions 请求；协议适配器只依赖 core.Service。
type Handler struct {
	svc      core.Service
	provider string
}

// NewChatCompletionsHandler 构造 providerID 对应的 OpenAI /v1/chat/completions 处理器。
func NewChatCompletionsHandler(svc core.Service, providerID string) http.Handler {
	return &Handler{svc: svc, provider: providerID}
}

// ServeHTTP 解析入站请求，按请求的 stream 字段返回 SSE 或聚合后的完整 JSON。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, stream, requestedModel, includeUsage, err := parseRequest(r)
	if err != nil {
		h.svc.RecordParseError(r.Context(), h.provider, openAIProtocol, requestedModel, err)
		writeError(w, err)
		return
	}
	callCtx := gateway.WithChatMeta(r.Context(), openAIProtocol, stream)
	inputTokens, err := h.svc.CountTokens(callCtx, h.provider, req)
	if err != nil {
		// CountTokens 不写用量记录。仅通过可选接口补一条零 token 错误记录；
		// 绝不再次调用 Chat/预检，避免瞬时失败在第二次成功时触发真实推理。
		if recorder, ok := h.svc.(core.PreflightErrorRecorder); ok {
			recorder.RecordPreflightError(callCtx, h.provider, openAIProtocol, requestedModel, err)
		}
		writeError(w, err)
		return
	}
	if !stream {
		h.serveNonStream(w, callCtx, req, requestedModel, inputTokens)
		return
	}
	h.serveStream(w, callCtx, req, requestedModel, includeUsage, inputTokens)
}

func (h *Handler) serveNonStream(w http.ResponseWriter, ctx context.Context, req core.ChatRequest, requestedModel string, inputTokens int) {
	var events []core.StreamEvent
	if err := h.svc.Chat(ctx, h.provider, req, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	}); err != nil {
		writeError(w, err)
		return
	}
	completion := aggregateCompletion(events, requestedModel, inputTokens, h.svc.CountOutput(events))
	_ = writeJSON(w, http.StatusOK, completion)
}

func (h *Handler) serveStream(w http.ResponseWriter, ctx context.Context, req core.ChatRequest, requestedModel string, includeUsage bool, inputTokens int) {
	created := time.Now().Unix()
	id := "chatcmpl-" + uuid.NewString()
	idLocked := false
	indexer := newToolCallIndexer()
	events := make([]core.StreamEvent, 0, 16)
	sse := newSSEWriter(w)
	var writeErr error
	finished := false

	sink := func(e core.StreamEvent) error {
		if writeErr != nil {
			return writeErr
		}
		events = append(events, e)
		switch e.Kind {
		case core.EventSignatureDelta:
			// OpenAI 侧不输出 Anthropic 签名。
			return nil
		case core.EventStart:
			if !idLocked && e.MessageID != "" {
				id = e.MessageID
			}
		}
		chunk, ok := encodeStreamEvent(e, id, requestedModel, created, indexer)
		if !ok {
			return nil
		}
		idLocked = true
		if err := sse.writeChunk(chunk); err != nil {
			writeErr = err
			return err
		}
		if e.Kind == core.EventFinish {
			finished = true
		}
		return nil
	}

	err := h.svc.Chat(ctx, h.provider, req, sink)
	if writeErr != nil {
		// 写/Flush 失败已经回传给 provider；连接已不可写，不再尝试错误事件或 [DONE]。
		return
	}
	writeUsage := func() error {
		if !includeUsage {
			return nil
		}
		outputTokens := h.svc.CountOutput(events)
		return sse.writeChunk(streamChunk{
			ID:      id,
			Object:  "chat.completion.chunk",
			Created: created,
			Model:   requestedModel,
			Choices: []streamChoice{},
			Usage: &tokenUsage{
				PromptTokens:     inputTokens,
				CompletionTokens: outputTokens,
				TotalTokens:      inputTokens + outputTokens,
			},
		})
	}
	if err != nil {
		if !sse.started {
			writeError(w, err)
			return
		}
		if finished {
			// The client already received a terminal finish_reason; a later provider error
			// must not append a contradictory error frame after a completed response.
			_ = writeUsage()
			_ = sse.writeDone()
			return
		}
		_ = sse.writeChunk(errorEnvelope{Error: describeError(err)})
		_ = sse.writeDone()
		return
	}

	if err := writeUsage(); err != nil {
		return
	}
	_ = sse.writeDone()
}

type tokenUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type functionCallOut struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type toolCallOut struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Function functionCallOut `json:"function"`
}

type completionMessage struct {
	Role             string        `json:"role"`
	Content          string        `json:"content"`
	ReasoningContent string        `json:"reasoning_content,omitempty"`
	ToolCalls        []toolCallOut `json:"tool_calls,omitempty"`
}

type completionChoice struct {
	Index        int               `json:"index"`
	Message      completionMessage `json:"message"`
	FinishReason string            `json:"finish_reason"`
}

type chatCompletion struct {
	ID      string             `json:"id"`
	Object  string             `json:"object"`
	Created int64              `json:"created"`
	Model   string             `json:"model"`
	Choices []completionChoice `json:"choices"`
	Usage   tokenUsage         `json:"usage"`
}

type toolCallAggregate struct {
	id        string
	name      string
	arguments strings.Builder
}

func aggregateCompletion(events []core.StreamEvent, requestedModel string, inputTokens, outputTokens int) chatCompletion {
	id := "chatcmpl-" + uuid.NewString()
	var content, reasoning strings.Builder
	finish := "stop"
	indexer := newToolCallIndexer()
	toolCalls := make(map[int]*toolCallAggregate)

	for _, e := range events {
		switch e.Kind {
		case core.EventStart:
			if e.MessageID != "" {
				id = e.MessageID
			}
		case core.EventTextDelta:
			content.WriteString(e.Text)
		case core.EventReasoningDelta:
			reasoning.WriteString(e.Text)
		case core.EventToolCallStart:
			idx := indexer.resolve(e)
			call := toolCalls[idx]
			if call == nil {
				call = &toolCallAggregate{}
				toolCalls[idx] = call
			}
			if e.ToolCallID != "" {
				call.id = e.ToolCallID
			}
			if e.ToolName != "" {
				call.name = e.ToolName
			}
		case core.EventToolCallDelta:
			idx := indexer.resolve(e)
			call := toolCalls[idx]
			if call == nil {
				call = &toolCallAggregate{}
				toolCalls[idx] = call
			}
			if call.id == "" && e.ToolCallID != "" {
				call.id = e.ToolCallID
			}
			call.arguments.WriteString(e.ArgsDelta)
		case core.EventFinish:
			finish = openAIFinishReason(e.FinishReason)
		}
	}

	message := completionMessage{Role: "assistant", Content: content.String()}
	if reasoning.Len() > 0 {
		message.ReasoningContent = reasoning.String()
	}
	if len(toolCalls) > 0 {
		// 非流式数组没有 index 字段，按 OpenAI 并行调用的序号顺序输出，确保与流式聚合一致。
		indices := make([]int, 0, len(toolCalls))
		for idx := range toolCalls {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		message.ToolCalls = make([]toolCallOut, 0, len(indices))
		for _, idx := range indices {
			call := toolCalls[idx]
			message.ToolCalls = append(message.ToolCalls, toolCallOut{
				ID:   call.id,
				Type: "function",
				Function: functionCallOut{
					Name:      call.name,
					Arguments: call.arguments.String(),
				},
			})
		}
	}
	return chatCompletion{
		ID:      id,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   requestedModel,
		Choices: []completionChoice{{
			Index:        0,
			Message:      message,
			FinishReason: finish,
		}},
		Usage: tokenUsage{
			PromptTokens:     inputTokens,
			CompletionTokens: outputTokens,
			TotalTokens:      inputTokens + outputTokens,
		},
	}
}

type streamChoice struct {
	Index        int    `json:"index"`
	Delta        any    `json:"delta"`
	FinishReason string `json:"finish_reason,omitempty"`
}

type streamChunk struct {
	ID      string         `json:"id"`
	Object  string         `json:"object"`
	Created int64          `json:"created"`
	Model   string         `json:"model"`
	Choices []streamChoice `json:"choices"`
	Usage   *tokenUsage    `json:"usage,omitempty"`
}

func encodeStreamEvent(e core.StreamEvent, id, model string, created int64, indexer *toolCallIndexer) (streamChunk, bool) {
	chunk := streamChunk{ID: id, Object: "chat.completion.chunk", Created: created, Model: model}
	switch e.Kind {
	case core.EventStart:
		chunk.Choices = []streamChoice{{Index: 0, Delta: map[string]any{"role": "assistant", "content": ""}}}
	case core.EventTextDelta:
		chunk.Choices = []streamChoice{{Index: 0, Delta: map[string]any{"content": e.Text}}}
	case core.EventReasoningDelta:
		chunk.Choices = []streamChoice{{Index: 0, Delta: map[string]any{"reasoning_content": e.Text}}}
	case core.EventToolCallStart:
		idx := indexer.resolve(e)
		chunk.Choices = []streamChoice{{Index: 0, Delta: map[string]any{"tool_calls": []any{map[string]any{
			"index":    idx,
			"id":       e.ToolCallID,
			"type":     "function",
			"function": map[string]any{"name": e.ToolName, "arguments": ""},
		}}}}}
	case core.EventToolCallDelta:
		idx := indexer.resolve(e)
		chunk.Choices = []streamChoice{{Index: 0, Delta: map[string]any{"tool_calls": []any{map[string]any{
			"index":    idx,
			"function": map[string]any{"arguments": e.ArgsDelta},
		}}}}}
	case core.EventFinish:
		chunk.Choices = []streamChoice{{Index: 0, Delta: map[string]any{}, FinishReason: openAIFinishReason(e.FinishReason)}}
	default:
		return streamChunk{}, false
	}
	return chunk, true
}

// toolCallIndexer 将缺省的 tool_call Index 按首次出现顺序从 0 分配，
// 并把带 ID 的 start/delta 关联到同一调用；显式 Index 原样保留。
type toolCallIndexer struct {
	byID    map[string]int
	used    map[int]bool
	last    int
	hasLast bool
}

func newToolCallIndexer() *toolCallIndexer {
	return &toolCallIndexer{byID: map[string]int{}, used: map[int]bool{}}
}

func (x *toolCallIndexer) resolve(e core.StreamEvent) int {
	if e.Index != nil {
		idx := *e.Index
		x.used[idx] = true
		x.last, x.hasLast = idx, true
		if e.ToolCallID != "" {
			x.byID[e.ToolCallID] = idx
		}
		return idx
	}
	if e.ToolCallID != "" {
		if idx, ok := x.byID[e.ToolCallID]; ok {
			x.last, x.hasLast = idx, true
			return idx
		}
	} else if e.Kind == core.EventToolCallDelta && x.hasLast {
		return x.last
	}
	idx := 0
	for x.used[idx] {
		idx++
	}
	x.used[idx] = true
	x.last, x.hasLast = idx, true
	if e.ToolCallID != "" {
		x.byID[e.ToolCallID] = idx
	}
	return idx
}

func openAIFinishReason(reason core.FinishReason) string {
	switch reason {
	case core.FinishLength:
		return "length"
	case core.FinishToolCalls:
		return "tool_calls"
	case core.FinishContent:
		return "content_filter"
	default:
		return "stop"
	}
}

type errorEnvelope struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

func openAIType(code core.ErrorCode) string {
	switch code {
	case core.CodeInvalidRequest, core.CodeUnsupported:
		return "invalid_request_error"
	case core.CodeNotFound, core.CodeProviderDisabled:
		return "not_found_error"
	case core.CodeNeedsLogin:
		return "authentication_error"
	case core.CodePermission:
		return "permission_error"
	case core.CodeRateLimited:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}

func writeError(w http.ResponseWriter, err error) {
	ce := normalizeCoreError(err)
	_ = writeJSON(w, gateway.HTTPStatusFor(ce.Code), errorEnvelope{Error: describeCoreError(ce)})
}

func describeError(err error) errorDetail {
	return describeCoreError(normalizeCoreError(err))
}

func describeCoreError(ce *core.Error) errorDetail {
	return errorDetail{
		Message: sanitizeErrorMessage(ce.Message),
		Type:    openAIType(ce.Code),
		Code:    string(ce.Code),
	}
}

// normalizeCoreError 把非 core.Error 与表外的错误码统一收敛为 internal，避免泄露底层实现。
func normalizeCoreError(err error) *core.Error {
	var ce *core.Error
	if !errors.As(err, &ce) || ce == nil {
		return &core.Error{Code: core.CodeInternal, Message: err.Error()}
	}
	if !isKnownErrorCode(ce.Code) {
		return &core.Error{Code: core.CodeInternal, Message: ce.Message}
	}
	return ce
}

func isKnownErrorCode(code core.ErrorCode) bool {
	switch code {
	case core.CodeInvalidRequest, core.CodeUnsupported, core.CodeNotFound, core.CodeProviderDisabled,
		core.CodeNeedsLogin, core.CodePermission, core.CodeRateLimited, core.CodeUpstreamUnavailable, core.CodeInternal:
		return true
	default:
		return false
	}
}

var (
	errorBearerPattern        = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=\-]+`)
	errorJSONSecretPattern    = regexp.MustCompile(`(?i)("(?:x-api-key|api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|token|secret|password|authorization)"\s*:\s*")([^"]*)(")`)
	errorAPIKeyHeaderPattern  = regexp.MustCompile(`(?i)(x[-_]api[-_]key\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	errorQuerySecretPattern   = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|token|key|sig|signature|password|secret)=)[^&\s#"']+`)
	errorAuthorizationPattern = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*)(?:Bearer\s+|Basic\s+)?("[^"]*"|'[^']*'|[^\s,;]+)`)
	errorPlainSecretPattern   = regexp.MustCompile(`(?i)(\b(?:access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|api[_-]?key|token|secret|password)\b\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s&"',;}\]]+)`)
	errorSKPattern            = regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9._-]+`)
	errorURLUserInfoPattern   = regexp.MustCompile(`(?i)(https?://)[^/\s:@]+:[^@\s]+@`)
	errorPathPattern          = regexp.MustCompile(`(?i)\b[A-Za-z]:[\\/][^\s"']*|\\\\[^\s"']+|/(?:Users|home|root|tmp|var|etc|opt|private|mnt|Volumes|Applications|Library)\b(?:/[^\s"']*)?`)
)

// sanitizeErrorMessage 在错误体边界做防御性脱敏；provider/gateway 的摘要可能已被处理过，
// 这里重复应用规则保持幂等，并限制错误消息不超过 200 字节。
func sanitizeErrorMessage(s string) string {
	s = errorBearerPattern.ReplaceAllString(s, "Bearer ***")
	s = errorJSONSecretPattern.ReplaceAllString(s, `${1}***${3}`)
	s = errorAPIKeyHeaderPattern.ReplaceAllString(s, "${1}***")
	s = errorQuerySecretPattern.ReplaceAllString(s, "${1}***")
	s = errorAuthorizationPattern.ReplaceAllString(s, "${1}***")
	s = errorPlainSecretPattern.ReplaceAllString(s, "${1}***")
	s = errorSKPattern.ReplaceAllString(s, "sk-***")
	s = errorURLUserInfoPattern.ReplaceAllString(s, "${1}***@")
	s = errorPathPattern.ReplaceAllString(s, "<path>")
	const maxBytes = 200
	if len(s) <= maxBytes {
		return s
	}
	limit := maxBytes - len("…")
	end := 0
	for i := range s {
		if i > limit {
			break
		}
		end = i
	}
	return s[:end] + "…"
}

func writeJSON(w http.ResponseWriter, status int, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	n, err := w.Write(body)
	if err != nil {
		return err
	}
	if n != len(body) {
		return io.ErrShortWrite
	}
	return nil
}

type sseWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	return &sseWriter{w: w, rc: http.NewResponseController(w)}
}

func (s *sseWriter) begin() {
	if s.started {
		return
	}
	header := s.w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	s.w.WriteHeader(http.StatusOK)
	s.started = true
}

func (s *sseWriter) writePayload(payload []byte) error {
	s.begin()
	frame := make([]byte, 0, len(payload)+8)
	frame = append(frame, "data: "...)
	frame = append(frame, payload...)
	frame = append(frame, "\n\n"...)
	n, err := s.w.Write(frame)
	if err != nil {
		return err
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	if err := s.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func (s *sseWriter) writeChunk(value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.writePayload(payload)
}

func (s *sseWriter) writeDone() error {
	return s.writePayload([]byte("[DONE]"))
}

func parseRequest(r *http.Request) (core.ChatRequest, bool, string, bool, error) {
	if r.Body == nil {
		return core.ChatRequest{}, false, "", false, invalidRequestError("request body is required")
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return core.ChatRequest{}, false, "", false, invalidRequestError("read request body: " + err.Error())
	}
	requestedModel := peekRequestedModel(data)
	if !isJSONObject(data) {
		return core.ChatRequest{}, false, requestedModel, false, invalidRequestError("request body must be a JSON object")
	}

	var body struct {
		Model               json.RawMessage `json:"model"`
		Messages            json.RawMessage `json:"messages"`
		Tools               json.RawMessage `json:"tools"`
		ToolChoice          json.RawMessage `json:"tool_choice"`
		Stream              bool            `json:"stream"`
		MaxTokens           *int            `json:"max_tokens"`
		MaxCompletionTokens *int            `json:"max_completion_tokens"`
		Temperature         *float64        `json:"temperature"`
		TopP                *float64        `json:"top_p"`
		Stop                json.RawMessage `json:"stop"`
		ReasoningEffort     string          `json:"reasoning_effort"`
		N                   json.RawMessage `json:"n"`
		ResponseFormat      json.RawMessage `json:"response_format"`
		Logprobs            json.RawMessage `json:"logprobs"`
		StreamOptions       *struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return core.ChatRequest{}, false, requestedModel, false, invalidRequestError("invalid request body: " + err.Error())
	}
	logUnknownOpenAIFields(data, knownChatRequestFields, "request")
	fail := func(err error) (core.ChatRequest, bool, string, bool, error) {
		return core.ChatRequest{}, false, requestedModel, false, err
	}

	if isAbsentOrNull(body.Model) {
		return fail(invalidRequestError("model is required"))
	}
	var model string
	if err := json.Unmarshal(body.Model, &model); err != nil || model == "" {
		return fail(invalidRequestError("model must be a non-empty string"))
	}
	requestedModel = model

	includeUsage := body.StreamOptions != nil && body.StreamOptions.IncludeUsage

	n := 0
	if !isAbsentOrNull(body.N) {
		if err := json.Unmarshal(body.N, &n); err != nil {
			return fail(invalidRequestError("n must be an integer"))
		}
		if n < 1 {
			return fail(invalidRequestError("n must be greater than or equal to 1"))
		}
		if n > 1 {
			return fail(&core.Error{Code: core.CodeUnsupported, Message: "unsupported OpenAI field: n > 1"})
		}
	}
	if !isAbsentOrNull(body.ResponseFormat) {
		if !isJSONObject(body.ResponseFormat) {
			return fail(invalidRequestError("response_format must be an object"))
		}
		return fail(&core.Error{Code: core.CodeUnsupported, Message: "unsupported OpenAI field: response_format"})
	}
	if !isAbsentOrNull(body.Logprobs) {
		var logprobs bool
		if err := json.Unmarshal(body.Logprobs, &logprobs); err != nil {
			return fail(invalidRequestError("logprobs must be a boolean"))
		}
		if logprobs {
			return fail(&core.Error{Code: core.CodeUnsupported, Message: "unsupported OpenAI field: logprobs"})
		}
	}

	stop, err := parseStop(body.Stop)
	if err != nil {
		return fail(invalidRequestError("stop: " + err.Error()))
	}
	if isAbsentOrNull(body.Messages) {
		return fail(invalidRequestError("messages is required and must be an array"))
	}
	messages, err := parseMessages(body.Messages)
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	tools, err := parseTools(body.Tools)
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	toolChoice, err := parseToolChoice(body.ToolChoice)
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}

	req := core.ChatRequest{
		Model:               model,
		Messages:            messages,
		Tools:               tools,
		ToolChoice:          toolChoice,
		MaxTokens:           body.MaxTokens,
		MaxCompletionTokens: body.MaxCompletionTokens,
		Temperature:         body.Temperature,
		TopP:                body.TopP,
		Stop:                stop,
		N:                   n,
	}
	if body.ReasoningEffort != "" && body.ReasoningEffort != "off" {
		req.Reasoning = &core.Reasoning{Effort: body.ReasoningEffort}
	}
	return req, body.Stream, requestedModel, includeUsage, nil
}

func invalidRequestError(message string) error {
	return &core.Error{Code: core.CodeInvalidRequest, Message: message}
}

func peekRequestedModel(data []byte) string {
	var peek struct {
		Model json.RawMessage `json:"model"`
	}
	if err := json.Unmarshal(data, &peek); err != nil {
		return ""
	}
	var model string
	if err := json.Unmarshal(peek.Model, &model); err != nil {
		return ""
	}
	return model
}

func isAbsentOrNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

var (
	knownChatRequestFields = map[string]bool{
		"model": true, "messages": true, "tools": true, "tool_choice": true, "stream": true,
		"max_tokens": true, "max_completion_tokens": true, "temperature": true, "top_p": true,
		"stop": true, "reasoning_effort": true, "n": true, "response_format": true,
		"logprobs": true, "stream_options": true,
	}
	knownChatMessageFields = map[string]bool{
		"role": true, "content": true, "tool_calls": true, "tool_call_id": true,
	}
)

// logUnknownOpenAIFields 只记录被忽略字段的名称，绝不记录请求体或字段值。
func logUnknownOpenAIFields(raw []byte, known map[string]bool, scope string) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		if !known[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		slog.Default().Debug("openai: ignoring unknown field", "scope", scope, "field", name)
	}
}

func parseStop(raw json.RawMessage) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var stop []string
	switch trimmed[0] {
	case '"':
		var single string
		if err := json.Unmarshal(raw, &single); err != nil {
			return nil, errors.New("must be a string or an array of strings")
		}
		stop = []string{single}
	case '[':
		if err := json.Unmarshal(raw, &stop); err != nil {
			return nil, errors.New("must be a string or an array of strings")
		}
	default:
		return nil, errors.New("must be a string or an array of strings")
	}
	if len(stop) > 4 {
		return nil, errors.New("supports at most 4 sequences")
	}
	for _, sequence := range stop {
		if sequence == "" {
			return nil, errors.New("must not contain an empty string")
		}
	}
	return stop, nil
}

func parseMessages(raw json.RawMessage) ([]core.Message, error) {
	if isAbsentOrNull(raw) {
		return nil, errors.New("messages must be an array")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, errors.New("messages must be an array")
	}
	messages := make([]core.Message, 0, len(rows))
	for i, row := range rows {
		message, err := parseMessage(row)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		messages = append(messages, message)
	}
	return messages, nil
}

func parseMessage(raw json.RawMessage) (core.Message, error) {
	if !isJSONObject(raw) {
		return core.Message{}, errors.New("message must be an object")
	}
	var body struct {
		Role       json.RawMessage `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCalls  json.RawMessage `json:"tool_calls"`
		ToolCallID json.RawMessage `json:"tool_call_id"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Message{}, fmt.Errorf("invalid message: %w", err)
	}
	logUnknownOpenAIFields(raw, knownChatMessageFields, "message")
	role, err := decodeRequiredString(body.Role, "role")
	if err != nil {
		return core.Message{}, err
	}
	isAssistant := role == string(core.RoleAssistant)
	if !isAssistant && len(bytes.TrimSpace(body.ToolCalls)) > 0 {
		return core.Message{}, errors.New("tool_calls is only allowed on assistant messages")
	}
	if !isAssistant && isAbsentOrNull(body.Content) {
		return core.Message{}, fmt.Errorf("content is required for role %q", role)
	}
	switch role {
	case string(core.RoleTool):
		callID, err := decodeRequiredString(body.ToolCallID, "tool_call_id")
		if err != nil {
			return core.Message{}, err
		}
		if callID == "" {
			return core.Message{}, errors.New("tool message requires a non-empty tool_call_id")
		}
		content, err := toolResultContent(body.Content)
		if err != nil {
			return core.Message{}, fmt.Errorf("tool message content: %w", err)
		}
		return core.Message{
			Role:  core.RoleUser,
			Parts: []core.Part{{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: callID, Content: content}}},
		}, nil
	case string(core.RoleSystem), string(core.RoleDeveloper), string(core.RoleUser), string(core.RoleAssistant):
	default:
		return core.Message{}, fmt.Errorf("unsupported role %q", role)
	}
	parts, err := parseContent(body.Content)
	if err != nil {
		return core.Message{}, fmt.Errorf("content: %w", err)
	}
	toolParts, err := parseToolCalls(body.ToolCalls)
	if err != nil {
		return core.Message{}, err
	}
	parts = append(parts, toolParts...)
	return core.Message{Role: core.Role(role), Parts: parts}, nil
}

func decodeRequiredString(raw json.RawMessage, name string) (string, error) {
	if isAbsentOrNull(raw) {
		return "", fmt.Errorf("%s is required", name)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return value, nil
}

func decodeOptionalString(raw json.RawMessage, name string) (string, error) {
	if isAbsentOrNull(raw) {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return value, nil
}

func parseContent(raw json.RawMessage) ([]core.Part, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, errors.New("must be a string or an array of content parts")
		}
		return []core.Part{{Type: core.PartText, Text: text}}, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, errors.New("must be a string or an array of content parts")
		}
		parts := make([]core.Part, 0, len(items))
		for i, item := range items {
			part, err := parseContentPart(item)
			if err != nil {
				return nil, fmt.Errorf("content[%d]: %w", i, err)
			}
			parts = append(parts, part)
		}
		return parts, nil
	default:
		return nil, errors.New("must be a string or an array of content parts")
	}
}

func parseContentPart(raw json.RawMessage) (core.Part, error) {
	if !isJSONObject(raw) {
		return core.Part{}, errors.New("content part must be an object")
	}
	var body struct {
		Type     json.RawMessage `json:"type"`
		Text     json.RawMessage `json:"text"`
		ImageURL json.RawMessage `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Part{}, fmt.Errorf("invalid content part: %w", err)
	}
	partType, err := decodeRequiredString(body.Type, "type")
	if err != nil {
		return core.Part{}, err
	}
	switch partType {
	case "text":
		text, err := decodeRequiredString(body.Text, "text")
		if err != nil {
			return core.Part{}, err
		}
		return core.Part{Type: core.PartText, Text: text}, nil
	case "image_url":
		if !isJSONObject(body.ImageURL) {
			return core.Part{}, errors.New("image_url must be an object")
		}
		var imageBody struct {
			URL    json.RawMessage `json:"url"`
			Detail json.RawMessage `json:"detail"`
		}
		if err := json.Unmarshal(body.ImageURL, &imageBody); err != nil {
			return core.Part{}, fmt.Errorf("invalid image_url: %w", err)
		}
		url, err := decodeRequiredString(imageBody.URL, "image_url.url")
		if err != nil {
			return core.Part{}, err
		}
		if url == "" {
			return core.Part{}, errors.New("image_url.url must not be empty")
		}
		detail, err := decodeOptionalString(imageBody.Detail, "image_url.detail")
		if err != nil {
			return core.Part{}, err
		}
		return core.Part{Type: core.PartImage, Image: &core.Image{URL: url, Detail: detail}}, nil
	default:
		return core.Part{}, fmt.Errorf("unsupported content part type %q", partType)
	}
}

func toolResultContent(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", errors.New("must be a string or an array of text parts")
		}
		return text, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return "", errors.New("must be a string or an array of text parts")
		}
		var text strings.Builder
		for i, item := range items {
			part, err := parseContentPart(item)
			if err != nil {
				return "", fmt.Errorf("part[%d]: %w", i, err)
			}
			if part.Type != core.PartText {
				return "", fmt.Errorf("part[%d]: tool message content only supports text parts", i)
			}
			text.WriteString(part.Text)
		}
		return text.String(), nil
	default:
		return "", errors.New("must be a string or an array of text parts")
	}
}

func parseToolCalls(raw json.RawMessage) ([]core.Part, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '[' {
		return nil, errors.New("tool_calls must be an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, errors.New("tool_calls must be an array")
	}
	parts := make([]core.Part, 0, len(items))
	for i, item := range items {
		part, err := parseToolCall(item)
		if err != nil {
			return nil, fmt.Errorf("tool_calls[%d]: %w", i, err)
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func parseToolCall(raw json.RawMessage) (core.Part, error) {
	if !isJSONObject(raw) {
		return core.Part{}, errors.New("tool call must be an object")
	}
	var body struct {
		ID       json.RawMessage `json:"id"`
		Type     json.RawMessage `json:"type"`
		Function json.RawMessage `json:"function"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Part{}, fmt.Errorf("invalid tool call: %w", err)
	}
	id, err := decodeRequiredString(body.ID, "id")
	if err != nil {
		return core.Part{}, err
	}
	if id == "" {
		return core.Part{}, errors.New("id must not be empty")
	}
	callType, err := decodeRequiredString(body.Type, "type")
	if err != nil {
		return core.Part{}, err
	}
	if callType != "function" {
		return core.Part{}, fmt.Errorf("unsupported tool call type %q", callType)
	}
	if !isJSONObject(body.Function) {
		return core.Part{}, errors.New("function must be an object")
	}
	var function struct {
		Name      json.RawMessage `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(body.Function, &function); err != nil {
		return core.Part{}, fmt.Errorf("invalid function: %w", err)
	}
	name, err := decodeRequiredString(function.Name, "function.name")
	if err != nil {
		return core.Part{}, err
	}
	if name == "" {
		return core.Part{}, errors.New("function.name must not be empty")
	}
	arguments, err := parseToolArguments(function.Arguments)
	if err != nil {
		return core.Part{}, err
	}
	return core.Part{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: id, Name: name, Arguments: arguments}}, nil
}

func parseToolArguments(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}"), nil
	}
	var arguments string
	if err := json.Unmarshal(raw, &arguments); err != nil {
		return nil, errors.New("function.arguments must be a JSON object string")
	}
	if strings.TrimSpace(arguments) == "" {
		return json.RawMessage("{}"), nil
	}
	trimmedArgs := bytes.TrimSpace([]byte(arguments))
	if len(trimmedArgs) == 0 || trimmedArgs[0] != '{' || !json.Valid(trimmedArgs) {
		return nil, errors.New("function.arguments must be a JSON object string")
	}
	return json.RawMessage(arguments), nil
}

func parseTools(raw json.RawMessage) ([]core.Tool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '[' {
		return nil, errors.New("tools must be an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, errors.New("tools must be an array")
	}
	tools := make([]core.Tool, 0, len(items))
	for i, item := range items {
		tool, err := parseTool(item)
		if err != nil {
			return nil, fmt.Errorf("tools[%d]: %w", i, err)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func parseTool(raw json.RawMessage) (core.Tool, error) {
	if !isJSONObject(raw) {
		return core.Tool{}, errors.New("tool must be an object")
	}
	var body struct {
		Type     json.RawMessage `json:"type"`
		Function json.RawMessage `json:"function"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Tool{}, fmt.Errorf("invalid tool: %w", err)
	}
	toolType, err := decodeRequiredString(body.Type, "type")
	if err != nil {
		return core.Tool{}, err
	}
	if toolType != "function" {
		return core.Tool{}, fmt.Errorf("unsupported tool type %q", toolType)
	}
	if !isJSONObject(body.Function) {
		return core.Tool{}, errors.New("function must be an object")
	}
	var function struct {
		Name        json.RawMessage `json:"name"`
		Description json.RawMessage `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal(body.Function, &function); err != nil {
		return core.Tool{}, fmt.Errorf("invalid function: %w", err)
	}
	name, err := decodeRequiredString(function.Name, "function.name")
	if err != nil {
		return core.Tool{}, err
	}
	if name == "" {
		return core.Tool{}, errors.New("function.name must not be empty")
	}
	description, err := decodeOptionalString(function.Description, "function.description")
	if err != nil {
		return core.Tool{}, err
	}
	var schema json.RawMessage
	trimmedParameters := bytes.TrimSpace(function.Parameters)
	if len(trimmedParameters) > 0 && !bytes.Equal(trimmedParameters, []byte("null")) {
		if trimmedParameters[0] != '{' || !json.Valid(trimmedParameters) {
			return core.Tool{}, errors.New("function.parameters must be a JSON object")
		}
		schema = function.Parameters
	}
	return core.Tool{Name: name, Description: description, Schema: schema}, nil
}

func parseToolChoice(raw json.RawMessage) (*core.ToolChoice, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	switch trimmed[0] {
	case '"':
		var mode string
		if err := json.Unmarshal(raw, &mode); err != nil {
			return nil, errors.New("must be a string or object")
		}
		switch mode {
		case "auto":
			return &core.ToolChoice{Mode: core.ToolChoiceAuto}, nil
		case "none":
			return &core.ToolChoice{Mode: core.ToolChoiceNone}, nil
		case "required":
			return &core.ToolChoice{Mode: core.ToolChoiceRequired}, nil
		default:
			return nil, fmt.Errorf("unsupported tool_choice %q", mode)
		}
	case '{':
		var body struct {
			Type     json.RawMessage `json:"type"`
			Function json.RawMessage `json:"function"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, fmt.Errorf("invalid tool_choice: %w", err)
		}
		choiceType, err := decodeRequiredString(body.Type, "type")
		if err != nil {
			return nil, err
		}
		if choiceType != "function" {
			return nil, fmt.Errorf("unsupported tool_choice type %q", choiceType)
		}
		if !isJSONObject(body.Function) {
			return nil, errors.New("tool_choice.function must be an object")
		}
		var function struct {
			Name json.RawMessage `json:"name"`
		}
		if err := json.Unmarshal(body.Function, &function); err != nil {
			return nil, fmt.Errorf("invalid tool_choice.function: %w", err)
		}
		name, err := decodeRequiredString(function.Name, "tool_choice.function.name")
		if err != nil {
			return nil, err
		}
		if name == "" {
			return nil, errors.New("tool_choice.function.name must not be empty")
		}
		return &core.ToolChoice{Mode: core.ToolChoiceTool, Name: name}, nil
	default:
		return nil, errors.New("must be a string or object")
	}
}
