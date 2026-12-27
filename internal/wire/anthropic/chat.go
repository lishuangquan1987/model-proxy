// Package anthropic implements the upstream Anthropic Messages wire protocol used by configured
// local agents. It is independent from the inbound Anthropic protocol adapter.
package anthropic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
)

const defaultMaxTokens = 4096

type request struct {
	Model         string           `json:"model"`
	MaxTokens     int              `json:"max_tokens"`
	System        []map[string]any `json:"system,omitempty"`
	Messages      []requestMessage `json:"messages"`
	Tools         []requestTool    `json:"tools,omitempty"`
	ToolChoice    any              `json:"tool_choice,omitempty"`
	Temperature   *float64         `json:"temperature,omitempty"`
	TopP          *float64         `json:"top_p,omitempty"`
	TopK          *int             `json:"top_k,omitempty"`
	StopSequences []string         `json:"stop_sequences,omitempty"`
	Thinking      *thinkingRequest `json:"thinking,omitempty"`
	Stream        bool             `json:"stream"`
}

type requestMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type requestTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"input_schema"`
}

type thinkingRequest struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens"`
}

// EncodeChatRequest 把统一请求编码为 Anthropic Messages 流式请求体。
func EncodeChatRequest(req core.ChatRequest) ([]byte, error) {
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 1) {
		return nil, invalidRequest("temperature must be between 0 and 1")
	}
	if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
		return nil, invalidRequest("top_p must be between 0 and 1")
	}
	if req.TopK != nil && *req.TopK <= 0 {
		return nil, invalidRequest("top_k must be greater than zero")
	}
	maxTokens := defaultMaxTokens
	if req.MaxCompletionTokens != nil {
		maxTokens = *req.MaxCompletionTokens
	} else if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}
	if maxTokens <= 0 {
		return nil, invalidRequest("max_tokens must be greater than zero")
	}

	body := request{
		Model:         req.Model,
		Messages:      make([]requestMessage, 0, len(req.Messages)),
		MaxTokens:     maxTokens,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		TopK:          req.TopK,
		StopSequences: req.Stop,
		Stream:        true,
	}

	for i, m := range req.Messages {
		if m.Role == core.RoleSystem || m.Role == core.RoleDeveloper {
			blocks, err := encodeSystem(m)
			if err != nil {
				return nil, fmt.Errorf("messages[%d]: %w", i, err)
			}
			body.System = append(body.System, blocks...)
			continue
		}
		role := "user"
		if m.Role == core.RoleAssistant {
			role = "assistant"
		}
		blocks, err := encodeContent(m.Parts)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		if len(blocks) == 0 {
			continue
		}
		appendMessage(&body.Messages, role, blocks)
	}

	if len(req.Tools) > 0 && (req.ToolChoice == nil || req.ToolChoice.Mode != core.ToolChoiceNone) {
		for _, t := range req.Tools {
			schema := t.Schema
			if len(bytes.TrimSpace(schema)) == 0 {
				schema = json.RawMessage(`{}`)
			}
			trimmed := bytes.TrimSpace(schema)
			if !json.Valid(trimmed) || trimmed[0] != '{' {
				return nil, invalidRequest("invalid JSON schema for tool " + t.Name)
			}
			body.Tools = append(body.Tools, requestTool{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: schema,
			})
		}
	}
	choice, err := encodeToolChoice(req.ToolChoice, len(body.Tools))
	if err != nil {
		return nil, err
	}
	body.ToolChoice = choice

	thinking, err := encodeThinking(req.Reasoning, maxTokens)
	if err != nil {
		return nil, err
	}
	body.Thinking = thinking
	if thinking != nil {
		if req.ToolChoice != nil && (req.ToolChoice.Mode == core.ToolChoiceRequired || req.ToolChoice.Mode == core.ToolChoiceTool) {
			return nil, invalidRequest("thinking does not support forced tool_choice")
		}
		if req.TopK != nil {
			return nil, invalidRequest("thinking does not support top_k")
		}
		if req.TopP != nil && (*req.TopP < 0.95 || *req.TopP > 1) {
			return nil, invalidRequest("thinking requires top_p to be between 0.95 and 1")
		}
		one := 1.0
		body.Temperature = &one
	}

	return json.Marshal(body)
}

