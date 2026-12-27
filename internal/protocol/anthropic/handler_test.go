package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/tokens"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

type anthropicParseError struct {
	providerID     string
	protocol       string
	requestedModel string
	err            error
}

type anthropicPreflightError struct {
	providerID     string
	protocol       string
	requestedModel string
	err            error
}

type anthropicFakeService struct {
	chat        func(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) error
	countTokens func(ctx context.Context, providerID string, req core.ChatRequest) (int, error)
	countOutput func(events []core.StreamEvent) int

	chatCalls       int
	countCalls      int
	lastReq         core.ChatRequest
	lastCountReq    core.ChatRequest
	lastProvider    string
	parseErrors     []anthropicParseError
	preflightErrors []anthropicPreflightError
}

func (s *anthropicFakeService) Chat(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) error {
	s.chatCalls++
	s.lastProvider = providerID
	s.lastReq = req
	if s.chat != nil {
		return s.chat(ctx, providerID, req, emit)
	}
	return anthropicEmitEvents(
		core.StreamEvent{Kind: core.EventStart, MessageID: "msg-default", Model: req.Model},
		core.StreamEvent{Kind: core.EventTextDelta, Text: "ok"},
		core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop},
	)(ctx, providerID, req, emit)
}

func (s *anthropicFakeService) Catalog(context.Context, string) (core.Catalog, error) {
	return core.Catalog{Models: []core.Model{{ID: "hy3", Name: "hy3"}}}, nil
}

func (s *anthropicFakeService) Status(context.Context, string) (core.Status, error) {
	return core.Status{}, nil
}

func (s *anthropicFakeService) CountTokens(ctx context.Context, providerID string, req core.ChatRequest) (int, error) {
	s.countCalls++
	s.lastCountReq = req
	if s.countTokens != nil {
		return s.countTokens(ctx, providerID, req)
	}
	return tokens.CountInput(req), nil
}

func (s *anthropicFakeService) CountOutput(events []core.StreamEvent) int {
	if s.countOutput != nil {
		return s.countOutput(events)
	}
	return tokens.CountOutput(events)
}

func (s *anthropicFakeService) CounterName() string { return "heuristic-v1" }

func (s *anthropicFakeService) RecordParseError(_ context.Context, providerID, protocol, requestedModel string, err error) {
	s.parseErrors = append(s.parseErrors, anthropicParseError{
		providerID:     providerID,
		protocol:       protocol,
		requestedModel: requestedModel,
		err:            err,
	})
}

func (s *anthropicFakeService) RecordPreflightError(_ context.Context, providerID, protocol, requestedModel string, err error) {
	s.preflightErrors = append(s.preflightErrors, anthropicPreflightError{
		providerID:     providerID,
		protocol:       protocol,
		requestedModel: requestedModel,
		err:            err,
	})
}

// anthropicServiceOnly hides the optional PreflightErrorRecorder capability.
type anthropicServiceOnly struct{ core.Service }

func anthropicEmitEvents(events ...core.StreamEvent) func(context.Context, string, core.ChatRequest, core.EventSink) error {
	return func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
		for _, e := range events {
			if err := emit(e); err != nil {
				return err
			}
		}
		return nil
	}
}

func anthropicNewRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/p/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	return req
}

func anthropicNewCountTokensRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/p/v1/messages/count_tokens", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func anthropicPostRequest(t *testing.T, handler http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func anthropicPostMessages(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	return anthropicPostRequest(t, handler, anthropicNewRequest(body))
}

func anthropicPostCountTokens(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	return anthropicPostRequest(t, handler, anthropicNewCountTokensRequest(body))
}

type anthropicHeaderSpy struct {
	*httptest.ResponseRecorder
	headerCalls int
	headerTypes []string
}

func (w *anthropicHeaderSpy) WriteHeader(code int) {
	w.headerCalls++
	w.headerTypes = append(w.headerTypes, w.Header().Get("Content-Type"))
	w.ResponseRecorder.WriteHeader(code)
}

func anthropicDecodeMap(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("decode JSON: %v: %s", err, data)
	}
	if m == nil {
		t.Fatalf("decoded JSON is null: %s", data)
	}
	return m
}

type anthropicTestError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func anthropicDecodeError(t *testing.T, data []byte) anthropicTestError {
	t.Helper()
	var env struct {
		Type  string             `json:"type"`
		Error anthropicTestError `json:"error"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("decode error body: %v: %s", err, data)
	}
	if env.Type != "error" {
		t.Fatalf("error body top-level type = %q, want error: %s", env.Type, data)
	}
	if env.Error.Type == "" || env.Error.Message == "" {
		t.Fatalf("error body missing type/message: %s", data)
	}
	return env.Error
}

type anthropicTestSSEEvent struct {
	Name string
	Data map[string]any
}

func anthropicSSEEvents(t *testing.T, body string) []anthropicTestSSEEvent {
	t.Helper()
	if body == "" {
		t.Fatal("SSE body is empty")
	}
	if !strings.HasSuffix(body, "\n\n") {
		t.Fatalf("SSE body is missing a trailing blank line: %q", body)
	}
	frames := strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n")
	events := make([]anthropicTestSSEEvent, 0, len(frames))
	for i, frame := range frames {
		lines := strings.Split(frame, "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "event: ") || !strings.HasPrefix(lines[1], "data: ") {
			t.Fatalf("SSE frame %d is malformed: %q", i, frame)
		}
		name := strings.TrimPrefix(lines[0], "event: ")
		var data map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &data); err != nil {
			t.Fatalf("decode SSE frame %d: %v: %s", i, err, frame)
		}
		if data["type"] != name {
			t.Fatalf("SSE frame %d event name %q != data.type %v", i, name, data["type"])
		}
		events = append(events, anthropicTestSSEEvent{Name: name, Data: data})
	}
	return events
}

func anthropicEventNames(events []anthropicTestSSEEvent) []string {
	names := make([]string, 0, len(events))
	for _, e := range events {
		names = append(names, e.Name)
	}
	return names
}

func anthropicAssertEventNames(t *testing.T, events []anthropicTestSSEEvent, want ...string) {
	t.Helper()
	got := anthropicEventNames(events)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SSE event names = %v, want %v", got, want)
	}
}

// anthropicAssertSequentialBlocks verifies every content block is opened and
// closed exactly once, indices are contiguous, and no two blocks overlap.
func anthropicAssertSequentialBlocks(t *testing.T, events []anthropicTestSSEEvent) map[int]string {
	t.Helper()
	blockTypes := map[int]string{}
	openIndex := -1
	nextIndex := 0
	for i, e := range events {
		switch e.Name {
		case "content_block_start":
			if openIndex != -1 {
				t.Fatalf("event %d starts block %v while block %d is still open", i, e.Data["index"], openIndex)
			}
			idx, ok := e.Data["index"].(float64)
			if !ok || int(idx) != nextIndex {
				t.Fatalf("event %d content_block_start index = %v, want %d", i, e.Data["index"], nextIndex)
			}
			openIndex = int(idx)
			nextIndex++
			block, ok := e.Data["content_block"].(map[string]any)
			if !ok {
				t.Fatalf("event %d content_block = %#v, want object", i, e.Data["content_block"])
			}
			typ, _ := block["type"].(string)
			blockTypes[openIndex] = typ
		case "content_block_delta":
			idx, ok := e.Data["index"].(float64)
			if !ok || int(idx) != openIndex {
				t.Fatalf("event %d content_block_delta index = %v, want open block %d", i, e.Data["index"], openIndex)
			}
			delta, ok := e.Data["delta"].(map[string]any)
			if !ok {
				t.Fatalf("event %d delta = %#v, want object", i, e.Data["delta"])
			}
			switch delta["type"] {
			case "signature_delta":
				if blockTypes[openIndex] != "thinking" {
					t.Fatalf("event %d signature_delta on %q block index %d", i, blockTypes[openIndex], openIndex)
				}
			case "text_delta":
				if blockTypes[openIndex] != "text" {
					t.Fatalf("event %d text_delta on %q block index %d", i, blockTypes[openIndex], openIndex)
				}
			case "thinking_delta":
				if blockTypes[openIndex] != "thinking" {
					t.Fatalf("event %d thinking_delta on %q block index %d", i, blockTypes[openIndex], openIndex)
				}
			case "input_json_delta":
				if blockTypes[openIndex] != "tool_use" {
					t.Fatalf("event %d input_json_delta on %q block index %d", i, blockTypes[openIndex], openIndex)
				}
			default:
				t.Fatalf("event %d has unexpected delta type %v", i, delta["type"])
			}
		case "content_block_stop":
			idx, ok := e.Data["index"].(float64)
			if !ok {
				t.Fatalf("event %d content_block_stop index = %#v", i, e.Data["index"])
			}
			// The error path closes a still-open block before sending event:error.
			if openIndex == -1 || int(idx) != openIndex {
				t.Fatalf("event %d content_block_stop index = %v, want open block %d", i, e.Data["index"], openIndex)
			}
			openIndex = -1
		}
	}
	if openIndex != -1 {
		t.Fatalf("content block %d was never stopped", openIndex)
	}
	for idx := 0; idx < nextIndex; idx++ {
		if _, ok := blockTypes[idx]; !ok {
			t.Fatalf("block index %d was not started", idx)
		}
	}
	return blockTypes
}

func anthropicJSONNumber(t *testing.T, value any) int {
	t.Helper()
	f, ok := value.(float64)
	if !ok {
		t.Fatalf("value = %#v, want JSON number", value)
	}
	return int(f)
}

func anthropicIntPtr(v int) *int { return &v }

func anthropicFindEvents(events []anthropicTestSSEEvent, name string) []anthropicTestSSEEvent {
	out := make([]anthropicTestSSEEvent, 0)
	for _, e := range events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

func TestAnthropicMessagesSSEStateMachineBasic(t *testing.T) {
	st, err := usage.Open(t.TempDir(), 90)
	if err != nil {
		t.Fatalf("usage.Open: %v", err)
	}
	_ = st
	var captured core.ChatRequest
	var emitted []core.StreamEvent
	svc := &anthropicFakeService{chat: func(_ context.Context, _ string, req core.ChatRequest, emit core.EventSink) error {
		captured = req
		emitted = []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "msg_1", Model: "upstream"},
			{Kind: core.EventTextDelta, Text: "hello"},
			{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "calc"},
			{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"a":1}`},
			{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
		}
		return anthropicEmitEvents(emitted...)(context.Background(), "", req, emit)
	}}
	body, _ := json.Marshal(map[string]any{
		"model": "hy3", "max_tokens": 100, "system": "be helpful",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	})
	rec := httptest.NewRecorder()
	spy := &anthropicHeaderSpy{ResponseRecorder: rec}
	NewMessagesHandler(svc, "workbuddy").ServeHTTP(spy, anthropicNewRequest(string(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if spy.headerCalls != 1 || spy.headerTypes[0] != "text/event-stream" {
		t.Fatalf("WriteHeader = %d/%v, want one text/event-stream", spy.headerCalls, spy.headerTypes)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", rec.Header().Get("Cache-Control"))
	}
	if len(captured.Messages) != 2 || captured.Messages[0].Role != core.RoleSystem {
		t.Fatalf("system not normalized: %+v", captured.Messages)
	}
	if captured.Messages[0].Parts[0].Text != "be helpful" || captured.Messages[1].Parts[0].Text != "hi" {
		t.Fatalf("messages = %+v", captured.Messages)
	}
	if captured.MaxTokens == nil || *captured.MaxTokens != 100 {
		t.Fatalf("max_tokens = %v, want 100", captured.MaxTokens)
	}
	if svc.lastProvider != "workbuddy" {
		t.Fatalf("provider = %q", svc.lastProvider)
	}

	events := anthropicSSEEvents(t, rec.Body.String())
	anthropicAssertEventNames(t, events,
		"message_start",
		"content_block_start", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_stop",
		"message_delta", "message_stop",
	)
	blocks := anthropicAssertSequentialBlocks(t, events)
	if blocks[0] != "text" || blocks[1] != "tool_use" {
		t.Fatalf("block types = %v, want text then tool_use", blocks)
	}
	if svc.chatCalls != 1 || svc.countCalls != 1 {
		t.Fatalf("chatCalls/countCalls = %d/%d, want 1/1", svc.chatCalls, svc.countCalls)
	}
	if len(svc.parseErrors) != 0 || len(svc.preflightErrors) != 0 {
		t.Fatalf("unexpected error accounting: parse=%d preflight=%d", len(svc.parseErrors), len(svc.preflightErrors))
	}

	start := events[0].Data["message"].(map[string]any)
	if start["id"] != "msg_1" || start["type"] != "message" || start["role"] != "assistant" || start["model"] != "hy3" {
		t.Fatalf("message_start message = %v", start)
	}
	if content, ok := start["content"].([]any); !ok || len(content) != 0 {
		t.Fatalf("message_start content = %#v, want []", start["content"])
	}
	if start["stop_reason"] != nil || start["stop_sequence"] != nil {
		t.Fatalf("message_start stop fields = %v/%v, want nil/nil", start["stop_reason"], start["stop_sequence"])
	}
	startUsage := start["usage"].(map[string]any)
	if anthropicJSONNumber(t, startUsage["input_tokens"]) != tokens.CountInput(captured) || anthropicJSONNumber(t, startUsage["output_tokens"]) != 0 {
		t.Fatalf("message_start usage = %v, want input=%d output=0", startUsage, tokens.CountInput(captured))
	}
	if got := events[1].Data["content_block"].(map[string]any); got["type"] != "text" || got["text"] != "" {
		t.Fatalf("text block start = %v", got)
	}
	if delta := events[2].Data["delta"].(map[string]any); delta["type"] != "text_delta" || delta["text"] != "hello" {
		t.Fatalf("text delta = %v", delta)
	}
	toolBlock := events[4].Data["content_block"].(map[string]any)
	if toolBlock["type"] != "tool_use" || toolBlock["id"] != "c1" || toolBlock["name"] != "calc" {
		t.Fatalf("tool_use block start = %v", toolBlock)
	}
	if input, ok := toolBlock["input"].(map[string]any); !ok || len(input) != 0 {
		t.Fatalf("tool_use block input = %#v, want {}", toolBlock["input"])
	}
	if delta := events[5].Data["delta"].(map[string]any); delta["type"] != "input_json_delta" || delta["partial_json"] != `{"a":1}` {
		t.Fatalf("input_json delta = %v", delta)
	}
	msgDelta := events[7].Data
	delta := msgDelta["delta"].(map[string]any)
	if delta["stop_reason"] != "end_turn" || delta["stop_sequence"] != nil {
		t.Fatalf("message_delta delta = %v", delta)
	}
	if got, want := anthropicJSONNumber(t, msgDelta["usage"].(map[string]any)["output_tokens"]), tokens.CountOutput(emitted); got != want || got <= 0 {
		t.Fatalf("message_delta output_tokens = %d, want %d", got, want)
	}
}

func TestAnthropicMessagesStreamFullSequenceWithReasoningAndParallelTools(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "msg_full", Model: "upstream-model"},
		{Kind: core.EventReasoningDelta, Text: "think-"},
		{Kind: core.EventReasoningDelta, Text: "more"},
		{Kind: core.EventSignatureDelta, Text: "sig-part"},
		{Kind: core.EventTextDelta, Text: "hello "},
		{Kind: core.EventTextDelta, Text: "world"},
		{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "alpha", Index: anthropicIntPtr(0)},
		{Kind: core.EventToolCallDelta, ToolCallID: "c1", Index: anthropicIntPtr(0), ArgsDelta: `{"a":`},
		{Kind: core.EventToolCallStart, ToolCallID: "c2", ToolName: "beta", Index: anthropicIntPtr(1)},
		{Kind: core.EventToolCallDelta, ToolCallID: "c2", Index: anthropicIntPtr(1), ArgsDelta: `{"b":`},
		{Kind: core.EventToolCallDelta, ToolCallID: "c1", Index: anthropicIntPtr(0), ArgsDelta: `1}`},
		{Kind: core.EventToolCallDelta, ToolCallID: "c2", Index: anthropicIntPtr(1), ArgsDelta: `2}`},
		{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
	}
	svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
	w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	streamEvents := anthropicSSEEvents(t, w.Body.String())
	anthropicAssertEventNames(t, streamEvents,
		"message_start",
		"content_block_start", "content_block_delta", "content_block_delta", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_stop",
		"message_delta", "message_stop",
	)
	blocks := anthropicAssertSequentialBlocks(t, streamEvents)
	wantTypes := []string{"thinking", "text", "tool_use", "tool_use"}
	if len(blocks) != len(wantTypes) {
		t.Fatalf("blocks = %v", blocks)
	}
	for i, want := range wantTypes {
		if blocks[i] != want {
			t.Fatalf("block %d = %q, want %q", i, blocks[i], want)
		}
	}

	// Thinking deltas and signature are emitted on index 0 before the block closes.
	thinkingStart := streamEvents[1].Data["content_block"].(map[string]any)
	if thinkingStart["type"] != "thinking" || thinkingStart["thinking"] != "" || thinkingStart["signature"] != "" {
		t.Fatalf("thinking block start = %v", thinkingStart)
	}
	for _, idx := range []int{2, 3} {
		if d := streamEvents[idx].Data["delta"].(map[string]any); d["type"] != "thinking_delta" {
			t.Fatalf("event %d delta = %v", idx, d)
		}
	}
	sig := streamEvents[4].Data["delta"].(map[string]any)
	if sig["type"] != "signature_delta" || sig["signature"] != "sig-part" || anthropicJSONNumber(t, streamEvents[4].Data["index"]) != 0 {
		t.Fatalf("signature delta = %v index=%v", sig, streamEvents[4].Data["index"])
	}
	if d := streamEvents[7].Data["delta"].(map[string]any); d["text"] != "hello " {
		t.Fatalf("first text delta = %v", d)
	}
	if d := streamEvents[8].Data["delta"].(map[string]any); d["text"] != "world" {
		t.Fatalf("second text delta = %v", d)
	}

	// Parallel/interleaved tool calls are emitted sequentially at finish, in
	// first-appearance order, with each argument stream kept independent.
	tool1 := streamEvents[10].Data["content_block"].(map[string]any)
	if tool1["id"] != "c1" || tool1["name"] != "alpha" || anthropicJSONNumber(t, streamEvents[10].Data["index"]) != 2 {
		t.Fatalf("tool1 start = %v", tool1)
	}
	if d := streamEvents[11].Data["delta"].(map[string]any); d["type"] != "input_json_delta" || d["partial_json"] != `{"a":1}` {
		t.Fatalf("tool1 delta = %v", d)
	}
	tool2 := streamEvents[13].Data["content_block"].(map[string]any)
	if tool2["id"] != "c2" || tool2["name"] != "beta" || anthropicJSONNumber(t, streamEvents[13].Data["index"]) != 3 {
		t.Fatalf("tool2 start = %v", tool2)
	}
	if d := streamEvents[14].Data["delta"].(map[string]any); d["partial_json"] != `{"b":2}` {
		t.Fatalf("tool2 delta = %v", d)
	}

	model := streamEvents[0].Data["message"].(map[string]any)
	if model["id"] != "msg_full" || model["model"] != "hy3" {
		t.Fatalf("message_start = %v", model)
	}
	msgDelta := streamEvents[len(streamEvents)-2].Data
	delta := msgDelta["delta"].(map[string]any)
	if delta["stop_reason"] != "end_turn" {
		t.Fatalf("stop_reason = %v", delta["stop_reason"])
	}
	if got, want := anthropicJSONNumber(t, msgDelta["usage"].(map[string]any)["output_tokens"]), tokens.CountOutput(events); got != want || got <= 0 {
		t.Fatalf("output_tokens = %d, want %d", got, want)
	}
	if svc.chatCalls != 1 || svc.countCalls != 1 {
		t.Fatalf("chatCalls/countCalls = %d/%d", svc.chatCalls, svc.countCalls)
	}
}

func TestAnthropicMessagesStreamToolIndexAllocationById(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "msg_ids"},
		{Kind: core.EventToolCallStart, ToolCallID: "first", ToolName: "one"},
		{Kind: core.EventToolCallDelta, ToolCallID: "first", ArgsDelta: `{"x":`},
		{Kind: core.EventToolCallStart, ToolCallID: "second", ToolName: "two"},
		{Kind: core.EventToolCallDelta, ToolCallID: "second", ArgsDelta: `{"y":`},
		{Kind: core.EventToolCallDelta, ToolCallID: "first", ArgsDelta: `1}`},
		{Kind: core.EventToolCallDelta, ToolCallID: "second", ArgsDelta: `2}`},
		{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
	}
	svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
	w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	streamEvents := anthropicSSEEvents(t, w.Body.String())
	anthropicAssertSequentialBlocks(t, streamEvents)
	toolStarts := anthropicFindEvents(streamEvents, "content_block_start")
	if len(toolStarts) != 2 {
		t.Fatalf("tool block starts = %d, want 2", len(toolStarts))
	}
	if toolStarts[0].Data["content_block"].(map[string]any)["id"] != "first" || toolStarts[1].Data["content_block"].(map[string]any)["id"] != "second" {
		t.Fatalf("tool block order = %v", toolStarts)
	}
	var partials []string
	for _, e := range anthropicFindEvents(streamEvents, "content_block_delta") {
		partials = append(partials, e.Data["delta"].(map[string]any)["partial_json"].(string))
	}
	if len(partials) != 2 || partials[0] != `{"x":1}` || partials[1] != `{"y":2}` {
		t.Fatalf("tool partial_json values = %v", partials)
	}
}

