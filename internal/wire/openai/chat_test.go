package openai

import (
	"bufio"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func mustEncode(t *testing.T, req core.ChatRequest) map[string]any {
	t.Helper()
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func messagesFromBody(t *testing.T, b []byte) []map[string]any {
	t.Helper()
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatal(err)
	}
	return body.Messages
}

func encodeMessages(t *testing.T, messages []core.Message) []map[string]any {
	t.Helper()
	b, err := EncodeChatRequest(core.ChatRequest{Model: "hy3", Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	return messagesFromBody(t, b)
}

func sse(lines ...string) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteString("\n\n")
	}
	return b.String()
}

func decodeAll(t *testing.T, stream string) []core.StreamEvent {
	t.Helper()
	var events []core.StreamEvent
	err := DecodeSSE(bufio.NewReader(strings.NewReader(stream)), func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestEncodeChatRequest(t *testing.T) {
	limit := 128
	req := core.ChatRequest{
		Model: "hy3",
		Messages: []core.Message{
			{Role: core.RoleDeveloper, Parts: []core.Part{{Type: core.PartText, Text: "sys"}}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "你好"}}},
		},
		Tools:      []core.Tool{{Name: "calc", Description: "math", Schema: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "calc"},
		MaxTokens:  &limit,
		Stop:       []string{"END"},
		Reasoning:  &core.Reasoning{Effort: "high"},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["stream"] != true || m["max_tokens"] != float64(128) {
		t.Fatalf("unexpected body: %s", b)
	}
	msgs := m["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages: %s", b)
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("developer not downgraded: %s", b)
	}
	if msgs[1].(map[string]any)["content"] != "你好" {
		t.Fatalf("user content: %s", b)
	}
	if m["tool_choice"] != "required" {
		t.Fatalf("tool_choice: %v", m["tool_choice"])
	}
	if !reflect.DeepEqual(m["stop"], []any{"END"}) {
		t.Fatalf("stop: %v", m["stop"])
	}
	if m["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort: %v", m["reasoning_effort"])
	}
	tools, ok := m["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools: %s", b)
	}
	tool := tools[0].(map[string]any)
	fn, ok := tool["function"].(map[string]any)
	if !ok || tool["type"] != "function" || fn["name"] != "calc" || fn["description"] != "math" {
		t.Fatalf("tool: %s", b)
	}
	params, ok := fn["parameters"].(map[string]any)
	if !ok || params["type"] != "object" {
		t.Fatalf("tool parameters: %s", b)
	}
}

func TestEncodeChatRequestPreservesSamplingAndLimits(t *testing.T) {
	maxTokens := 128
	maxCompletionTokens := 256
	temperature := 0.25
	topP := 0.75
	m := mustEncode(t, core.ChatRequest{
		Model:               "hy3",
		MaxTokens:           &maxTokens,
		MaxCompletionTokens: &maxCompletionTokens,
		Temperature:         &temperature,
		TopP:                &topP,
	})
	if m["max_tokens"] != float64(128) || m["max_completion_tokens"] != float64(256) {
		t.Fatalf("limits: %v", m)
	}
	if m["temperature"] != 0.25 || m["top_p"] != 0.75 {
		t.Fatalf("sampling: %v", m)
	}
	if _, ok := m["reasoning_effort"]; ok {
		t.Fatalf("unexpected reasoning_effort: %v", m)
	}
}

