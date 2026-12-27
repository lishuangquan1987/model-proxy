package responses

import (
	"bufio"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func decodeMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestEncodeChatRequestMessagesAndOptions(t *testing.T) {
	maxTokens, maxCompletion := 100, 900
	temp, topP := 0.2, 0.8
	req := core.ChatRequest{
		Model:               "deepseek-v4-flash",
		MaxTokens:           &maxTokens,
		MaxCompletionTokens: &maxCompletion,
		Temperature:         &temp,
		TopP:                &topP,
		Reasoning:           &core.Reasoning{Effort: "high"},
		Messages: []core.Message{
			{Role: core.RoleSystem, Parts: []core.Part{{Type: core.PartText, Text: "sys one"}}},
			{Role: core.RoleDeveloper, Parts: []core.Part{{Type: core.PartText, Text: "sys two"}}},
			{Role: core.RoleUser, Parts: []core.Part{
				{Type: core.PartText, Text: "hello"},
				{Type: core.PartImage, Image: &core.Image{URL: "data:image/png;base64,AAAA", Detail: "high"}},
			}},
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartThinking, Text: "hidden", Thinking: &core.Thinking{Signature: "unused"}},
				{Type: core.PartText, Text: "calling"},
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{
					ID: "call_1", Name: "weather", Arguments: json.RawMessage(`{"city":"Paris"}`),
				}},
			}},
			{Role: core.RoleUser, Parts: []core.Part{
				{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_1", Content: "sunny", IsError: true}},
			}},
			{Role: core.RoleAssistant, Parts: []core.Part{{Type: core.PartText, Text: "done"}}},
		},
		Tools: []core.Tool{{
			Name: "weather", Description: "Get weather", Schema: json.RawMessage(`{"type":"object"}`),
		}},
		ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceRequired},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeMap(t, b)
	if got["model"] != "deepseek-v4-flash" || got["stream"] != true || got["store"] != false {
		t.Fatalf("model/stream/store = %v/%v/%v", got["model"], got["stream"], got["store"])
	}
	if got["instructions"] != "sys one\n\nsys two" {
		t.Fatalf("instructions = %q", got["instructions"])
	}
	if got["max_output_tokens"] != float64(900) || got["temperature"] != 0.2 || got["top_p"] != 0.8 {
		t.Fatalf("limits = %v/%v/%v", got["max_output_tokens"], got["temperature"], got["top_p"])
	}
	if got["reasoning"].(map[string]any)["effort"] != "high" || got["tool_choice"] != "required" {
		t.Fatalf("reasoning/tool_choice = %#v/%v", got["reasoning"], got["tool_choice"])
	}
	input := got["input"].([]any)
	if len(input) != 5 {
		t.Fatalf("input len = %d, want 5: %#v", len(input), input)
	}
	user := input[0].(map[string]any)
	content := user["content"].([]any)
	if user["role"] != "user" || len(content) != 2 ||
		content[0].(map[string]any)["type"] != "input_text" ||
		content[1].(map[string]any)["type"] != "input_image" ||
		content[1].(map[string]any)["detail"] != "high" {
		t.Fatalf("user input = %#v", user)
	}
	assistant := input[1].(map[string]any)
	if assistant["role"] != "assistant" ||
		assistant["content"].([]any)[0].(map[string]any)["type"] != "output_text" {
		t.Fatalf("assistant message = %#v", assistant)
	}
	fn := input[2].(map[string]any)
	if fn["type"] != "function_call" || fn["call_id"] != "call_1" || fn["name"] != "weather" ||
		fn["arguments"] != `{"city":"Paris"}` {
		t.Fatalf("function_call = %#v", fn)
	}
	out := input[3].(map[string]any)
	if out["type"] != "function_call_output" || out["call_id"] != "call_1" || out["output"] != "sunny" {
		t.Fatalf("function_call_output = %#v", out)
	}
	if input[4].(map[string]any)["role"] != "assistant" ||
		input[4].(map[string]any)["content"].([]any)[0].(map[string]any)["text"] != "done" {
		t.Fatalf("last assistant message = %#v", input[4])
	}
	tool := got["tools"].([]any)[0].(map[string]any)
	if tool["type"] != "function" || tool["name"] != "weather" || tool["parameters"] == nil {
		t.Fatalf("tool = %#v", tool)
	}
	if strings.Contains(string(b), "hidden") {
		t.Fatal("encoding leaked assistant thinking into responses input")
	}
}

