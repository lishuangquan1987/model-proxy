package openai

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
)

// Message 是 OpenAI 聊天请求中的单条消息。
type Message struct {
	Role       string     `json:"role"`
	Content    any        `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolCall 是 OpenAI 工具调用对象，也用于解析流式响应中的工具调用增量。
type ToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Tool 是 OpenAI 函数工具声明。
type Tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	} `json:"function"`
}

// ChatBody 是 OpenAI chat completions 请求体。
type ChatBody struct {
	Model               string    `json:"model"`
	Messages            []Message `json:"messages"`
	Tools               []Tool    `json:"tools,omitempty"`
	ToolChoice          any       `json:"tool_choice,omitempty"`
	Stream              bool      `json:"stream"`
	MaxTokens           *int      `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int      `json:"max_completion_tokens,omitempty"`
	Temperature         *float64  `json:"temperature,omitempty"`
	TopP                *float64  `json:"top_p,omitempty"`
	Stop                []string  `json:"stop,omitempty"`
	ReasoningEffort     string    `json:"reasoning_effort,omitempty"`
}

// EncodeChatRequest 把统一请求编码为 OpenAI chat completions 请求体。
func EncodeChatRequest(req core.ChatRequest) ([]byte, error) {
	if req.MaxTokens != nil && *req.MaxTokens <= 0 {
		return nil, invalidRequest("max_tokens must be greater than zero")
	}
	if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens <= 0 {
		return nil, invalidRequest("max_completion_tokens must be greater than zero")
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 2) {
		return nil, invalidRequest("temperature out of range")
	}
	if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
		return nil, invalidRequest("top_p out of range")
	}
	if req.TopK != nil {
		return nil, invalidRequest("top_k is not supported by OpenAI Chat upstream")
	}
	effort := ""
	if req.Reasoning != nil {
		effort = effectiveReasoningEffort(req.Reasoning)
	}
	maxTokens := req.MaxTokens
	if req.MaxCompletionTokens != nil {
		// Core 约定两个上限同时出现时以 max_completion_tokens 为准；不要把两者一起发给上游。
		maxTokens = nil
	}
	body := ChatBody{
		Model:               req.Model,
		Messages:            make([]Message, 0, len(req.Messages)),
		Stream:              true, // 上游只接受流式请求
		MaxTokens:           maxTokens,
		MaxCompletionTokens: req.MaxCompletionTokens,
		Temperature:         req.Temperature,
		TopP:                req.TopP,
		Stop:                req.Stop,
		ReasoningEffort:     effort,
	}
	for _, m := range req.Messages {
		body.Messages = append(body.Messages, encodeMessage(m)...)
	}
	for _, t := range req.Tools {
		var ft Tool
		ft.Type = "function"
		ft.Function.Name = t.Name
		ft.Function.Description = t.Description
		ft.Function.Parameters = t.Schema
		body.Tools = append(body.Tools, ft)
	}
	if req.ToolChoice != nil {
		switch req.ToolChoice.Mode {
		case core.ToolChoiceNone:
			body.Tools = nil
		case core.ToolChoiceRequired:
			body.ToolChoice = "required"
		case core.ToolChoiceTool:
			body.ToolChoice = "required" // WorkBuddy 上游只接受字符串形态，指定工具名降级为 required
		default:
			body.ToolChoice = "auto"
		}
	}
	return json.Marshal(body)
}

// OpenAI 方言没有 thinking 预算字段。Anthropic 入站只带 BudgetTokens 时按预算映射为
// reasoning_effort；显式 Effort 优先（已由 gateway 按模型能力校验），预算映射只选模型
// AllowedEfforts 声明的最近档位，避免向上游发送不支持的 effort。
func effectiveReasoningEffort(reasoning *core.Reasoning) string {
	if reasoning == nil {
		return ""
	}
	if reasoning.Effort != "" {
		return reasoning.Effort
	}
	return core.EffortForBudget(reasoning.BudgetTokens, reasoning.AllowedEfforts)
}

