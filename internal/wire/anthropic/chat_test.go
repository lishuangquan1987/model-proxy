package anthropic

import (
	"bufio"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func numbers(t *testing.T, value any) float64 {
	t.Helper()
	switch v := value.(type) {
	case float64:
		return v
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			t.Fatal(err)
		}
		return float64(n)
	default:
		t.Fatalf("value is %T, want number", value)
		return 0
	}
}

func TestEncodeChatRequestMessagesToolsAndThinking(t *testing.T) {
	maxTokens := 4096
	temperature := 0.3
	topP := 0.9
	topK := 20
	req := core.ChatRequest{
		Model:       "deepseek-v4-pro",
		MaxTokens:   &maxTokens,
		Temperature: &temperature,
		TopP:        &topP,
		TopK:        &topK,
		Stop:        []string{"END"},
		Messages: []core.Message{
			{Role: core.RoleSystem, Parts: []core.Part{{Type: core.PartText, Text: "sys one"}}},
			{Role: core.RoleDeveloper, Parts: []core.Part{{Type: core.PartText, Text: "sys two"}}},
			{Role: core.RoleUser, Parts: []core.Part{
				{Type: core.PartText, Text: "hello"},
				{Type: core.PartImage, Image: &core.Image{URL: "data:image/png;base64,AAAA"}},
			}},
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartThinking, Text: "think", Thinking: &core.Thinking{Signature: "sig"}},
				{Type: core.PartText, Text: "calling"},
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{
					ID: "call_1", Name: "weather", Arguments: json.RawMessage(`{"city":"Paris"}`),
				}},
			}},
			{Role: core.RoleUser, Parts: []core.Part{
				{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_1", Content: "sunny", IsError: true}},
			}},
		},
		Tools: []core.Tool{{
			Name: "weather", Description: "Get weather", Schema: json.RawMessage(`{"type":"object"}`),
		}},
		ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceAuto},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "deepseek-v4-pro" || got["stream"] != true {
		t.Fatalf("model/stream = %v/%v", got["model"], got["stream"])
	}
	if numbers(t, got["max_tokens"]) != 4096 || numbers(t, got["temperature"]) != 0.3 {
		t.Fatalf("max_tokens/temperature = %v/%v", got["max_tokens"], got["temperature"])
	}
	if got["top_p"] != 0.9 || numbers(t, got["top_k"]) != 20 {
		t.Fatalf("top_p/top_k = %v/%v", got["top_p"], got["top_k"])
	}
	system := got["system"].([]any)
	if len(system) != 2 || system[1].(map[string]any)["text"] != "sys two" {
		t.Fatalf("system = %#v", system)
	}
	msgs := got["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages len = %d, want 3", len(msgs))
	}
	first := msgs[0].(map[string]any)
	blocks := first["content"].([]any)
	if first["role"] != "user" || blocks[1].(map[string]any)["type"] != "image" {
		t.Fatalf("first message = %#v", first)
	}
	source := blocks[1].(map[string]any)["source"].(map[string]any)
	if source["type"] != "base64" || source["media_type"] != "image/png" || source["data"] != "AAAA" {
		t.Fatalf("image source = %#v", source)
	}
	assistant := msgs[1].(map[string]any)
	blocks = assistant["content"].([]any)
	if assistant["role"] != "assistant" || len(blocks) != 3 {
		t.Fatalf("assistant message = %#v", assistant)
	}
	if blocks[0].(map[string]any)["type"] != "thinking" || blocks[0].(map[string]any)["signature"] != "sig" {
		t.Fatalf("thinking block = %#v", blocks[0])
	}
	toolUse := blocks[2].(map[string]any)
	if toolUse["type"] != "tool_use" || toolUse["id"] != "call_1" || toolUse["name"] != "weather" {
		t.Fatalf("tool_use = %#v", toolUse)
	}
	input := toolUse["input"].(map[string]any)
	if input["city"] != "Paris" {
		t.Fatalf("tool input = %#v", input)
	}
	result := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if result["type"] != "tool_result" || result["tool_use_id"] != "call_1" || result["is_error"] != true {
		t.Fatalf("tool_result = %#v", result)
	}
	tools := got["tools"].([]any)
	if tools[0].(map[string]any)["input_schema"] == nil || got["tool_choice"].(map[string]any)["type"] != "auto" {
		t.Fatalf("tools/tool_choice = %#v / %#v", tools, got["tool_choice"])
	}
}

