// Package anthropic 实现 Anthropic Messages 与 count_tokens 的入站协议适配器。
package anthropic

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

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
)

const anthropicProtocol = "anthropic"

// Handler 处理 Anthropic Messages 及 count_tokens 请求；协议适配器只依赖 core.Service。
type Handler struct {
	svc      core.Service
	provider string
}

// NewMessagesHandler 构造 providerID 对应的 Anthropic /v1/messages 处理器。
func NewMessagesHandler(svc core.Service, providerID string) http.Handler {
	return &Handler{svc: svc, provider: providerID}
}

// NewCountTokensHandler 构造 providerID 对应的只读 /v1/messages/count_tokens 处理器。
func NewCountTokensHandler(svc core.Service, providerID string) http.Handler {
	return &Handler{svc: svc, provider: providerID}
}

// ServeHTTP 解析入站请求，按请求的 stream 字段返回 SSE 或聚合后的完整 JSON。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/v1/messages/count_tokens") {
		h.serveCountTokens(w, r)
		return
	}

	req, stream, requestedModel, err := parseRequest(r)
	if err != nil {
		h.svc.RecordParseError(r.Context(), h.provider, anthropicProtocol, requestedModel, err)
		writeError(w, err)
		return
	}
	callCtx := gateway.WithChatMeta(r.Context(), anthropicProtocol, stream)
	inputTokens, err := h.svc.CountTokens(callCtx, h.provider, req)
	if err != nil {
		// CountTokens 不写用量记录。仅通过可选接口补一条零 token 错误记录；
		// 绝不再次调用 Chat/预检，避免瞬时失败在第二次成功时触发真实推理。
		if recorder, ok := h.svc.(core.PreflightErrorRecorder); ok {
			recorder.RecordPreflightError(callCtx, h.provider, anthropicProtocol, requestedModel, err)
		}
		writeError(w, err)
		return
	}
	if !stream {
		h.serveNonStream(w, callCtx, req, requestedModel, inputTokens)
		return
	}
	h.serveStream(w, callCtx, req, requestedModel, inputTokens)
}

// serveCountTokens 只读计数：解析或预检失败均不写任何用量记录，成功也不写。
func (h *Handler) serveCountTokens(w http.ResponseWriter, r *http.Request) {
	req, _, _, err := parseRequest(r)
	if err != nil {
		writeError(w, err)
		return
	}
	n, err := h.svc.CountTokens(gateway.WithChatMeta(r.Context(), anthropicProtocol, false), h.provider, req)
	if err != nil {
		writeError(w, err)
		return
	}
	_ = writeJSON(w, http.StatusOK, map[string]int{"input_tokens": n})
}

func (h *Handler) serveNonStream(w http.ResponseWriter, ctx context.Context, req core.ChatRequest, requestedModel string, inputTokens int) {
	var events []core.StreamEvent
	if err := h.svc.Chat(ctx, h.provider, req, func(e core.StreamEvent) error {
		if e.Kind == core.EventRedactedThinking && e.ThinkingData == "" {
			return errors.New("redacted_thinking event has no data")
		}
		events = append(events, e)
		return nil
	}); err != nil {
		writeError(w, err)
		return
	}
	response := aggregateAnthropicMessage(events, requestedModel, inputTokens, h.svc.CountOutput(events))
	_ = writeJSON(w, http.StatusOK, response)
}

func (h *Handler) serveStream(w http.ResponseWriter, ctx context.Context, req core.ChatRequest, requestedModel string, inputTokens int) {
	s := newAnthropicStream(h.svc, w, requestedModel, inputTokens)
	err := h.svc.Chat(ctx, h.provider, req, s.sink)
	if s.writeErr != nil {
		// 写/Flush 失败已经回传给 provider；连接已不可写，不再尝试错误事件或封口。
		return
	}
	if err != nil {
		if !s.started {
			writeError(w, err)
			return
		}
		if s.finished {
			// finish 已经正常发出 message_delta/message_stop；迟到的错误不再破坏已完成的事件序列。
			return
		}
		_ = s.finishWithError(err)
		return
	}
	if err := s.ensureStart(); err != nil {
		return
	}
	if !s.finished {
		_ = s.finish("end_turn", "")
	}
}

type sseWriter struct {
	w       http.ResponseWriter
	started bool
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	return &sseWriter{w: w}
}

func (s *sseWriter) write(event string, data any) error {
	if !s.started {
		header := s.w.Header()
		header.Set("Content-Type", "text/event-stream")
		header.Set("Cache-Control", "no-cache")
		s.w.WriteHeader(http.StatusOK)
		s.started = true
	}
	return writeSSE(s.w, event, data)
}