func TestEncodeChatRequestToolChoice(t *testing.T) {
	tool := core.Tool{Name: "calc", Description: "math", Schema: json.RawMessage(`{"type":"object"}`)}
	tests := []struct {
		name       string
		choice     *core.ToolChoice
		wantChoice string
		wantTools  bool
	}{
		{name: "omitted keeps tools and omits choice", wantTools: true},
		{name: "auto", choice: &core.ToolChoice{Mode: core.ToolChoiceAuto}, wantChoice: "auto", wantTools: true},
		{name: "required", choice: &core.ToolChoice{Mode: core.ToolChoiceRequired}, wantChoice: "required", wantTools: true},
		{name: "tool downgraded", choice: &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "calc"}, wantChoice: "required", wantTools: true},
		{name: "none removes tools and choice", choice: &core.ToolChoice{Mode: core.ToolChoiceNone}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mustEncode(t, core.ChatRequest{
				Model:      "hy3",
				Tools:      []core.Tool{tool},
				ToolChoice: tt.choice,
			})
			gotChoice, hasChoice := m["tool_choice"]
			if tt.wantChoice == "" {
				if hasChoice {
					t.Fatalf("unexpected tool_choice: %v", gotChoice)
				}
			} else if !hasChoice || gotChoice != tt.wantChoice {
				t.Fatalf("tool_choice = %v, want %q", gotChoice, tt.wantChoice)
			}
			_, hasTools := m["tools"]
			if hasTools != tt.wantTools {
				t.Fatalf("tools present = %v, want %v; body: %v", hasTools, tt.wantTools, m)
			}
		})
	}
}