func TestAnthropicMessagesStreamSignatureSafety(t *testing.T) {
	t.Run("signature after text is ignored", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "msg_sig"},
			{Kind: core.EventTextDelta, Text: "answer"},
			{Kind: core.EventSignatureDelta, Text: "orphan-signature"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
		}
		svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "signature_delta") || strings.Contains(w.Body.String(), `"index":-1`) {
			t.Fatalf("orphan signature must not be written at a bogus index: %s", w.Body.String())
		}
		streamEvents := anthropicSSEEvents(t, w.Body.String())
		anthropicAssertSequentialBlocks(t, streamEvents)
	})
	t.Run("signature before any thinking is ignored safely", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "msg_sig2"},
			{Kind: core.EventSignatureDelta, Text: "orphan-signature"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
		}
		svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
		streamEvents := anthropicSSEEvents(t, w.Body.String())
		anthropicAssertEventNames(t, streamEvents, "message_start", "message_delta", "message_stop")
		anthropicAssertSequentialBlocks(t, streamEvents)
	})
	t.Run("signature attaches to each current thinking block", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "msg_sig3"},
			{Kind: core.EventReasoningDelta, Text: "first"},
			{Kind: core.EventSignatureDelta, Text: "sig-1"},
			{Kind: core.EventTextDelta, Text: "middle"},
			{Kind: core.EventReasoningDelta, Text: "second"},
			{Kind: core.EventSignatureDelta, Text: "sig-2"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
		}
		svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
		streamEvents := anthropicSSEEvents(t, w.Body.String())
		blocks := anthropicAssertSequentialBlocks(t, streamEvents)
		if len(blocks) != 3 || blocks[0] != "thinking" || blocks[1] != "text" || blocks[2] != "thinking" {
			t.Fatalf("blocks = %v", blocks)
		}
		sigs := anthropicFindEvents(streamEvents, "content_block_delta")
		var got []string
		var indices []int
		for _, e := range sigs {
			d := e.Data["delta"].(map[string]any)
			if d["type"] == "signature_delta" {
				got = append(got, d["signature"].(string))
				indices = append(indices, anthropicJSONNumber(t, e.Data["index"]))
			}
		}
		if !reflect.DeepEqual(got, []string{"sig-1", "sig-2"}) || !reflect.DeepEqual(indices, []int{0, 2}) {
			t.Fatalf("signature deltas = %v at %v, want [sig-1 sig-2] at [0 2]", got, indices)
		}
	})
}

func TestAnthropicMessagesStreamLazyStartAndDuplicateFinish(t *testing.T) {
	t.Run("no events still emits a complete empty message", func(t *testing.T) {
		svc := &anthropicFakeService{chat: func(context.Context, string, core.ChatRequest, core.EventSink) error { return nil }}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
		streamEvents := anthropicSSEEvents(t, w.Body.String())
		anthropicAssertEventNames(t, streamEvents, "message_start", "message_delta", "message_stop")
		start := streamEvents[0].Data["message"].(map[string]any)
		id, _ := start["id"].(string)
		if !strings.HasPrefix(id, "msg_") {
			t.Fatalf("generated message id = %q, want msg_ prefix", id)
		}
		delta := streamEvents[1].Data["delta"].(map[string]any)
		if delta["stop_reason"] != "end_turn" || anthropicJSONNumber(t, streamEvents[1].Data["usage"].(map[string]any)["output_tokens"]) != 0 {
			t.Fatalf("message_delta = %v", streamEvents[1].Data)
		}
	})
	t.Run("duplicate finish emits closure once", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "msg_dup"},
			{Kind: core.EventTextDelta, Text: "x"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
			{Kind: core.EventFinish, FinishReason: core.FinishLength},
		}
		svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		streamEvents := anthropicSSEEvents(t, w.Body.String())
		if got := len(anthropicFindEvents(streamEvents, "message_delta")); got != 1 {
			t.Fatalf("message_delta count = %d, want 1", got)
		}
		if got := len(anthropicFindEvents(streamEvents, "message_stop")); got != 1 {
			t.Fatalf("message_stop count = %d, want 1", got)
		}
		delta := streamEvents[len(streamEvents)-2].Data["delta"].(map[string]any)
		if delta["stop_reason"] != "end_turn" {
			t.Fatalf("first finish reason should win, got %v", delta["stop_reason"])
		}
	})
	t.Run("message id is taken from the first start event", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "msg_provided"},
			{Kind: core.EventTextDelta, Text: "x"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
		}
		svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		streamEvents := anthropicSSEEvents(t, w.Body.String())
		if got := streamEvents[0].Data["message"].(map[string]any)["id"]; got != "msg_provided" {
			t.Fatalf("message id = %v", got)
		}
	})
}

func TestAnthropicSyntheticUsageUsesServiceCounters(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "msg_usage"},
		{Kind: core.EventTextDelta, Text: "hello"},
		{Kind: core.EventFinish, FinishReason: core.FinishStop},
	}
	for _, stream := range []bool{false, true} {
		stream := stream
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			svc := &anthropicFakeService{
				chat:        anthropicEmitEvents(events...),
				countTokens: func(context.Context, string, core.ChatRequest) (int, error) { return 41, nil },
				countOutput: func([]core.StreamEvent) int { return 17 },
			}
			body := fmt.Sprintf(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
			w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), body)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			if stream {
				streamEvents := anthropicSSEEvents(t, w.Body.String())
				start := streamEvents[0].Data["message"].(map[string]any)["usage"].(map[string]any)
				if anthropicJSONNumber(t, start["input_tokens"]) != 41 || anthropicJSONNumber(t, start["output_tokens"]) != 0 {
					t.Fatalf("message_start usage = %v", start)
				}
				msgDelta := streamEvents[len(streamEvents)-2].Data["usage"].(map[string]any)
				if anthropicJSONNumber(t, msgDelta["output_tokens"]) != 17 {
					t.Fatalf("message_delta usage = %v, want output_tokens 17", msgDelta)
				}
			} else {
				resp := anthropicDecodeMap(t, w.Body.Bytes())
				usageMap := resp["usage"].(map[string]any)
				if anthropicJSONNumber(t, usageMap["input_tokens"]) != 41 || anthropicJSONNumber(t, usageMap["output_tokens"]) != 17 {
					t.Fatalf("response usage = %v", usageMap)
				}
			}
			if svc.chatCalls != 1 || svc.countCalls != 1 {
				t.Fatalf("chatCalls/countCalls = %d/%d", svc.chatCalls, svc.countCalls)
			}
		})
	}
}

func TestAnthropicMessagesNonStreamAggregation(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "msg_agg", Model: "upstream-model"},
		{Kind: core.EventReasoningDelta, Text: "plan"},
		{Kind: core.EventSignatureDelta, Text: "sig-raw="},
		{Kind: core.EventTextDelta, Text: "hello "},
		{Kind: core.EventTextDelta, Text: "world"},
		{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "alpha"},
		{Kind: core.EventToolCallStart, ToolCallID: "c2", ToolName: "beta"},
		{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"a":`},
		{Kind: core.EventToolCallDelta, ToolCallID: "c2", ArgsDelta: `{"b":`},
		{Kind: core.EventToolCallDelta, ToolCallID: "c2", ArgsDelta: `2}`},
		{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `1}`},
		{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
	}
	svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
	rec := httptest.NewRecorder()
	spy := &anthropicHeaderSpy{ResponseRecorder: rec}
	body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`
	NewMessagesHandler(svc, "p").ServeHTTP(spy, anthropicNewRequest(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if spy.headerCalls != 1 || spy.headerTypes[0] != "application/json" {
		t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
	}
	resp := anthropicDecodeMap(t, rec.Body.Bytes())
	if resp["id"] != "msg_agg" || resp["type"] != "message" || resp["role"] != "assistant" || resp["model"] != "hy3" {
		t.Fatalf("response identity = %v", resp)
	}
	if resp["stop_reason"] != "end_turn" || resp["stop_sequence"] != nil {
		t.Fatalf("stop = %v/%v, want end_turn/nil", resp["stop_reason"], resp["stop_sequence"])
	}
	content, ok := resp["content"].([]any)
	if !ok || len(content) != 4 {
		t.Fatalf("content = %#v, want 4 blocks", resp["content"])
	}
	thinking := content[0].(map[string]any)
	if thinking["type"] != "thinking" || thinking["thinking"] != "plan" || thinking["signature"] != "sig-raw=" {
		t.Fatalf("thinking block = %v", thinking)
	}
	text := content[1].(map[string]any)
	if text["type"] != "text" || text["text"] != "hello world" {
		t.Fatalf("text block = %v", text)
	}
	tool1 := content[2].(map[string]any)
	if tool1["type"] != "tool_use" || tool1["id"] != "c1" || tool1["name"] != "alpha" {
		t.Fatalf("tool1 block = %v", tool1)
	}
	input1, ok := tool1["input"].(map[string]any)
	if !ok || anthropicJSONNumber(t, input1["a"]) != 1 {
		t.Fatalf("tool1 input = %#v, want object with a=1", tool1["input"])
	}
	tool2 := content[3].(map[string]any)
	if tool2["type"] != "tool_use" || tool2["id"] != "c2" || tool2["name"] != "beta" {
		t.Fatalf("tool2 block = %v", tool2)
	}
	input2, ok := tool2["input"].(map[string]any)
	if !ok || anthropicJSONNumber(t, input2["b"]) != 2 {
		t.Fatalf("tool2 input = %#v, want object with b=2", tool2["input"])
	}
	usageMap := resp["usage"].(map[string]any)
	if anthropicJSONNumber(t, usageMap["input_tokens"]) != tokens.CountInput(svc.lastReq) {
		t.Fatalf("input tokens = %v, want %d", usageMap["input_tokens"], tokens.CountInput(svc.lastReq))
	}
	if anthropicJSONNumber(t, usageMap["output_tokens"]) != tokens.CountOutput(events) {
		t.Fatalf("output tokens = %v, want %d", usageMap["output_tokens"], tokens.CountOutput(events))
	}
	if svc.chatCalls != 1 || svc.countCalls != 1 {
		t.Fatalf("chatCalls/countCalls = %d/%d", svc.chatCalls, svc.countCalls)
	}
}

func TestAnthropicMessagesNonStreamEmptyContent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []core.StreamEvent
	}{
		{name: "start and finish", events: []core.StreamEvent{{Kind: core.EventStart, MessageID: "msg_empty"}, {Kind: core.EventFinish, FinishReason: core.FinishStop}}},
		{name: "no events", events: nil},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &anthropicFakeService{chat: anthropicEmitEvents(tc.events...)}
			w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}]}`)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			resp := anthropicDecodeMap(t, w.Body.Bytes())
			content, ok := resp["content"].([]any)
			if !ok || len(content) != 0 {
				t.Fatalf("content = %#v, want empty array", resp["content"])
			}
			if !strings.Contains(w.Body.String(), `"content":[]`) {
				t.Fatalf("content must serialize as []: %s", w.Body.String())
			}
			if resp["stop_reason"] != "end_turn" || resp["stop_sequence"] != nil {
				t.Fatalf("stop = %v/%v", resp["stop_reason"], resp["stop_sequence"])
			}
			if tc.name == "start and finish" && resp["id"] != "msg_empty" {
				t.Fatalf("id = %v, want msg_empty", resp["id"])
			}
			usageMap := resp["usage"].(map[string]any)
			if anthropicJSONNumber(t, usageMap["output_tokens"]) != 0 {
				t.Fatalf("output_tokens = %v, want 0", usageMap["output_tokens"])
			}
		})
	}
}

func TestAnthropicMessagesNonStreamInvalidToolArgumentsAreHandled(t *testing.T) {
	for _, args := range []string{`{"a":`, `"just-a-string"`, `[1,2]`, ``, `   `} {
		args := args
		t.Run(fmt.Sprintf("args=%q", args), func(t *testing.T) {
			events := []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_bad_args"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "bad"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: args},
				{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
			}
			svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
			w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}]}`)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			resp := anthropicDecodeMap(t, w.Body.Bytes())
			content := resp["content"].([]any)
			if len(content) != 1 {
				t.Fatalf("content = %#v", content)
			}
			input, ok := content[0].(map[string]any)["input"].(map[string]any)
			if !ok || len(input) != 0 {
				t.Fatalf("tool input = %#v, want empty object fallback", content[0].(map[string]any)["input"])
			}
			if !json.Valid(w.Body.Bytes()) {
				t.Fatalf("response is not valid JSON: %s", w.Body.String())
			}
		})
	}
}