// encodeMessage 按原始顺序拆分一条 core 消息：OpenAI 的 role:tool 只能承载一个结果，
// 而 Anthropic 允许一条 user 消息包含多个 tool_result，普通片段仍留在相邻的 user 消息中。
func encodeMessage(m core.Message) []Message {
	role := string(m.Role)
	if m.Role == core.RoleDeveloper {
		role = string(core.RoleSystem)
	}
	var out []Message
	var normal []core.Part
	flush := func() {
		if len(normal) == 0 {
			return
		}
		if msg, ok := encodeMessageParts(role, normal); ok {
			out = append(out, msg)
		}
		normal = nil
	}
	for _, p := range m.Parts {
		switch p.Type {
		case core.PartThinking:
			// 上游 OpenAI 方言不接收历史 thinking 块
		case core.PartToolResult:
			if p.ToolResult == nil {
				continue
			}
			flush()
			out = append(out, Message{
				Role:       string(core.RoleTool),
				Content:    p.ToolResult.Content,
				ToolCallID: p.ToolResult.CallID,
			})
		default:
			normal = append(normal, p)
		}
	}
	flush()
	return out
}

func encodeMessageParts(role string, parts []core.Part) (Message, bool) {
	out := Message{Role: role}
	var plain strings.Builder
	var contentParts []any
	hasText := false
	hasImage := false
	for _, p := range parts {
		switch p.Type {
		case core.PartText:
			hasText = true
			plain.WriteString(p.Text)
			contentParts = append(contentParts, map[string]any{"type": "text", "text": p.Text})
		case core.PartImage:
			if p.Image == nil {
				continue
			}
			img := map[string]any{"url": p.Image.URL}
			if p.Image.Detail != "" {
				img["detail"] = p.Image.Detail
			}
			contentParts = append(contentParts, map[string]any{"type": "image_url", "image_url": img})
			hasImage = true
		case core.PartToolCall:
			if p.ToolCall == nil {
				continue
			}
			tc := ToolCall{ID: p.ToolCall.ID, Type: "function"}
			tc.Function.Name = p.ToolCall.Name
			tc.Function.Arguments = string(p.ToolCall.Arguments)
			out.ToolCalls = append(out.ToolCalls, tc)
		}
	}
	switch {
	case hasImage:
		out.Content = contentParts
	case hasText:
		out.Content = plain.String()
	}
	return out, hasText || hasImage || len(out.ToolCalls) > 0
}

