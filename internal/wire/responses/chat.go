// Package responses implements the upstream OpenAI Responses wire protocol used by configured local
// agents. It is independent from any inbound protocol adapter.
package responses

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/lishuangquan/model-proxy/internal/core"
)

type request struct {
	Model           string            `json:"model"`
	Instructions    string            `json:"instructions,omitempty"`
	Input           []any             `json:"input"`
	Tools           []requestTool     `json:"tools,omitempty"`
	ToolChoice      any               `json:"tool_choice,omitempty"`
	MaxOutputTokens *int              `json:"max_output_tokens,omitempty"`
	Temperature     *float64          `json:"temperature,omitempty"`
	TopP            *float64          `json:"top_p,omitempty"`
	Reasoning       *requestReasoning `json:"reasoning,omitempty"`
	Stream          bool              `json:"stream"`
	Store           bool              `json:"store"`
}

type requestReasoning struct {
	Effort string `json:"effort"`
}

type requestTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters"`
}

// EncodeChatRequest 把统一请求编码为 OpenAI Responses 流式请求体。
func EncodeChatRequest(req core.ChatRequest) ([]byte, error) {
	if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens <= 0 {
		return nil, invalidRequest("max_completion_tokens must be greater than zero")
	}
	if req.MaxTokens != nil && *req.MaxTokens <= 0 {
		return nil, invalidRequest("max_tokens must be greater than zero")
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 2) {
		return nil, invalidRequest("temperature out of range")
	}
	if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
		return nil, invalidRequest("top_p out of range")
	}
	if req.TopK != nil {
		return nil, invalidRequest("top_k is not supported by OpenAI Responses upstream")
	}
	if len(req.Stop) > 0 {
		return nil, invalidRequest("stop is not supported by OpenAI Responses upstream")
	}
	body := request{
		Model:       req.Model,
		Input:       make([]any, 0, len(req.Messages)),
		Temperature: req.Temperature,
		TopP:        req.TopP,
		Stream:      true,
		Store:       false,
	}
	if req.MaxCompletionTokens != nil {
		body.MaxOutputTokens = req.MaxCompletionTokens
	} else if req.MaxTokens != nil {
		body.MaxOutputTokens = req.MaxTokens
	}
	if effort := effectiveReasoningEffort(req.Reasoning); effort != "" {
		body.Reasoning = &requestReasoning{Effort: effort}
	}

	var instructions []string
	leading := true
	for i, m := range req.Messages {
		if leading && (m.Role == core.RoleSystem || m.Role == core.RoleDeveloper) && textOnly(m) {
			for _, p := range m.Parts {
				if p.Text != "" {
					instructions = append(instructions, p.Text)
				}
			}
			continue
		}
		leading = false
		items, err := encodeMessage(m)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		body.Input = append(body.Input, items...)
	}
	body.Instructions = strings.Join(instructions, "\n\n")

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
				Type: "function", Name: t.Name, Description: t.Description, Parameters: schema,
			})
		}
	}
	choice, err := encodeToolChoice(req.ToolChoice, len(body.Tools))
	if err != nil {
		return nil, err
	}
	body.ToolChoice = choice
	return json.Marshal(body)
}

// Responses 方言没有 thinking 预算字段；只有预算时映射为 reasoning.effort。显式 Effort
// 优先（已由 gateway 按模型能力校验），预算映射只选模型 AllowedEfforts 的最近档位。
func effectiveReasoningEffort(reasoning *core.Reasoning) string {
	if reasoning == nil {
		return ""
	}
	if reasoning.Effort != "" {
		return reasoning.Effort
	}
	return core.EffortForBudget(reasoning.BudgetTokens, reasoning.AllowedEfforts)
}