// writeSSE 写出单个 Anthropic SSE 帧；Write、短写或 Flush 失败都返回给调用方。
func writeSSE(w http.ResponseWriter, event string, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	frame := make([]byte, 0, len(event)+len(payload)+16)
	frame = append(frame, "event: "...)
	frame = append(frame, event...)
	frame = append(frame, "\ndata: "...)
	frame = append(frame, payload...)
	frame = append(frame, "\n\n"...)
	n, err := w.Write(frame)
	if err != nil {
		return err
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

type anthropicToolCall struct {
	id   string
	name string
	args strings.Builder
}

// pendingItem 是首个工具事件之后按原始事件顺序暂存的输出块。工具参数在
// finish 前可能交错到达，无法安全地边收边写；首个工具事件之后的文本/思考
// 也必须排在工具块之后，才能让流式与非流式聚合得到相同的 content 顺序。
type pendingItem struct {
	kind      string // tool | text | thinking | redacted_thinking
	text      string
	signature string
	data      string
	call      *anthropicToolCall
}

type anthropicStream struct {
	svc            core.Service
	requestedModel string
	inputTokens    int
	msgID          string
	sse            *sseWriter
	events         []core.StreamEvent

	started  bool
	finished bool
	writeErr error

	nextIndex int
	open      bool
	openIndex int
	openKind  string

	indexer   *toolIndexer
	toolPhase bool
	pending   []*pendingItem
	toolItems map[int]*pendingItem
}

func newAnthropicStream(svc core.Service, w http.ResponseWriter, requestedModel string, inputTokens int) *anthropicStream {
	return &anthropicStream{
		svc:            svc,
		requestedModel: requestedModel,
		inputTokens:    inputTokens,
		msgID:          "msg_" + uuid.NewString(),
		sse:            newSSEWriter(w),
		indexer:        newToolIndexer(),
		toolItems:      map[int]*pendingItem{},
	}
}

func (s *anthropicStream) sink(e core.StreamEvent) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.events = append(s.events, e)
	return s.handleEvent(e)
}

func (s *anthropicStream) emit(event string, payload any) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	if err := s.sse.write(event, payload); err != nil {
		s.writeErr = err
		return err
	}
	return nil
}

func (s *anthropicStream) handleEvent(e core.StreamEvent) error {
	if s.finished {
		return nil
	}
	switch e.Kind {
	case core.EventStart:
		if s.started {
			return nil
		}
		if e.MessageID != "" {
			s.msgID = e.MessageID
		}
		return s.ensureStart()
	case core.EventTextDelta:
		if err := s.ensureStart(); err != nil {
			return err
		}
		if s.toolPhase {
			s.bufferContent("text", e.Text)
			return nil
		}
		if err := s.ensureBlock("text"); err != nil {
			return err
		}
		return s.emitDelta(s.openIndex, map[string]string{"type": "text_delta", "text": e.Text})
	case core.EventReasoningDelta:
		if err := s.ensureStart(); err != nil {
			return err
		}
		if s.toolPhase {
			s.bufferContent("thinking", e.Text)
			return nil
		}
		if err := s.ensureBlock("thinking"); err != nil {
			return err
		}
		return s.emitDelta(s.openIndex, map[string]string{"type": "thinking_delta", "thinking": e.Text})
	case core.EventSignatureDelta:
		if err := s.ensureStart(); err != nil {
			return err
		}
		if s.toolPhase {
			// 签名只能附着在最近的 thinking 块上；中间夹了工具占位就不再属于它。
			if n := len(s.pending); n > 0 && s.pending[n-1].kind == "thinking" {
				s.pending[n-1].signature += e.Text
			}
			return nil
		}
		if !s.open || s.openKind != "thinking" {
			// 签名只能附着在当前打开的 thinking 块上；顺序不允许时宁可忽略也不写非法 index。
			return nil
		}
		return s.emitDelta(s.openIndex, map[string]string{"type": "signature_delta", "signature": e.Text})
	case core.EventRedactedThinking:
		if e.ThinkingData == "" {
			return errors.New("redacted_thinking event has no data")
		}
		if err := s.ensureStart(); err != nil {
			return err
		}
		if s.toolPhase {
			s.pending = append(s.pending, &pendingItem{kind: "redacted_thinking", data: e.ThinkingData})
			return nil
		}
		if err := s.closeBlock(); err != nil {
			return err
		}
		idx := s.nextIndex
		s.nextIndex++
		if err := s.emit("content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         idx,
			"content_block": map[string]any{"type": "redacted_thinking", "data": e.ThinkingData},
		}); err != nil {
			return err
		}
		return s.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
	case core.EventToolCallStart, core.EventToolCallDelta:
		if err := s.ensureStart(); err != nil {
			return err
		}
		s.toolPhase = true
		s.addToolEvent(e)
		return nil
	case core.EventFinish:
		if err := s.ensureStart(); err != nil {
			return err
		}
		stopReason, stopSequence := anthropicFinish(e)
		return s.finish(stopReason, stopSequence)
	default:
		return nil
	}
}

func (s *anthropicStream) ensureStart() error {
	if s.started {
		return nil
	}
	s.started = true
	message := map[string]any{
		"id":            s.msgID,
		"type":          "message",
		"role":          "assistant",
		"model":         s.requestedModel,
		"content":       []any{},
		"stop_reason":   nil,
		"stop_sequence": nil,
		"usage":         map[string]int{"input_tokens": s.inputTokens, "output_tokens": 0},
	}
	return s.emit("message_start", map[string]any{"type": "message_start", "message": message})
}