type sseChunk struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Type    string          `json:"type"`
	Message string          `json:"message"`
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Delta struct {
			Role             string     `json:"role"`
			Content          string     `json:"content"`
			Refusal          string     `json:"refusal"`
			ReasoningContent string     `json:"reasoning_content"`
			ToolCalls        []ToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

type toolCallState struct {
	index       int
	id          string
	idGenerated bool
	name        string
	started     bool
	pendingArgs []string
}

type toolCallTracker struct {
	byIndex     map[int]*toolCallState
	order       []*toolCallState
	indexByID   map[string]int
	indexByName map[string]int
	nextIndex   int
	current     int
	hasCurrent  bool
	emit        func(core.StreamEvent) error
}

func newToolCallTracker(emit func(core.StreamEvent) error) *toolCallTracker {
	return &toolCallTracker{
		byIndex:     map[int]*toolCallState{},
		indexByID:   map[string]int{},
		indexByName: map[string]int{},
		emit:        emit,
	}
}

func (t *toolCallTracker) create(index int, tc ToolCall) *toolCallState {
	id := tc.ID
	generated := id == ""
	if generated {
		id = "call_" + uuid.NewString()
	}
	s := &toolCallState{index: index, id: id, idGenerated: generated}
	t.byIndex[index] = s
	t.order = append(t.order, s)
	if index >= t.nextIndex {
		t.nextIndex = index + 1
	}
	return s
}

func (t *toolCallTracker) allocate(tc ToolCall) *toolCallState {
	idx := t.nextIndex
	for t.byIndex[idx] != nil {
		idx++
	}
	t.nextIndex = idx + 1
	return t.create(idx, tc)
}

func (t *toolCallTracker) resolve(tc ToolCall) (*toolCallState, error) {
	if tc.Index != nil {
		idx := *tc.Index
		if s := t.byIndex[idx]; s != nil {
			return s, nil
		}
		if tc.ID == "" && tc.Function.Name == "" && tc.Function.Arguments == "" {
			return nil, nil
		}
		return t.create(idx, tc), nil
	}
	if tc.ID != "" {
		if idx, ok := t.indexByID[tc.ID]; ok {
			if s := t.byIndex[idx]; s != nil {
				return s, nil
			}
		}
		if t.hasCurrent {
			if cur := t.byIndex[t.current]; cur != nil && cur.idGenerated {
				if !cur.started {
					return cur, nil
				}
				if tc.Function.Name == "" || tc.Function.Name == cur.name {
					// OpenAI/WorkBuddy 标准流都会带 index；省略 index 时无法区分迟到 ID 与新调用，
					// 这类歧义输入明确拒绝，不猜测归属。
					return nil, fmt.Errorf("openai SSE: tool call %q has no index; cannot distinguish a late ID from a new call", tc.ID)
				}
			}
		}
		return t.allocate(tc), nil
	}
	if tc.Function.Name != "" {
		if t.hasCurrent {
			if cur := t.byIndex[t.current]; cur != nil && cur.name == tc.Function.Name {
				return cur, nil
			}
		}
		for _, s := range t.order {
			if !s.started && s.name == "" {
				return s, nil
			}
		}
		if idx, ok := t.indexByName[tc.Function.Name]; ok {
			if s := t.byIndex[idx]; s != nil {
				return s, nil
			}
		}
		return t.allocate(tc), nil
	}
	// 无 index/id/name 的纯 args 片段只能视为当前调用的续片；
	// 多个并行调用都缺这些标识时，上游信息不足以消歧。
	if tc.Function.Arguments == "" {
		return nil, nil
	}
	if t.hasCurrent {
		if cur := t.byIndex[t.current]; cur != nil {
			return cur, nil
		}
	}
	return t.allocate(tc), nil
}

func (t *toolCallTracker) bind(s *toolCallState, tc ToolCall) {
	if tc.ID != "" {
		if s.idGenerated && !s.started {
			s.id = tc.ID
			s.idGenerated = false
		}
		t.indexByID[tc.ID] = s.index
		t.indexByID[s.id] = s.index
	}
	if tc.Function.Name != "" && s.name == "" {
		s.name = tc.Function.Name
		if _, ok := t.indexByName[s.name]; !ok {
			t.indexByName[s.name] = s.index
		}
	}
}

func (t *toolCallTracker) process(tc ToolCall) error {
	s, err := t.resolve(tc)
	if err != nil {
		return err
	}
	if s == nil {
		return nil
	}
	t.bind(s, tc)
	t.current = s.index
	t.hasCurrent = true
	if err := t.activate(s); err != nil {
		return err
	}
	if tc.Function.Arguments == "" {
		return nil
	}
	if !s.started {
		s.pendingArgs = append(s.pendingArgs, tc.Function.Arguments)
		return nil
	}
	return t.emitDelta(s, tc.Function.Arguments)
}

func (t *toolCallTracker) activate(s *toolCallState) error {
	if s.started || s.name == "" {
		return nil
	}
	s.started = true
	if err := t.emit(core.StreamEvent{
		Kind:       core.EventToolCallStart,
		Index:      intPtr(s.index),
		ToolCallID: s.id,
		ToolName:   s.name,
	}); err != nil {
		return err
	}
	for _, fragment := range s.pendingArgs {
		if err := t.emitDelta(s, fragment); err != nil {
			return err
		}
	}
	s.pendingArgs = nil
	return nil
}

func (t *toolCallTracker) emitDelta(s *toolCallState, fragment string) error {
	return t.emit(core.StreamEvent{
		Kind:       core.EventToolCallDelta,
		Index:      intPtr(s.index),
		ToolCallID: s.id,
		ArgsDelta:  fragment,
	})
}

func (t *toolCallTracker) finalize() error {
	for _, s := range t.order {
		if !s.started && s.name == "" {
			return fmt.Errorf("openai SSE: tool call index %d has no function name", s.index)
		}
	}
	for _, s := range t.order {
		if err := t.activate(s); err != nil {
			return err
		}
	}
	return nil
}

// DecodeSSE 读取上游 OpenAI SSE，并把增量解码为统一的流式事件。
func DecodeSSE(r *bufio.Reader, emit func(core.StreamEvent) error) error {
	started := false
	finished := false
	calls := newToolCallTracker(emit)

	start := func(id, model string) error {
		if started {
			return nil
		}
		started = true
		return emit(core.StreamEvent{Kind: core.EventStart, MessageID: id, Model: model})
	}
	finish := func(reason core.FinishReason) error {
		if finished {
			return nil
		}
		// 空流或只有 [DONE] 时也不能发出孤立的 finish。
		if err := start("", ""); err != nil {
			return err
		}
		if err := calls.finalize(); err != nil {
			return err
		}
		finished = true
		return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: reason})
	}

	process := func(data, eventName string) error {
		data = strings.TrimSpace(data)
		if data == "" {
			return nil
		}
		if data == "[DONE]" {
			return finish(core.FinishStop)
		}
		var ch sseChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return fmt.Errorf("openai SSE: %w", err)
		}
		if err := openAIStreamError(&ch, eventName); err != nil {
			return err
		}
		if err := start(ch.ID, ch.Model); err != nil {
			return err
		}
		for _, c := range ch.Choices {
			if finished {
				break
			}
			if c.Delta.ReasoningContent != "" {
				if err := emit(core.StreamEvent{Kind: core.EventReasoningDelta, Text: c.Delta.ReasoningContent}); err != nil {
					return err
				}
			}
			if c.Delta.Content != "" {
				if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: c.Delta.Content}); err != nil {
					return err
				}
			}
			// OpenAI 的拒绝内容（如内容安全策略拒绝）通过 delta.refusal 流式返回；
			// 与正文一样转成文本增量，不能静默丢弃后只给客户端一个空回答。
			if c.Delta.Refusal != "" {
				if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: c.Delta.Refusal}); err != nil {
					return err
				}
			}
			for _, tc := range c.Delta.ToolCalls {
				if err := calls.process(tc); err != nil {
					return err
				}
			}
			if c.FinishReason != "" {
				if err := finish(finishReason(c.FinishReason)); err != nil {
					return err
				}
				// Once a finish_reason has been delivered, trailing usage/[DONE]/transport errors
				// must not turn a completed response into an error or emit events after finish.
				return nil
			}
		}
		return nil
	}

	var pendingData []string
	eventName := ""
	for {
		line, readErr := r.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(pendingData) > 0 {
				if err := process(strings.Join(pendingData, "\n"), eventName); err != nil {
					return err
				}
				pendingData = nil
				if finished {
					return nil
				}
			}
			// 每个事件边界都要清空 event 名；只有 event: error 没有 data 的空事件
			// 不能污染下一个正常 data 事件。
			eventName = ""
		} else if strings.HasPrefix(trimmed, "data:") {
			pendingData = append(pendingData, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
		} else if strings.HasPrefix(trimmed, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return readErr
			}
			break
		}
	}
	if len(pendingData) > 0 {
		if err := process(strings.Join(pendingData, "\n"), eventName); err != nil {
			return err
		}
	}
	if finished {
		return nil
	}
	return finish(core.FinishStop)
}