func encodeMessage(m core.Message) ([]any, error) {
	role := "user"
	switch m.Role {
	case core.RoleAssistant:
		role = "assistant"
	case core.RoleUser, core.RoleTool:
	case core.RoleSystem:
		role = "system"
	case core.RoleDeveloper:
		role = "system"
	default:
		return nil, invalidRequest("unsupported message role " + string(m.Role))
	}

	var items []any
	var blocks []any
	flush := func() {
		if len(blocks) == 0 {
			return
		}
		item := map[string]any{"type": "message", "role": role, "content": blocks}
		items = append(items, item)
		blocks = nil
	}
	for _, p := range m.Parts {
		switch p.Type {
		case core.PartText:
			if role == "assistant" {
				blocks = append(blocks, map[string]any{"type": "output_text", "text": p.Text})
			} else {
				blocks = append(blocks, map[string]any{"type": "input_text", "text": p.Text})
			}
		case core.PartImage:
			if role == "assistant" {
				return nil, invalidRequest("assistant messages do not support image input")
			}
			if p.Image == nil || strings.TrimSpace(p.Image.URL) == "" {
				return nil, invalidRequest("image part has no image URL")
			}
			img := map[string]any{"type": "input_image", "image_url": p.Image.URL}
			if p.Image.Detail != "" {
				img["detail"] = p.Image.Detail
			}
			blocks = append(blocks, img)
		case core.PartToolCall:
			if role != "assistant" {
				return nil, invalidRequest("tool calls are only valid in assistant messages")
			}
			if p.ToolCall == nil {
				return nil, invalidRequest("tool call part has no tool call")
			}
			flush()
			args, err := compactToolArguments(p.ToolCall.Arguments)
			if err != nil {
				return nil, fmt.Errorf("tool call %q: %w", p.ToolCall.Name, err)
			}
			items = append(items, map[string]any{
				"type": "function_call", "call_id": p.ToolCall.ID, "name": p.ToolCall.Name, "arguments": string(args),
			})
		case core.PartToolResult:
			if role == "assistant" {
				return nil, invalidRequest("tool results are not valid in assistant messages")
			}
			if p.ToolResult == nil {
				return nil, invalidRequest("tool result part has no tool result")
			}
			flush()
			items = append(items, map[string]any{
				"type": "function_call_output", "call_id": p.ToolResult.CallID, "output": p.ToolResult.Content,
			})
		case core.PartThinking:
			// Responses 的推理回放依赖原生 item id/encrypted_content；统一请求没有这些字段，
			// 因而只保留可见推理文本，不把无法验证的 thinking 当成原生状态发送。
		default:
			return nil, invalidRequest("unsupported content part type " + string(p.Type))
		}
	}
	flush()
	return items, nil
}

func textOnly(m core.Message) bool {
	for _, p := range m.Parts {
		if p.Type != core.PartText {
			return false
		}
	}
	return true
}

func compactToolArguments(raw json.RawMessage) (json.RawMessage, error) {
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
			return "auto", nil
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
		return "auto", nil
	case core.ToolChoiceRequired:
		return "required", nil
	case core.ToolChoiceTool:
		if choice.Name == "" {
			return nil, invalidRequest("tool_choice tool name is empty")
		}
		return map[string]any{"type": "function", "name": choice.Name}, nil
	default:
		return nil, invalidRequest("unsupported tool_choice mode " + string(choice.Mode))
	}
}