func anthropicTextBlock(text string) map[string]any {
	return map[string]any{"type": "text", "text": text}
}

func anthropicThinkingBlock(text, signature string) map[string]any {
	return map[string]any{"type": "thinking", "thinking": text, "signature": signature}
}

func anthropicToolBlock(id, name string, input map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}

// anthropicStreamContent 把 Anthropic SSE 还原成与聚合响应相同形状的 content 块，
// 用来比较 stream:true 与 stream:false 的块顺序和内容是否一致。
func anthropicStreamContent(t *testing.T, body string) []map[string]any {
	t.Helper()
	events := anthropicSSEEvents(t, body)
	anthropicAssertSequentialBlocks(t, events)
	content := make([]map[string]any, 0)
	var current map[string]any
	var partial strings.Builder
	currentIndex := -1
	for _, e := range events {
		switch e.Name {
		case "content_block_start":
			currentIndex = anthropicJSONNumber(t, e.Data["index"])
			raw, err := json.Marshal(e.Data["content_block"])
			if err != nil {
				t.Fatalf("marshal content_block: %v", err)
			}
			var block map[string]any
			if err := json.Unmarshal(raw, &block); err != nil {
				t.Fatalf("decode content_block: %v", err)
			}
			current = block
			partial.Reset()
			content = append(content, current)
		case "content_block_delta":
			if current == nil {
				t.Fatalf("content_block_delta without open block: %v", e.Data)
			}
			delta := e.Data["delta"].(map[string]any)
			switch delta["type"] {
			case "text_delta":
				current["text"] = current["text"].(string) + delta["text"].(string)
			case "thinking_delta":
				current["thinking"] = current["thinking"].(string) + delta["thinking"].(string)
			case "signature_delta":
				current["signature"] = current["signature"].(string) + delta["signature"].(string)
			case "input_json_delta":
				partial.WriteString(delta["partial_json"].(string))
			default:
				t.Fatalf("unexpected delta type: %v", delta["type"])
			}
		case "content_block_stop":
			if current == nil {
				t.Fatalf("content_block_stop without open block: %v", e.Data)
			}
			if current["type"] == "tool_use" {
				input := map[string]any{}
				if s := partial.String(); s != "" {
					if err := json.Unmarshal([]byte(s), &input); err != nil {
						t.Fatalf("tool block %d partial_json %q is not a JSON object: %v", currentIndex, s, err)
					}
				}
				current["input"] = input
			}
			partial.Reset()
			current = nil
		}
	}
	if current != nil {
		t.Fatalf("block %d was never stopped", currentIndex)
	}
	return content
}

func anthropicNonStreamContent(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	resp := anthropicDecodeMap(t, body)
	raw, ok := resp["content"].([]any)
	if !ok {
		t.Fatalf("content = %#v, want array", resp["content"])
	}
	out := make([]map[string]any, 0, len(raw))
	for i, item := range raw {
		block, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("content[%d] = %#v, want object", i, item)
		}
		out = append(out, block)
	}
	return out
}

// 工具调用与文本/思考交错时，流式输出与 non-stream 聚合必须得到完全相同的
// content 块顺序与内容：工具块按首次出现顺序输出，之后的内容排在对应工具块之后。
func TestAnthropicInterleavedContentOrderStreamMatchesNonStream(t *testing.T) {
	finishTools := core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishToolCalls}
	cases := []struct {
		name   string
		events []core.StreamEvent
		want   []map[string]any
	}{
		{
			name: "text then tool then text",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix1"},
				{Kind: core.EventTextDelta, Text: "a"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "lookup"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"q":1}`},
				{Kind: core.EventTextDelta, Text: "b"},
				finishTools,
			},
			want: []map[string]any{
				anthropicTextBlock("a"),
				anthropicToolBlock("c1", "lookup", map[string]any{"q": float64(1)}),
				anthropicTextBlock("b"),
			},
		},
		{
			name: "tool then text",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix2"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "lookup"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"q":2}`},
				{Kind: core.EventTextDelta, Text: "after"},
				finishTools,
			},
			want: []map[string]any{
				anthropicToolBlock("c1", "lookup", map[string]any{"q": float64(2)}),
				anthropicTextBlock("after"),
			},
		},
		{
			name: "thinking then tool then thinking",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix3"},
				{Kind: core.EventReasoningDelta, Text: "plan"},
				{Kind: core.EventSignatureDelta, Text: "sig-1"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "lookup"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"x":3}`},
				{Kind: core.EventReasoningDelta, Text: "more"},
				{Kind: core.EventSignatureDelta, Text: "sig-2"},
				finishTools,
			},
			want: []map[string]any{
				anthropicThinkingBlock("plan", "sig-1"),
				anthropicToolBlock("c1", "lookup", map[string]any{"x": float64(3)}),
				anthropicThinkingBlock("more", "sig-2"),
			},
		},
		{
			name: "text tool text tool text",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix4"},
				{Kind: core.EventTextDelta, Text: "a"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "one"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"a":1}`},
				{Kind: core.EventTextDelta, Text: "b"},
				{Kind: core.EventToolCallStart, ToolCallID: "c2", ToolName: "two"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c2", ArgsDelta: `{"b":2}`},
				{Kind: core.EventTextDelta, Text: "c"},
				finishTools,
			},
			want: []map[string]any{
				anthropicTextBlock("a"),
				anthropicToolBlock("c1", "one", map[string]any{"a": float64(1)}),
				anthropicTextBlock("b"),
				anthropicToolBlock("c2", "two", map[string]any{"b": float64(2)}),
				anthropicTextBlock("c"),
			},
		},
		{
			name: "tool delta after text keeps coalescing",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix5"},
				{Kind: core.EventTextDelta, Text: "a"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "one"},
				{Kind: core.EventTextDelta, Text: "b"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"q":1}`},
				{Kind: core.EventTextDelta, Text: "c"},
				finishTools,
			},
			want: []map[string]any{
				anthropicTextBlock("a"),
				anthropicToolBlock("c1", "one", map[string]any{"q": float64(1)}),
				anthropicTextBlock("bc"),
			},
		},
		{
			name: "tool then text then tool delta then text",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix6"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "one"},
				{Kind: core.EventTextDelta, Text: "b"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"q":1}`},
				{Kind: core.EventTextDelta, Text: "c"},
				finishTools,
			},
			want: []map[string]any{
				anthropicToolBlock("c1", "one", map[string]any{"q": float64(1)}),
				anthropicTextBlock("bc"),
			},
		},
		{
			name: "orphan signature after tool is ignored",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix7"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "one"},
				{Kind: core.EventSignatureDelta, Text: "orphan"},
				{Kind: core.EventTextDelta, Text: "b"},
				finishTools,
			},
			want: []map[string]any{
				anthropicToolBlock("c1", "one", map[string]any{}),
				anthropicTextBlock("b"),
			},
		},
		{
			name: "events after finish are ignored",
			events: []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_mix8"},
				{Kind: core.EventTextDelta, Text: "done"},
				{Kind: core.EventFinish, FinishReason: core.FinishStop},
				{Kind: core.EventTextDelta, Text: "late"},
				{Kind: core.EventToolCallStart, ToolCallID: "c9", ToolName: "late"},
				{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
			},
			want: []map[string]any{anthropicTextBlock("done")},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			stream := anthropicPostMessages(t, NewMessagesHandler(&anthropicFakeService{chat: anthropicEmitEvents(tc.events...)}, "p"),
				`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
			if stream.Code != http.StatusOK {
				t.Fatalf("stream status = %d body=%s", stream.Code, stream.Body.String())
			}
			gotStream := anthropicStreamContent(t, stream.Body.String())

			aggregated := anthropicPostMessages(t, NewMessagesHandler(&anthropicFakeService{chat: anthropicEmitEvents(tc.events...)}, "p"),
				`{"model":"hy3","messages":[{"role":"user","content":"hi"}]}`)
			if aggregated.Code != http.StatusOK {
				t.Fatalf("non-stream status = %d body=%s", aggregated.Code, aggregated.Body.String())
			}
			gotAggregated := anthropicNonStreamContent(t, aggregated.Body.Bytes())

			if !reflect.DeepEqual(gotStream, gotAggregated) {
				t.Fatalf("stream content = %#v, non-stream content = %#v", gotStream, gotAggregated)
			}
			if !reflect.DeepEqual(gotStream, tc.want) {
				t.Fatalf("content = %#v, want %#v", gotStream, tc.want)
			}
		})
	}
}

// 非法工具参数在流式与非流式都回退为空对象 input，且流式不发送非法的
// input_json_delta；合法参数才发送。
func TestAnthropicToolArgumentsInvalidFallbackMatchesAcrossModes(t *testing.T) {
	cases := []struct {
		name      string
		args      string
		wantInput map[string]any
		wantDelta bool
	}{
		{name: "empty arguments", args: "", wantInput: map[string]any{}, wantDelta: false},
		{name: "whitespace arguments", args: "   ", wantInput: map[string]any{}, wantDelta: false},
		{name: "tab/newline arguments", args: "\t\n", wantInput: map[string]any{}, wantDelta: false},
		{name: "malformed JSON", args: `{"a":`, wantInput: map[string]any{}, wantDelta: false},
		{name: "non-object JSON", args: `"just-a-string"`, wantInput: map[string]any{}, wantDelta: false},
		{name: "array arguments", args: `[1,2]`, wantInput: map[string]any{}, wantDelta: false},
		{name: "null arguments", args: `null`, wantInput: map[string]any{}, wantDelta: false},
		{name: "valid object", args: `{"a":1}`, wantInput: map[string]any{"a": float64(1)}, wantDelta: true},
		{name: "empty object", args: `{}`, wantInput: map[string]any{}, wantDelta: true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			events := []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "msg_args"},
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "worker"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: tc.args},
				{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
			}
			stream := anthropicPostMessages(t, NewMessagesHandler(&anthropicFakeService{chat: anthropicEmitEvents(events...)}, "p"),
				`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
			if stream.Code != http.StatusOK {
				t.Fatalf("stream status = %d body=%s", stream.Code, stream.Body.String())
			}
			gotStream := anthropicStreamContent(t, stream.Body.String())
			inputDeltas := 0
			for _, e := range anthropicFindEvents(anthropicSSEEvents(t, stream.Body.String()), "content_block_delta") {
				if e.Data["delta"].(map[string]any)["type"] == "input_json_delta" {
					inputDeltas++
				}
			}
			if (inputDeltas > 0) != tc.wantDelta {
				t.Fatalf("input_json_delta count = %d, want delta present = %v (args=%q)", inputDeltas, tc.wantDelta, tc.args)
			}

			aggregated := anthropicPostMessages(t, NewMessagesHandler(&anthropicFakeService{chat: anthropicEmitEvents(events...)}, "p"),
				`{"model":"hy3","messages":[{"role":"user","content":"hi"}]}`)
			if aggregated.Code != http.StatusOK {
				t.Fatalf("non-stream status = %d body=%s", aggregated.Code, aggregated.Body.String())
			}
			gotAggregated := anthropicNonStreamContent(t, aggregated.Body.Bytes())
			want := []map[string]any{anthropicToolBlock("c1", "worker", tc.wantInput)}
			if !reflect.DeepEqual(gotStream, want) {
				t.Fatalf("stream content = %#v, want %#v", gotStream, want)
			}
			if !reflect.DeepEqual(gotAggregated, want) {
				t.Fatalf("non-stream content = %#v, want %#v", gotAggregated, want)
			}
		})
	}
}

func TestAnthropicMessagesNonStreamErrorDiscardsPartialEvents(t *testing.T) {
	svc := &anthropicFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
		if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_partial"}); err != nil {
			return err
		}
		if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "partial answer"}); err != nil {
			return err
		}
		return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream down"}
	}}
	rec := httptest.NewRecorder()
	spy := &anthropicHeaderSpy{ResponseRecorder: rec}
	NewMessagesHandler(svc, "p").ServeHTTP(spy, anthropicNewRequest(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 body=%s", rec.Code, rec.Body.String())
	}
	if spy.headerCalls != 1 || spy.headerTypes[0] != "application/json" {
		t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
	}
	got := rec.Body.String()
	if strings.Contains(got, "partial answer") || strings.Contains(got, `"content"`) || strings.Contains(got, "msg_partial") {
		t.Fatalf("partial response leaked into error body: %s", got)
	}
	detail := anthropicDecodeError(t, rec.Body.Bytes())
	if detail.Type != "api_error" || detail.Message != "upstream down" {
		t.Fatalf("error = %+v", detail)
	}
}