func TestEncodeChatRequestSplitsToolResultsInOrder(t *testing.T) {
	messages := encodeMessages(t, []core.Message{{
		Role: core.RoleUser,
		Parts: []core.Part{
			{Type: core.PartText, Text: "before"},
			{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_a", Content: "alpha"}},
			{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_b", Content: "beta"}},
			{Type: core.PartText, Text: "between "},
			{Type: core.PartText, Text: "continued"},
			{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_c", Content: "gamma", IsError: true}},
			{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_d", Content: ""}},
			{Type: core.PartText, Text: "after"},
		},
	}})
	want := []struct {
		role    string
		content string
		callID  string
	}{
		{role: "user", content: "before"},
		{role: "tool", content: "alpha", callID: "call_a"},
		{role: "tool", content: "beta", callID: "call_b"},
		{role: "user", content: "between continued"},
		{role: "tool", content: "gamma", callID: "call_c"},
		{role: "tool", content: "", callID: "call_d"},
		{role: "user", content: "after"},
	}
	if len(messages) != len(want) {
		t.Fatalf("got %d messages, want %d: %+v", len(messages), len(want), messages)
	}
	for i, w := range want {
		got := messages[i]
		if got["role"] != w.role {
			t.Fatalf("message %d role = %v, want %q", i, got["role"], w.role)
		}
		content, ok := got["content"].(string)
		if !ok || content != w.content {
			t.Fatalf("message %d content = %#v, want %q", i, got["content"], w.content)
		}
		id, hasID := got["tool_call_id"]
		if w.callID == "" {
			if hasID {
				t.Fatalf("message %d unexpected tool_call_id: %v", i, id)
			}
		} else if id != w.callID {
			t.Fatalf("message %d tool_call_id = %v, want %q", i, id, w.callID)
		}
	}
}

func TestEncodeChatRequestTextUsesStringContent(t *testing.T) {
	tests := []struct {
		name  string
		parts []core.Part
		want  string
	}{
		{
			name:  "single text",
			parts: []core.Part{{Type: core.PartText, Text: "hello"}},
			want:  "hello",
		},
		{
			name: "multiple text concatenated",
			parts: []core.Part{
				{Type: core.PartText, Text: "a"},
				{Type: core.PartText, Text: "b"},
			},
			want: "ab",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			messages := encodeMessages(t, []core.Message{{Role: core.RoleUser, Parts: tt.parts}})
			if len(messages) != 1 {
				t.Fatalf("messages: %+v", messages)
			}
			content, ok := messages[0]["content"].(string)
			if !ok || content != tt.want {
				t.Fatalf("content = %#v, want string %q", messages[0]["content"], tt.want)
			}
		})
	}
}

func TestEncodeChatRequestMultimodalContentParts(t *testing.T) {
	messages := encodeMessages(t, []core.Message{{
		Role: core.RoleUser,
		Parts: []core.Part{
			{Type: core.PartText, Text: "look at these:"},
			{Type: core.PartImage, Image: &core.Image{URL: "https://example.test/a.png", Detail: "high"}},
			{Type: core.PartImage, Image: &core.Image{URL: "data:image/png;base64,AAAA", MediaType: "image/png"}},
			{Type: core.PartText, Text: "and this one"},
			{Type: core.PartImage, Image: &core.Image{URL: "https://example.test/b.jpg", Detail: "low"}},
		},
	}})
	if len(messages) != 1 {
		t.Fatalf("messages: %+v", messages)
	}
	parts, ok := messages[0]["content"].([]any)
	if !ok {
		t.Fatalf("content is not an array: %#v", messages[0]["content"])
	}
	want := []struct {
		typ    string
		text   string
		url    string
		detail string
	}{
		{typ: "text", text: "look at these:"},
		{typ: "image_url", url: "https://example.test/a.png", detail: "high"},
		{typ: "image_url", url: "data:image/png;base64,AAAA"},
		{typ: "text", text: "and this one"},
		{typ: "image_url", url: "https://example.test/b.jpg", detail: "low"},
	}
	if len(parts) != len(want) {
		t.Fatalf("got %d content parts, want %d: %+v", len(parts), len(want), parts)
	}
	for i, w := range want {
		part, ok := parts[i].(map[string]any)
		if !ok || part["type"] != w.typ {
			t.Fatalf("content part %d = %#v, want type %q", i, parts[i], w.typ)
		}
		if w.typ == "text" {
			if part["text"] != w.text {
				t.Fatalf("content part %d text = %v, want %q", i, part["text"], w.text)
			}
			continue
		}
		image, ok := part["image_url"].(map[string]any)
		if !ok || image["url"] != w.url {
			t.Fatalf("content part %d image_url = %#v, want url %q", i, part["image_url"], w.url)
		}
		detail, hasDetail := image["detail"]
		if w.detail == "" {
			if hasDetail {
				t.Fatalf("content part %d unexpected detail: %v", i, detail)
			}
		} else if !hasDetail || detail != w.detail {
			t.Fatalf("content part %d detail = %v, want %q", i, detail, w.detail)
		}
	}
}

func TestEncodeChatRequestIgnoresThinkingAndPreservesToolCalls(t *testing.T) {
	req := core.ChatRequest{
		Model: "hy3",
		Messages: []core.Message{{
			Role: core.RoleAssistant,
			Parts: []core.Part{
				{Type: core.PartThinking, Text: "secret-thought", Thinking: &core.Thinking{Signature: "secret-signature"}},
				{Type: core.PartText, Text: "answer"},
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "call_1", Name: "calc", Arguments: json.RawMessage(`{"a":1}`)}},
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "call_2", Name: "lookup", Arguments: json.RawMessage(`{}`)}},
			},
		}},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret-thought") || strings.Contains(string(b), "secret-signature") {
		t.Fatalf("thinking leaked into request: %s", b)
	}
	messages := messagesFromBody(t, b)
	if len(messages) != 1 {
		t.Fatalf("messages: %s", b)
	}
	msg := messages[0]
	if msg["role"] != "assistant" || msg["content"] != "answer" {
		t.Fatalf("assistant message: %s", b)
	}
	calls, ok := msg["tool_calls"].([]any)
	if !ok || len(calls) != 2 {
		t.Fatalf("tool_calls: %s", b)
	}
	want := []struct {
		id   string
		name string
		args string
	}{
		{id: "call_1", name: "calc", args: `{"a":1}`},
		{id: "call_2", name: "lookup", args: `{}`},
	}
	for i, w := range want {
		call := calls[i].(map[string]any)
		fn := call["function"].(map[string]any)
		if call["id"] != w.id || call["type"] != "function" || fn["name"] != w.name || fn["arguments"] != w.args {
			t.Fatalf("tool call %d = %#v, want %+v", i, call, w)
		}
	}
}