type sseEvent struct {
	Type        string `json:"type"`
	OutputIndex int    `json:"output_index"`
	ItemID      string `json:"item_id"`
	Delta       string `json:"delta"`
	Refusal     string `json:"refusal"`
	Arguments   string `json:"arguments"`
	Message     string `json:"message"`
	Code        string `json:"code"`
	Item        struct {
		ID        string `json:"id"`
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"item"`
	Response struct {
		ID                string `json:"id"`
		Model             string `json:"model"`
		Status            string `json:"status"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"response"`
	Error struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type responseTool struct {
	itemID      string
	callID      string
	callIDFinal bool
	name        string
	index       int
	started     bool
	args        []string
	delivered   bool
}

// DecodeSSE 读取 OpenAI Responses SSE，并把增量解码为统一的流式事件。
func DecodeSSE(r *bufio.Reader, emit func(core.StreamEvent) error) error {
	var (
		started       bool
		finished      bool
		toolCount     int
		toolsByItem   = map[string]*responseTool{}
		toolsByIndex  = map[int]*responseTool{}
		refusalDeltas = map[int]bool{}
		pending       []string
	)
	start := func(id, model string) error {
		if started {
			return nil
		}
		started = true
		return emit(core.StreamEvent{Kind: core.EventStart, MessageID: id, Model: model})
	}
	ensureStart := func() error { return start("", "") }

	findTool := func(itemID string, outputIndex int) *responseTool {
		if t := toolsByItem[itemID]; t != nil {
			return t
		}
		if t := toolsByIndex[outputIndex]; t != nil {
			return t
		}
		t := &responseTool{index: toolCount, itemID: itemID}
		toolCount++
		toolsByIndex[outputIndex] = t
		if itemID != "" {
			toolsByItem[itemID] = t
		}
		return t
	}
	startTool := func(t *responseTool) error {
		if t.started {
			return nil
		}
		if t.name == "" || !t.callIDFinal {
			return nil
		}
		t.started = true
		if err := emit(core.StreamEvent{
			Kind: core.EventToolCallStart, Index: intPtr(t.index), ToolCallID: t.callID, ToolName: t.name,
		}); err != nil {
			return err
		}
		hadArgs := len(t.args) > 0
		for _, fragment := range t.args {
			if err := emit(core.StreamEvent{
				Kind: core.EventToolCallDelta, Index: intPtr(t.index), ToolCallID: t.callID, ArgsDelta: fragment,
			}); err != nil {
				return err
			}
		}
		t.args = nil
		if hadArgs {
			t.delivered = true
		}
		return nil
	}
	finish := func(reason core.FinishReason) error {
		if finished {
			return nil
		}
		for _, t := range toolsByIndex {
			if !t.started {
				return &core.Error{
					Code:    core.CodeUpstreamUnavailable,
					Message: "responses SSE: function_call is missing call_id or name",
				}
			}
		}
		if err := ensureStart(); err != nil {
			return err
		}
		finished = true
		return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: reason})
	}
	hasTool := func() bool {
		return len(toolsByItem) > 0 || len(toolsByIndex) > 0
	}

	process := func(data string) error {
		var ev sseEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("responses SSE: %w", err)
		}
		switch ev.Type {
		case "response.created", "response.in_progress":
			return start(ev.Response.ID, ev.Response.Model)
		case "response.output_item.added":
			if ev.Item.Type != "function_call" {
				return nil
			}
			t := findTool(ev.Item.ID, ev.OutputIndex)
			if ev.Item.CallID != "" {
				t.callID = ev.Item.CallID
				t.callIDFinal = true
			}
			if ev.Item.Name != "" {
				t.name = ev.Item.Name
			}
			if err := ensureStart(); err != nil {
				return err
			}
			if ev.Item.Arguments != "" {
				t.args = append(t.args, ev.Item.Arguments)
			}
			if err := startTool(t); err != nil {
				return err
			}
		case "response.output_text.delta":
			if ev.Delta != "" {
				if err := ensureStart(); err != nil {
					return err
				}
				return emit(core.StreamEvent{Kind: core.EventTextDelta, Text: ev.Delta})
			}
		case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
			if ev.Delta != "" {
				if err := ensureStart(); err != nil {
					return err
				}
				return emit(core.StreamEvent{Kind: core.EventReasoningDelta, Text: ev.Delta})
			}
		case "response.refusal.delta":
			if ev.Delta != "" {
				if err := ensureStart(); err != nil {
					return err
				}
				refusalDeltas[ev.OutputIndex] = true
				return emit(core.StreamEvent{Kind: core.EventTextDelta, Text: ev.Delta})
			}
		case "response.refusal.done":
			// done 携带完整拒绝文本，已经流过增量时不能再次追加。
			if ev.Refusal != "" && !refusalDeltas[ev.OutputIndex] {
				if err := ensureStart(); err != nil {
					return err
				}
				return emit(core.StreamEvent{Kind: core.EventTextDelta, Text: ev.Refusal})
			}
			return nil
		case "response.function_call_arguments.delta":
			if ev.Delta == "" {
				return nil
			}
			t := findTool(ev.ItemID, ev.OutputIndex)
			if !t.started {
				t.args = append(t.args, ev.Delta)
				return startTool(t)
			}
			t.delivered = true
			return emit(core.StreamEvent{
				Kind: core.EventToolCallDelta, Index: intPtr(t.index), ToolCallID: t.callID, ArgsDelta: ev.Delta,
			})
		case "response.function_call_arguments.done":
			if ev.Arguments == "" {
				return nil
			}
			t := findTool(ev.ItemID, ev.OutputIndex)
			if t.delivered {
				return nil
			}
			if !t.started {
				// arguments.done carries the complete value; it replaces any buffered delta fragments.
				t.args = []string{ev.Arguments}
				return startTool(t)
			}
			t.delivered = true
			return emit(core.StreamEvent{
				Kind: core.EventToolCallDelta, Index: intPtr(t.index), ToolCallID: t.callID, ArgsDelta: ev.Arguments,
			})
		case "response.output_item.done":
			if ev.Item.Type != "function_call" {
				return nil
			}
			t := findTool(ev.Item.ID, ev.OutputIndex)
			if !t.callIDFinal && ev.Item.CallID != "" {
				t.callID = ev.Item.CallID
				t.callIDFinal = true
			}
			if t.name == "" {
				t.name = ev.Item.Name
			}
			if !t.started {
				if len(t.args) == 0 && ev.Item.Arguments != "" {
					t.args = append(t.args, ev.Item.Arguments)
				}
				return startTool(t)
			}
			if err := startTool(t); err != nil {
				return err
			}
			if !t.delivered && ev.Item.Arguments != "" {
				t.delivered = true
				return emit(core.StreamEvent{
					Kind: core.EventToolCallDelta, Index: intPtr(t.index), ToolCallID: t.callID, ArgsDelta: ev.Item.Arguments,
				})
			}
		case "response.completed":
			reason := core.FinishStop
			if hasTool() {
				reason = core.FinishToolCalls
			}
			return finish(reason)
		case "response.incomplete":
			reason := core.FinishStop
			if ev.Response.IncompleteDetails != nil {
				switch ev.Response.IncompleteDetails.Reason {
				case "max_output_tokens":
					reason = core.FinishLength
				case "content_filter":
					reason = core.FinishContent
				}
			}
			if reason == core.FinishStop && hasTool() {
				reason = core.FinishToolCalls
			}
			return finish(reason)
		case "response.failed":
			code, message := "server_error", "response failed"
			if ev.Response.Error != nil {
				code, message = ev.Response.Error.Code, ev.Response.Error.Message
			}
			return responseStreamError(code, message)
		case "error":
			code, message := ev.Code, ev.Message
			if code == "" {
				code = ev.Error.Code
			}
			if message == "" {
				message = ev.Error.Message
			}
			return responseStreamError(code, message)
		}
		return nil
	}

	for {
		line, readErr := r.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(pending) > 0 {
				if err := process(strings.Join(pending, "\n")); err != nil {
					return err
				}
				pending = nil
				if finished {
					return nil
				}
			}
		} else if strings.HasPrefix(trimmed, "data:") {
			pending = append(pending, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return readErr
			}
			break
		}
	}
	if len(pending) > 0 {
		if err := process(strings.Join(pending, "\n")); err != nil {
			return err
		}
	}
	if finished {
		return nil
	}
	return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "responses SSE: stream ended before a terminal response event"}
}

func responseStreamError(code, message string) error {
	errCode := core.CodeUpstreamUnavailable
	switch code {
	case "authentication_error", "invalid_api_key":
		errCode = core.CodeNeedsLogin
	case "permission_error", "insufficient_permissions":
		errCode = core.CodePermission
	case "invalid_request_error", "context_length_exceeded":
		errCode = core.CodeInvalidRequest
	case "rate_limit_exceeded":
		errCode = core.CodeRateLimited
	case "not_found":
		errCode = core.CodeNotFound
	}
	if message == "" {
		message = code
	}
	return &core.Error{Code: errCode, Message: "responses stream: " + message}
}

func invalidRequest(message string) error {
	return &core.Error{Code: core.CodeInvalidRequest, Message: message}
}

func intPtr(v int) *int { return &v }