func (s *anthropicStream) ensureBlock(kind string) error {
	if s.open && s.openKind == kind {
		return nil
	}
	if err := s.closeBlock(); err != nil {
		return err
	}
	idx := s.nextIndex
	s.nextIndex++

	var block map[string]any
	switch kind {
	case "text":
		block = map[string]any{"type": "text", "text": ""}
	case "thinking":
		block = map[string]any{"type": "thinking", "thinking": "", "signature": ""}
	default:
		block = map[string]any{"type": kind}
	}
	if err := s.emit("content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         idx,
		"content_block": block,
	}); err != nil {
		return err
	}
	s.open = true
	s.openIndex = idx
	s.openKind = kind
	return nil
}

func (s *anthropicStream) closeBlock() error {
	if !s.open {
		return nil
	}
	if err := s.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": s.openIndex}); err != nil {
		return err
	}
	s.open = false
	s.openKind = ""
	return nil
}

func (s *anthropicStream) emitDelta(index int, delta map[string]string) error {
	return s.emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": index, "delta": delta})
}

// bufferContent 把首个工具事件之后的文本/思考按事件顺序暂存；相邻同类内容合并成一块。
func (s *anthropicStream) bufferContent(kind, text string) {
	if n := len(s.pending); n > 0 && s.pending[n-1].kind == kind {
		s.pending[n-1].text += text
		return
	}
	s.pending = append(s.pending, &pendingItem{kind: kind, text: text})
}

func (s *anthropicStream) addToolEvent(e core.StreamEvent) {
	idx := s.indexer.resolve(e)
	item := s.toolItems[idx]
	if item == nil {
		item = &pendingItem{kind: "tool", call: &anthropicToolCall{}}
		s.toolItems[idx] = item
		s.pending = append(s.pending, item)
	}
	call := item.call
	if e.Kind == core.EventToolCallStart {
		if e.ToolCallID != "" {
			call.id = e.ToolCallID
		}
		if e.ToolName != "" {
			call.name = e.ToolName
		}
	} else if call.id == "" && e.ToolCallID != "" {
		call.id = e.ToolCallID
	}
	if e.ArgsDelta != "" {
		call.args.WriteString(e.ArgsDelta)
	}
}

// flushPending 在 finish 前按原始事件顺序写出暂存块：工具调用按首次出现顺序
// 整块输出，其后的文本/思考排在工具块之后，流式与聚合路径由此得到一致的
// content 顺序，也避免并行/交错的上游工具参数流破坏 Anthropic 的严格块契约。
func (s *anthropicStream) flushPending() error {
	for _, item := range s.pending {
		idx := s.nextIndex
		s.nextIndex++
		switch item.kind {
		case "tool":
			call := item.call
			block := map[string]any{
				"type":  "tool_use",
				"id":    call.id,
				"name":  call.name,
				"input": map[string]any{},
			}
			if err := s.emit("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": block,
			}); err != nil {
				return err
			}
			// 与聚合路径一致：非法参数不发 input_json_delta，客户端看到的 input 仍是 {}。
			if args := call.args.String(); strings.TrimSpace(args) != "" {
				if _, ok := parseToolInput(args); ok {
					if err := s.emitDelta(idx, map[string]string{"type": "input_json_delta", "partial_json": args}); err != nil {
						return err
					}
				}
			}
			if err := s.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}); err != nil {
				return err
			}
		case "text":
			if err := s.emit("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": map[string]any{"type": "text", "text": ""},
			}); err != nil {
				return err
			}
			if err := s.emitDelta(idx, map[string]string{"type": "text_delta", "text": item.text}); err != nil {
				return err
			}
			if err := s.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}); err != nil {
				return err
			}
		case "thinking":
			if err := s.emit("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": map[string]any{"type": "thinking", "thinking": "", "signature": ""},
			}); err != nil {
				return err
			}
			if err := s.emitDelta(idx, map[string]string{"type": "thinking_delta", "thinking": item.text}); err != nil {
				return err
			}
			if item.signature != "" {
				if err := s.emitDelta(idx, map[string]string{"type": "signature_delta", "signature": item.signature}); err != nil {
					return err
				}
			}
			if err := s.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}); err != nil {
				return err
			}
		case "redacted_thinking":
			if err := s.emit("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": map[string]any{"type": "redacted_thinking", "data": item.data},
			}); err != nil {
				return err
			}
			if err := s.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *anthropicStream) finish(stopReason, stopSequence string) error {
	if s.finished {
		return nil
	}
	s.finished = true
	if err := s.closeBlock(); err != nil {
		return err
	}
	if err := s.flushPending(); err != nil {
		return err
	}
	outputTokens := s.svc.CountOutput(s.events)
	if err := s.emit("message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   stopReason,
			"stop_sequence": stopSequenceValue(stopSequence),
		},
		"usage": map[string]int{"output_tokens": outputTokens},
	}); err != nil {
		return err
	}
	return s.emit("message_stop", map[string]any{"type": "message_stop"})
}

// finishWithError 在已发出 message_start 后写出 Anthropic error 事件，并用 message_stop 封口。
func (s *anthropicStream) finishWithError(err error) error {
	if s.finished {
		return nil
	}
	s.finished = true
	if closeErr := s.closeBlock(); closeErr != nil {
		return closeErr
	}
	ce := normalizeCoreError(err)
	payload := map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    anthropicType(ce.Code),
			"message": sanitizeErrorMessage(ce.Message),
		},
	}
	if writeErr := s.emit("error", payload); writeErr != nil {
		return writeErr
	}
	return s.emit("message_stop", map[string]any{"type": "message_stop"})
}