func TestEncodeChatRequestThinkingBudgetAndConstraints(t *testing.T) {
	maxTokens := 4096
	base := core.ChatRequest{
		Model:     "m",
		Messages:  []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
		MaxTokens: &maxTokens,
		Reasoning: &core.Reasoning{BudgetTokens: 2048},
	}
	b, err := EncodeChatRequest(base)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["thinking"].(map[string]any)["type"] != "enabled" ||
		numbers(t, got["thinking"].(map[string]any)["budget_tokens"]) != 2048 ||
		numbers(t, got["temperature"]) != 1 {
		t.Fatalf("thinking request = %#v", got)
	}

	topP := 0.9
	invalid := base
	invalid.TopP = &topP
	if _, err := EncodeChatRequest(invalid); err == nil {
		t.Fatal("thinking + top_p=0.9 succeeded")
	}
	allowedTopP := 0.95
	withTopP := base
	withTopP.TopP = &allowedTopP
	if _, err := EncodeChatRequest(withTopP); err != nil {
		t.Fatalf("thinking + top_p=0.95: %v", err)
	}
	topK := 20
	invalid = base
	invalid.TopK = &topK
	if _, err := EncodeChatRequest(invalid); err == nil {
		t.Fatal("thinking + top_k succeeded")
	}
	invalid = base
	invalid.Tools = []core.Tool{{Name: "weather", Schema: json.RawMessage(`{"type":"object"}`)}}
	invalid.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceRequired}
	if _, err := EncodeChatRequest(invalid); err == nil {
		t.Fatal("thinking + required tool choice succeeded")
	}
	invalid.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "weather"}
	if _, err := EncodeChatRequest(invalid); err == nil {
		t.Fatal("thinking + named tool choice succeeded")
	}
	invalid.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceAuto}
	if _, err := EncodeChatRequest(invalid); err != nil {
		t.Fatalf("thinking + auto tool choice: %v", err)
	}
}

func TestEncodeChatRequestMergesAdjacentRolesAndChoosesMaxTokens(t *testing.T) {
	maxTokens, maxCompletion := 100, 900
	req := core.ChatRequest{
		Model:               "m",
		MaxTokens:           &maxTokens,
		MaxCompletionTokens: &maxCompletion,
		Messages: []core.Message{
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "one"}}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "two"}}},
			{Role: core.RoleAssistant, Parts: []core.Part{{Type: core.PartThinking, Text: "unsigned", Thinking: &core.Thinking{}}}},
		},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		MaxTokens int `json:"max_tokens"`
		Messages  []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.MaxTokens != 900 {
		t.Fatalf("max_tokens = %d, want 900", got.MaxTokens)
	}
	if len(got.Messages) != 1 || len(got.Messages[0].Content) != 2 {
		t.Fatalf("messages = %#v", got.Messages)
	}
}

func TestEncodeChatRequestToolChoiceAndEffort(t *testing.T) {
	maxTokens := 4096
	req := core.ChatRequest{
		Model:      "m",
		Messages:   []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
		MaxTokens:  &maxTokens,
		Tools:      []core.Tool{{Name: "weather", Schema: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "weather"},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["tool_choice"].(map[string]any)["type"] != "tool" || got["tool_choice"].(map[string]any)["name"] != "weather" {
		t.Fatalf("tool_choice = %#v", got["tool_choice"])
	}
	none := &core.ToolChoice{Mode: core.ToolChoiceNone}
	req.ToolChoice = none
	req.Reasoning = &core.Reasoning{Effort: "high"}
	b, err = EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	got = map[string]any{}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["tools"]; ok {
		t.Fatalf("tool_choice none must omit tools: %#v", got["tools"])
	}
	if numbers(t, got["thinking"].(map[string]any)["budget_tokens"]) != 3072 {
		t.Fatalf("thinking = %#v", got["thinking"])
	}
	if req.Reasoning.Effort != "high" {
		t.Fatal("encoder modified caller request")
	}

	req.Reasoning = nil
	req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceRequired}
	if _, err := EncodeChatRequest(req); err != nil {
		t.Fatalf("required tool choice: %v", err)
	}
	noTools := req
	noTools.Tools = nil
	noTools.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceRequired}
	if _, err := EncodeChatRequest(noTools); err == nil {
		t.Fatal("required tool choice without tools succeeded")
	}
}

func TestEncodeChatRequestRejectsInvalidThinkingBudget(t *testing.T) {
	maxTokens := 2048
	req := core.ChatRequest{
		Model:     "m",
		MaxTokens: &maxTokens,
		Reasoning: &core.Reasoning{BudgetTokens: 2048},
	}
	_, err := EncodeChatRequest(req)
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeInvalidRequest {
		t.Fatalf("error = %v", err)
	}
}

