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
	effort := ""
	if req.Reasoning != nil {
		effort = req.Reasoning.Effort
	}
	body := ChatBody{
		Model:               req.Model,
		Stream:              true, // 上游只接受流式请求
		MaxTokens:           req.MaxTokens,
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
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Role             string     `json:"role"`
			Content          string     `json:"content"`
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

	for {
		line, readErr := r.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if data == "[DONE]" {
				return finish(core.FinishStop)
			}
			var ch sseChunk
			if err := json.Unmarshal([]byte(data), &ch); err != nil {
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
				for _, tc := range c.Delta.ToolCalls {
					if err := calls.process(tc); err != nil {
						return err
					}
				}
				if c.FinishReason != "" {
					if err := finish(finishReason(c.FinishReason)); err != nil {
						return err
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			return finish(core.FinishStop)
		}
	}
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