func TestAnthropicMessagesFinishReasonMapping(t *testing.T) {
	cases := []struct {
		name       string
		reason     core.FinishReason
		stopSeq    string
		wantReason string
		wantSeq    any
	}{
		{name: "stop", reason: core.FinishStop, wantReason: "end_turn"},
		{name: "length", reason: core.FinishLength, wantReason: "max_tokens"},
		{name: "content filter", reason: core.FinishContent, wantReason: "refusal"},
		{name: "tool calls", reason: core.FinishToolCalls, wantReason: "end_turn"},
		{name: "stop sequence", reason: core.FinishStop, stopSeq: "STOP_HERE", wantReason: "stop_sequence", wantSeq: "STOP_HERE"},
		{name: "unknown defaults to end_turn", reason: core.FinishReason("mystery"), wantReason: "end_turn"},
		{name: "empty defaults to end_turn", reason: "", wantReason: "end_turn"},
	}
	for _, tc := range cases {
		tc := tc
		for _, stream := range []bool{false, true} {
			stream := stream
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				events := []core.StreamEvent{
					{Kind: core.EventStart, MessageID: "msg_finish"},
					{Kind: core.EventTextDelta, Text: "hello"},
					{Kind: core.EventFinish, FinishReason: tc.reason, StopSequence: tc.stopSeq},
				}
				svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
				body := fmt.Sprintf(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
				w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), body)
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
				}
				if stream {
					streamEvents := anthropicSSEEvents(t, w.Body.String())
					msgDelta := streamEvents[len(streamEvents)-2].Data["delta"].(map[string]any)
					if msgDelta["stop_reason"] != tc.wantReason || msgDelta["stop_sequence"] != tc.wantSeq {
						t.Fatalf("message_delta stop = %v/%v, want %v/%v", msgDelta["stop_reason"], msgDelta["stop_sequence"], tc.wantReason, tc.wantSeq)
					}
				} else {
					resp := anthropicDecodeMap(t, w.Body.Bytes())
					if resp["stop_reason"] != tc.wantReason || resp["stop_sequence"] != tc.wantSeq {
						t.Fatalf("response stop = %v/%v, want %v/%v", resp["stop_reason"], resp["stop_sequence"], tc.wantReason, tc.wantSeq)
					}
				}
			})
		}
	}
}

func TestAnthropicMessagesPreStartErrorMapping(t *testing.T) {
	cases := []struct {
		code   core.ErrorCode
		status int
		typ    string
	}{
		{core.CodeInvalidRequest, http.StatusBadRequest, "invalid_request_error"},
		{core.CodeUnsupported, http.StatusBadRequest, "invalid_request_error"},
		{core.CodeNotFound, http.StatusNotFound, "not_found_error"},
		{core.CodeProviderDisabled, http.StatusNotFound, "not_found_error"},
		{core.CodeNeedsLogin, http.StatusUnauthorized, "authentication_error"},
		{core.CodePermission, http.StatusForbidden, "permission_error"},
		{core.CodeRateLimited, http.StatusTooManyRequests, "rate_limit_error"},
		{core.CodeUpstreamUnavailable, http.StatusBadGateway, "api_error"},
		{core.CodeInternal, http.StatusInternalServerError, "api_error"},
	}
	for _, tc := range cases {
		tc := tc
		for _, stream := range []bool{false, true} {
			stream := stream
			t.Run(fmt.Sprintf("%s/stream=%v", tc.code, stream), func(t *testing.T) {
				svc := &anthropicFakeService{chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
					return &core.Error{Code: tc.code, Message: "mapped error message"}
				}}
				rec := httptest.NewRecorder()
				spy := &anthropicHeaderSpy{ResponseRecorder: rec}
				body := fmt.Sprintf(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
				NewMessagesHandler(svc, "p").ServeHTTP(spy, anthropicNewRequest(body))
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d, body=%s", rec.Code, tc.status, rec.Body.String())
				}
				if spy.headerCalls != 1 || len(spy.headerTypes) != 1 || spy.headerTypes[0] != "application/json" {
					t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
				}
				detail := anthropicDecodeError(t, rec.Body.Bytes())
				if detail.Message != "mapped error message" || detail.Type != tc.typ {
					t.Fatalf("error = %+v, want type=%s message=mapped error message", detail, tc.typ)
				}
				if stream && strings.Contains(rec.Body.String(), "data:") {
					t.Fatalf("pre-start streaming error must be plain JSON, got %q", rec.Body.String())
				}
				if svc.chatCalls != 1 || svc.countCalls != 1 || len(svc.parseErrors) != 0 || len(svc.preflightErrors) != 0 {
					t.Fatalf("service calls: chat=%d count=%d parse=%d preflight=%d", svc.chatCalls, svc.countCalls, len(svc.parseErrors), len(svc.preflightErrors))
				}
			})
		}
	}
}

func TestAnthropicMessagesNonCoreUnknownAndSanitizedErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantType   string
		wantMsg    string
		forbidden  []string
	}{
		{
			name:       "non-core is internal and redacted",
			err:        errors.New(`boom Bearer super-secret-token sk-proj-abcdef1234567890 at C:\Users\alice\auth.json`),
			wantStatus: http.StatusInternalServerError,
			wantType:   "api_error",
			forbidden:  []string{"super-secret-token", "sk-proj-abcdef1234567890", "alice", `C:\Users`},
		},
		{
			name:       "core error message redacted and cause never leaked",
			err:        &core.Error{Code: core.CodeRateLimited, Message: "slow down Bearer core-secret-token", Cause: errors.New("hidden-cause-value")},
			wantStatus: http.StatusTooManyRequests,
			wantType:   "rate_limit_error",
			wantMsg:    "slow down Bearer ***",
			forbidden:  []string{"core-secret-token", "hidden-cause-value"},
		},
		{
			name:       "unknown core code maps to internal",
			err:        &core.Error{Code: core.ErrorCode("mystery"), Message: "mystery error", Cause: errors.New("unknown-cause")},
			wantStatus: http.StatusInternalServerError,
			wantType:   "api_error",
			wantMsg:    "mystery error",
			forbidden:  []string{"unknown-cause"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &anthropicFakeService{chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
				return tc.err
			}}
			w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			detail := anthropicDecodeError(t, w.Body.Bytes())
			if detail.Type != tc.wantType {
				t.Fatalf("error type = %q, want %q", detail.Type, tc.wantType)
			}
			if tc.wantMsg != "" && detail.Message != tc.wantMsg {
				t.Fatalf("error message = %q, want %q", detail.Message, tc.wantMsg)
			}
			if len(detail.Message) > 200 || !utf8.ValidString(detail.Message) {
				t.Fatalf("error message must be <=200 bytes and valid UTF-8: %d %q", len(detail.Message), detail.Message)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("error body leaked %q: %s", secret, w.Body.String())
				}
			}
		})
	}
	t.Run("long multibyte message is truncated safely", func(t *testing.T) {
		svc := &anthropicFakeService{chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
			return &core.Error{Code: core.CodeInternal, Message: strings.Repeat("中", 100)}
		}}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}]}`)
		detail := anthropicDecodeError(t, w.Body.Bytes())
		if len(detail.Message) > 200 || !utf8.ValidString(detail.Message) || !strings.HasSuffix(detail.Message, "…") {
			t.Fatalf("truncated message len=%d valid=%v suffix=%q", len(detail.Message), utf8.ValidString(detail.Message), detail.Message[len(detail.Message)-3:])
		}
	})
}

func TestAnthropicMessagesPostStartErrorStreamsErrorAndMessageStop(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantType   string
		forbidden  []string
		wantMarker string
	}{
		{
			name:       "core upstream error",
			err:        &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream failed Bearer upstream-secret", Cause: errors.New("cause-secret")},
			wantType:   "api_error",
			forbidden:  []string{"upstream-secret", "cause-secret"},
			wantMarker: "Bearer ***",
		},
		{
			name:       "non-core error is internal",
			err:        errors.New("boom Bearer boom-secret sk-boomsecret123"),
			wantType:   "api_error",
			forbidden:  []string{"boom-secret", "sk-boomsecret123"},
			wantMarker: "Bearer ***",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &anthropicFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
				if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_stream_error"}); err != nil {
					return err
				}
				if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "partial"}); err != nil {
					return err
				}
				return tc.err
			}}
			rec := httptest.NewRecorder()
			spy := &anthropicHeaderSpy{ResponseRecorder: rec}
			NewMessagesHandler(svc, "p").ServeHTTP(spy, anthropicNewRequest(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 for post-start error, body=%s", rec.Code, rec.Body.String())
			}
			if spy.headerCalls != 1 || spy.headerTypes[0] != "text/event-stream" {
				t.Fatalf("WriteHeader = %d/%v, want one text/event-stream", spy.headerCalls, spy.headerTypes)
			}
			events := anthropicSSEEvents(t, rec.Body.String())
			anthropicAssertEventNames(t, events,
				"message_start",
				"content_block_start", "content_block_delta", "content_block_stop",
				"error", "message_stop",
			)
			anthropicAssertSequentialBlocks(t, events)
			if got := len(anthropicFindEvents(events, "message_stop")); got != 1 {
				t.Fatalf("message_stop count = %d, want 1", got)
			}
			if got := len(anthropicFindEvents(events, "message_delta")); got != 0 {
				t.Fatalf("message_delta count = %d, want 0 on error", got)
			}
			errData := events[len(events)-2].Data
			errBody, ok := errData["error"].(map[string]any)
			if !ok {
				t.Fatalf("error event data = %v", errData)
			}
			message, _ := errBody["message"].(string)
			if errBody["type"] != tc.wantType || !strings.Contains(message, tc.wantMarker) {
				t.Fatalf("error event = %v, want type %s and marker %q", errBody, tc.wantType, tc.wantMarker)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(rec.Body.String(), secret) {
					t.Fatalf("error stream leaked %q: %s", secret, rec.Body.String())
				}
			}
		})
	}
	t.Run("error after start but before content", func(t *testing.T) {
		svc := &anthropicFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_err_before_content"}); err != nil {
				return err
			}
			return &core.Error{Code: core.CodeRateLimited, Message: "slow down"}
		}}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		events := anthropicSSEEvents(t, w.Body.String())
		anthropicAssertEventNames(t, events, "message_start", "error", "message_stop")
		anthropicAssertSequentialBlocks(t, events)
	})
	t.Run("buffered tool calls are dropped on mid-stream error", func(t *testing.T) {
		svc := &anthropicFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_err_tool"}); err != nil {
				return err
			}
			if err := emit(core.StreamEvent{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "calc"}); err != nil {
				return err
			}
			return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream died"}
		}}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		events := anthropicSSEEvents(t, w.Body.String())
		anthropicAssertEventNames(t, events, "message_start", "error", "message_stop")
		if strings.Contains(w.Body.String(), "tool_use") {
			t.Fatalf("buffered tool_use block must not be emitted on error: %s", w.Body.String())
		}
	})
	t.Run("late error after finish does not emit another closure", func(t *testing.T) {
		svc := &anthropicFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_late_error"}); err != nil {
				return err
			}
			if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "done"}); err != nil {
				return err
			}
			if err := emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop}); err != nil {
				return err
			}
			return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "late failure"}
		}}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		events := anthropicSSEEvents(t, w.Body.String())
		if got := len(anthropicFindEvents(events, "message_stop")); got != 1 {
			t.Fatalf("message_stop count = %d, want 1", got)
		}
		if got := len(anthropicFindEvents(events, "error")); got != 0 {
			t.Fatalf("error event count = %d, want 0 after a finished stream", got)
		}
		anthropicAssertEventNames(t, events,
			"message_start", "content_block_start", "content_block_delta", "content_block_stop",
			"message_delta", "message_stop",
		)
	})
}

var (
	errAnthropicTestWrite = errors.New("injected response write failure")
	errAnthropicTestFlush = errors.New("injected response flush failure")
)

type anthropicFailingWriter struct {
	header      http.Header
	body        bytes.Buffer
	status      int
	headerCalls int
	headerType  string
	writeCalls  int
	failWriteAt int
	flushCalls  int
	failFlushAt int
}

func newAnthropicFailingWriter(failWriteAt, failFlushAt int) *anthropicFailingWriter {
	return &anthropicFailingWriter{
		header:      make(http.Header),
		failWriteAt: failWriteAt,
		failFlushAt: failFlushAt,
	}
}

func (w *anthropicFailingWriter) Header() http.Header { return w.header }

func (w *anthropicFailingWriter) WriteHeader(code int) {
	w.headerCalls++
	w.status = code
	w.headerType = w.header.Get("Content-Type")
}

func (w *anthropicFailingWriter) Write(p []byte) (int, error) {
	w.writeCalls++
	if w.failWriteAt > 0 && w.writeCalls >= w.failWriteAt {
		return 0, errAnthropicTestWrite
	}
	return w.body.Write(p)
}

func (w *anthropicFailingWriter) FlushError() error {
	w.flushCalls++
	if w.failFlushAt > 0 && w.flushCalls >= w.failFlushAt {
		return errAnthropicTestFlush
	}
	return nil
}

func TestAnthropicMessagesClientWriteFailureStopsUpstream(t *testing.T) {
	body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`
	run := func(t *testing.T, writer *anthropicFailingWriter) (sinkErr error) {
		t.Helper()
		attempts, delivered := 0, 0
		svc := &anthropicFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_write"}); err != nil {
				sinkErr = err
				return err
			}
			for i := 0; i < 5; i++ {
				attempts++
				err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: fmt.Sprintf("d%d", i)})
				if err != nil {
					sinkErr = err
					return err
				}
				delivered++
			}
			return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop})
		}}
		NewMessagesHandler(svc, "p").ServeHTTP(writer, anthropicNewRequest(body))
		if svc.chatCalls != 1 {
			t.Fatalf("chatCalls = %d, want 1", svc.chatCalls)
		}
		if attempts != 2 || delivered != 1 {
			t.Fatalf("text delta attempts/delivered = %d/%d, want 2/1 (must stop after sink error)", attempts, delivered)
		}
		if writer.headerCalls != 1 || writer.status != http.StatusOK || writer.headerType != "text/event-stream" {
			t.Fatalf("WriteHeader calls/status/type = %d/%d/%q", writer.headerCalls, writer.status, writer.headerType)
		}
		if got := writer.body.String(); strings.Contains(got, "message_stop") || strings.Contains(got, "event: error") || strings.Contains(got, "event: message_delta") {
			t.Fatalf("body after write failure = %q, want no post-failure frames", got)
		}
		return sinkErr
	}
	t.Run("write failure", func(t *testing.T) {
		writer := newAnthropicFailingWriter(4, 0)
		sinkErr := run(t, writer)
		if !errors.Is(sinkErr, errAnthropicTestWrite) {
			t.Fatalf("EventSink error = %v, want injected write failure", sinkErr)
		}
		if writer.writeCalls != 4 || writer.flushCalls != 3 {
			t.Fatalf("Write/Flush calls = %d/%d, want 4/3", writer.writeCalls, writer.flushCalls)
		}
		got := writer.body.String()
		if !strings.Contains(got, `"text":"d0"`) || strings.Contains(got, "d1") {
			t.Fatalf("body after write failure = %q, want start, block start and d0 only", got)
		}
	})
	t.Run("flush failure", func(t *testing.T) {
		writer := newAnthropicFailingWriter(0, 4)
		sinkErr := run(t, writer)
		if !errors.Is(sinkErr, errAnthropicTestFlush) {
			t.Fatalf("EventSink error = %v, want injected flush failure", sinkErr)
		}
		if writer.writeCalls != 4 || writer.flushCalls != 4 {
			t.Fatalf("Write/Flush calls = %d/%d, want 4/4", writer.writeCalls, writer.flushCalls)
		}
		got := writer.body.String()
		if !strings.Contains(got, `"text":"d0"`) || !strings.Contains(got, `"text":"d1"`) {
			t.Fatalf("body after flush failure = %q, want the two written text frames", got)
		}
	})
	t.Run("start write failure", func(t *testing.T) {
		writer := newAnthropicFailingWriter(1, 0)
		var sinkErr error
		svc := &anthropicFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
			sinkErr = emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_write_start"})
			return sinkErr
		}}
		NewMessagesHandler(svc, "p").ServeHTTP(writer, anthropicNewRequest(body))
		if !errors.Is(sinkErr, errAnthropicTestWrite) {
			t.Fatalf("EventSink error = %v, want injected write failure", sinkErr)
		}
		if writer.writeCalls != 1 || writer.failWriteAt != 1 || writer.headerCalls != 1 {
			t.Fatalf("Write calls/header calls = %d/%d, want 1/1", writer.writeCalls, writer.headerCalls)
		}
		if writer.body.Len() != 0 {
			t.Fatalf("body after failed first frame = %q, want empty", writer.body.String())
		}
	})
}