func TestEncodeChatRequestRejectsInvalidToolArguments(t *testing.T) {
	req := core.ChatRequest{
		Model: "m",
		Messages: []core.Message{{Role: core.RoleAssistant, Parts: []core.Part{{
			Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "x", Name: "t", Arguments: json.RawMessage(`[]`)},
		}}}},
	}
	_, err := EncodeChatRequest(req)
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeInvalidRequest {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeSSEThinkingSignatureTextAndParallelTools(t *testing.T) {
	sse := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"id":"msg_1","model":"deepseek-v4-pro"}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"Paris\"}"}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_2","name":"clock","input":{}}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")
	var events []core.StreamEvent
	err := DecodeSSE(bufio.NewReader(strings.NewReader(sse)), func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 10 {
		t.Fatalf("events = %#v", events)
	}
	if events[0].Kind != core.EventStart || events[0].MessageID != "msg_1" || events[0].Model != "deepseek-v4-pro" {
		t.Fatalf("start = %#v", events[0])
	}
	if events[1].Kind != core.EventReasoningDelta || events[1].Text != "think" ||
		events[2].Kind != core.EventSignatureDelta || events[2].Text != "sig" ||
		events[3].Kind != core.EventTextDelta || events[3].Text != "hi" {
		t.Fatalf("content events = %#v", events[1:4])
	}
	if events[4].Kind != core.EventToolCallStart || events[4].Index == nil || *events[4].Index != 0 ||
		events[4].ToolCallID != "toolu_1" || events[4].ToolName != "weather" {
		t.Fatalf("tool start = %#v", events[4])
	}
	if events[5].Kind != core.EventToolCallDelta || events[5].ArgsDelta != `{"city":` ||
		events[6].Kind != core.EventToolCallDelta || events[6].ArgsDelta != `"Paris"}` {
		t.Fatalf("tool deltas = %#v", events[5:7])
	}
	if events[7].Kind != core.EventToolCallStart || *events[7].Index != 1 || events[7].ToolName != "clock" {
		t.Fatalf("second tool start = %#v", events[7])
	}
	if events[8].Kind != core.EventToolCallDelta || *events[8].Index != 1 || events[8].ArgsDelta != "{}" {
		t.Fatalf("second tool delta = %#v", events[8])
	}
	if events[9].Kind != core.EventFinish || events[9].FinishReason != core.FinishToolCalls {
		t.Fatalf("finish = %#v; all = %#v", events[9], events)
	}
}

func TestDecodeSSEFinishMappingAndStopSequence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reason     string
		sequence   string
		want       core.FinishReason
		wantString string
	}{
		{name: "max tokens", reason: "max_tokens", want: core.FinishLength},
		{name: "stop sequence", reason: "stop_sequence", sequence: "END", want: core.FinishStop, wantString: "END"},
		{name: "refusal", reason: "refusal", want: core.FinishContent},
		{name: "end turn", reason: "end_turn", want: core.FinishStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sse := `data: {"type":"message_start","message":{"id":"m","model":"x"}}` + "\n\n" +
				`data: {"type":"message_delta","delta":{"stop_reason":"` + tc.reason + `","stop_sequence":` +
				func() string {
					if tc.sequence == "" {
						return "null"
					}
					return `"` + tc.sequence + `"`
				}() + `}}` + "\n\n" +
				`data: {"type":"message_stop"}` + "\n\n"
			var events []core.StreamEvent
			if err := DecodeSSE(bufio.NewReader(strings.NewReader(sse)), func(e core.StreamEvent) error {
				events = append(events, e)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			last := events[len(events)-1]
			if last.Kind != core.EventFinish || last.FinishReason != tc.want || last.StopSequence != tc.wantString {
				t.Fatalf("finish = %#v", last)
			}
		})
	}
}