func openAIStreamError(ch *sseChunk, eventName string) error {
	raw := strings.TrimSpace(string(ch.Error))
	if raw != "" && raw != "null" {
		// OpenAI 兼容服务可能把无错误写成 ""/false/[]/{}。只有非空错误对象或
		// 非空错误字符串才算错误，避免把正常流截断。
		switch raw[0] {
		case '{':
			var body struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				Code    any    `json:"code"`
			}
			if err := json.Unmarshal(ch.Error, &body); err == nil &&
				(strings.TrimSpace(body.Message) != "" || strings.TrimSpace(body.Type) != "" || body.Code != nil) {
				codeText := ""
				if body.Code != nil {
					codeText = fmt.Sprint(body.Code)
				}
				message := strings.TrimSpace(body.Message)
				if message == "" {
					message = strings.TrimSpace(body.Type)
				}
				if message == "" {
					message = codeText
				}
				return &core.Error{Code: openAIStreamErrorCode(body.Type, codeText), Message: "openai stream: " + message}
			}
		case '"':
			var text string
			if err := json.Unmarshal(ch.Error, &text); err == nil && strings.TrimSpace(text) != "" {
				return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "openai stream: " + strings.TrimSpace(text)}
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(eventName), "error") || strings.EqualFold(strings.TrimSpace(ch.Type), "error") {
		message := strings.TrimSpace(ch.Message)
		if message == "" {
			message = "upstream returned an error event"
		}
		return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "openai stream: " + message}
	}
	return nil
}

func openAIStreamErrorCode(values ...string) core.ErrorCode {
	for _, value := range values {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "authentication_error", "invalid_api_key":
			return core.CodeNeedsLogin
		case "permission_error", "insufficient_permissions":
			return core.CodePermission
		case "invalid_request_error", "context_length_exceeded":
			return core.CodeInvalidRequest
		case "rate_limit_exceeded", "insufficient_quota", "billing_error":
			return core.CodeRateLimited
		case "not_found", "not_found_error":
			return core.CodeNotFound
		}
	}
	return core.CodeUpstreamUnavailable
}

func finishReason(reason string) core.FinishReason {
	switch reason {
	case "length":
		return core.FinishLength
	case "tool_calls", "function_call":
		return core.FinishToolCalls
	case "content_filter":
		return core.FinishContent
	default:
		return core.FinishStop
	}
}

func intPtr(v int) *int {
	return &v
}

func invalidRequest(message string) error {
	return &core.Error{Code: core.CodeInvalidRequest, Message: message}
}