// anthropicFinish 按协议映射表转换 finish 原因；命中停止序列时优先使用 stop_sequence。
func anthropicFinish(e core.StreamEvent) (string, string) {
	reason := "end_turn"
	switch e.FinishReason {
	case core.FinishLength:
		reason = "max_tokens"
	case core.FinishContent:
		reason = "refusal"
	}
	if e.StopSequence != "" {
		return "stop_sequence", e.StopSequence
	}
	return reason, ""
}

func stopSequenceValue(sequence string) any {
	if sequence == "" {
		return nil
	}
	return sequence
}

// aggregateAnthropicMessage 按事件顺序聚合非流式响应；工具参数按逻辑 index 拼接后解析成对象 input。
// 块顺序与流式一致：工具首次出现前的文本/思考按类型成块，工具按首次出现顺序占位，
// 其后的文本/思考另起新块排在相应工具块之后；finish 之后的事件忽略。
func aggregateAnthropicMessage(events []core.StreamEvent, requestedModel string, inputTokens, outputTokens int) map[string]any {
	msgID := "msg_" + uuid.NewString()
	content := make([]map[string]any, 0)
	stopReason := "end_turn"
	stopSequence := ""
	gotEventID := false
	gotFinish := false
	openKind := ""

	indexer := newToolIndexer()
	toolBlocks := map[int]map[string]any{}
	toolArgs := map[int]*strings.Builder{}

	for _, e := range events {
		if gotFinish {
			break
		}
		switch e.Kind {
		case core.EventStart:
			if !gotEventID && e.MessageID != "" {
				msgID = e.MessageID
				gotEventID = true
			}
		case core.EventTextDelta:
			if openKind != "text" {
				content = append(content, map[string]any{"type": "text", "text": ""})
				openKind = "text"
			}
			block := content[len(content)-1]
			block["text"] = block["text"].(string) + e.Text
		case core.EventReasoningDelta:
			if openKind != "thinking" {
				content = append(content, map[string]any{"type": "thinking", "thinking": "", "signature": ""})
				openKind = "thinking"
			}
			block := content[len(content)-1]
			block["thinking"] = block["thinking"].(string) + e.Text
		case core.EventSignatureDelta:
			if openKind == "thinking" {
				block := content[len(content)-1]
				block["signature"] = block["signature"].(string) + e.Text
			}
		case core.EventRedactedThinking:
			content = append(content, map[string]any{"type": "redacted_thinking", "data": e.ThinkingData})
			openKind = ""
		case core.EventToolCallStart, core.EventToolCallDelta:
			idx := indexer.resolve(e)
			block := toolBlocks[idx]
			if block == nil {
				block = map[string]any{
					"type":  "tool_use",
					"id":    "",
					"name":  "",
					"input": map[string]any{},
				}
				toolBlocks[idx] = block
				toolArgs[idx] = &strings.Builder{}
				content = append(content, block)
				// 工具块之后的内容必须另起一块，与流式按首现顺序占位后的输出一致。
				openKind = ""
			}
			if e.Kind == core.EventToolCallStart {
				if e.ToolCallID != "" {
					block["id"] = e.ToolCallID
				}
				if e.ToolName != "" {
					block["name"] = e.ToolName
				}
			} else if block["id"] == "" && e.ToolCallID != "" {
				block["id"] = e.ToolCallID
			}
			if e.ArgsDelta != "" {
				toolArgs[idx].WriteString(e.ArgsDelta)
			}
		case core.EventFinish:
			stopReason, stopSequence = anthropicFinish(e)
			gotFinish = true
		}
	}

	for idx, block := range toolBlocks {
		input, _ := parseToolInput(toolArgs[idx].String())
		block["input"] = input
	}

	return map[string]any{
		"id":            msgID,
		"type":          "message",
		"role":          "assistant",
		"model":         requestedModel,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": stopSequenceValue(stopSequence),
		"usage": map[string]int{
			"input_tokens":  inputTokens,
			"output_tokens": outputTokens,
		},
	}
}

// parseToolInput 把工具参数文本解析成 Anthropic 要求的对象 input。返回的 bool 表示
// 参数是否为合法 JSON 对象；流式与非流式都用它保证非法参数回退为空对象且不 panic。
func parseToolInput(args string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return map[string]any{}, true
	}
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		slog.Default().Debug("anthropic: ignoring invalid tool arguments", "bytes", len(trimmed))
		return map[string]any{}, false
	}
	object, ok := value.(map[string]any)
	if !ok || object == nil {
		slog.Default().Debug("anthropic: tool arguments were not a JSON object", "bytes", len(trimmed))
		return map[string]any{}, false
	}
	return object, true
}

// toolIndexer 将缺省的工具调用 Index 按首次出现顺序从 0 分配，
// 并把带 ID 的 start/delta 关联到同一调用；显式 Index 原样保留。
type toolIndexer struct {
	byID    map[string]int
	used    map[int]bool
	last    int
	hasLast bool
}

func newToolIndexer() *toolIndexer {
	return &toolIndexer{byID: map[string]int{}, used: map[int]bool{}}
}