func TestAnthropicMessagesTransientPreflightFailureRecordsOnceAndDoesNotChat(t *testing.T) {
	for _, stream := range []bool{false, true} {
		stream := stream
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			countErr := &core.Error{Code: core.CodeRateLimited, Message: "count precheck failed"}
			countAttempts := 0
			svc := &anthropicFakeService{
				countTokens: func(context.Context, string, core.ChatRequest) (int, error) {
					countAttempts++
					if countAttempts == 1 {
						return 0, countErr
					}
					// A second preflight would succeed; the handler must never retry it.
					return 5, nil
				},
				chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
					t.Error("CountTokens failure must not call Chat")
					return nil
				},
			}
			body := fmt.Sprintf(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
			rec := httptest.NewRecorder()
			spy := &anthropicHeaderSpy{ResponseRecorder: rec}
			NewMessagesHandler(svc, "p").ServeHTTP(spy, anthropicNewRequest(body))
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429, body=%s", rec.Code, rec.Body.String())
			}
			if spy.headerCalls != 1 || spy.headerTypes[0] != "application/json" {
				t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
			}
			if strings.Contains(rec.Body.String(), "data:") {
				t.Fatalf("CountTokens failure must not start an SSE stream: %s", rec.Body.String())
			}
			detail := anthropicDecodeError(t, rec.Body.Bytes())
			if detail.Type != "rate_limit_error" || detail.Message != "count precheck failed" {
				t.Fatalf("error detail = %+v, want original CountTokens error", detail)
			}
			if svc.chatCalls != 0 || svc.countCalls != 1 || countAttempts != 1 {
				t.Fatalf("chatCalls=%d countCalls=%d countAttempts=%d, want 0/1/1", svc.chatCalls, svc.countCalls, countAttempts)
			}
			if len(svc.parseErrors) != 0 {
				t.Fatalf("CountTokens error must not be recorded as a parse error: %d", len(svc.parseErrors))
			}
			if len(svc.preflightErrors) != 1 {
				t.Fatalf("RecordPreflightError calls = %d, want 1", len(svc.preflightErrors))
			}
			recorded := svc.preflightErrors[0]
			if recorded.providerID != "p" || recorded.protocol != "anthropic" || recorded.requestedModel != "hy3" || recorded.err != countErr {
				t.Fatalf("preflight error record = %+v, want provider/protocol/model and original error", recorded)
			}
		})
	}
}

func TestAnthropicMessagesCountTokensErrorWithoutRecorderOnlyWritesError(t *testing.T) {
	countErr := &core.Error{Code: core.CodeUpstreamUnavailable, Message: "count precheck failed"}
	svc := &anthropicFakeService{
		countTokens: func(context.Context, string, core.ChatRequest) (int, error) {
			return 0, countErr
		},
		chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
			t.Error("CountTokens failure must not call Chat")
			return nil
		},
	}
	handler := NewMessagesHandler(anthropicServiceOnly{Service: svc}, "p")
	w := anthropicPostMessages(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502, body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if strings.Contains(w.Body.String(), "data:") {
		t.Fatalf("CountTokens failure must not start an SSE stream: %s", w.Body.String())
	}
	detail := anthropicDecodeError(t, w.Body.Bytes())
	if detail.Type != "api_error" || detail.Message != "count precheck failed" {
		t.Fatalf("error detail = %+v, want original CountTokens error", detail)
	}
	if svc.chatCalls != 0 || svc.countCalls != 1 {
		t.Fatalf("chatCalls=%d countCalls=%d, want 0/1", svc.chatCalls, svc.countCalls)
	}
	if len(svc.preflightErrors) != 0 || len(svc.parseErrors) != 0 {
		t.Fatalf("no recorder/parse record expected: preflight=%d parse=%d", len(svc.preflightErrors), len(svc.parseErrors))
	}
}

func TestAnthropicCountTokensReadOnlyAndMatchesMessagesInput(t *testing.T) {
	body := `{
		"model":"hy3",
		"system":[{"type":"text","text":"sys one"},{"type":"text","text":"sys two"}],
		"messages":[
			{"role":"user","content":[
				{"type":"text","text":"look"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}},
				{"type":"tool_result","tool_use_id":"call_1","content":[{"type":"text","text":"res-"},{"type":"text","text":"one"}],"is_error":true}
			]},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"hmm","signature":"sig-123"},
				{"type":"text","text":"checking"},
				{"type":"tool_use","id":"call_1","name":"lookup","input":{"q":"x"}}
			]}
		],
		"tools":[{"name":"lookup","description":"look up","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}],
		"tool_choice":{"type":"tool","name":"lookup"},
		"max_tokens":4096,
		"temperature":0.2,
		"top_p":0.9,
		"top_k":5,
		"stop_sequences":["END"],
		"thinking":{"type":"enabled","budget_tokens":1024}
	}`
	svc := &anthropicFakeService{}
	w := anthropicPostCountTokens(t, NewCountTokensHandler(svc, "p"), body)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	resp := anthropicDecodeMap(t, w.Body.Bytes())
	n := anthropicJSONNumber(t, resp["input_tokens"])
	if n <= 0 || n != tokens.CountInput(svc.lastCountReq) {
		t.Fatalf("input_tokens = %d, want tokens.CountInput(req) = %d", n, tokens.CountInput(svc.lastCountReq))
	}
	if svc.chatCalls != 0 || svc.countCalls != 1 {
		t.Fatalf("count_tokens chatCalls/countCalls = %d/%d, want 0/1", svc.chatCalls, svc.countCalls)
	}
	if len(svc.parseErrors) != 0 || len(svc.preflightErrors) != 0 {
		t.Fatalf("count_tokens must never write usage records: parse=%d preflight=%d", len(svc.parseErrors), len(svc.preflightErrors))
	}

	svc2 := &anthropicFakeService{chat: anthropicEmitEvents(
		core.StreamEvent{Kind: core.EventStart, MessageID: "msg_same"},
		core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop},
	)}
	sameBody := strings.TrimSpace(body)
	sameBody = sameBody[:len(sameBody)-1] + `,"stream":false}`
	w2 := anthropicPostMessages(t, NewMessagesHandler(svc2, "p"), sameBody)
	if w2.Code != http.StatusOK {
		t.Fatalf("messages status = %d body=%s", w2.Code, w2.Body.String())
	}
	msgResp := anthropicDecodeMap(t, w2.Body.Bytes())
	usageMap := msgResp["usage"].(map[string]any)
	if got := anthropicJSONNumber(t, usageMap["input_tokens"]); got != n {
		t.Fatalf("messages usage.input_tokens = %d, want count_tokens result %d", got, n)
	}
	if !reflect.DeepEqual(svc.lastCountReq, svc2.lastReq) {
		t.Fatalf("count_tokens request differs from messages Chat request:\ncount=%+v\nchat=%+v", svc.lastCountReq, svc2.lastReq)
	}
}

func TestAnthropicCountTokensParseErrorsNeverRecordAnything(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"malformed JSON", `{"model":"m",`},
		{"missing messages", `{"model":"m"}`},
		{"empty messages", `{"model":"m","messages":[]}`},
		{"null messages", `{"model":"m","messages":null}`},
		{"invalid role", `{"model":"m","messages":[{"role":"system","content":"x"}]}`},
		{"null content", `{"model":"m","messages":[{"role":"user","content":null}]}`},
		{"invalid text block", `{"model":"m","messages":[{"role":"user","content":[{"type":"text"}]}]}`},
		{"malformed tool_choice", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"tool"}}`},
		{"negative max_tokens", `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":-1}`},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &anthropicFakeService{}
			w := anthropicPostCountTokens(t, NewCountTokensHandler(svc, "p"), tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 body=%s", w.Code, w.Body.String())
			}
			if got := w.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}
			detail := anthropicDecodeError(t, w.Body.Bytes())
			if detail.Type != "invalid_request_error" {
				t.Fatalf("error type = %q, want invalid_request_error", detail.Type)
			}
			if svc.chatCalls != 0 || svc.countCalls != 0 {
				t.Fatalf("parse error must not call Chat/CountTokens: chat=%d count=%d", svc.chatCalls, svc.countCalls)
			}
			if len(svc.parseErrors) != 0 || len(svc.preflightErrors) != 0 {
				t.Fatalf("count_tokens parse error must not write usage records: parse=%d preflight=%d", len(svc.parseErrors), len(svc.preflightErrors))
			}
		})
	}
}