func TestEncodeChatRequestToolChoiceAndValidation(t *testing.T) {
	req := core.ChatRequest{
		Model:      "m",
		Messages:   []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
		Tools:      []core.Tool{{Name: "weather", Schema: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "weather"},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeMap(t, b)
	choice := got["tool_choice"].(map[string]any)
	if choice["type"] != "function" || choice["name"] != "weather" {
		t.Fatalf("tool_choice = %#v", choice)
	}
	req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceNone}
	b, err = EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	got = decodeMap(t, b)
	if _, ok := got["tools"]; ok {
		t.Fatalf("tool_choice none must omit tools: %#v", got["tools"])
	}
	req.Tools = nil
	req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceRequired}
	if _, err := EncodeChatRequest(req); err == nil {
		t.Fatal("required tool choice without tools succeeded")
	}
	req.Tools = []core.Tool{{Name: "weather", Schema: json.RawMessage(`[]`)}}
	req.ToolChoice = nil
	if _, err := EncodeChatRequest(req); err == nil {
		t.Fatal("invalid tool JSON schema succeeded")
	}
}

func TestEncodeChatRequestRejectsBadToolArguments(t *testing.T) {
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

func sseReader(blocks ...string) *bufio.Reader {
	return bufio.NewReader(strings.NewReader(strings.Join(blocks, "\n\n") + "\n\n"))
}

func collect(t *testing.T, r *bufio.Reader) ([]core.StreamEvent, error) {
	t.Helper()
	var events []core.StreamEvent
	err := DecodeSSE(r, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	return events, err
}

func TestDecodeSSEReasoningTextAndCompleted(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"resp_1","model":"deepseek-flash","status":"in_progress"}}`,
		`data: {"type":"response.in_progress","response":{"id":"resp_1","model":"deepseek-flash"}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning"}}`,
		`data: {"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"delta":"thin"}`,
		`data: {"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"delta":"king"}`,
		`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"delta":"OK"}`,
		`data: {"type":"response.completed","response":{"id":"resp_1","model":"deepseek-flash","status":"completed","output":[{"type":"reasoning"},{"type":"message"}]}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 5 {
		t.Fatalf("events = %#v", events)
	}
	if events[0].Kind != core.EventStart || events[0].MessageID != "resp_1" || events[0].Model != "deepseek-flash" {
		t.Fatalf("start = %#v", events[0])
	}
	if events[1].Kind != core.EventReasoningDelta || events[1].Text != "thin" ||
		events[2].Kind != core.EventReasoningDelta || events[2].Text != "king" ||
		events[3].Kind != core.EventTextDelta || events[3].Text != "OK" {
		t.Fatalf("content events = %#v", events[1:4])
	}
	if events[4].Kind != core.EventFinish || events[4].FinishReason != core.FinishStop {
		t.Fatalf("finish = %#v", events[4])
	}
}

func TestDecodeSSEFunctionCallAndArgumentsDone(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"resp_1","model":"deepseek-flash"}}`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"weather","arguments":""}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"city\":"}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"\"Paris\"}"}`,
		`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":1,"arguments":"{\"city\":\"Paris\"}"}`,
		`data: {"type":"response.output_item.done","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Paris\"}"}}`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"reasoning"},{"type":"function_call"}]}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 5 {
		t.Fatalf("events = %#v", events)
	}
	if events[0].Kind != core.EventStart || events[1].Kind != core.EventToolCallStart ||
		events[1].ToolCallID != "call_1" || events[1].ToolName != "weather" ||
		events[1].Index == nil || *events[1].Index != 0 {
		t.Fatalf("start events = %#v", events[:2])
	}
	if events[2].Kind != core.EventToolCallDelta || events[2].ArgsDelta != `{"city":` ||
		events[3].Kind != core.EventToolCallDelta || events[3].ArgsDelta != `"Paris"}` {
		t.Fatalf("argument events = %#v", events[2:4])
	}
	if events[4].Kind != core.EventFinish || events[4].FinishReason != core.FinishToolCalls {
		t.Fatalf("finish = %#v", events[4])
	}
}

func TestDecodeSSEFunctionCallWithoutDeltasUsesDoneArguments(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"resp_1","model":"m"}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"clock"}}`,
		`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"arguments":"{\"tz\":\"UTC\"}"}`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[1].Kind != core.EventToolCallStart ||
		events[2].Kind != core.EventToolCallDelta || events[2].ArgsDelta != `{"tz":"UTC"}` ||
		events[3].FinishReason != core.FinishToolCalls {
		t.Fatalf("events = %#v", events)
	}
}