func (x *toolIndexer) resolve(e core.StreamEvent) int {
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

// normalizeCoreError 把非 core.Error 与表外的错误码统一收敛为 internal，避免泄露底层实现。
func normalizeCoreError(err error) *core.Error {
	var ce *core.Error
	if !errors.As(err, &ce) || ce == nil {
		message := ""
		if err != nil {
			message = err.Error()
		}
		return &core.Error{Code: core.CodeInternal, Message: message}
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

func anthropicType(code core.ErrorCode) string {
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
	_ = writeJSON(w, gateway.HTTPStatusFor(ce.Code), map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    anthropicType(ce.Code),
			"message": sanitizeErrorMessage(ce.Message),
		},
	})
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

// sanitizeErrorMessage 在错误体边界做防御性脱敏，并限制错误消息不超过 200 字节。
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

func invalidRequestError(message string) error {
	return &core.Error{Code: core.CodeInvalidRequest, Message: message}
}

func parseRequest(r *http.Request) (core.ChatRequest, bool, string, error) {
	if r.Body == nil {
		return core.ChatRequest{}, false, "", invalidRequestError("request body is required")
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return core.ChatRequest{}, false, "", invalidRequestError("read request body: " + err.Error())
	}
	requestedModel := peekRequestedModel(data)
	if !isJSONObject(data) {
		// 先拒绝非对象请求体，避免把 Go 匿名结构体类型与字段 tag 暴露到错误消息里。
		return core.ChatRequest{}, false, requestedModel, invalidRequestError("request body must be a JSON object")
	}

	var body struct {
		Model         json.RawMessage `json:"model"`
		System        json.RawMessage `json:"system"`
		Messages      json.RawMessage `json:"messages"`
		Tools         json.RawMessage `json:"tools"`
		ToolChoice    json.RawMessage `json:"tool_choice"`
		MaxTokens     json.RawMessage `json:"max_tokens"`
		Temperature   json.RawMessage `json:"temperature"`
		TopP          json.RawMessage `json:"top_p"`
		TopK          json.RawMessage `json:"top_k"`
		StopSequences json.RawMessage `json:"stop_sequences"`
		Thinking      json.RawMessage `json:"thinking"`
		Stream        json.RawMessage `json:"stream"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return core.ChatRequest{}, false, requestedModel, invalidRequestError("invalid request body: " + err.Error())
	}
	fail := func(err error) (core.ChatRequest, bool, string, error) {
		return core.ChatRequest{}, false, requestedModel, err
	}
	logUnknownAnthropicFields(data, knownAnthropicRequestFields, "request")

	if isAbsentOrNull(body.Model) {
		return fail(invalidRequestError("model is required"))
	}
	var model string
	if err := json.Unmarshal(body.Model, &model); err != nil || model == "" {
		return fail(invalidRequestError("model must be a non-empty string"))
	}
	requestedModel = model

	stream, err := decodeOptionalBool(body.Stream, "stream")
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	maxTokens, err := parseMaxTokens(body.MaxTokens)
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	temperature, err := parseOptionalFloat(body.Temperature, "temperature")
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	topP, err := parseOptionalFloat(body.TopP, "top_p")
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	topK, err := parseOptionalInt(body.TopK, "top_k")
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	stop, err := parseStopSequences(body.StopSequences)
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	reasoning, err := parseThinking(body.Thinking)
	if err != nil {
		return fail(invalidRequestError(err.Error()))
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
	systemParts, err := parseSystem(body.System)
	if err != nil {
		return fail(invalidRequestError(err.Error()))
	}
	if len(systemParts) > 0 {
		messages = append([]core.Message{{Role: core.RoleSystem, Parts: systemParts}}, messages...)
	}

	return core.ChatRequest{
		Model:       model,
		Messages:    messages,
		Tools:       tools,
		ToolChoice:  toolChoice,
		MaxTokens:   maxTokens,
		Temperature: temperature,
		TopP:        topP,
		TopK:        topK,
		Stop:        stop,
		Reasoning:   reasoning,
	}, stream, requestedModel, nil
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

func decodeOptionalBool(raw json.RawMessage, name string) (bool, error) {
	if isAbsentOrNull(raw) {
		return false, nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return value, nil
}

func parseOptionalFloat(raw json.RawMessage, name string) (*float64, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("%s must be a number", name)
	}
	return &value, nil
}

func parseOptionalInt(raw json.RawMessage, name string) (*int, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("%s must be an integer", name)
	}
	return &value, nil
}

func parseMaxTokens(raw json.RawMessage) (*int, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, errors.New("max_tokens must be an integer")
	}
	if value <= 0 {
		return nil, errors.New("max_tokens must be greater than 0")
	}
	return &value, nil
}

func parseStopSequences(raw json.RawMessage) ([]string, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("stop_sequences must be an array of strings")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, errors.New("stop_sequences must be an array of strings")
	}
	sequences := make([]string, 0, len(items))
	for i, item := range items {
		if isAbsentOrNull(item) {
			return nil, fmt.Errorf("stop_sequences[%d] must be a string", i)
		}
		var sequence string
		if err := json.Unmarshal(item, &sequence); err != nil {
			return nil, fmt.Errorf("stop_sequences[%d] must be a string", i)
		}
		sequences = append(sequences, sequence)
	}
	return sequences, nil
}

func parseThinking(raw json.RawMessage) (*core.Reasoning, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	if !isJSONObject(raw) {
		return nil, errors.New("thinking must be an object")
	}
	var body struct {
		Type         json.RawMessage `json:"type"`
		BudgetTokens json.RawMessage `json:"budget_tokens"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, errors.New("invalid thinking object")
	}
	thinkingType := ""
	if !isAbsentOrNull(body.Type) {
		if err := json.Unmarshal(body.Type, &thinkingType); err != nil {
			return nil, errors.New("thinking.type must be a string")
		}
	}
	budget := 0
	if !isAbsentOrNull(body.BudgetTokens) {
		if err := json.Unmarshal(body.BudgetTokens, &budget); err != nil {
			return nil, errors.New("thinking.budget_tokens must be an integer")
		}
		if budget < 0 {
			return nil, errors.New("thinking.budget_tokens must not be negative")
		}
	}
	if thinkingType == "enabled" && budget > 0 {
		return &core.Reasoning{BudgetTokens: budget}, nil
	}
	return nil, nil
}

func parseSystem(raw json.RawMessage) ([]core.Part, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, errors.New("system must be a string or an array of text blocks")
		}
		return []core.Part{{Type: core.PartText, Text: text}}, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, errors.New("system must be a string or an array of text blocks")
		}
		parts := make([]core.Part, 0, len(items))
		for i, item := range items {
			part, err := parseSystemBlock(item)
			if err != nil {
				return nil, fmt.Errorf("system[%d]: %w", i, err)
			}
			parts = append(parts, part)
		}
		return parts, nil
	default:
		return nil, errors.New("system must be a string or an array of text blocks")
	}
}

