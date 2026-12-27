package openai

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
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
		Messages:            []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
		MaxTokens:           &maxTokens,
		MaxCompletionTokens: &maxCompletionTokens,
		Temperature:         &temperature,
		TopP:                &topP,
	})
	if _, ok := m["max_tokens"]; ok {
		t.Fatalf("max_tokens must not be sent alongside max_completion_tokens: %v", m)
	}
	if m["max_completion_tokens"] != float64(256) {
		t.Fatalf("limits: %v", m)
	}
	if m["temperature"] != 0.25 || m["top_p"] != 0.75 {
		t.Fatalf("sampling: %v", m)
	}
	if _, ok := m["reasoning_effort"]; ok {
		t.Fatalf("unexpected reasoning_effort: %v", m)
	}

	onlyLegacy := mustEncode(t, core.ChatRequest{Model: "hy3", Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}}, MaxTokens: &maxTokens})
	if onlyLegacy["max_tokens"] != float64(128) {
		t.Fatalf("legacy max_tokens: %v", onlyLegacy)
	}
	if _, ok := onlyLegacy["max_completion_tokens"]; ok {
		t.Fatalf("unexpected max_completion_tokens when only max_tokens is set: %v", onlyLegacy)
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
				Messages:   []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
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
		{
			name:  "explicit empty text",
			parts: []core.Part{{Type: core.PartText, Text: ""}},
			want:  "",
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

func TestEncodeChatRequestDropsMessagesWithoutEncodableContent(t *testing.T) {
	messages := encodeMessages(t, []core.Message{
		{Role: core.RoleUser},
		{Role: core.RoleAssistant, Parts: []core.Part{{Type: core.PartThinking, Text: "history"}}},
		{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartImage, Image: nil}}},
		{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartToolCall, ToolCall: nil}}},
		{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "kept"}}},
	})
	if len(messages) != 1 {
		t.Fatalf("got %d messages, want only the non-empty one: %+v", len(messages), messages)
	}
	if messages[0]["role"] != "user" || messages[0]["content"] != "kept" {
		t.Fatalf("unexpected message: %+v", messages[0])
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

func TestEncodeDecodeEmptyToolCallArgumentsRoundTrip(t *testing.T) {
	b, err := EncodeChatRequest(core.ChatRequest{
		Model: "hy3",
		Messages: []core.Message{{
			Role: core.RoleAssistant,
			Parts: []core.Part{{
				Type:     core.PartToolCall,
				ToolCall: &core.ToolCall{ID: "call_empty", Name: "noop", Arguments: json.RawMessage("")},
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var generic struct {
		Messages []struct {
			ToolCalls []map[string]any `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(b, &generic); err != nil {
		t.Fatal(err)
	}
	if len(generic.Messages) != 1 || len(generic.Messages[0].ToolCalls) != 1 {
		t.Fatalf("encoded tool calls: %s", b)
	}
	fn, ok := generic.Messages[0].ToolCalls[0]["function"].(map[string]any)
	if !ok {
		t.Fatalf("encoded function: %s", b)
	}
	args, ok := fn["arguments"].(string)
	if !ok || args != "" {
		t.Fatalf("arguments field = %#v, want explicit empty string; body: %s", fn["arguments"], b)
	}

	var body struct {
		Messages []Message `json:"messages"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatal(err)
	}
	tc := body.Messages[0].ToolCalls[0]
	idx := 0
	tc.Index = &idx
	chunk, err := json.Marshal(map[string]any{
		"id":    "cmpl-empty",
		"model": "hy3",
		"choices": []any{map[string]any{
			"delta": map[string]any{"tool_calls": []any{tc}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	events := decodeAll(t, sse(string(chunk), `[DONE]`))
	if len(events) != 3 || events[0].Kind != core.EventStart ||
		events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
		events[1].ToolCallID != "call_empty" || events[1].ToolName != "noop" ||
		events[2].Kind != core.EventFinish || events[2].FinishReason != core.FinishStop {
		t.Fatalf("round-trip events: %+v", events)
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

func TestDecodeSSEMissingToolCallIDAndNameFragments(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-p","model":"hy3","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"calc","arguments":"}"}}]}}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 6 || events[0].Kind != core.EventStart ||
		events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
		events[1].ToolName != "calc" {
		t.Fatalf("events: %+v", events)
	}
	generatedID := events[1].ToolCallID
	if !strings.HasPrefix(generatedID, "call_") || len(generatedID) != len("call_")+36 {
		t.Fatalf("generated tool call ID = %q, want call_<uuid>", generatedID)
	}
	wantDeltas := []string{`{"a":`, `1`, `}`}
	for i, want := range wantDeltas {
		d := events[2+i]
		if d.Kind != core.EventToolCallDelta || d.ArgsDelta != want || d.ToolCallID != generatedID ||
			d.Index == nil || *d.Index != 0 {
			t.Fatalf("tool delta %d = %+v, want args %q", i, d, want)
		}
	}
	if events[5].Kind != core.EventFinish || events[5].FinishReason != core.FinishStop {
		t.Fatalf("finish: %+v", events[5])
	}
}

func TestDecodeSSEStoresIDUntilToolNameArrives(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-id","model":"hy3","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_real","function":{"arguments":"{\"a\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"calc","arguments":"1}"}}]}}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 5 || events[0].Kind != core.EventStart ||
		events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
		events[1].ToolCallID != "call_real" || events[1].ToolName != "calc" {
		t.Fatalf("events: %+v", events)
	}
	for i, want := range []string{`{"a":`, `1}`} {
		d := events[2+i]
		if d.Kind != core.EventToolCallDelta || d.ToolCallID != "call_real" || d.ArgsDelta != want {
			t.Fatalf("tool delta %d = %+v, want args %q", i, d, want)
		}
	}
	if events[4].Kind != core.EventFinish || events[4].FinishReason != core.FinishStop {
		t.Fatalf("finish: %+v", events[4])
	}
}

func TestDecodeSSERejectsPendingToolCallWithoutName(t *testing.T) {
	tests := []struct {
		name   string
		stream string
	}{
		{
			name:   "ID only before DONE",
			stream: sse(`{"id":"cmpl-bad","model":"hy3","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{}"}}]}}]}`, `[DONE]`),
		},
		{
			name:   "arguments only before DONE",
			stream: sse(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]}}]}`, `[DONE]`),
		},
		{
			name:   "pending before EOF",
			stream: sse(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{}"}}]}}]}`),
		},
		{
			name:   "pending before finish_reason",
			stream: sse(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var events []core.StreamEvent
			err := DecodeSSE(bufio.NewReader(strings.NewReader(tt.stream)), func(e core.StreamEvent) error {
				events = append(events, e)
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "name") {
				t.Fatalf("DecodeSSE error = %v, want missing function name error", err)
			}
			if len(events) != 1 || events[0].Kind != core.EventStart {
				t.Fatalf("events: %+v", events)
			}
		})
	}
}

func TestDecodeSSEParallelCallsWithoutIndex(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-auto","model":"hy3","choices":[{"delta":{"tool_calls":[{"id":"call_a","function":{"name":"alpha","arguments":"{\"a\":"}},{"id":"call_b","function":{"name":"beta","arguments":"{\"b\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"id":"call_a","function":{"arguments":"1}"}},{"id":"call_b","function":{"arguments":"2}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 8 || events[0].Kind != core.EventStart || events[7].Kind != core.EventFinish ||
		events[7].FinishReason != core.FinishToolCalls {
		t.Fatalf("events: %+v", events)
	}
	want := []struct {
		kind  core.EventKind
		index int
		id    string
		name  string
		args  string
	}{
		{kind: core.EventToolCallStart, index: 0, id: "call_a", name: "alpha"},
		{kind: core.EventToolCallDelta, index: 0, id: "call_a", args: `{"a":`},
		{kind: core.EventToolCallStart, index: 1, id: "call_b", name: "beta"},
		{kind: core.EventToolCallDelta, index: 1, id: "call_b", args: `{"b":`},
		{kind: core.EventToolCallDelta, index: 0, id: "call_a", args: `1}`},
		{kind: core.EventToolCallDelta, index: 1, id: "call_b", args: `2}`},
	}
	for i, w := range want {
		e := events[1+i]
		if e.Kind != w.kind || e.Index == nil || *e.Index != w.index || e.ToolCallID != w.id ||
			e.ToolName != w.name || e.ArgsDelta != w.args {
			t.Fatalf("event %d = %+v, want %+v", 1+i, e, w)
		}
	}
}

func TestDecodeSSENameFragmentsFillPendingCallsInOrderWithoutIndex(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-pending-pair","model":"hy3","choices":[{"delta":{"tool_calls":[{"id":"call_a"},{"id":"call_b"}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"alpha","arguments":"{\"a\":1}"}},{"function":{"name":"beta","arguments":"{\"b\":2}"}}]}}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 6 || events[0].Kind != core.EventStart || events[5].Kind != core.EventFinish ||
		events[5].FinishReason != core.FinishStop {
		t.Fatalf("events: %+v", events)
	}
	want := []struct {
		kind core.EventKind
		id   string
		name string
		args string
	}{
		{kind: core.EventToolCallStart, id: "call_a", name: "alpha"},
		{kind: core.EventToolCallDelta, id: "call_a", args: `{"a":1}`},
		{kind: core.EventToolCallStart, id: "call_b", name: "beta"},
		{kind: core.EventToolCallDelta, id: "call_b", args: `{"b":2}`},
	}
	for i, w := range want {
		e := events[1+i]
		if e.Kind != w.kind || e.ToolCallID != w.id || e.ToolName != w.name || e.ArgsDelta != w.args {
			t.Fatalf("event %d = %+v, want %+v", 1+i, e, w)
		}
		wantIndex := 0
		if w.id == "call_b" {
			wantIndex = 1
		}
		if e.Index == nil || *e.Index != wantIndex {
			t.Fatalf("event %d index = %v, want %d", 1+i, e.Index, wantIndex)
		}
	}
}

func TestDecodeSSELateIDForGeneratedToolCallWithoutIndex(t *testing.T) {
	t.Run("late ID after start is rejected", func(t *testing.T) {
		stream := sse(
			`{"id":"cmpl-late","model":"hy3","choices":[{"delta":{"tool_calls":[{"function":{"name":"calc","arguments":"{\"a\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_real","function":{"arguments":"1"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_real","function":{"arguments":"}"}}]}}]}`,
			`[DONE]`,
		)
		var events []core.StreamEvent
		err := DecodeSSE(bufio.NewReader(strings.NewReader(stream)), func(e core.StreamEvent) error {
			events = append(events, e)
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "index") || !strings.Contains(err.Error(), "cannot distinguish") {
			t.Fatalf("DecodeSSE error = %v, want ambiguous missing-index error", err)
		}
		if len(events) != 3 || events[0].Kind != core.EventStart ||
			events[1].Kind != core.EventToolCallStart || events[2].Kind != core.EventToolCallDelta {
			t.Fatalf("events: %+v", events)
		}
		if events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
			events[1].ToolName != "calc" {
			t.Fatalf("tool start: %+v", events[1])
		}
		generatedID := events[1].ToolCallID
		if !strings.HasPrefix(generatedID, "call_") || len(generatedID) != len("call_")+36 {
			t.Fatalf("generated tool call ID = %q, want call_<uuid>", generatedID)
		}
		if d := events[2]; d.Index == nil || *d.Index != 0 || d.ToolCallID != generatedID || d.ArgsDelta != `{"a":` {
			t.Fatalf("tool delta = %+v, want only the pre-error fragment on generated ID %q", d, generatedID)
		}
	})

	t.Run("late ID with same name after start is rejected", func(t *testing.T) {
		stream := sse(
			`{"id":"cmpl-late-same","model":"hy3","choices":[{"delta":{"tool_calls":[{"function":{"name":"calc","arguments":"{\"a\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_real","function":{"name":"calc","arguments":"1}"}}]}}]}`,
			`[DONE]`,
		)
		var events []core.StreamEvent
		err := DecodeSSE(bufio.NewReader(strings.NewReader(stream)), func(e core.StreamEvent) error {
			events = append(events, e)
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "index") || !strings.Contains(err.Error(), "cannot distinguish") {
			t.Fatalf("DecodeSSE error = %v, want ambiguous missing-index error", err)
		}
		if len(events) != 3 || events[0].Kind != core.EventStart ||
			events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
			events[1].ToolName != "calc" || events[2].Kind != core.EventToolCallDelta {
			t.Fatalf("events: %+v", events)
		}
		generatedID := events[1].ToolCallID
		if !strings.HasPrefix(generatedID, "call_") || len(generatedID) != len("call_")+36 {
			t.Fatalf("generated tool call ID = %q, want call_<uuid>", generatedID)
		}
		if d := events[2]; d.Index == nil || *d.Index != 0 || d.ToolCallID != generatedID || d.ArgsDelta != `{"a":` {
			t.Fatalf("tool delta = %+v, want only the pre-error fragment on generated ID %q", d, generatedID)
		}
	})

	t.Run("pending call before start still adopts late ID", func(t *testing.T) {
		stream := sse(
			`{"id":"cmpl-late-pending","model":"hy3","choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{\"a\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_real","function":{"name":"calc","arguments":"1}"}}]}}]}`,
			`[DONE]`,
		)
		events := decodeAll(t, stream)
		if len(events) != 5 || events[0].Kind != core.EventStart ||
			events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
			events[1].ToolCallID != "call_real" || events[1].ToolName != "calc" ||
			events[4].Kind != core.EventFinish || events[4].FinishReason != core.FinishStop {
			t.Fatalf("events: %+v", events)
		}
		for i, want := range []string{`{"a":`, `1}`} {
			d := events[2+i]
			if d.Kind != core.EventToolCallDelta || d.Index == nil || *d.Index != 0 ||
				d.ToolCallID != "call_real" || d.ArgsDelta != want {
				t.Fatalf("tool delta %d = %+v, want args %q on adopted ID", i, d, want)
			}
		}
	})

	t.Run("different name still allocates new call", func(t *testing.T) {
		stream := sse(
			`{"id":"cmpl-late-other","model":"hy3","choices":[{"delta":{"tool_calls":[{"function":{"name":"alpha","arguments":"{\"a\":1}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"call_b","function":{"name":"beta","arguments":"{\"b\":2}"}}]}}]}`,
			`[DONE]`,
		)
		events := decodeAll(t, stream)
		if len(events) != 6 || events[0].Kind != core.EventStart || events[5].Kind != core.EventFinish ||
			events[5].FinishReason != core.FinishStop {
			t.Fatalf("events: %+v", events)
		}
		if events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
			events[1].ToolName != "alpha" {
			t.Fatalf("first tool start: %+v", events[1])
		}
		generatedID := events[1].ToolCallID
		if !strings.HasPrefix(generatedID, "call_") || len(generatedID) != len("call_")+36 {
			t.Fatalf("generated tool call ID = %q, want call_<uuid>", generatedID)
		}
		if d := events[2]; d.Kind != core.EventToolCallDelta || d.Index == nil || *d.Index != 0 ||
			d.ToolCallID != generatedID || d.ArgsDelta != `{"a":1}` {
			t.Fatalf("first tool delta: %+v", d)
		}
		if events[3].Kind != core.EventToolCallStart || events[3].Index == nil || *events[3].Index != 1 ||
			events[3].ToolCallID != "call_b" || events[3].ToolName != "beta" {
			t.Fatalf("second tool start: %+v", events[3])
		}
		if d := events[4]; d.Kind != core.EventToolCallDelta || d.Index == nil || *d.Index != 1 ||
			d.ToolCallID != "call_b" || d.ArgsDelta != `{"b":2}` {
			t.Fatalf("second tool delta: %+v", d)
		}
	})
}

func TestDecodeSSEPureArgumentsFollowCurrentToolCall(t *testing.T) {
	stream := sse(
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_x","function":{"name":"calc","arguments":"{\"a\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"1}"}}]}}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 5 || events[0].Kind != core.EventStart ||
		events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 1 ||
		events[1].ToolCallID != "call_x" || events[1].ToolName != "calc" {
		t.Fatalf("events: %+v", events)
	}
	for i, want := range []string{`{"a":`, `1}`} {
		d := events[2+i]
		if d.Kind != core.EventToolCallDelta || d.Index == nil || *d.Index != 1 ||
			d.ToolCallID != "call_x" || d.ArgsDelta != want {
			t.Fatalf("tool delta %d = %+v, want args %q", i, d, want)
		}
	}
	if events[4].Kind != core.EventFinish || events[4].FinishReason != core.FinishStop {
		t.Fatalf("finish: %+v", events[4])
	}
}

func TestDecodeSSENewNameWithoutIndexAllocatesNextIndex(t *testing.T) {
	stream := sse(
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"alpha"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"beta","arguments":"{\"b\":1}"}}]}}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 5 || events[0].Kind != core.EventStart ||
		events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
		events[1].ToolCallID != "call_a" || events[1].ToolName != "alpha" ||
		events[2].Kind != core.EventToolCallStart || events[2].Index == nil || *events[2].Index != 1 ||
		events[2].ToolName != "beta" {
		t.Fatalf("events: %+v", events)
	}
	if !strings.HasPrefix(events[2].ToolCallID, "call_") || len(events[2].ToolCallID) != len("call_")+36 {
		t.Fatalf("generated tool call ID = %q, want call_<uuid>", events[2].ToolCallID)
	}
	if d := events[3]; d.Kind != core.EventToolCallDelta || d.Index == nil || *d.Index != 1 ||
		d.ToolCallID != events[2].ToolCallID || d.ArgsDelta != `{"b":1}` {
		t.Fatalf("tool delta = %+v", d)
	}
	if events[4].Kind != core.EventFinish || events[4].FinishReason != core.FinishStop {
		t.Fatalf("finish: %+v", events[4])
	}
}