func TestAnthropicCountTokensPreflightErrorsNeverRecordAnything(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantType   string
	}{
		{"rate limited", &core.Error{Code: core.CodeRateLimited, Message: "slow down"}, http.StatusTooManyRequests, "rate_limit_error"},
		{"permission", &core.Error{Code: core.CodePermission, Message: "not allowed"}, http.StatusForbidden, "permission_error"},
		{"upstream unavailable", &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream down"}, http.StatusBadGateway, "api_error"},
		{"non-core internal", errors.New("unexpected failure"), http.StatusInternalServerError, "api_error"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &anthropicFakeService{
				countTokens: func(context.Context, string, core.ChatRequest) (int, error) { return 0, tc.err },
				chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
					t.Error("count_tokens preflight failure must not call Chat")
					return nil
				},
			}
			body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`
			w := anthropicPostCountTokens(t, NewCountTokensHandler(svc, "p"), body)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			detail := anthropicDecodeError(t, w.Body.Bytes())
			if detail.Type != tc.wantType {
				t.Fatalf("error type = %q, want %q", detail.Type, tc.wantType)
			}
			if svc.chatCalls != 0 || svc.countCalls != 1 {
				t.Fatalf("chatCalls/countCalls = %d/%d, want 0/1", svc.chatCalls, svc.countCalls)
			}
			if len(svc.parseErrors) != 0 || len(svc.preflightErrors) != 0 {
				t.Fatalf("count_tokens preflight error must not write usage records: parse=%d preflight=%d", len(svc.parseErrors), len(svc.preflightErrors))
			}
		})
	}
}

func TestAnthropicSanitizeErrorMessagePatterns(t *testing.T) {
	unixPaths := []string{
		"/Users/a/x", "/home/b/y", "/tmp/z", "/var/log/w", "/etc/hosts", "/opt/p",
		"/private/q", "/mnt/r", "/Volumes/s", "/Applications/t", "/Library/u",
	}
	unixPathWant := make([]string, len(unixPaths))
	for i := range unixPathWant {
		unixPathWant[i] = "<path>"
	}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"ordinary message unchanged", "invalid request: model is required", "invalid request: model is required"},
		{"bearer token", "upstream Bearer abcDEF123._~+/=- retry", "upstream Bearer *** retry"},
		{"bearer lowercase", "bearer lower-secret", "Bearer ***"},
		{"bearer masked is idempotent", "Bearer ***", "Bearer ***"},
		{"bearer without value", "bearer", "bearer"},
		{"JSON api_key", `{"api_key":"json-secret","n":1}`, `{"api_key":"***","n":1}`},
		{"JSON token", `{"token":"json-token"}`, `{"token":"***"}`},
		{"JSON lookalikes unchanged", `{"max_tokens":10,"api_key_hint":"visible"}`, `{"max_tokens":10,"api_key_hint":"visible"}`},
		{"api key header", "X-API-KEY: header-secret", "X-API-KEY: ***"},
		{"api key header lowercase equals", "x_api_key=header-two", "x_api_key=***"},
		{"api key header masked", "x-api-key: ***", "x-api-key: ***"},
		{"query token", "GET https://example.test/v1?token=query-secret&x=1", "GET https://example.test/v1?token=***&x=1"},
		{"query api_key ampersand", "https://example.test/x?x=1&api_key=q-secret&y=2", "https://example.test/x?x=1&api_key=***&y=2"},
		{"query unrelated param unchanged", "https://example.test/x?max_tokens=10&pages=2", "https://example.test/x?max_tokens=10&pages=2"},
		{"plain token", "token=plain-secret", "token=***"},
		{"plain api_key colon", "api_key: plain-key", "api_key: ***"},
		{"plain secret word colon", "secret: plain-secret", "secret: ***"},
		{"plain lookalikes unchanged", "max_tokens=10 task-force secret sauce", "max_tokens=10 task-force secret sauce"},
		{"sk token", "upstream sk-proj-abcdef1234567890 rejected", "upstream sk-*** rejected"},
		{"sk masked unchanged", "sk-***", "sk-***"},
		{"url userinfo", "https://user:pass@example.test/v1/chat", "https://***@example.test/v1/chat"},
		{"url email-like path unchanged", "https://example.test/v1/a@b", "https://example.test/v1/a@b"},
		{"windows path", `at C:\Users\alice\auth.json done`, "at <path> done"},
		{"unc path", `at \\server\share\file.txt done`, "at <path> done"},
		{"unix paths", "paths " + strings.Join(unixPaths, " "), "paths " + strings.Join(unixPathWant, " ")},
		{"non-path slash paths unchanged", "endpoints /api/v1/chat /usr/local/bin a/b", "endpoints /api/v1/chat /usr/local/bin a/b"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeErrorMessage(tc.in)
			if got != tc.want {
				t.Fatalf("sanitizeErrorMessage(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if again := sanitizeErrorMessage(got); again != got {
				t.Fatalf("sanitizeErrorMessage not idempotent for %q: %q then %q", tc.in, got, again)
			}
		})
	}
}

func TestAnthropicSanitizeErrorMessageTruncation(t *testing.T) {
	ascii := sanitizeErrorMessage(strings.Repeat("a", 300))
	if len(ascii) != 200 || !strings.HasSuffix(ascii, "…") || !utf8.ValidString(ascii) {
		t.Fatalf("ascii truncated length=%d suffix=%q valid=%v", len(ascii), ascii[len(ascii)-3:], utf8.ValidString(ascii))
	}
	if !strings.HasPrefix(ascii, strings.Repeat("a", 197)) {
		t.Fatalf("ascii truncation did not keep the expected prefix")
	}
	multibyte := sanitizeErrorMessage(strings.Repeat("中", 100))
	if len(multibyte) > 200 || !utf8.ValidString(multibyte) || !strings.HasSuffix(multibyte, "…") {
		t.Fatalf("multibyte truncated length=%d valid=%v suffix=%q", len(multibyte), utf8.ValidString(multibyte), multibyte[len(multibyte)-3:])
	}
	if again := sanitizeErrorMessage(multibyte); again != multibyte {
		t.Fatalf("multibyte truncation not idempotent: %q then %q", multibyte, again)
	}
	short := "中文 error"
	if got := sanitizeErrorMessage(short); got != short {
		t.Fatalf("short multibyte message changed: %q", got)
	}
}

func TestAnthropicMessagesParseErrorsRecordOnce(t *testing.T) {
	cases := []struct {
		name               string
		body               string
		wantRequestedModel string
	}{
		{name: "malformed JSON", body: `{"model":"m",`, wantRequestedModel: ""},
		{name: "trailing garbage", body: `{"model":"m","messages":[{"role":"user","content":"hi"}]} trailing`, wantRequestedModel: ""},
		{name: "empty body", body: ``, wantRequestedModel: ""},
		{name: "null body", body: `null`, wantRequestedModel: ""},
		{name: "array body", body: `[]`, wantRequestedModel: ""},
		{name: "missing model", body: `{"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: ""},
		{name: "empty model", body: `{"model":"","messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: ""},
		{name: "numeric model", body: `{"model":5,"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: ""},
		{name: "missing messages", body: `{"model":"m"}`, wantRequestedModel: "m"},
		{name: "null messages", body: `{"model":"m","messages":null}`, wantRequestedModel: "m"},
		{name: "empty messages array", body: `{"model":"m","messages":[]}`, wantRequestedModel: "m"},
		{name: "messages not array", body: `{"model":"m","messages":"hi"}`, wantRequestedModel: "m"},
		{name: "message not object", body: `{"model":"m","messages":["hi"]}`, wantRequestedModel: "m"},
		{name: "message null", body: `{"model":"m","messages":[null]}`, wantRequestedModel: "m"},
		{name: "missing role", body: `{"model":"m","messages":[{"content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "numeric role", body: `{"model":"m","messages":[{"role":5,"content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system role not allowed", body: `{"model":"m","messages":[{"role":"system","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "developer role not allowed", body: `{"model":"m","messages":[{"role":"developer","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "tool role not allowed", body: `{"model":"m","messages":[{"role":"tool","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "missing content", body: `{"model":"m","messages":[{"role":"user"}]}`, wantRequestedModel: "m"},
		{name: "null content", body: `{"model":"m","messages":[{"role":"user","content":null}]}`, wantRequestedModel: "m"},
		{name: "numeric content", body: `{"model":"m","messages":[{"role":"user","content":5}]}`, wantRequestedModel: "m"},
		{name: "object content", body: `{"model":"m","messages":[{"role":"user","content":{}}]}`, wantRequestedModel: "m"},
		{name: "content block not object", body: `{"model":"m","messages":[{"role":"user","content":[1]}]}`, wantRequestedModel: "m"},
		{name: "content block null", body: `{"model":"m","messages":[{"role":"user","content":[null]}]}`, wantRequestedModel: "m"},
		{name: "content block missing type", body: `{"model":"m","messages":[{"role":"user","content":[{"text":"x"}]}]}`, wantRequestedModel: "m"},
		{name: "unknown content block type", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"audio"}]}]}`, wantRequestedModel: "m"},
		{name: "text block missing text", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text"}]}]}`, wantRequestedModel: "m"},
		{name: "text block numeric text", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":5}]}]}`, wantRequestedModel: "m"},
		{name: "text block null text", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":null}]}]}`, wantRequestedModel: "m"},
		{name: "thinking block missing thinking", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","signature":"s"}]}]}`, wantRequestedModel: "m"},
		{name: "thinking block missing signature", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x"}]}]}`, wantRequestedModel: "m"},
		{name: "thinking block numeric thinking", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":5,"signature":"s"}]}]}`, wantRequestedModel: "m"},
		{name: "thinking block numeric signature", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":5}]}]}`, wantRequestedModel: "m"},
		{name: "redacted thinking missing data", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"redacted_thinking"}]}]}`, wantRequestedModel: "m"},
		{name: "redacted thinking numeric data", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":5}]}]}`, wantRequestedModel: "m"},
		{name: "image missing source", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image"}]}]}`, wantRequestedModel: "m"},
		{name: "image source not object", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":"x"}]}]}`, wantRequestedModel: "m"},
		{name: "image source missing type", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"media_type":"image/png","data":"aGVsbG8="}}]}]}`, wantRequestedModel: "m"},
		{name: "image source unknown type", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","url":"https://example.test/a.png"}}]}]}`, wantRequestedModel: "m"},
		{name: "base64 image missing data", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png"}}]}]}`, wantRequestedModel: "m"},
		{name: "base64 image missing media_type", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"aGVsbG8="}}]}]}`, wantRequestedModel: "m"},
		{name: "base64 image numeric data", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":5}}]}]}`, wantRequestedModel: "m"},
		{name: "url image missing url", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url"}}]}]}`, wantRequestedModel: "m"},
		{name: "url image numeric url", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":5}}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use missing id", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","name":"f","input":{}}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use empty id", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"","name":"f","input":{}}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use missing name", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c1","input":{}}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use empty name", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"","input":{}}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use missing input", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f"}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use null input", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f","input":null}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use array input", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f","input":[]}]}]}`, wantRequestedModel: "m"},
		{name: "tool_use string input", body: `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f","input":"x"}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result missing tool_use_id", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","content":"ok"}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result empty tool_use_id", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"","content":"ok"}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result numeric content", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":5}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result non-text block content", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":[{"type":"image","source":{"type":"url","url":"https://example.test/a.png"}}]}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result text block missing text", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text"}]}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result text block numeric text", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text","text":5}]}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result numeric is_error", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"ok","is_error":1}]}]}`, wantRequestedModel: "m"},
		{name: "tool_result string is_error", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"ok","is_error":"true"}]}]}`, wantRequestedModel: "m"},
		{name: "system numeric", body: `{"model":"m","system":5,"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system bool", body: `{"model":"m","system":true,"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system object", body: `{"model":"m","system":{},"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system array of strings", body: `{"model":"m","system":["hi"],"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system block null", body: `{"model":"m","system":[null],"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system block missing type", body: `{"model":"m","system":[{"text":"hi"}],"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system block wrong type", body: `{"model":"m","system":[{"type":"image","text":"hi"}],"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system block missing text", body: `{"model":"m","system":[{"type":"text"}],"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "system block numeric text", body: `{"model":"m","system":[{"type":"text","text":5}],"messages":[{"role":"user","content":"hi"}]}`, wantRequestedModel: "m"},
		{name: "tools not array", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":{}}`, wantRequestedModel: "m"},
		{name: "tool not object", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[1]}`, wantRequestedModel: "m"},
		{name: "tool missing name", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"input_schema":{}}]}`, wantRequestedModel: "m"},
		{name: "tool empty name", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"","input_schema":{}}]}`, wantRequestedModel: "m"},
		{name: "tool numeric name", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":5,"input_schema":{}}]}`, wantRequestedModel: "m"},
		{name: "tool numeric type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","type":5,"input_schema":{}}]}`, wantRequestedModel: "m"},
		{name: "tool unsupported type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","type":"computer_20241022","input_schema":{}}]}`, wantRequestedModel: "m"},
		{name: "tool numeric description", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","description":5,"input_schema":{}}]}`, wantRequestedModel: "m"},
		{name: "tool missing input_schema", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f"}]}`, wantRequestedModel: "m"},
		{name: "tool null input_schema", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":null}]}`, wantRequestedModel: "m"},
		{name: "tool string input_schema", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":"object"}]}`, wantRequestedModel: "m"},
		{name: "tool array input_schema", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":[]}]}`, wantRequestedModel: "m"},
		{name: "tool_choice unknown string", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":"bogus"}`, wantRequestedModel: "m"},
		{name: "tool_choice string required", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":"required"}`, wantRequestedModel: "m"},
		{name: "tool_choice string tool", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":"tool"}`, wantRequestedModel: "m"},
		{name: "tool_choice empty string", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":""}`, wantRequestedModel: "m"},
		{name: "tool_choice empty object", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":{}}`, wantRequestedModel: "m"},
		{name: "tool_choice object unknown type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"bogus"}}`, wantRequestedModel: "m"},
		{name: "tool_choice object type tool missing name", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"tool"}}`, wantRequestedModel: "m"},
		{name: "tool_choice object type tool empty name", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"tool","name":""}}`, wantRequestedModel: "m"},
		{name: "tool_choice object type tool numeric name", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"tool","name":5}}`, wantRequestedModel: "m"},
		{name: "tool_choice object numeric type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":5}}`, wantRequestedModel: "m"},
		{name: "tool_choice bool", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":true}`, wantRequestedModel: "m"},
		{name: "tool_choice number", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":1}`, wantRequestedModel: "m"},
		{name: "tool_choice array", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":[]}`, wantRequestedModel: "m"},
		{name: "max_tokens zero", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":0}`, wantRequestedModel: "m"},
		{name: "max_tokens negative", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":-1}`, wantRequestedModel: "m"},
		{name: "max_tokens fractional", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":1.5}`, wantRequestedModel: "m"},
		{name: "max_tokens string", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":"10"}`, wantRequestedModel: "m"},
		{name: "max_tokens bool", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":true}`, wantRequestedModel: "m"},
		{name: "stream wrong type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":"yes"}`, wantRequestedModel: "m"},
		{name: "temperature wrong type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":"hot"}`, wantRequestedModel: "m"},
		{name: "top_p wrong type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"top_p":"high"}`, wantRequestedModel: "m"},
		{name: "top_k fractional", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"top_k":1.5}`, wantRequestedModel: "m"},
		{name: "stop_sequences wrong type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop_sequences":"END"}`, wantRequestedModel: "m"},
		{name: "stop_sequences numeric element", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop_sequences":[1]}`, wantRequestedModel: "m"},
		{name: "stop_sequences null element", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop_sequences":[null]}`, wantRequestedModel: "m"},
		{name: "thinking not object", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"thinking":"enabled"}`, wantRequestedModel: "m"},
		{name: "thinking array", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"thinking":[]}`, wantRequestedModel: "m"},
		{name: "thinking numeric type", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"thinking":{"type":5,"budget_tokens":1024}}`, wantRequestedModel: "m"},
		{name: "thinking numeric budget", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":"many"}}`, wantRequestedModel: "m"},
		{name: "thinking fractional budget", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":1.5}}`, wantRequestedModel: "m"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &anthropicFakeService{}
			rec := httptest.NewRecorder()
			spy := &anthropicHeaderSpy{ResponseRecorder: rec}
			NewMessagesHandler(svc, "p").ServeHTTP(spy, anthropicNewRequest(tc.body))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400, body=%s", rec.Code, rec.Body.String())
			}
			if spy.headerCalls != 1 || len(spy.headerTypes) != 1 || spy.headerTypes[0] != "application/json" {
				t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
			}
			detail := anthropicDecodeError(t, rec.Body.Bytes())
			if detail.Type != "invalid_request_error" {
				t.Fatalf("error type = %q, want invalid_request_error (%s)", detail.Type, detail.Message)
			}
			if svc.chatCalls != 0 || svc.countCalls != 0 {
				t.Fatalf("parse error must not call Chat/CountTokens: chat=%d count=%d", svc.chatCalls, svc.countCalls)
			}
			if len(svc.preflightErrors) != 0 {
				t.Fatalf("parse error must not call RecordPreflightError: %d", len(svc.preflightErrors))
			}
			if len(svc.parseErrors) != 1 {
				t.Fatalf("RecordParseError calls = %d, want 1", len(svc.parseErrors))
			}
			recorded := svc.parseErrors[0]
			if recorded.providerID != "p" || recorded.protocol != "anthropic" || recorded.requestedModel != tc.wantRequestedModel {
				t.Fatalf("parse error record = %+v, want provider=p protocol=anthropic requestedModel=%q", recorded, tc.wantRequestedModel)
			}
			var ce *core.Error
			if !errors.As(recorded.err, &ce) || ce.Code != core.CodeInvalidRequest {
				t.Fatalf("recorded error = %T %v, want *core.Error invalid_request", recorded.err, recorded.err)
			}
		})
	}
}

const anthropicValidBaseFields = `"model":"m","messages":[{"role":"user","content":"hi"}]`

func anthropicBodyWithExtra(extra string) string {
	if extra == "" {
		return "{" + anthropicValidBaseFields + "}"
	}
	return "{" + anthropicValidBaseFields + "," + extra + "}"
}

func anthropicTestParse(t *testing.T, body string) (core.ChatRequest, bool, string, error) {
	t.Helper()
	return parseRequest(anthropicNewRequest(body))
}

func TestAnthropicParseRequestScalarsAndLimits(t *testing.T) {
	t.Run("max_tokens", func(t *testing.T) {
		for _, tc := range []struct {
			extra     string
			wantNil   bool
			wantValue int
		}{
			{"", true, 0},
			{`"max_tokens":null`, true, 0},
			{`"max_tokens":1`, false, 1},
			{`"max_tokens":4096`, false, 4096},
		} {
			req, _, _, err := anthropicTestParse(t, anthropicBodyWithExtra(tc.extra))
			if err != nil {
				t.Fatalf("parse %s: %v", tc.extra, err)
			}
			if tc.wantNil {
				if req.MaxTokens != nil {
					t.Fatalf("%s: max_tokens = %d, want nil", tc.extra, *req.MaxTokens)
				}
			} else if req.MaxTokens == nil || *req.MaxTokens != tc.wantValue {
				t.Fatalf("%s: max_tokens = %v, want %d", tc.extra, req.MaxTokens, tc.wantValue)
			}
		}
	})
	t.Run("other scalar fields pass through", func(t *testing.T) {
		req, stream, model, err := anthropicTestParse(t, anthropicBodyWithExtra(`"max_tokens":10,"temperature":0.25,"top_p":0.75,"top_k":7,"stream":true,"stop_sequences":["END","STOP"]`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if !stream || model != "m" {
			t.Fatalf("stream/model = %v/%q, want true/m", stream, model)
		}
		if req.Temperature == nil || *req.Temperature != 0.25 || req.TopP == nil || *req.TopP != 0.75 || req.TopK == nil || *req.TopK != 7 {
			t.Fatalf("temperature/top_p/top_k = %v/%v/%v", req.Temperature, req.TopP, req.TopK)
		}
		if !reflect.DeepEqual(req.Stop, []string{"END", "STOP"}) {
			t.Fatalf("stop = %#v", req.Stop)
		}
	})
	t.Run("stop_sequences count and empties are left for the gateway", func(t *testing.T) {
		req, _, _, err := anthropicTestParse(t, anthropicBodyWithExtra(`"stop_sequences":["","a","b","c","d"]`))
		if err != nil {
			t.Fatalf("parse must not enforce gateway stop rules: %v", err)
		}
		if !reflect.DeepEqual(req.Stop, []string{"", "a", "b", "c", "d"}) {
			t.Fatalf("stop = %#v", req.Stop)
		}
	})
}

func TestAnthropicParseRequestThinking(t *testing.T) {
	cases := []struct {
		name          string
		extra         string
		wantBudget    int
		wantReasoning bool
	}{
		{"absent", "", 0, false},
		{"null", `"thinking":null`, 0, false},
		{"enabled with budget", `"thinking":{"type":"enabled","budget_tokens":1024}`, 1024, true},
		{"enabled with one token", `"thinking":{"type":"enabled","budget_tokens":1}`, 1, true},
		{"disabled ignores budget", `"thinking":{"type":"disabled","budget_tokens":4096}`, 0, false},
		{"missing type does not enable", `"thinking":{"budget_tokens":4096}`, 0, false},
		{"empty object does not enable", `"thinking":{}`, 0, false},
		{"enabled with zero budget does not enable", `"thinking":{"type":"enabled","budget_tokens":0}`, 0, false},
		{"enabled with missing budget does not enable", `"thinking":{"type":"enabled"}`, 0, false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			req, _, _, err := anthropicTestParse(t, anthropicBodyWithExtra(tc.extra))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if tc.wantReasoning {
				if req.Reasoning == nil || req.Reasoning.BudgetTokens != tc.wantBudget {
					t.Fatalf("reasoning = %+v, want budget %d", req.Reasoning, tc.wantBudget)
				}
			} else if req.Reasoning != nil {
				t.Fatalf("reasoning = %+v, want nil", req.Reasoning)
			}
			// The handler must not normalize temperature; gateway does that.
			if req.Temperature != nil {
				t.Fatalf("temperature = %v, want nil from parse", *req.Temperature)
			}
		})
	}
}

func TestAnthropicRejectsNegativeThinkingBudget(t *testing.T) {
	_, _, _, err := anthropicTestParse(t, anthropicBodyWithExtra(`"thinking":{"type":"enabled","budget_tokens":-5}`))
	if err == nil || !strings.Contains(err.Error(), "budget_tokens") {
		t.Fatalf("negative budget error = %v, want budget_tokens rejection", err)
	}
}

func TestAnthropicParseRequestToolChoiceVariants(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    *core.ToolChoice
		wantErr bool
	}{
		{name: "absent", raw: "", want: nil},
		{name: "null", raw: "null", want: nil},
		{name: "string auto", raw: `"auto"`, want: &core.ToolChoice{Mode: core.ToolChoiceAuto}},
		{name: "string any", raw: `"any"`, want: &core.ToolChoice{Mode: core.ToolChoiceRequired}},
		{name: "string none", raw: `"none"`, want: &core.ToolChoice{Mode: core.ToolChoiceNone}},
		{name: "object auto", raw: `{"type":"auto"}`, want: &core.ToolChoice{Mode: core.ToolChoiceAuto}},
		{name: "object any", raw: `{"type":"any"}`, want: &core.ToolChoice{Mode: core.ToolChoiceRequired}},
		{name: "object none", raw: `{"type":"none"}`, want: &core.ToolChoice{Mode: core.ToolChoiceNone}},
		{name: "object tool", raw: `{"type":"tool","name":"calc"}`, want: &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "calc"}},
		{name: "object with ignored extra field", raw: `{"type":"auto","disable_parallel_tool_use":true}`, want: &core.ToolChoice{Mode: core.ToolChoiceAuto}},
		{name: "string required", raw: `"required"`, wantErr: true},
		{name: "string tool", raw: `"tool"`, wantErr: true},
		{name: "string bogus", raw: `"bogus"`, wantErr: true},
		{name: "string empty", raw: `""`, wantErr: true},
		{name: "object empty", raw: `{}`, wantErr: true},
		{name: "object bogus type", raw: `{"type":"bogus"}`, wantErr: true},
		{name: "object tool missing name", raw: `{"type":"tool"}`, wantErr: true},
		{name: "object tool empty name", raw: `{"type":"tool","name":""}`, wantErr: true},
		{name: "object tool numeric name", raw: `{"type":"tool","name":5}`, wantErr: true},
		{name: "object numeric type", raw: `{"type":5}`, wantErr: true},
		{name: "bool", raw: `true`, wantErr: true},
		{name: "number", raw: `1`, wantErr: true},
		{name: "array", raw: `[]`, wantErr: true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			req, _, _, err := anthropicTestParse(t, anthropicBodyWithExtra(func() string {
				if tc.raw == "" {
					return ""
				}
				return `"tool_choice":` + tc.raw
			}()))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("tool_choice %s accepted, want invalid", tc.raw)
				}
				var ce *core.Error
				if !errors.As(err, &ce) || ce.Code != core.CodeInvalidRequest {
					t.Fatalf("error = %T %v, want invalid_request", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if !reflect.DeepEqual(req.ToolChoice, tc.want) {
				t.Fatalf("tool_choice = %+v, want %+v", req.ToolChoice, tc.want)
			}
		})
	}
}

func TestAnthropicParseRequestSystemAndToolsAccepted(t *testing.T) {
	t.Run("system string", func(t *testing.T) {
		req, _, _, err := anthropicTestParse(t, `{"model":"m","system":"be helpful","messages":[{"role":"user","content":"hi"}]}`)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(req.Messages) != 2 || req.Messages[0].Role != core.RoleSystem {
			t.Fatalf("messages = %+v", req.Messages)
		}
		want := []core.Part{{Type: core.PartText, Text: "be helpful"}}
		if !reflect.DeepEqual(req.Messages[0].Parts, want) {
			t.Fatalf("system parts = %+v", req.Messages[0].Parts)
		}
	})
	t.Run("system blocks keep order and drop cache_control", func(t *testing.T) {
		req, _, _, err := anthropicTestParse(t, `{"model":"m","system":[{"type":"text","text":"first","cache_control":{"type":"ephemeral"}},{"type":"text","text":"second"}],"messages":[{"role":"user","content":"hi"}]}`)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		want := []core.Part{{Type: core.PartText, Text: "first"}, {Type: core.PartText, Text: "second"}}
		if len(req.Messages) != 2 || req.Messages[0].Role != core.RoleSystem || !reflect.DeepEqual(req.Messages[0].Parts, want) {
			t.Fatalf("system message = %+v", req.Messages)
		}
	})
	t.Run("system null and empty array are unset", func(t *testing.T) {
		for _, body := range []string{
			`{"model":"m","system":null,"messages":[{"role":"user","content":"hi"}]}`,
			`{"model":"m","system":[],"messages":[{"role":"user","content":"hi"}]}`,
		} {
			req, _, _, err := anthropicTestParse(t, body)
			if err != nil {
				t.Fatalf("parse %s: %v", body, err)
			}
			if len(req.Messages) != 1 || req.Messages[0].Role != core.RoleUser {
				t.Fatalf("%s: messages = %+v", body, req.Messages)
			}
		}
	})
	t.Run("tools with optional type and description", func(t *testing.T) {
		body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[
			{"name":"plain","description":"desc","input_schema":{"type":"object","properties":{"x":{"type":"string"}}}},
			{"name":"custom","type":"custom","input_schema":{}},
			{"name":"function","type":"function","description":null,"input_schema":{"type":"object"}}
		]}`
		req, _, _, err := anthropicTestParse(t, body)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(req.Tools) != 3 {
			t.Fatalf("tools = %+v", req.Tools)
		}
		if req.Tools[0].Name != "plain" || req.Tools[0].Description != "desc" || !json.Valid(req.Tools[0].Schema) {
			t.Fatalf("tool[0] = %+v", req.Tools[0])
		}
		if req.Tools[1].Name != "custom" || req.Tools[1].Description != "" || string(req.Tools[1].Schema) != "{}" {
			t.Fatalf("tool[1] = %+v", req.Tools[1])
		}
		if req.Tools[2].Name != "function" || req.Tools[2].Description != "" {
			t.Fatalf("tool[2] = %+v", req.Tools[2])
		}
	})
}

func TestAnthropicParseRequestContentNormalization(t *testing.T) {
	body := `{
		"model":"claude-alias",
		"system":[{"type":"text","text":"sys-a"},{"type":"text","text":"sys-b"}],
		"messages":[
			{"role":"user","content":"hello","unknown_message_field":"ignored"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"deep thought","signature":"sig+/=原样"},
				{"type":"redacted_thinking","data":"opaque-data"},
				{"type":"text","text":"answer"},
				{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"q":"中文","n":1,"nested":{"a":true}}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"part-1"},{"type":"text","text":"part-2"}],"is_error":true},
				{"type":"text","text":"after"},
				{"type":"tool_result","tool_use_id":"toolu_2","content":"plain result"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}},
				{"type":"image","source":{"type":"url","url":"https://example.test/a.png","media_type":"image/webp"}}
			]}
		]
	}`
	req, _, model, err := anthropicTestParse(t, body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if model != "claude-alias" || req.Model != "claude-alias" {
		t.Fatalf("model = %q/%q", req.Model, model)
	}
	if len(req.Messages) != 4 {
		t.Fatalf("messages = %d, want 4: %+v", len(req.Messages), req.Messages)
	}
	if req.Messages[0].Role != core.RoleSystem || len(req.Messages[0].Parts) != 2 || req.Messages[0].Parts[1].Text != "sys-b" {
		t.Fatalf("system message = %+v", req.Messages[0])
	}
	if req.Messages[1].Role != core.RoleUser || len(req.Messages[1].Parts) != 1 || req.Messages[1].Parts[0].Text != "hello" {
		t.Fatalf("user message = %+v", req.Messages[1])
	}
	assistant := req.Messages[2]
	if assistant.Role != core.RoleAssistant || len(assistant.Parts) != 4 {
		t.Fatalf("assistant message = %+v", assistant)
	}
	think := assistant.Parts[0]
	if think.Type != core.PartThinking || think.Text != "deep thought" || think.Thinking == nil || think.Thinking.Redacted || think.Thinking.Signature != "sig+/=原样" {
		t.Fatalf("thinking part = %+v", think)
	}
	redacted := assistant.Parts[1]
	if redacted.Type != core.PartThinking || redacted.Text != "" || redacted.Thinking == nil || !redacted.Thinking.Redacted || redacted.Thinking.Signature != "" || redacted.Thinking.Data != "opaque-data" {
		t.Fatalf("redacted thinking part = %+v", redacted)
	}
	if txt := assistant.Parts[2]; txt.Type != core.PartText || txt.Text != "answer" {
		t.Fatalf("assistant text part = %+v", txt)
	}
	call := assistant.Parts[3]
	if call.Type != core.PartToolCall || call.ToolCall == nil || call.ToolCall.ID != "toolu_1" || call.ToolCall.Name != "lookup" {
		t.Fatalf("tool_use part = %+v", call)
	}
	var args map[string]any
	if err := json.Unmarshal(call.ToolCall.Arguments, &args); err != nil {
		t.Fatalf("tool_use arguments are not valid JSON: %v: %s", err, call.ToolCall.Arguments)
	}
	if args["q"] != "中文" || args["n"] != float64(1) {
		t.Fatalf("tool_use arguments = %v", args)
	}
	nested, ok := args["nested"].(map[string]any)
	if !ok || nested["a"] != true {
		t.Fatalf("tool_use nested arguments = %v", args["nested"])
	}

	toolMessage := req.Messages[3]
	if toolMessage.Role != core.RoleUser || len(toolMessage.Parts) != 5 {
		t.Fatalf("tool result message = %+v", toolMessage)
	}
	if p := toolMessage.Parts[0]; p.Type != core.PartToolResult || p.ToolResult == nil || p.ToolResult.CallID != "toolu_1" || p.ToolResult.Content != "part-1part-2" || !p.ToolResult.IsError {
		t.Fatalf("first tool_result = %+v", p)
	}
	if p := toolMessage.Parts[1]; p.Type != core.PartText || p.Text != "after" {
		t.Fatalf("text between tool results = %+v", p)
	}
	if p := toolMessage.Parts[2]; p.Type != core.PartToolResult || p.ToolResult == nil || p.ToolResult.CallID != "toolu_2" || p.ToolResult.Content != "plain result" || p.ToolResult.IsError {
		t.Fatalf("second tool_result = %+v", p)
	}
	if p := toolMessage.Parts[3]; p.Type != core.PartImage || p.Image == nil || p.Image.URL != "data:image/png;base64,aGVsbG8=" || p.Image.MediaType != "image/png" {
		t.Fatalf("base64 image part = %+v", p)
	}
	if p := toolMessage.Parts[4]; p.Type != core.PartImage || p.Image == nil || p.Image.URL != "https://example.test/a.png" || p.Image.MediaType != "image/webp" {
		t.Fatalf("url image part = %+v", p)
	}
}

func TestAnthropicParseRequestAcceptsEmptyContent(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","messages":[{"role":"user","content":""}]}`,
		`{"model":"m","messages":[{"role":"user","content":[]}]}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
	} {
		if _, _, _, err := anthropicTestParse(t, body); err != nil {
			t.Fatalf("parse %s: %v", body, err)
		}
	}
}

// Anthropic 的 tool_result.content 可省略/为 null（空结果）；OpenAI 入站同样按空串处理。
func TestAnthropicParseRequestToolResultContentOptional(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1"}]}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":null}]}]}`,
	} {
		req, _, _, err := anthropicTestParse(t, body)
		if err != nil {
			t.Fatalf("parse %s: %v", body, err)
		}
		if len(req.Messages) != 1 || len(req.Messages[0].Parts) != 1 {
			t.Fatalf("messages = %+v", req.Messages)
		}
		part := req.Messages[0].Parts[0]
		if part.Type != core.PartToolResult || part.ToolResult == nil {
			t.Fatalf("part = %+v, want tool_result", part)
		}
		if part.ToolResult.CallID != "t1" || part.ToolResult.Content != "" || part.ToolResult.IsError {
			t.Fatalf("tool_result = %+v, want call t1 with empty content and is_error=false", part.ToolResult)
		}
	}
}

// 非对象请求体给出稳定的错误消息，不能把内部匿名结构体类型/字段 tag 暴露出去。
func TestAnthropicParseRequestNonObjectBodyErrorIsStable(t *testing.T) {
	for _, body := range []string{`[]`, `null`, `"text"`, `5`, `true`} {
		_, _, _, err := anthropicTestParse(t, body)
		if err == nil {
			t.Fatalf("parse %s: want error", body)
		}
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeInvalidRequest {
			t.Fatalf("parse %s: error = %T %v, want invalid_request", body, err, err)
		}
		if ce.Message != "request body must be a JSON object" {
			t.Fatalf("parse %s: message = %q", body, ce.Message)
		}
	}
}

func TestAnthropicParseRequestLogsUnknownFieldNamesOnly(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	body := `{"model":"m","messages":[{"role":"user","content":"hi","leak_msg_field":"MSG_SECRET_VALUE"}],"leak_top_field":"TOP_SECRET_VALUE"}`
	if _, _, _, err := anthropicTestParse(t, body); err != nil {
		t.Fatalf("parse: %v", err)
	}
	logged := buf.String()
	if !strings.Contains(logged, "leak_top_field") || !strings.Contains(logged, "leak_msg_field") {
		t.Fatalf("unknown field names were not logged at debug level: %q", logged)
	}
	if strings.Contains(logged, "TOP_SECRET_VALUE") || strings.Contains(logged, "MSG_SECRET_VALUE") {
		t.Fatalf("debug log leaked unknown field values: %q", logged)
	}
	if strings.Contains(logged, "field=model") || strings.Contains(logged, "field=content") {
		t.Fatalf("known fields must not be logged as unknown: %q", logged)
	}
}

type anthropicGatewayProvider struct {
	meta        core.Meta
	cat         core.Catalog
	models      func(ctx context.Context) (core.Catalog, error)
	modelsCalls int
	chat        func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error
	chatCalls   int
}

func (p *anthropicGatewayProvider) Meta() core.Meta { return p.meta }

func (p *anthropicGatewayProvider) Status(context.Context) core.Status { return core.Status{} }

func (p *anthropicGatewayProvider) Models(ctx context.Context) (core.Catalog, error) {
	p.modelsCalls++
	if p.models != nil {
		return p.models(ctx)
	}
	return p.cat, nil
}

func (p *anthropicGatewayProvider) Chat(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
	p.chatCalls++
	if p.chat != nil {
		return p.chat(ctx, req, emit)
	}
	return nil
}

func (p *anthropicGatewayProvider) Close() error { return nil }

func anthropicNewGatewayService(t *testing.T, provider core.Provider) (*gateway.Service, *usage.Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := usage.Open(dir, 90)
	if err != nil {
		t.Fatalf("usage.Open: %v", err)
	}
	cfg, err := gateway.LoadConfig(dir)
	if err != nil {
		t.Fatalf("gateway.LoadConfig: %v", err)
	}
	if err := cfg.Update(func(c *gateway.Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		return nil
	}); err != nil {
		t.Fatalf("configure provider: %v", err)
	}
	return gateway.NewService(cfg, store, map[string]core.Provider{"p": provider}), store
}

func anthropicGatewayCatalog() core.Catalog {
	return core.Catalog{Models: []core.Model{{
		ID:           "m1",
		Name:         "M1",
		MaxOutput:    4096,
		Capabilities: core.ModelCapabilities{Images: true, Tools: true, Reasoning: true, Efforts: []string{"low", "high"}},
	}}}
}

func anthropicGatewayProviderEmitEvents(events ...core.StreamEvent) func(context.Context, core.ChatRequest, core.EventSink) error {
	return func(_ context.Context, _ core.ChatRequest, emit core.EventSink) error {
		for _, e := range events {
			if err := emit(e); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestAnthropicGatewayAccounting(t *testing.T) {
	cat := anthropicGatewayCatalog()

	t.Run("preflight model failure records exactly one error", func(t *testing.T) {
		for _, stream := range []bool{false, true} {
			stream := stream
			t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
				provider := &anthropicGatewayProvider{meta: core.Meta{ID: "p", Name: "P"}, cat: cat}
				gw, store := anthropicNewGatewayService(t, provider)
				handler := NewMessagesHandler(gw, "p")
				body := fmt.Sprintf(`{"model":"missing","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
				w := anthropicPostMessages(t, handler, body)
				if w.Code != http.StatusNotFound {
					t.Fatalf("status = %d, want 404, body=%s", w.Code, w.Body.String())
				}
				detail := anthropicDecodeError(t, w.Body.Bytes())
				if detail.Type != "not_found_error" {
					t.Fatalf("error detail = %+v", detail)
				}
				if provider.chatCalls != 0 {
					t.Fatalf("precheck failure reached provider.Chat %d times", provider.chatCalls)
				}
				records := store.Records()
				if len(records) != 1 {
					t.Fatalf("usage records = %d, want exactly 1: %+v", len(records), records)
				}
				rec := records[0]
				if rec.Provider != "p" || rec.Protocol != "anthropic" || rec.RequestedModel != "missing" || rec.Model != "" {
					t.Fatalf("record identity = %+v", rec)
				}
				if rec.InputTokens != 0 || rec.OutputTokens != 0 || rec.Counter != "heuristic-v1" {
					t.Fatalf("record tokens/counter = %+v", rec)
				}
				if rec.Stream != stream || rec.Status != "error" || rec.ErrorCode != string(core.CodeNotFound) || rec.HTTPStatus != http.StatusNotFound || rec.ErrorSummary == "" {
					t.Fatalf("record status = %+v", rec)
				}
			})
		}
	})

	t.Run("preflight failure neither retries Models nor reaches Chat", func(t *testing.T) {
		cases := []struct {
			name       string
			modelErr   error
			wantStatus int
			wantType   string
			wantCode   string
		}{
			{
				name:       "core error",
				modelErr:   &core.Error{Code: core.CodeUpstreamUnavailable, Message: "models temporarily unavailable"},
				wantStatus: http.StatusBadGateway,
				wantType:   "api_error",
				wantCode:   string(core.CodeUpstreamUnavailable),
			},
			{
				name:       "non-core error is internal",
				modelErr:   errors.New("models temporarily unavailable"),
				wantStatus: http.StatusInternalServerError,
				wantType:   "api_error",
				wantCode:   string(core.CodeInternal),
			},
		}
		for _, tc := range cases {
			tc := tc
			for _, stream := range []bool{false, true} {
				stream := stream
				t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
					provider := &anthropicGatewayProvider{meta: core.Meta{ID: "p", Name: "P"}, cat: cat}
					provider.models = func(context.Context) (core.Catalog, error) {
						if provider.modelsCalls == 1 {
							// The second call would succeed: a retry would reach provider.Chat.
							return core.Catalog{}, tc.modelErr
						}
						return cat, nil
					}
					gw, store := anthropicNewGatewayService(t, provider)
					handler := NewMessagesHandler(gw, "p")
					body := fmt.Sprintf(`{"model":"m1","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
					w := anthropicPostMessages(t, handler, body)
					if w.Code != tc.wantStatus {
						t.Fatalf("status = %d, want %d, body=%s", w.Code, tc.wantStatus, w.Body.String())
					}
					if got := w.Header().Get("Content-Type"); got != "application/json" {
						t.Fatalf("Content-Type = %q, want application/json", got)
					}
					detail := anthropicDecodeError(t, w.Body.Bytes())
					if detail.Type != tc.wantType || detail.Message != "models temporarily unavailable" {
						t.Fatalf("error detail = %+v, want type=%s and CountTokens message", detail, tc.wantType)
					}
					if provider.modelsCalls != 1 {
						t.Fatalf("provider.Models calls = %d, want 1 (no re-preflight)", provider.modelsCalls)
					}
					if provider.chatCalls != 0 {
						t.Fatalf("CountTokens preflight failure reached provider.Chat %d times", provider.chatCalls)
					}
					records := store.Records()
					if len(records) != 1 {
						t.Fatalf("usage records = %d, want exactly 1: %+v", len(records), records)
					}
					rec := records[0]
					if rec.Provider != "p" || rec.Protocol != "anthropic" || rec.RequestedModel != "m1" || rec.Model != "" {
						t.Fatalf("record identity = %+v", rec)
					}
					if rec.InputTokens != 0 || rec.OutputTokens != 0 || rec.Counter != "heuristic-v1" {
						t.Fatalf("record tokens/counter = %+v", rec)
					}
					if rec.Stream != stream || rec.Status != "error" || rec.ErrorCode != tc.wantCode || rec.HTTPStatus != tc.wantStatus || rec.ErrorSummary == "" {
						t.Fatalf("record status = %+v", rec)
					}
				})
			}
		}
	})

	t.Run("successful request records exactly one ok record", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "gw-id", Model: "m1"},
			{Kind: core.EventTextDelta, Text: "hello"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
		}
		wantInput := tokens.CountInput(core.ChatRequest{Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}}})
		for _, stream := range []bool{false, true} {
			stream := stream
			t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
				provider := &anthropicGatewayProvider{
					meta: core.Meta{ID: "p", Name: "P"},
					cat:  cat,
					chat: anthropicGatewayProviderEmitEvents(events...),
				}
				gw, store := anthropicNewGatewayService(t, provider)
				handler := NewMessagesHandler(gw, "p")
				body := fmt.Sprintf(`{"model":"m1","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
				w := anthropicPostMessages(t, handler, body)
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
				}
				if stream {
					streamEvents := anthropicSSEEvents(t, w.Body.String())
					start := streamEvents[0].Data["message"].(map[string]any)
					if start["id"] != "gw-id" || start["model"] != "m1" {
						t.Fatalf("message_start = %v", start)
					}
					if got := anthropicJSONNumber(t, start["usage"].(map[string]any)["input_tokens"]); got != wantInput {
						t.Fatalf("message_start input_tokens = %d, want %d", got, wantInput)
					}
					msgDelta := streamEvents[len(streamEvents)-2].Data
					if got := anthropicJSONNumber(t, msgDelta["usage"].(map[string]any)["output_tokens"]); got != tokens.CountOutput(events) || got == 0 {
						t.Fatalf("message_delta output_tokens = %d, want %d", got, tokens.CountOutput(events))
					}
				} else {
					resp := anthropicDecodeMap(t, w.Body.Bytes())
					content := resp["content"].([]any)
					if len(content) != 1 || content[0].(map[string]any)["text"] != "hello" {
						t.Fatalf("content = %#v", content)
					}
					usageMap := resp["usage"].(map[string]any)
					if got := anthropicJSONNumber(t, usageMap["input_tokens"]); got != wantInput {
						t.Fatalf("response input_tokens = %d, want %d", got, wantInput)
					}
					if got := anthropicJSONNumber(t, usageMap["output_tokens"]); got != tokens.CountOutput(events) {
						t.Fatalf("response output_tokens = %d, want %d", got, tokens.CountOutput(events))
					}
				}
				if provider.chatCalls != 1 {
					t.Fatalf("provider chat calls = %d, want 1", provider.chatCalls)
				}
				records := store.Records()
				if len(records) != 1 {
					t.Fatalf("usage records = %d, want exactly 1: %+v", len(records), records)
				}
				rec := records[0]
				if rec.Provider != "p" || rec.Protocol != "anthropic" || rec.RequestedModel != "m1" || rec.Model != "m1" {
					t.Fatalf("record identity = %+v", rec)
				}
				if rec.InputTokens != wantInput {
					t.Fatalf("input tokens = %d, want %d", rec.InputTokens, wantInput)
				}
				if rec.OutputTokens != tokens.CountOutput(events) || rec.OutputTokens == 0 {
					t.Fatalf("output tokens = %d, want %d", rec.OutputTokens, tokens.CountOutput(events))
				}
				if rec.Counter != "heuristic-v1" || rec.Stream != stream || rec.Status != "ok" || rec.ErrorCode != "" || rec.HTTPStatus != http.StatusOK {
					t.Fatalf("record status = %+v", rec)
				}
			})
		}
	})

	t.Run("parse error records exactly one zero-token record", func(t *testing.T) {
		provider := &anthropicGatewayProvider{meta: core.Meta{ID: "p", Name: "P"}, cat: cat}
		gw, store := anthropicNewGatewayService(t, provider)
		handler := NewMessagesHandler(gw, "p")
		w := anthropicPostMessages(t, handler, `{"model":"m1","stream":false}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400, body=%s", w.Code, w.Body.String())
		}
		detail := anthropicDecodeError(t, w.Body.Bytes())
		if detail.Type != "invalid_request_error" {
			t.Fatalf("error detail = %+v", detail)
		}
		if provider.chatCalls != 0 || provider.modelsCalls != 0 {
			t.Fatalf("parse error reached provider: chat=%d models=%d", provider.chatCalls, provider.modelsCalls)
		}
		records := store.Records()
		if len(records) != 1 {
			t.Fatalf("usage records = %d, want exactly 1: %+v", len(records), records)
		}
		rec := records[0]
		if rec.Provider != "p" || rec.Protocol != "anthropic" || rec.RequestedModel != "m1" || rec.Model != "" {
			t.Fatalf("record identity = %+v", rec)
		}
		if rec.InputTokens != 0 || rec.OutputTokens != 0 || rec.Status != "error" || rec.ErrorCode != string(core.CodeInvalidRequest) || rec.HTTPStatus != http.StatusBadRequest || rec.ErrorSummary == "" {
			t.Fatalf("record status = %+v", rec)
		}
	})

	t.Run("count_tokens success and failures never write usage", func(t *testing.T) {
		t.Run("success", func(t *testing.T) {
			provider := &anthropicGatewayProvider{meta: core.Meta{ID: "p", Name: "P"}, cat: cat}
			gw, store := anthropicNewGatewayService(t, provider)
			handler := NewCountTokensHandler(gw, "p")
			w := anthropicPostCountTokens(t, handler, `{"model":"m1","messages":[{"role":"user","content":"hi"}]}`)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
			}
			n := anthropicJSONNumber(t, anthropicDecodeMap(t, w.Body.Bytes())["input_tokens"])
			if n <= 0 || n != tokens.CountInput(core.ChatRequest{Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}}}) {
				t.Fatalf("input_tokens = %d, want heuristic input count", n)
			}
			if provider.chatCalls != 0 {
				t.Fatalf("count_tokens called provider.Chat %d times", provider.chatCalls)
			}
			if records := store.Records(); len(records) != 0 {
				t.Fatalf("count_tokens success wrote %d usage records: %+v", len(records), records)
			}
		})
		t.Run("parse failure", func(t *testing.T) {
			provider := &anthropicGatewayProvider{meta: core.Meta{ID: "p", Name: "P"}, cat: cat}
			gw, store := anthropicNewGatewayService(t, provider)
			handler := NewCountTokensHandler(gw, "p")
			w := anthropicPostCountTokens(t, handler, `{"model":"m1","messages":[]}`)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400, body=%s", w.Code, w.Body.String())
			}
			if detail := anthropicDecodeError(t, w.Body.Bytes()); detail.Type != "invalid_request_error" {
				t.Fatalf("error detail = %+v", detail)
			}
			if provider.chatCalls != 0 || provider.modelsCalls != 0 {
				t.Fatalf("count_tokens parse error reached provider: chat=%d models=%d", provider.chatCalls, provider.modelsCalls)
			}
			if records := store.Records(); len(records) != 0 {
				t.Fatalf("count_tokens parse error wrote %d usage records: %+v", len(records), records)
			}
		})
		t.Run("preflight failure", func(t *testing.T) {
			provider := &anthropicGatewayProvider{meta: core.Meta{ID: "p", Name: "P"}, cat: cat}
			gw, store := anthropicNewGatewayService(t, provider)
			handler := NewCountTokensHandler(gw, "p")
			w := anthropicPostCountTokens(t, handler, `{"model":"missing","messages":[{"role":"user","content":"hi"}]}`)
			if w.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404, body=%s", w.Code, w.Body.String())
			}
			if detail := anthropicDecodeError(t, w.Body.Bytes()); detail.Type != "not_found_error" {
				t.Fatalf("error detail = %+v", detail)
			}
			if provider.chatCalls != 0 {
				t.Fatalf("count_tokens preflight error called provider.Chat %d times", provider.chatCalls)
			}
			if records := store.Records(); len(records) != 0 {
				t.Fatalf("count_tokens preflight error wrote %d usage records: %+v", len(records), records)
			}
		})
	})
}