func TestDecodeSSEParallelToolsUseSequentialIndexes(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"resp_1","model":"m"}}`,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"alpha"}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":2,"delta":"{}"}`,
		`data: {"type":"response.output_item.added","output_index":5,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"beta"}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":5,"delta":"{}"}`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	var starts []core.StreamEvent
	for _, e := range events {
		if e.Kind == core.EventToolCallStart {
			starts = append(starts, e)
		}
	}
	if len(starts) != 2 || *starts[0].Index != 0 || starts[0].ToolCallID != "call_a" ||
		*starts[1].Index != 1 || starts[1].ToolCallID != "call_b" {
		t.Fatalf("tool starts = %#v", starts)
	}
	last := events[len(events)-1]
	if last.Kind != core.EventFinish || last.FinishReason != core.FinishToolCalls {
		t.Fatalf("last = %#v", last)
	}
}

func TestDecodeSSEIncompleteFailedAndEmitError(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.output_text.delta","delta":"partial"}`,
		`data: {"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if events[len(events)-1].FinishReason != core.FinishLength {
		t.Fatalf("incomplete finish = %#v", events[len(events)-1])
	}

	_, err = collect(t, sseReader(`data: {"type":"response.failed","response":{"id":"r","error":{"code":"rate_limit_exceeded","message":"slow down"}}}`))
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeRateLimited {
		t.Fatalf("failed error = %v", err)
	}
	_, err = collect(t, sseReader(`data: {"type":"error","code":"invalid_request_error","message":"bad"}`))
	if !errors.As(err, &ce) || ce.Code != core.CodeInvalidRequest {
		t.Fatalf("error event = %v", err)
	}

	sentinel := errors.New("sink stopped")
	calls := 0
	err = DecodeSSE(sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.output_text.delta","delta":"hello"}`,
	), func(core.StreamEvent) error {
		calls++
		return sentinel
	})
	if !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("emit error = %v calls=%d", err, calls)
	}
}

func TestEncodeChatRequestPreservesNonLeadingSystemInOrder(t *testing.T) {
	req := core.ChatRequest{
		Model: "m",
		Messages: []core.Message{
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "u0"}}},
			{Role: core.RoleSystem, Parts: []core.Part{
				{Type: core.PartText, Text: "mid"},
				{Type: core.PartImage, Image: &core.Image{URL: "https://img.example/x.png"}},
			}},
			{Role: core.RoleDeveloper, Parts: []core.Part{{Type: core.PartText, Text: "dev"}}},
			{Role: core.RoleAssistant, Parts: []core.Part{{Type: core.PartText, Text: "answer"}}},
		},
	}
	b, err := EncodeChatRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeMap(t, b)
	if _, ok := got["instructions"]; ok {
		t.Fatalf("non-leading system moved into instructions: %#v", got["instructions"])
	}
	input := got["input"].([]any)
	if len(input) != 4 {
		t.Fatalf("input = %#v", input)
	}
	wantRoles := []string{"user", "system", "system", "assistant"}
	for i, want := range wantRoles {
		if input[i].(map[string]any)["role"] != want {
			t.Fatalf("input[%d] role = %v, want %s", i, input[i].(map[string]any)["role"], want)
		}
	}
	content := input[1].(map[string]any)["content"].([]any)
	if len(content) != 2 || content[1].(map[string]any)["type"] != "input_image" {
		t.Fatalf("mid-conversation system content = %#v", content)
	}
	if input[3].(map[string]any)["content"].([]any)[0].(map[string]any)["type"] != "output_text" {
		t.Fatalf("assistant content = %#v", input[3])
	}
}