func TestDecodeSSE(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-1","model":"hy3","choices":[{"delta":{"role":"assistant","content":""}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"think"}}]}`,
		`{"choices":[{"delta":{"content":"你好"}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"calc","arguments":""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]}}]}`,
		`{"choices":[{"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":999,"completion_tokens":999}}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 6 || events[0].Kind != core.EventStart || events[0].MessageID != "cmpl-1" || events[0].Model != "hy3" {
		t.Fatalf("events: %+v", events)
	}
	if events[1].Kind != core.EventReasoningDelta || events[1].Text != "think" {
		t.Fatalf("reasoning: %+v", events[1])
	}
	if events[2].Kind != core.EventTextDelta || events[2].Text != "你好" {
		t.Fatalf("text: %+v", events[2])
	}
	if events[3].Kind != core.EventToolCallStart || events[3].ToolCallID != "c1" ||
		events[3].Index == nil || *events[3].Index != 0 || events[3].ToolName != "calc" {
		t.Fatalf("tool start: %+v", events[3])
	}
	if events[4].Kind != core.EventToolCallDelta || events[4].ToolCallID != "c1" ||
		events[4].Index == nil || *events[4].Index != 0 || events[4].ArgsDelta != `{"a":1}` {
		t.Fatalf("tool delta: %+v", events[4])
	}
	if events[5].Kind != core.EventFinish || events[5].FinishReason != core.FinishToolCalls {
		t.Fatalf("finish: %+v", events[5])
	}
}

func TestDecodeSSEToolCallFragmentsAndParallelCalls(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-t","model":"hy3","choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_a","function":{"name":"alpha","arguments":""}},{"index":1,"id":"call_b","function":{"name":"beta","arguments":"{\"b\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"alpha","arguments":"{\"a\":"}},{"index":1,"id":"call_b","function":{"name":"beta","arguments":"\"x\""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}},{"index":1,"function":{"arguments":"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 9 || events[0].Kind != core.EventStart || events[len(events)-1].Kind != core.EventFinish {
		t.Fatalf("events: %+v", events)
	}
	var starts []core.StreamEvent
	var deltas []core.StreamEvent
	for _, e := range events[1 : len(events)-1] {
		switch e.Kind {
		case core.EventToolCallStart:
			starts = append(starts, e)
		case core.EventToolCallDelta:
			deltas = append(deltas, e)
		default:
			t.Fatalf("unexpected event: %+v", e)
		}
	}
	if len(starts) != 2 {
		t.Fatalf("tool starts: %+v", starts)
	}
	if starts[0].Index == nil || *starts[0].Index != 0 || starts[0].ToolCallID != "call_a" || starts[0].ToolName != "alpha" {
		t.Fatalf("first tool start: %+v", starts[0])
	}
	if starts[1].Index == nil || *starts[1].Index != 1 || starts[1].ToolCallID != "call_b" || starts[1].ToolName != "beta" {
		t.Fatalf("second tool start: %+v", starts[1])
	}
	wantDeltas := []struct {
		index int
		id    string
		args  string
	}{
		{index: 1, id: "call_b", args: `{"b":`},
		{index: 0, id: "call_a", args: `{"a":`},
		{index: 1, id: "call_b", args: `"x"`},
		{index: 0, id: "call_a", args: `1}`},
		{index: 1, id: "call_b", args: `}`},
	}
	if len(deltas) != len(wantDeltas) {
		t.Fatalf("got %d tool deltas, want %d: %+v", len(deltas), len(wantDeltas), deltas)
	}
	accumulated := map[int]string{}
	for i, w := range wantDeltas {
		d := deltas[i]
		if d.Index == nil || *d.Index != w.index || d.ToolCallID != w.id || d.ArgsDelta != w.args {
			t.Fatalf("tool delta %d = %+v, want %+v", i, d, w)
		}
		accumulated[w.index] += d.ArgsDelta
	}
	if accumulated[0] != `{"a":1}` || accumulated[1] != `{"b":"x"}` {
		t.Fatalf("accumulated arguments: %v", accumulated)
	}
	if events[len(events)-1].FinishReason != core.FinishToolCalls {
		t.Fatalf("finish: %+v", events[len(events)-1])
	}
}

func TestDecodeSSEIgnoresUsage(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-u","model":"hy3","choices":[],"usage":{"prompt_tokens":999,"completion_tokens":999,"total_tokens":1998}}`,
		`{"choices":[{"delta":{"content":"ok"}}]}`,
		`{"id":"cmpl-u","model":"hy3","choices":[],"usage":{"prompt_tokens":123,"completion_tokens":456,"total_tokens":579}}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 3 || events[0].Kind != core.EventStart || events[0].MessageID != "cmpl-u" ||
		events[1].Kind != core.EventTextDelta || events[1].Text != "ok" ||
		events[2].Kind != core.EventFinish || events[2].FinishReason != core.FinishStop {
		t.Fatalf("events: %+v", events)
	}
}

func TestDecodeSSEFinishReasonMapping(t *testing.T) {
	withFinish := func(reason string) string {
		return sse(
			`{"id":"cmpl-f","model":"hy3","choices":[{"delta":{"content":"x"},"finish_reason":"`+reason+`"}]}`,
			`[DONE]`,
		)
	}
	tests := []struct {
		name   string
		stream string
		want   core.FinishReason
	}{
		{name: "stop", stream: withFinish("stop"), want: core.FinishStop},
		{name: "length", stream: withFinish("length"), want: core.FinishLength},
		{name: "tool_calls", stream: withFinish("tool_calls"), want: core.FinishToolCalls},
		{name: "function_call", stream: withFinish("function_call"), want: core.FinishToolCalls},
		{name: "content_filter", stream: withFinish("content_filter"), want: core.FinishContent},
		{name: "unknown defaults to stop", stream: withFinish("something_else"), want: core.FinishStop},
		{
			name: "missing finish before DONE",
			stream: sse(
				`{"id":"cmpl-f","model":"hy3","choices":[{"delta":{"content":"x"}}]}`,
				`[DONE]`,
			),
			want: core.FinishStop,
		},
		{
			name:   "missing finish before EOF",
			stream: sse(`{"id":"cmpl-f","model":"hy3","choices":[{"delta":{"content":"x"}}]}`),
			want:   core.FinishStop,
		},
		{
			name:   "missing finish before EOF without trailing newline",
			stream: `data: {"id":"cmpl-f","model":"hy3","choices":[{"delta":{"content":"x"}}]}`,
			want:   core.FinishStop,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events := decodeAll(t, tt.stream)
			if len(events) != 3 {
				t.Fatalf("events: %+v", events)
			}
			if events[0].Kind != core.EventStart || events[1].Kind != core.EventTextDelta ||
				events[1].Text != "x" || events[2].Kind != core.EventFinish {
				t.Fatalf("events: %+v", events)
			}
			if events[2].FinishReason != tt.want {
				t.Fatalf("finish reason = %q, want %q", events[2].FinishReason, tt.want)
			}
		})
	}
}

func TestDecodeSSEAlwaysStartsWithStartAndEndsWithFinish(t *testing.T) {
	tests := []struct {
		name   string
		stream string
	}{
		{name: "empty reader", stream: ""},
		{name: "blank lines", stream: "\n\n"},
		{name: "comment only", stream: ": keepalive\n\n"},
		{name: "DONE only", stream: sse(`[DONE]`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events := decodeAll(t, tt.stream)
			if len(events) != 2 || events[0].Kind != core.EventStart || events[1].Kind != core.EventFinish {
				t.Fatalf("events: %+v", events)
			}
			if events[1].FinishReason != core.FinishStop {
				t.Fatalf("finish reason: %q", events[1].FinishReason)
			}
		})
	}
}

func TestDecodeSSEPropagatesSinkError(t *testing.T) {
	sentinel := errors.New("sink unavailable")
	err := DecodeSSE(
		bufio.NewReader(strings.NewReader(sse(`{"choices":[{"delta":{"content":"x"}}]}`))),
		func(core.StreamEvent) error { return sentinel },
	)
	if !errors.Is(err, sentinel) {
		t.Fatalf("DecodeSSE error = %v, want %v", err, sentinel)
	}
}