func TestDecodeSSEToolCallWithMissingArguments(t *testing.T) {
	stream := sse(
		`{"id":"cmpl-noargs","model":"hy3","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_noargs","function":{"name":"noop"}}]}}]}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 3 || events[0].Kind != core.EventStart ||
		events[1].Kind != core.EventToolCallStart || events[1].Index == nil || *events[1].Index != 0 ||
		events[1].ToolCallID != "call_noargs" || events[1].ToolName != "noop" ||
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
	stream := sse(
		`{"id":"cmpl-e","model":"hy3","choices":[{"delta":{"reasoning_content":"r","content":"t"}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"arguments":"{"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"calc","arguments":"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		`[DONE]`,
	)
	full := decodeAll(t, stream)
	if len(full) != 7 {
		t.Fatalf("events: %+v", full)
	}
	for failAt := 0; failAt < len(full); failAt++ {
		t.Run(string(rune('0'+failAt)), func(t *testing.T) {
			seen := 0
			err := DecodeSSE(
				bufio.NewReader(strings.NewReader(stream)),
				func(core.StreamEvent) error {
					if seen == failAt {
						return sentinel
					}
					seen++
					return nil
				},
			)
			if !errors.Is(err, sentinel) {
				t.Fatalf("failAt %d: DecodeSSE error = %v, want %v", failAt, err, sentinel)
			}
			if seen != failAt {
				t.Fatalf("failAt %d: delivered %d events", failAt, seen)
			}
		})
	}
}

type fixedErrorReader struct {
	err error
}

func (r fixedErrorReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestDecodeSSEReturnsNonEOFReadError(t *testing.T) {
	sentinel := errors.New("connection reset")
	stream := sse(`{"id":"cmpl-r","model":"hy3","choices":[{"delta":{"content":"x"}}]}`)
	var events []core.StreamEvent
	r := bufio.NewReader(io.MultiReader(strings.NewReader(stream), fixedErrorReader{err: sentinel}))
	err := DecodeSSE(r, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("DecodeSSE error = %v, want %v", err, sentinel)
	}
	if len(events) != 2 || events[0].Kind != core.EventStart || events[1].Kind != core.EventTextDelta {
		t.Fatalf("events: %+v", events)
	}
}

func TestDecodeSSEStreamErrorFrames(t *testing.T) {
	cases := []struct {
		name     string
		stream   string
		wantCode core.ErrorCode
		wantText string
	}{
		{
			name:     "error before content",
			stream:   sse(`{"error":{"message":"quota exceeded","type":"insufficient_quota"}}`),
			wantCode: core.CodeRateLimited,
			wantText: "quota exceeded",
		},
		{
			name:     "error after partial content",
			stream:   sse(`{"id":"c1","model":"m","choices":[{"delta":{"content":"partial"}}]}`, `{"error":{"message":"server overloaded","type":"server_error"}}`),
			wantCode: core.CodeUpstreamUnavailable,
			wantText: "server overloaded",
		},
		{
			name:     "event error envelope",
			stream:   "event: error\ndata: {\"message\":\"bad gateway\"}\n\n",
			wantCode: core.CodeUpstreamUnavailable,
			wantText: "bad gateway",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var events []core.StreamEvent
			err := DecodeSSE(bufio.NewReader(strings.NewReader(tc.stream)), func(e core.StreamEvent) error {
				events = append(events, e)
				return nil
			})
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != tc.wantCode || !strings.Contains(ce.Message, tc.wantText) {
				t.Fatalf("DecodeSSE error = %v, want core.Error code=%s containing %q", err, tc.wantCode, tc.wantText)
			}
			for _, e := range events {
				if e.Kind == core.EventFinish {
					t.Fatalf("error stream unexpectedly emitted finish: %+v", events)
				}
			}
		})
	}
}

func TestDecodeSSETrailingErrorAfterFinishIsIgnored(t *testing.T) {
	stream := sse(
		`{"id":"c1","model":"m","choices":[{"delta":{"content":"ok"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		`{"error":{"message":"late upstream failure","type":"server_error"}}`,
		`[DONE]`,
	)
	events := decodeAll(t, stream)
	if len(events) != 3 || events[0].Kind != core.EventStart || events[1].Kind != core.EventTextDelta || events[1].Text != "ok" ||
		events[2].Kind != core.EventFinish || events[2].FinishReason != core.FinishStop {
		t.Fatalf("events = %+v", events)
	}
}

func TestDecodeSSEMultilineDataAndCRLF(t *testing.T) {
	streams := []string{
		"data: {\"id\":\"c1\",\n" +
			"data: \"model\":\"m\",\n" +
			"data: \"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
			"data: [DONE]\n\n",
		"data: {\"id\":\"c1\",\r\n" +
			"data: \"model\":\"m\",\r\n" +
			"data: \"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\r\n\r\n" +
			"data: [DONE]\r\n\r\n",
	}
	for i, stream := range streams {
		events := decodeAll(t, stream)
		if len(events) != 3 || events[0].Kind != core.EventStart || events[0].MessageID != "c1" || events[0].Model != "m" ||
			events[1].Kind != core.EventTextDelta || events[1].Text != "ok" ||
			events[2].Kind != core.EventFinish || events[2].FinishReason != core.FinishStop {
			t.Fatalf("stream[%d] events = %+v", i, events)
		}
	}
}

func TestEncodeChatRequestMapsThinkingBudgetToReasoningEffort(t *testing.T) {
	cases := []struct {
		budget  int
		effort  string
		allowed []string
		want    string
	}{
		{budget: 2048, effort: "", want: "medium"},
		{budget: 1000, effort: "high", want: "high"},
		{budget: 16000, effort: "low", want: "low"},
		{budget: 16000, allowed: []string{"high"}, want: "high"},
		{budget: 2048, allowed: []string{"medium", "ultra"}, want: "medium"},
		{budget: 3000, allowed: []string{"low", "high"}, want: "low"},
		{budget: 3000, allowed: []string{"mystery"}, want: ""},
	}
	for _, tc := range cases {
		m := mustEncode(t, core.ChatRequest{
			Model:     "m",
			Messages:  []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
			Reasoning: &core.Reasoning{BudgetTokens: tc.budget, Effort: tc.effort, AllowedEfforts: tc.allowed},
		})
		got, present := m["reasoning_effort"]
		if tc.want == "" {
			if present {
				t.Fatalf("budget=%d effort=%q allowed=%v: reasoning_effort = %v, want absent", tc.budget, tc.effort, tc.allowed, got)
			}
		} else if got != tc.want {
			t.Fatalf("budget=%d effort=%q allowed=%v: reasoning_effort = %v, want %q", tc.budget, tc.effort, tc.allowed, got, tc.want)
		}
	}
}

func TestDecodeSSERefusalAsText(t *testing.T) {
	events := decodeAll(t, sse(
		`{"id":"c1","model":"m","choices":[{"delta":{"refusal":"cannot "}}]}`,
		`{"choices":[{"delta":{"refusal":"help with that"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	))
	if len(events) != 4 || events[0].Kind != core.EventStart || events[1].Kind != core.EventTextDelta ||
		events[1].Text != "cannot " || events[2].Kind != core.EventTextDelta || events[2].Text != "help with that" ||
		events[3].Kind != core.EventFinish {
		t.Fatalf("events = %+v", events)
	}
}

func TestEncodeChatRequestEncodesEmptyMessageListAsArray(t *testing.T) {
	m := mustEncode(t, core.ChatRequest{Model: "m"})
	messages, ok := m["messages"].([]any)
	if !ok || len(messages) != 0 {
		t.Fatalf("empty messages encoded as %#v, want []", m["messages"])
	}
}

func TestDecodeSSEIgnoresEmptyErrorFieldsAndEventOnlyError(t *testing.T) {
	for _, emptyError := range []string{`""`, `false`, `[]`, `{}`} {
		stream := sse(`{"id":"c1","model":"m","error":` + emptyError +
			`,"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
		events := decodeAll(t, stream)
		if len(events) != 3 || events[1].Kind != core.EventTextDelta || events[1].Text != "ok" ||
			events[2].Kind != core.EventFinish {
			t.Fatalf("empty error %s: events = %+v", emptyError, events)
		}
	}
	// 只有 event: error 没有 data 是空事件，不能把后续正常 data 事件当成错误。
	stream := "event: error\n\n" +
		sse(`{"id":"c1","model":"m","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
	events := decodeAll(t, stream)
	if len(events) != 3 || events[1].Kind != core.EventTextDelta || events[1].Text != "ok" ||
		events[2].Kind != core.EventFinish {
		t.Fatalf("event-only error poisoned next event: %+v", events)
	}
}