func parseSystemBlock(raw json.RawMessage) (core.Part, error) {
	if !isJSONObject(raw) {
		return core.Part{}, errors.New("block must be an object")
	}
	var body struct {
		Type json.RawMessage `json:"type"`
		Text json.RawMessage `json:"text"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Part{}, errors.New("invalid system block")
	}
	blockType, err := decodeRequiredString(body.Type, "type")
	if err != nil {
		return core.Part{}, err
	}
	if blockType != "text" {
		return core.Part{}, fmt.Errorf("unsupported system block type %q", blockType)
	}
	text, err := decodeRequiredString(body.Text, "text")
	if err != nil {
		return core.Part{}, err
	}
	return core.Part{Type: core.PartText, Text: text}, nil
}

func parseMessages(raw json.RawMessage) ([]core.Message, error) {
	if isAbsentOrNull(raw) {
		return nil, errors.New("messages is required and must be an array")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("messages must be an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, errors.New("messages must be an array")
	}
	if len(items) == 0 {
		return nil, errors.New("messages must not be empty")
	}
	messages := make([]core.Message, 0, len(items))
	for i, item := range items {
		message, err := parseAnthropicMessage(item)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		messages = append(messages, message)
	}
	return messages, nil
}

func parseAnthropicMessage(raw json.RawMessage) (core.Message, error) {
	if !isJSONObject(raw) {
		return core.Message{}, errors.New("message must be an object")
	}
	var body struct {
		Role    json.RawMessage `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Message{}, fmt.Errorf("invalid message: %w", err)
	}
	logUnknownAnthropicFields(raw, knownAnthropicMessageFields, "message")

	role, err := decodeRequiredString(body.Role, "role")
	if err != nil {
		return core.Message{}, err
	}
	if role != "user" && role != "assistant" {
		return core.Message{}, fmt.Errorf("role must be user or assistant, got %q", role)
	}
	parts, err := parseMessageContent(body.Content)
	if err != nil {
		return core.Message{}, fmt.Errorf("content: %w", err)
	}
	return core.Message{Role: core.Role(role), Parts: parts}, nil
}

func parseMessageContent(raw json.RawMessage) ([]core.Part, error) {
	if isAbsentOrNull(raw) {
		return nil, errors.New("content is required")
	}
	trimmed := bytes.TrimSpace(raw)
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, errors.New("content must be a string or an array of content blocks")
		}
		return []core.Part{{Type: core.PartText, Text: text}}, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, errors.New("content must be a string or an array of content blocks")
		}
		parts := make([]core.Part, 0, len(items))
		for i, item := range items {
			part, err := parseContentBlock(item)
			if err != nil {
				return nil, fmt.Errorf("content[%d]: %w", i, err)
			}
			parts = append(parts, part)
		}
		return parts, nil
	default:
		return nil, errors.New("content must be a string or an array of content blocks")
	}
}

type apiContentBlock struct {
	Type      json.RawMessage `json:"type"`
	Text      json.RawMessage `json:"text"`
	Thinking  json.RawMessage `json:"thinking"`
	Signature json.RawMessage `json:"signature"`
	Data      json.RawMessage `json:"data"`
	Source    json.RawMessage `json:"source"`
	ID        json.RawMessage `json:"id"`
	Name      json.RawMessage `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID json.RawMessage `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   json.RawMessage `json:"is_error"`
}