func appendMessage(messages *[]requestMessage, role string, blocks []any) {
	if n := len(*messages); n > 0 && (*messages)[n-1].Role == role {
		(*messages)[n-1].Content = append((*messages)[n-1].Content, blocks...)
		if role == "user" {
			(*messages)[n-1].Content = toolResultsFirst((*messages)[n-1].Content)
		}
		return
	}
	if role == "user" {
		blocks = toolResultsFirst(blocks)
	}
	*messages = append(*messages, requestMessage{Role: role, Content: blocks})
}

// Anthropic 要求 user content 中的 tool_result 全部排在普通文本/图片之前；合并相邻
// user 消息或上游入站本来就把文本写在结果前时，需要重新稳定排序，否则上游会拒绝请求。
func toolResultsFirst(blocks []any) []any {
	needsReorder := false
	seenOther := false
	for _, block := range blocks {
		m, _ := block.(map[string]any)
		isResult := m != nil && m["type"] == "tool_result"
		if isResult {
			if seenOther {
				needsReorder = true
				break
			}
			continue
		}
		seenOther = true
	}
	if !needsReorder {
		return blocks
	}
	ordered := make([]any, 0, len(blocks))
	for _, block := range blocks {
		if m, _ := block.(map[string]any); m != nil && m["type"] == "tool_result" {
			ordered = append(ordered, block)
		}
	}
	for _, block := range blocks {
		if m, _ := block.(map[string]any); m != nil && m["type"] == "tool_result" {
			continue
		}
		ordered = append(ordered, block)
	}
	return ordered
}

func encodeSystem(m core.Message) ([]map[string]any, error) {
	var out []map[string]any
	for _, p := range m.Parts {
		if p.Type != core.PartText {
			return nil, invalidRequest("system messages only support text parts")
		}
		if p.Text == "" {
			continue
		}
		out = append(out, map[string]any{"type": "text", "text": p.Text})
	}
	return out, nil
}

func encodeContent(parts []core.Part) ([]any, error) {
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case core.PartText:
			if p.Text == "" {
				continue
			}
			out = append(out, map[string]any{"type": "text", "text": p.Text})
		case core.PartImage:
			if p.Image == nil {
				return nil, invalidRequest("image part has no image")
			}
			img, err := encodeImage(p.Image)
			if err != nil {
				return nil, err
			}
			out = append(out, img)
		case core.PartToolCall:
			if p.ToolCall == nil {
				return nil, invalidRequest("tool call part has no tool call")
			}
			input, err := compactToolInput(p.ToolCall.Arguments)
			if err != nil {
				return nil, fmt.Errorf("tool call %q: %w", p.ToolCall.Name, err)
			}
			out = append(out, map[string]any{
				"type":  "tool_use",
				"id":    p.ToolCall.ID,
				"name":  p.ToolCall.Name,
				"input": input,
			})
		case core.PartToolResult:
			if p.ToolResult == nil {
				return nil, invalidRequest("tool result part has no tool result")
			}
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": p.ToolResult.CallID,
				"content":     p.ToolResult.Content,
			}
			if p.ToolResult.IsError {
				block["is_error"] = true
			}
			out = append(out, block)
		case core.PartThinking:
			if p.Thinking == nil {
				return nil, invalidRequest("thinking part has no thinking metadata")
			}
			if p.Thinking.Redacted {
				if p.Thinking.Data == "" {
					continue
				}
				out = append(out, map[string]any{"type": "redacted_thinking", "data": p.Thinking.Data})
				continue
			}
			if p.Thinking.Signature == "" {
				continue
			}
			out = append(out, map[string]any{
				"type":      "thinking",
				"thinking":  p.Text,
				"signature": p.Thinking.Signature,
			})
		default:
			return nil, invalidRequest("unsupported content part type " + string(p.Type))
		}
	}
	return out, nil
}

func encodeImage(img *core.Image) (map[string]any, error) {
	url := strings.TrimSpace(img.URL)
	if strings.HasPrefix(url, "data:") {
		head, data, found := strings.Cut(url, ",")
		if !found || !strings.Contains(head, ";base64") {
			return nil, invalidRequest("image data URI must contain a base64 payload")
		}
		mediaType := strings.TrimPrefix(strings.SplitN(head, ";", 2)[0], "data:")
		if mediaType == "" {
			mediaType = img.MediaType
		}
		if mediaType == "" {
			return nil, invalidRequest("image data URI has no media type")
		}
		return map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mediaType,
				"data":       data,
			},
		}, nil
	}
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		return map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "url", "url": url},
		}, nil
	}
	return nil, invalidRequest("image URL must be http(s) or a base64 data URI")
}