func TestDecodeSSECallIDFromAuthoritativeDoneEvent(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_item","type":"function_call","name":"clock"}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_item","output_index":0,"delta":"{}"}`,
		`data: {"type":"response.function_call_arguments.done","item_id":"fc_item","output_index":0,"arguments":"{}"}`,
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"fc_item","type":"function_call","call_id":"call_real","name":"clock","arguments":"{}"}}`,
		`data: {"type":"response.completed","response":{"id":"r","status":"completed"}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[1].Kind != core.EventToolCallStart ||
		events[1].ToolCallID != "call_real" || events[1].ToolName != "clock" {
		t.Fatalf("events = %#v", events)
	}
	if events[2].Kind != core.EventToolCallDelta || events[2].ArgsDelta != "{}" ||
		events[3].FinishReason != core.FinishToolCalls {
		t.Fatalf("tail events = %#v", events[2:])
	}
}

func TestDecodeSSEDelayedNameWithArgumentsDoneDeduplicates(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_item","type":"function_call","call_id":"call_real"}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_item","output_index":0,"delta":"{\"tz\":"}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_item","output_index":0,"delta":"\"UTC\"}"}`,
		`data: {"type":"response.function_call_arguments.done","item_id":"fc_item","output_index":0,"arguments":"{\"tz\":\"UTC\"}"}`,
		`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"fc_item","type":"function_call","call_id":"call_real","name":"clock","arguments":"{\"tz\":\"UTC\"}"}}`,
		`data: {"type":"response.completed","response":{"id":"r","status":"completed"}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	args := ""
	deltaCount := 0
	for _, e := range events {
		if e.Kind == core.EventToolCallDelta {
			deltaCount++
			args += e.ArgsDelta
		}
	}
	if deltaCount != 1 || args != `{"tz":"UTC"}` {
		t.Fatalf("arguments were duplicated: %#v", events)
	}
	if events[1].Kind != core.EventToolCallStart || events[1].ToolCallID != "call_real" ||
		events[1].ToolName != "clock" {
		t.Fatalf("tool start = %#v", events[1])
	}
}

func TestDecodeSSEMissingFunctionCallMetadataFails(t *testing.T) {
	_, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_item","type":"function_call"}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_item","output_index":0,"delta":"{}"}`,
		`data: {"type":"response.completed","response":{"id":"r","status":"completed"}}`,
	))
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable ||
		!strings.Contains(ce.Message, "call_id") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeSSERequiresTerminalEvent(t *testing.T) {
	var events []core.StreamEvent
	err := DecodeSSE(sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.output_text.delta","delta":"partial"}`,
	), func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
		t.Fatalf("error = %v", err)
	}
	for _, e := range events {
		if e.Kind == core.EventFinish {
			t.Fatalf("truncated responses stream emitted finish: %#v", events)
		}
	}
}