func parseContentBlock(raw json.RawMessage) (core.Part, error) {
	if !isJSONObject(raw) {
		return core.Part{}, errors.New("content block must be an object")
	}
	var body apiContentBlock
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Part{}, errors.New("invalid content block")
	}
	blockType, err := decodeRequiredString(body.Type, "type")
	if err != nil {
		return core.Part{}, err
	}
	switch blockType {
	case "text":
		text, err := decodeRequiredString(body.Text, "text")
		if err != nil {
			return core.Part{}, err
		}
		return core.Part{Type: core.PartText, Text: text}, nil
	case "thinking":
		thinkingText, err := decodeRequiredString(body.Thinking, "thinking")
		if err != nil {
			return core.Part{}, err
		}
		signature, err := decodeRequiredString(body.Signature, "signature")
		if err != nil {
			return core.Part{}, err
		}
		return core.Part{
			Type:     core.PartThinking,
			Text:     thinkingText,
			Thinking: &core.Thinking{Signature: signature},
		}, nil
	case "redacted_thinking":
		data, err := decodeRequiredString(body.Data, "data")
		if err != nil {
			return core.Part{}, err
		}
		if data == "" {
			return core.Part{}, errors.New("data must not be empty")
		}
		return core.Part{
			Type:     core.PartThinking,
			Thinking: &core.Thinking{Redacted: true, Data: data},
		}, nil
	case "image":
		return parseImageBlock(body.Source)
	case "tool_use":
		id, err := decodeRequiredString(body.ID, "id")
		if err != nil {
			return core.Part{}, err
		}
		if id == "" {
			return core.Part{}, errors.New("id must not be empty")
		}
		name, err := decodeRequiredString(body.Name, "name")
		if err != nil {
			return core.Part{}, err
		}
		if name == "" {
			return core.Part{}, errors.New("name must not be empty")
		}
		if isAbsentOrNull(body.Input) {
			return core.Part{}, errors.New("input is required and must be a JSON object")
		}
		if !isJSONObject(body.Input) {
			return core.Part{}, errors.New("input must be a JSON object")
		}
		arguments, err := compactJSONObject(body.Input)
		if err != nil {
			return core.Part{}, fmt.Errorf("input %w", err)
		}
		return core.Part{
			Type:     core.PartToolCall,
			ToolCall: &core.ToolCall{ID: id, Name: name, Arguments: arguments},
		}, nil
	case "tool_result":
		return parseToolResultBlock(body)
	default:
		return core.Part{}, fmt.Errorf("unsupported content block type %q", blockType)
	}
}

func parseImageBlock(raw json.RawMessage) (core.Part, error) {
	if isAbsentOrNull(raw) || !isJSONObject(raw) {
		return core.Part{}, errors.New("image source must be an object")
	}
	var source struct {
		Type      json.RawMessage `json:"type"`
		MediaType json.RawMessage `json:"media_type"`
		Data      json.RawMessage `json:"data"`
		URL       json.RawMessage `json:"url"`
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		return core.Part{}, errors.New("invalid image source")
	}
	sourceType, err := decodeRequiredString(source.Type, "source.type")
	if err != nil {
		return core.Part{}, err
	}
	switch sourceType {
	case "base64":
		mediaType, err := decodeRequiredString(source.MediaType, "source.media_type")
		if err != nil {
			return core.Part{}, err
		}
		if mediaType == "" {
			return core.Part{}, errors.New("source.media_type must not be empty")
		}
		data, err := decodeRequiredString(source.Data, "source.data")
		if err != nil {
			return core.Part{}, err
		}
		if data == "" {
			return core.Part{}, errors.New("source.data must not be empty")
		}
		return core.Part{
			Type:  core.PartImage,
			Image: &core.Image{URL: "data:" + mediaType + ";base64," + data, MediaType: mediaType},
		}, nil
	case "url":
		url, err := decodeRequiredString(source.URL, "source.url")
		if err != nil {
			return core.Part{}, err
		}
		if url == "" {
			return core.Part{}, errors.New("source.url must not be empty")
		}
		mediaType, err := decodeOptionalString(source.MediaType, "source.media_type")
		if err != nil {
			return core.Part{}, err
		}
		return core.Part{
			Type:  core.PartImage,
			Image: &core.Image{URL: url, MediaType: mediaType},
		}, nil
	default:
		return core.Part{}, fmt.Errorf("unsupported image source type %q", sourceType)
	}
}

func parseToolResultBlock(body apiContentBlock) (core.Part, error) {
	callID, err := decodeRequiredString(body.ToolUseID, "tool_use_id")
	if err != nil {
		return core.Part{}, err
	}
	if callID == "" {
		return core.Part{}, errors.New("tool_use_id must not be empty")
	}
	content, err := parseToolResultContent(body.Content)
	if err != nil {
		return core.Part{}, fmt.Errorf("content: %w", err)
	}
	isError := false
	if !isAbsentOrNull(body.IsError) {
		if err := json.Unmarshal(body.IsError, &isError); err != nil {
			return core.Part{}, errors.New("is_error must be a boolean")
		}
	}
	return core.Part{
		Type: core.PartToolResult,
		ToolResult: &core.ToolResult{
			CallID:  callID,
			Content: content,
			IsError: isError,
		},
	}, nil
}