func TestAnthropicRedactedThinkingEventsReachClient(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "msg-redacted"},
		{Kind: core.EventRedactedThinking, ThinkingData: "opaque+/="},
		{Kind: core.EventTextDelta, Text: "answer"},
		{Kind: core.EventFinish, FinishReason: core.FinishStop},
	}
	for _, stream := range []bool{true, false} {
		body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`
		if stream {
			body = `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`
		}
		svc := &anthropicFakeService{chat: anthropicEmitEvents(events...)}
		w := anthropicPostMessages(t, NewMessagesHandler(svc, "p"), body)
		if w.Code != http.StatusOK {
			t.Fatalf("stream=%v status = %d; body=%s", stream, w.Code, w.Body.String())
		}
		if stream {
			if !strings.Contains(w.Body.String(), `"type":"redacted_thinking"`) || !strings.Contains(w.Body.String(), `"data":"opaque+/="`) {
				t.Fatalf("stream missing redacted_thinking block: %s", w.Body.String())
			}
			continue
		}
		var resp struct {
			Content []map[string]any `json:"content"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode aggregate response: %v: %s", err, w.Body.String())
		}
		if len(resp.Content) != 2 || resp.Content[0]["type"] != "redacted_thinking" || resp.Content[0]["data"] != "opaque+/=" ||
			resp.Content[1]["type"] != "text" || resp.Content[1]["text"] != "answer" {
			t.Fatalf("aggregate content = %#v", resp.Content)
		}
	}
}

func TestAnthropicRejectsEmptyRedactedThinkingData(t *testing.T) {
	body := `{"model":"hy3","max_tokens":1024,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"redacted_thinking","data":""}]},{"role":"user","content":"again"}]}`
	w := anthropicPostMessages(t, NewMessagesHandler(&anthropicFakeService{}, "p"), body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for empty redacted_thinking data; body=%s", w.Code, w.Body.String())
	}

	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "msg-empty-redacted"},
		{Kind: core.EventRedactedThinking},
		{Kind: core.EventFinish, FinishReason: core.FinishStop},
	}
	streamBody := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`
	w = anthropicPostMessages(t, NewMessagesHandler(&anthropicFakeService{chat: anthropicEmitEvents(events...)}, "p"), streamBody)
	if !strings.Contains(w.Body.String(), "event: error") {
		t.Fatalf("empty redacted_thinking event did not produce protocol error: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"type":"redacted_thinking"`) {
		t.Fatalf("empty redacted_thinking event was emitted to client: %s", w.Body.String())
	}
}