func TestDecodeSSEMultilineDataReadErrorAndLaterEmitFailure(t *testing.T) {
	events, err := collect(t, bufio.NewReader(strings.NewReader(
		`data: {"type":"response.completed",`+"\n"+
			`data: "response":{"id":"r","status":"completed"}}`+"\n\n")))
	if err != nil || len(events) != 2 || events[0].Kind != core.EventStart || events[1].Kind != core.EventFinish {
		t.Fatalf("multiline events = %#v, err=%v", events, err)
	}

	reader := &responsesFailAfterReader{data: []byte(`data: {"type":"response.created","response":{"id":"r","model":"m"}}` + "\n\n")}
	_, err = collect(t, bufio.NewReader(reader))
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("read error = %v", err)
	}

	sentinel := errors.New("sink failed later")
	calls := 0
	err = DecodeSSE(sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		`data: {"type":"response.completed","response":{"id":"r","status":"completed"}}`,
	), func(core.StreamEvent) error {
		calls++
		if calls == 2 {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) || calls != 2 {
		t.Fatalf("later emit error = %v calls=%d", err, calls)
	}
}

type responsesFailAfterReader struct {
	data []byte
}

func (r *responsesFailAfterReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, errors.New("boom")
}

func TestDecodeSSEIncompleteContentFilter(t *testing.T) {
	events, err := collect(t, sseReader(
		`data: {"type":"response.created","response":{"id":"r","model":"m"}}`,
		`data: {"type":"response.incomplete","response":{"id":"r","status":"incomplete","incomplete_details":{"reason":"content_filter"}}}`,
	))
	if err != nil || len(events) != 2 || events[1].Kind != core.EventFinish ||
		events[1].FinishReason != core.FinishContent {
		t.Fatalf("events = %#v, err=%v", events, err)
	}
}

func TestEncodeChatRequestMapsThinkingBudgetToReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		budget  int
		effort  string
		allowed []string
		want    string
	}{
		{budget: 2048, effort: "", want: "medium"},
		{budget: 1000, effort: "high", want: "high"},
		{budget: 16000, effort: "low", want: "low"},
		{budget: 16000, allowed: []string{"high"}, want: "high"},
		{budget: 3000, allowed: []string{"low", "high"}, want: "low"},
	} {
		b, err := EncodeChatRequest(core.ChatRequest{
			Model:     "m",
			Messages:  []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
			Reasoning: &core.Reasoning{BudgetTokens: tc.budget, Effort: tc.effort, AllowedEfforts: tc.allowed},
		})
		if err != nil {
			t.Fatal(err)
		}
		reasoning, _ := decodeMap(t, b)["reasoning"].(map[string]any)
		if reasoning == nil || reasoning["effort"] != tc.want {
			t.Fatalf("budget=%d effort=%q: reasoning = %#v, want effort %q", tc.budget, tc.effort, reasoning, tc.want)
		}
	}
}

func TestDecodeSSERefusalAsTextOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		mid  string
		want string
	}{
		{
			name: "delta then done",
			mid:  `data: {"type":"response.refusal.delta","output_index":0,"delta":"cannot "}` + "\n\n" + `data: {"type":"response.refusal.done","output_index":0,"refusal":"cannot help"}`,
			want: "cannot ",
		},
		{
			name: "done only",
			mid:  `data: {"type":"response.refusal.done","output_index":0,"refusal":"cannot help"}`,
			want: "cannot help",
		},
	} {
		lines := []string{`data: {"type":"response.created","response":{"id":"r","model":"m"}}`, tc.mid}
		lines = append(lines, `data: {"type":"response.completed","response":{"id":"r","status":"completed"}}`)
		events, err := collect(t, sseReader(lines...))
		if err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		textDeltas := 0
		for _, e := range events {
			if e.Kind == core.EventTextDelta {
				textDeltas++
				text.WriteString(e.Text)
			}
		}
		// 增量已经流过时 done 不能重复追加；只有 done 时完整文本仍须到达客户端。
		if textDeltas != 1 || text.String() != tc.want {
			t.Fatalf("%s events = %+v", tc.name, events)
		}
	}
}

func TestEncodeChatRequestEncodesEmptyMessageListAsArray(t *testing.T) {
	b, err := EncodeChatRequest(core.ChatRequest{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	input, ok := decodeMap(t, b)["input"].([]any)
	if !ok || len(input) != 0 {
		t.Fatalf("empty input encoded as %#v, want []", decodeMap(t, b)["input"])
	}
}
