package openai

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"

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
		Arguments string `json:"arguments,omitempty"`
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
		out = append(out, encodeMessageParts(role, normal))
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
	if len(normal) > 0 {
		flush()
	} else if len(out) == 0 {
		out = append(out, encodeMessageParts(role, nil))
	}
	return out
}

func encodeMessageParts(role string, parts []core.Part) Message {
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
	return out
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

// DecodeSSE 读取上游 OpenAI SSE，并把增量解码为统一的流式事件。
func DecodeSSE(r *bufio.Reader, emit func(core.StreamEvent) error) error {
	started := false
	finished := false
	callIDByIndex := map[int]string{}
	startedCalls := map[int]bool{}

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
					idx := 0
					if tc.Index != nil {
						idx = *tc.Index
					}
					if tc.ID != "" {
						callIDByIndex[idx] = tc.ID
					}
					if !startedCalls[idx] && (tc.ID != "" || tc.Function.Name != "") {
						startedCalls[idx] = true
						e := core.StreamEvent{
							Kind:       core.EventToolCallStart,
							Index:      intPtr(idx),
							ToolCallID: callIDByIndex[idx],
							ToolName:   tc.Function.Name,
						}
						if err := emit(e); err != nil {
							return err
						}
					}
					if tc.Function.Arguments != "" {
						e := core.StreamEvent{
							Kind:       core.EventToolCallDelta,
							Index:      intPtr(idx),
							ToolCallID: callIDByIndex[idx],
							ArgsDelta:  tc.Function.Arguments,
						}
						if err := emit(e); err != nil {
							return err
						}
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