func parseToolResultContent(raw json.RawMessage) (string, error) {
	if isAbsentOrNull(raw) {
		// Anthropic 的 tool_result.content 可省略（表示空结果）；OpenAI 入站同样把
		// 缺失/null 当空字符串，保持一致。
		return "", nil
	}
	trimmed := bytes.TrimSpace(raw)
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", errors.New("content must be a string or an array of text blocks")
		}
		return text, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return "", errors.New("content must be a string or an array of text blocks")
		}
		var text strings.Builder
		for i, item := range items {
			if !isJSONObject(item) {
				return "", fmt.Errorf("content[%d] must be an object", i)
			}
			var block struct {
				Type json.RawMessage `json:"type"`
				Text json.RawMessage `json:"text"`
			}
			if err := json.Unmarshal(item, &block); err != nil {
				return "", fmt.Errorf("content[%d]: invalid block", i)
			}
			blockType, err := decodeRequiredString(block.Type, "type")
			if err != nil {
				return "", fmt.Errorf("content[%d]: %w", i, err)
			}
			if blockType != "text" {
				return "", fmt.Errorf("content[%d]: only text blocks are supported", i)
			}
			partText, err := decodeRequiredString(block.Text, "text")
			if err != nil {
				return "", fmt.Errorf("content[%d]: %w", i, err)
			}
			text.WriteString(partText)
		}
		return text.String(), nil
	default:
		return "", errors.New("content must be a string or an array of text blocks")
	}
}

func compactJSONObject(raw json.RawMessage) (json.RawMessage, error) {
	if !isJSONObject(raw) {
		return nil, errors.New("must be a JSON object")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, errors.New("must be valid JSON")
	}
	return json.RawMessage(buf.Bytes()), nil
}

func parseTools(raw json.RawMessage) ([]core.Tool, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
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
		Type        json.RawMessage `json:"type"`
		Name        json.RawMessage `json:"name"`
		Description json.RawMessage `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return core.Tool{}, errors.New("invalid tool")
	}
	if !isAbsentOrNull(body.Type) {
		var toolType string
		if err := json.Unmarshal(body.Type, &toolType); err != nil {
			return core.Tool{}, errors.New("type must be a string")
		}
		if toolType != "custom" && toolType != "function" {
			return core.Tool{}, fmt.Errorf("unsupported tool type %q", toolType)
		}
	}
	name, err := decodeRequiredString(body.Name, "name")
	if err != nil {
		return core.Tool{}, err
	}
	if name == "" {
		return core.Tool{}, errors.New("name must not be empty")
	}
	description, err := decodeOptionalString(body.Description, "description")
	if err != nil {
		return core.Tool{}, err
	}
	if isAbsentOrNull(body.InputSchema) {
		return core.Tool{}, errors.New("input_schema is required and must be a JSON object")
	}
	if !isJSONObject(body.InputSchema) {
		return core.Tool{}, errors.New("input_schema must be a JSON object")
	}
	// 保留调用方 schema 的原始字节（仅去首尾空白），与 wire 层原样透传一致。
	schema := json.RawMessage(append([]byte(nil), bytes.TrimSpace(body.InputSchema)...))
	return core.Tool{Name: name, Description: description, Schema: schema}, nil
}

func parseToolChoice(raw json.RawMessage) (*core.ToolChoice, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	switch trimmed[0] {
	case '"':
		var mode string
		if err := json.Unmarshal(raw, &mode); err != nil {
			return nil, errors.New("tool_choice must be a string or object")
		}
		switch mode {
		case "auto":
			return &core.ToolChoice{Mode: core.ToolChoiceAuto}, nil
		case "any":
			return &core.ToolChoice{Mode: core.ToolChoiceRequired}, nil
		case "none":
			return &core.ToolChoice{Mode: core.ToolChoiceNone}, nil
		default:
			return nil, fmt.Errorf("unsupported tool_choice %q", mode)
		}
	case '{':
		var body struct {
			Type json.RawMessage `json:"type"`
			Name json.RawMessage `json:"name"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, errors.New("invalid tool_choice")
		}
		choiceType, err := decodeRequiredString(body.Type, "tool_choice.type")
		if err != nil {
			return nil, err
		}
		switch choiceType {
		case "auto":
			return &core.ToolChoice{Mode: core.ToolChoiceAuto}, nil
		case "any":
			return &core.ToolChoice{Mode: core.ToolChoiceRequired}, nil
		case "none":
			return &core.ToolChoice{Mode: core.ToolChoiceNone}, nil
		case "tool":
			name, err := decodeRequiredString(body.Name, "tool_choice.name")
			if err != nil {
				return nil, err
			}
			if name == "" {
				return nil, errors.New("tool_choice.name must not be empty")
			}
			return &core.ToolChoice{Mode: core.ToolChoiceTool, Name: name}, nil
		default:
			return nil, fmt.Errorf("unsupported tool_choice type %q", choiceType)
		}
	default:
		return nil, errors.New("tool_choice must be a string or object")
	}
}

var (
	knownAnthropicRequestFields = map[string]bool{
		"model": true, "system": true, "messages": true, "tools": true, "tool_choice": true,
		"max_tokens": true, "temperature": true, "top_p": true, "top_k": true,
		"stop_sequences": true, "thinking": true, "stream": true,
	}
	knownAnthropicMessageFields = map[string]bool{
		"role": true, "content": true,
	}
)

// logUnknownAnthropicFields 只记录被忽略字段的名称，绝不记录请求体或字段值。
func logUnknownAnthropicFields(raw []byte, known map[string]bool, scope string) {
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
		slog.Default().Debug("anthropic: ignoring unknown field", "scope", scope, "field", name)
	}
}