func TestDecodeSSEErrorEventAndEmitFailure(t *testing.T) {
	sse := `data: {"type":"error","error":{"type":"authentication_error","message":"bad credential"}}` + "\n\n"
	err := DecodeSSE(bufio.NewReader(strings.NewReader(sse)), func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeNeedsLogin {
		t.Fatalf("error = %v", err)
	}

	sse = `data: {"type":"message_start","message":{"id":"m","model":"x"}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n"
	sentinel := errors.New("sink stopped")
	calls := 0
	err = DecodeSSE(bufio.NewReader(strings.NewReader(sse)), func(core.StreamEvent) error {
		calls++
		return sentinel
	})
	if !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("emit error = %v, calls=%d", err, calls)
	}
}

func TestDecodeSSEMissingMessageStopFails(t *testing.T) {
	cases := []string{
		"",
		`data: {"type":"message_start","message":{"id":"m","model":"x"}}` + "\n\n",
		`data: {"type":"message_start","message":{"id":"m","model":"x"}}` + "\n\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n",
	}
	for _, sse := range cases {
		var events []core.StreamEvent
		err := DecodeSSE(bufio.NewReader(strings.NewReader(sse)), func(e core.StreamEvent) error {
			events = append(events, e)
			return nil
		})
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
			t.Fatalf("error = %v", err)
		}
		for _, event := range events {
			if event.Kind == core.EventFinish {
				t.Fatalf("truncated stream emitted finish: %#v", events)
			}
		}
	}
}

func TestDecodeSSEAnonymousErrorFrameAndBillingError(t *testing.T) {
	for _, sse := range []string{
		`data: {"error":{"message":"waiting for generation timed out"}}` + "\n\n",
		`data: {"type":"error","error":{"type":"billing_error","message":"insufficient balance"}}` + "\n\n",
	} {
		var events []core.StreamEvent
		err := DecodeSSE(bufio.NewReader(strings.NewReader(sse)), func(e core.StreamEvent) error {
			events = append(events, e)
			return nil
		})
		var ce *core.Error
		if !errors.As(err, &ce) {
			t.Fatalf("error = %v", err)
		}
		if len(events) != 0 {
			t.Fatalf("error frame emitted events: %#v", events)
		}
	}
	err := DecodeSSE(bufio.NewReader(strings.NewReader(
		`data: {"type":"error","error":{"type":"billing_error","message":"insufficient balance"}}`+"\n\n")),
		func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeRateLimited {
		t.Fatalf("billing error = %v", err)
	}
}

func TestEncodeSkipsEmptyTextBlocks(t *testing.T) {
	req := core.ChatRequest{
		Model: "m",
		Messages: []core.Message{
			{Role: core.RoleSystem, Parts: []core.Part{{Type: core.PartText, Text: ""}, {Type: core.PartText, Text: "keep"}}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: ""}, {Type: core.PartText, Text: "hi"}}},
		},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"text":""`) {
		t.Fatalf("empty text block was encoded: %s", b)
	}
}

func TestEncodeEmptyMatchingMessagesAsArray(t *testing.T) {
	b, err := EncodeChatRequest(core.ChatRequest{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	messages, ok := got["messages"].([]any)
	if !ok || len(messages) != 0 {
		t.Fatalf("empty messages encoded as %#v, want []", got["messages"])
	}
}

func TestEncodeRestoresRedactedThinkingBlock(t *testing.T) {
	req := core.ChatRequest{
		Model: "m",
		Messages: []core.Message{{
			Role: core.RoleAssistant,
			Parts: []core.Part{
				{Type: core.PartThinking, Thinking: &core.Thinking{Redacted: true, Data: "opaque+/="}},
				{Type: core.PartText, Text: "answer"},
			},
		}},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 || len(got.Messages[0].Content) != 2 {
		t.Fatalf("messages = %#v", got.Messages)
	}
	first := got.Messages[0].Content[0]
	if first["type"] != "redacted_thinking" || first["data"] != "opaque+/=" {
		t.Fatalf("first block = %#v, want redacted_thinking with original opaque data", first)
	}
	if got.Messages[0].Content[1]["type"] != "text" || got.Messages[0].Content[1]["text"] != "answer" {
		t.Fatalf("second block = %#v", got.Messages[0].Content[1])
	}
}

func TestDecodeSSERedactedThinkingBlock(t *testing.T) {
	sse := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"id":"msg_1","model":"m"}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque+/="}}`,
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"answer"}}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")
	var events []core.StreamEvent
	if err := DecodeSSE(bufio.NewReader(strings.NewReader(sse)), func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].Kind != core.EventStart || events[1].Kind != core.EventRedactedThinking ||
		events[1].ThinkingData != "opaque+/=" || events[2].Kind != core.EventTextDelta || events[2].Text != "answer" ||
		events[3].Kind != core.EventFinish {
		t.Fatalf("events = %+v", events)
	}
}

func TestEncodePutsToolResultsBeforeOtherUserBlocksWhenMerging(t *testing.T) {
	req := core.ChatRequest{
		Model: "m",
		Messages: []core.Message{
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "question"}}},
			{Role: core.RoleAssistant, Parts: []core.Part{{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "call-1", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)}}}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "also answer this"}}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call-1", Content: "file contents"}}}},
		},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Messages) != 3 {
		t.Fatalf("messages = %#v", body.Messages)
	}
	merged := body.Messages[2]
	if merged.Role != "user" || len(merged.Content) != 2 || merged.Content[0]["type"] != "tool_result" || merged.Content[1]["type"] != "text" {
		t.Fatalf("merged user content = %#v, want tool_result first", merged.Content)
	}
}