func compactToolInput(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	if !json.Valid(trimmed) || trimmed[0] != '{' {
		return nil, invalidRequest("tool call arguments must be a JSON object")
	}
	return trimmed, nil
}

func encodeToolChoice(choice *core.ToolChoice, tools int) (any, error) {
	if choice == nil {
		if tools > 0 {
			return map[string]any{"type": "auto"}, nil
		}
		return nil, nil
	}
	if choice.Mode == core.ToolChoiceNone {
		return nil, nil
	}
	if tools == 0 {
		if choice.Mode == core.ToolChoiceAuto {
			return nil, nil
		}
		return nil, invalidRequest("tool_choice requires at least one tool")
	}
	switch choice.Mode {
	case core.ToolChoiceAuto:
		return map[string]any{"type": "auto"}, nil
	case core.ToolChoiceRequired:
		return map[string]any{"type": "any"}, nil
	case core.ToolChoiceTool:
		if choice.Name == "" {
			return nil, invalidRequest("tool_choice tool name is empty")
		}
		return map[string]any{"type": "tool", "name": choice.Name}, nil
	default:
		return nil, invalidRequest("unsupported tool_choice mode " + string(choice.Mode))
	}
}

func encodeThinking(reasoning *core.Reasoning, maxTokens int) (*thinkingRequest, error) {
	if reasoning == nil {
		return nil, nil
	}
	budget := reasoning.BudgetTokens
	if budget == 0 && reasoning.Effort != "" {
		var ok bool
		budget, ok = effortBudget(reasoning.Effort, maxTokens)
		if !ok {
			return nil, invalidRequest("max_tokens is too small for thinking; at least 1025 is required")
		}
	}
	if budget == 0 {
		return nil, nil
	}
	if budget < 1024 {
		return nil, invalidRequest("thinking budget must be at least 1024")
	}
	if budget >= maxTokens {
		return nil, invalidRequest("thinking budget must be less than max_tokens")
	}
	return &thinkingRequest{Type: "enabled", BudgetTokens: budget}, nil
}

func effortBudget(effort string, maxTokens int) (int, bool) {
	if maxTokens <= 1024 {
		return 0, false
	}
	// Anthropic 只有思考预算，没有 effort 字段；按可用输出空间分档，保证预算小于 max_tokens。
	numerator, denominator := 1, 2
	switch effort {
	case "low":
		numerator, denominator = 1, 4
	case "medium":
		numerator, denominator = 1, 2
	case "high":
		numerator, denominator = 3, 4
	case "xhigh":
		numerator, denominator = 4, 5
	case "max":
		numerator, denominator = 7, 8
	default:
		return 0, false
	}
	budget := maxTokens * numerator / denominator
	if budget >= maxTokens {
		budget = maxTokens - 1
	}
	if budget < 1024 {
		return 0, false
	}
	return budget, true
}

type sseEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		ID    string `json:"id"`
		Model string `json:"model"`
	} `json:"message"`
	ContentBlock struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Data string `json:"data"`
	} `json:"content_block"`
	Delta struct {
		Type         string  `json:"type"`
		Text         string  `json:"text"`
		Thinking     string  `json:"thinking"`
		Signature    string  `json:"signature"`
		PartialJSON  string  `json:"partial_json"`
		StopReason   string  `json:"stop_reason"`
		StopSequence *string `json:"stop_sequence"`
	} `json:"delta"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type toolState struct {
	id   string
	next int
}

// DecodeSSE 读取 Anthropic Messages SSE，并把增量解码为统一的流式事件。
func DecodeSSE(r *bufio.Reader, emit func(core.StreamEvent) error) error {
	var (
		started      bool
		finished     bool
		stopReason   string
		stopSequence string
		toolCount    int
		toolsByBlock = map[int]*toolState{}
		pendingData  []string
		terminal     bool
	)
	start := func(id, model string) error {
		if started {
			return nil
		}
		started = true
		return emit(core.StreamEvent{Kind: core.EventStart, MessageID: id, Model: model})
	}
	finish := func() error {
		if finished {
			return nil
		}
		if err := start("", ""); err != nil {
			return err
		}
		finished = true
		stop, sequence := anthropicFinish(stopReason, stopSequence)
		return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: stop, StopSequence: sequence})
	}
	process := func(data string) error {
		var ev sseEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("anthropic SSE: %w", err)
		}
		if ev.Error.Type != "" || ev.Error.Message != "" {
			return anthropicStreamError(ev.Error.Type, ev.Error.Message)
		}
		switch ev.Type {
		case "message_start":
			return start(ev.Message.ID, ev.Message.Model)
		case "content_block_start":
			if ev.ContentBlock.Type == "redacted_thinking" {
				if !started {
					if err := start("", ""); err != nil {
						return err
					}
				}
				if ev.ContentBlock.Data == "" {
					return errors.New("anthropic SSE: redacted_thinking block has no data")
				}
				return emit(core.StreamEvent{Kind: core.EventRedactedThinking, ThinkingData: ev.ContentBlock.Data})
			}
			if ev.ContentBlock.Type != "tool_use" {
				return nil
			}
			if !started {
				if err := start("", ""); err != nil {
					return err
				}
			}
			id := ev.ContentBlock.ID
			if id == "" {
				id = "call_" + uuid.NewString()
			}
			index := toolCount
			toolCount++
			toolsByBlock[ev.Index] = &toolState{id: id, next: index}
			return emit(core.StreamEvent{
				Kind:       core.EventToolCallStart,
				Index:      intPtr(index),
				ToolCallID: id,
				ToolName:   ev.ContentBlock.Name,
			})
		case "content_block_delta":
			if !started {
				if err := start("", ""); err != nil {
					return err
				}
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					return emit(core.StreamEvent{Kind: core.EventTextDelta, Text: ev.Delta.Text})
				}
			case "thinking_delta":
				if ev.Delta.Thinking != "" {
					return emit(core.StreamEvent{Kind: core.EventReasoningDelta, Text: ev.Delta.Thinking})
				}
			case "signature_delta":
				if ev.Delta.Signature != "" {
					return emit(core.StreamEvent{Kind: core.EventSignatureDelta, Text: ev.Delta.Signature})
				}
			case "input_json_delta":
				state := toolsByBlock[ev.Index]
				if state == nil {
					return fmt.Errorf("anthropic SSE: input_json_delta for unknown content block %d", ev.Index)
				}
				if ev.Delta.PartialJSON != "" {
					return emit(core.StreamEvent{
						Kind:       core.EventToolCallDelta,
						Index:      intPtr(state.next),
						ToolCallID: state.id,
						ArgsDelta:  ev.Delta.PartialJSON,
					})
				}
			}
		case "message_delta":
			if ev.Delta.StopReason != "" {
				stopReason = ev.Delta.StopReason
			}
			if ev.Delta.StopSequence != nil {
				stopSequence = *ev.Delta.StopSequence
			}
		case "message_stop":
			terminal = true
			return finish()
		case "error":
			return anthropicStreamError(ev.Error.Type, ev.Error.Message)
		}
		return nil
	}

	for {
		line, readErr := r.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(pendingData) > 0 {
				if err := process(strings.Join(pendingData, "\n")); err != nil {
					return err
				}
				pendingData = nil
				if terminal {
					return nil
				}
			}
		} else if strings.HasPrefix(trimmed, "data:") {
			pendingData = append(pendingData, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return readErr
			}
			break
		}
	}
	if len(pendingData) > 0 {
		if err := process(strings.Join(pendingData, "\n")); err != nil {
			return err
		}
	}
	if !terminal {
		return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "anthropic SSE: stream ended before message_stop"}
	}
	return nil
}

func anthropicFinish(reason, stopSequence string) (core.FinishReason, string) {
	switch reason {
	case "max_tokens":
		return core.FinishLength, ""
	case "tool_use":
		return core.FinishToolCalls, ""
	case "stop_sequence":
		return core.FinishStop, stopSequence
	case "refusal":
		return core.FinishContent, ""
	default:
		return core.FinishStop, ""
	}
}

func anthropicStreamError(kind, message string) error {
	code := core.CodeUpstreamUnavailable
	switch kind {
	case "authentication_error":
		code = core.CodeNeedsLogin
	case "permission_error":
		code = core.CodePermission
	case "invalid_request_error", "request_too_large":
		code = core.CodeInvalidRequest
	case "not_found_error":
		code = core.CodeNotFound
	case "rate_limit_error":
		code = core.CodeRateLimited
	case "billing_error":
		code = core.CodeRateLimited
	case "overloaded_error", "api_error":
		code = core.CodeUpstreamUnavailable
	}
	if message == "" {
		message = kind
	}
	return &core.Error{Code: code, Message: "anthropic stream: " + message}
}

func invalidRequest(message string) error {
	return &core.Error{Code: core.CodeInvalidRequest, Message: message}
}

func intPtr(v int) *int { return &v }
