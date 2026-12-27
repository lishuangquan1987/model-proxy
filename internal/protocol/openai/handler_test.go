package openai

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

type openAIFakeService struct {
	chat        func(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) error
	countTokens func(ctx context.Context, providerID string, req core.ChatRequest) (int, error)
	countOutput func(events []core.StreamEvent) int

	chatCalls       int
	countCalls      int
	lastReq         core.ChatRequest
	lastProvider    string
	parseErrors     []openAIParseError
	preflightErrors []openAIPreflightError
}

type openAIParseError struct {
	providerID     string
	protocol       string
	requestedModel string
	err            error
}

type openAIPreflightError struct {
	providerID     string
	protocol       string
	requestedModel string
	err            error
}

func (s *openAIFakeService) Chat(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) error {
	s.chatCalls++
	s.lastProvider = providerID
	s.lastReq = req
	if s.chat != nil {
		return s.chat(ctx, providerID, req, emit)
	}
	return openAIEmitEvents(
		core.StreamEvent{Kind: core.EventStart, MessageID: "cmpl-default", Model: req.Model},
		core.StreamEvent{Kind: core.EventTextDelta, Text: "ok"},
		core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop},
	)(ctx, providerID, req, emit)
}

func (s *openAIFakeService) Catalog(context.Context, string) (core.Catalog, error) {
	return core.Catalog{Models: []core.Model{{ID: "hy3", Name: "hy3"}}}, nil
}

func (s *openAIFakeService) Status(context.Context, string) (core.Status, error) {
	return core.Status{}, nil
}

func (s *openAIFakeService) CountTokens(ctx context.Context, providerID string, req core.ChatRequest) (int, error) {
	s.countCalls++
	if s.countTokens != nil {
		return s.countTokens(ctx, providerID, req)
	}
	return tokens.CountInput(req), nil
}

func (s *openAIFakeService) CountOutput(events []core.StreamEvent) int {
	if s.countOutput != nil {
		return s.countOutput(events)
	}
	return tokens.CountOutput(events)
}

func (s *openAIFakeService) CounterName() string { return "heuristic-v1" }

func (s *openAIFakeService) RecordParseError(_ context.Context, providerID, protocol, requestedModel string, err error) {
	s.parseErrors = append(s.parseErrors, openAIParseError{
		providerID:     providerID,
		protocol:       protocol,
		requestedModel: requestedModel,
		err:            err,
	})
}

func (s *openAIFakeService) RecordPreflightError(_ context.Context, providerID, protocol, requestedModel string, err error) {
	s.preflightErrors = append(s.preflightErrors, openAIPreflightError{
		providerID:     providerID,
		protocol:       protocol,
		requestedModel: requestedModel,
		err:            err,
	})
}

// openAIServiceOnly 只暴露 core.Service，用于验证 handler 对可选预检记录接口的缺失处理。
type openAIServiceOnly struct{ core.Service }

func openAIEmitEvents(events ...core.StreamEvent) func(context.Context, string, core.ChatRequest, core.EventSink) error {
	return func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
		for _, e := range events {
			if err := emit(e); err != nil {
				return err
			}
		}
		return nil
	}
}

func openAIProviderEmitEvents(events ...core.StreamEvent) func(context.Context, core.ChatRequest, core.EventSink) error {
	return func(_ context.Context, _ core.ChatRequest, emit core.EventSink) error {
		for _, e := range events {
			if err := emit(e); err != nil {
				return err
			}
		}
		return nil
	}
}

func openAINewRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/p/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func openAIPostChat(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, openAINewRequest(body))
	return w
}

type openAIHeaderSpy struct {
	*httptest.ResponseRecorder
	headerCalls int
	headerTypes []string
}

func (w *openAIHeaderSpy) WriteHeader(code int) {
	w.headerCalls++
	w.headerTypes = append(w.headerTypes, w.Header().Get("Content-Type"))
	w.ResponseRecorder.WriteHeader(code)
}

func openAIParseRequest(t *testing.T, body string) (core.ChatRequest, bool, string, bool, error) {
	t.Helper()
	return parseRequest(openAINewRequest(body))
}

func openAIWantErrorCode(t *testing.T, err error, want core.ErrorCode) *core.Error {
	t.Helper()
	var ce *core.Error
	if !errors.As(err, &ce) {
		t.Fatalf("error = %T %v, want *core.Error with code %q", err, err, want)
	}
	if ce.Code != want {
		t.Fatalf("error code = %q, want %q (%v)", ce.Code, want, err)
	}
	return ce
}

func openAIDecodeMap(t *testing.T, data []byte) map[string]any {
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

type openAITestError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

func openAIDecodeError(t *testing.T, data []byte) openAITestError {
	t.Helper()
	var env struct {
		Error openAITestError `json:"error"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("decode error body: %v: %s", err, data)
	}
	if env.Error.Type == "" || env.Error.Code == "" {
		t.Fatalf("error body missing type/code: %s", data)
	}
	return env.Error
}

func openAIAssertUsage(t *testing.T, got map[string]any, prompt, completion int) {
	t.Helper()
	want := map[string]int{
		"prompt_tokens":     prompt,
		"completion_tokens": completion,
		"total_tokens":      prompt + completion,
	}
	for key, value := range want {
		gotValue, ok := got[key].(float64)
		if !ok || int(gotValue) != value {
			t.Fatalf("usage %s = %v, want %d (usage=%v)", key, got[key], value, got)
		}
	}
}

func openAISSEPayloads(t *testing.T, body string) []string {
	t.Helper()
	if body == "" {
		t.Fatal("SSE body is empty")
	}
	if !strings.HasSuffix(body, "\n\n") {
		t.Fatalf("SSE body is missing a trailing blank line: %q", body)
	}
	parts := strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n")
	payloads := make([]string, 0, len(parts))
	for i, part := range parts {
		if !strings.HasPrefix(part, "data: ") {
			t.Fatalf("SSE frame %d is not a data frame: %q", i, part)
		}
		payloads = append(payloads, strings.TrimPrefix(part, "data: "))
	}
	return payloads
}

func openAISSEChunks(t *testing.T, body string) []map[string]any {
	t.Helper()
	payloads := openAISSEPayloads(t, body)
	if len(payloads) == 0 || payloads[len(payloads)-1] != "[DONE]" {
		t.Fatalf("SSE stream does not end with [DONE]: %q", body)
	}
	chunks := make([]map[string]any, 0, len(payloads)-1)
	for i, payload := range payloads[:len(payloads)-1] {
		if payload == "[DONE]" {
			t.Fatalf("SSE stream has an early [DONE] at frame %d", i)
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("decode SSE frame %d: %v: %s", i, err, payload)
		}
		chunks = append(chunks, chunk)
	}
	return chunks
}

func openAIAssertChunkIdentity(t *testing.T, chunk map[string]any, id string, created float64, model string) {
	t.Helper()
	if chunk["id"] != id {
		t.Fatalf("chunk id = %v, want %q", chunk["id"], id)
	}
	if chunk["object"] != "chat.completion.chunk" {
		t.Fatalf("chunk object = %v", chunk["object"])
	}
	if chunk["created"] != created {
		t.Fatalf("chunk created = %v, want %v", chunk["created"], created)
	}
	if chunk["model"] != model {
		t.Fatalf("chunk model = %v, want %q", chunk["model"], model)
	}
}

func openAIStreamChoice(t *testing.T, chunk map[string]any) map[string]any {
	t.Helper()
	choices, ok := chunk["choices"].([]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices = %#v, want exactly one", chunk["choices"])
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		t.Fatalf("choice = %#v, want object", choices[0])
	}
	return choice
}

func openAIStreamDelta(t *testing.T, chunk map[string]any) map[string]any {
	t.Helper()
	delta, ok := openAIStreamChoice(t, chunk)["delta"].(map[string]any)
	if !ok {
		t.Fatalf("delta = %#v, want object", openAIStreamChoice(t, chunk)["delta"])
	}
	return delta
}

func openAIStreamToolCalls(t *testing.T, delta map[string]any) []any {
	t.Helper()
	calls, ok := delta["tool_calls"].([]any)
	if !ok || len(calls) == 0 {
		t.Fatalf("delta.tool_calls = %#v, want non-empty array", delta["tool_calls"])
	}
	return calls
}

func openAICompletionMessage(t *testing.T, completion map[string]any) (map[string]any, string) {
	t.Helper()
	choices, ok := completion["choices"].([]any)
	if !ok || len(choices) != 1 {
		t.Fatalf("choices = %#v, want exactly one", completion["choices"])
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		t.Fatalf("choice = %#v, want object", choices[0])
	}
	message, ok := choice["message"].(map[string]any)
	if !ok {
		t.Fatalf("message = %#v, want object", choice["message"])
	}
	finish, _ := choice["finish_reason"].(string)
	return message, finish
}

func TestChatCompletionsNonStreamAndSyntheticUsage(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "cmpl-1", Model: "upstream-model"},
		{Kind: core.EventTextDelta, Text: "hello"},
		{Kind: core.EventFinish, FinishReason: core.FinishStop},
	}
	svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
	handler := NewChatCompletionsHandler(svc, "p")
	body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`
	w := openAIPostChat(t, handler, body)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	result := openAIDecodeMap(t, w.Body.Bytes())
	if result["id"] != "cmpl-1" || result["object"] != "chat.completion" || result["model"] != "hy3" {
		t.Fatalf("unexpected completion header fields: %v", result)
	}
	if created, ok := result["created"].(float64); !ok || created <= 0 {
		t.Fatalf("created = %v, want positive Unix seconds", result["created"])
	}
	message, finish := openAICompletionMessage(t, result)
	if message["role"] != "assistant" || message["content"] != "hello" {
		t.Fatalf("message = %v", message)
	}
	if finish != "stop" {
		t.Fatalf("finish_reason = %q, want stop", finish)
	}
	if _, ok := message["tool_calls"]; ok {
		t.Fatalf("tool_calls should be omitted when there are none: %v", message)
	}
	if _, ok := message["reasoning_content"]; ok {
		t.Fatalf("reasoning_content should be omitted when empty: %v", message)
	}
	usageMap, ok := result["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage = %#v, want object", result["usage"])
	}
	openAIAssertUsage(t, usageMap, tokens.CountInput(svc.lastReq), tokens.CountOutput(events))
	if svc.lastProvider != "p" || svc.chatCalls != 1 || svc.countCalls != 1 || len(svc.parseErrors) != 0 {
		t.Fatalf("unexpected service calls: provider=%q chat=%d count=%d parseErrors=%d", svc.lastProvider, svc.chatCalls, svc.countCalls, len(svc.parseErrors))
	}
}

func TestChatCompletionsNonStreamAggregation(t *testing.T) {
	t.Run("empty content and reasoning", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "cmpl-empty"},
			{Kind: core.EventReasoningDelta, Text: "think"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
		}
		svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
		handler := NewChatCompletionsHandler(svc, "p")
		w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
		}
		message, finish := openAICompletionMessage(t, openAIDecodeMap(t, w.Body.Bytes()))
		content, ok := message["content"]
		if !ok || content != "" {
			t.Fatalf("content = %#v (present=%v), want empty string", content, ok)
		}
		if message["reasoning_content"] != "think" {
			t.Fatalf("reasoning_content = %v, want think", message["reasoning_content"])
		}
		if _, ok := message["tool_calls"]; ok {
			t.Fatalf("tool_calls should be omitted: %v", message)
		}
		if finish != "stop" {
			t.Fatalf("finish_reason = %q, want stop", finish)
		}
	})

	t.Run("tools ordered by index with concatenated arguments", func(t *testing.T) {
		idx1, idx0 := 1, 0
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "cmpl-tools"},
			{Kind: core.EventToolCallStart, Index: &idx1, ToolCallID: "call_b", ToolName: "beta"},
			{Kind: core.EventToolCallDelta, Index: &idx1, ToolCallID: "call_b", ArgsDelta: `{"b":`},
			{Kind: core.EventToolCallDelta, Index: &idx1, ToolCallID: "call_b", ArgsDelta: `2}`},
			{Kind: core.EventToolCallStart, Index: &idx0, ToolCallID: "call_a", ToolName: "alpha"},
			{Kind: core.EventToolCallDelta, Index: &idx0, ToolCallID: "call_a", ArgsDelta: `{"a":1}`},
			{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
		}
		svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
		handler := NewChatCompletionsHandler(svc, "p")
		w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
		}
		message, finish := openAICompletionMessage(t, openAIDecodeMap(t, w.Body.Bytes()))
		if finish != "tool_calls" {
			t.Fatalf("finish_reason = %q, want tool_calls", finish)
		}
		calls, ok := message["tool_calls"].([]any)
		if !ok || len(calls) != 2 {
			t.Fatalf("tool_calls = %#v, want 2 calls", message["tool_calls"])
		}
		first := calls[0].(map[string]any)
		second := calls[1].(map[string]any)
		if first["id"] != "call_a" || second["id"] != "call_b" {
			t.Fatalf("tool order = [%v, %v], want index order [call_a, call_b]", first["id"], second["id"])
		}
		firstFn := first["function"].(map[string]any)
		secondFn := second["function"].(map[string]any)
		if firstFn["name"] != "alpha" || firstFn["arguments"] != `{"a":1}` {
			t.Fatalf("first function = %v", firstFn)
		}
		if secondFn["name"] != "beta" || secondFn["arguments"] != `{"b":2}` {
			t.Fatalf("second function = %v", secondFn)
		}
		if first["type"] != "function" || second["type"] != "function" {
			t.Fatalf("tool call types = %v / %v", first["type"], second["type"])
		}
	})

	t.Run("nil index parallel tools allocated by first occurrence", func(t *testing.T) {
		events := []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "cmpl-parallel"},
			{Kind: core.EventToolCallStart, ToolCallID: "call_a", ToolName: "alpha"},
			{Kind: core.EventToolCallDelta, ToolCallID: "call_a", ArgsDelta: `{"x":1}`},
			{Kind: core.EventToolCallStart, ToolCallID: "call_b", ToolName: "beta"},
			{Kind: core.EventToolCallDelta, ToolCallID: "call_b", ArgsDelta: `{"y":2}`},
			{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
		}
		svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
		handler := NewChatCompletionsHandler(svc, "p")
		w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
		}
		message, _ := openAICompletionMessage(t, openAIDecodeMap(t, w.Body.Bytes()))
		calls, ok := message["tool_calls"].([]any)
		if !ok || len(calls) != 2 {
			t.Fatalf("tool_calls = %#v, want 2 calls", message["tool_calls"])
		}
		first := calls[0].(map[string]any)
		second := calls[1].(map[string]any)
		if first["id"] != "call_a" || second["id"] != "call_b" {
			t.Fatalf("tool order = [%v, %v], want [call_a, call_b]", first["id"], second["id"])
		}
		if got := first["function"].(map[string]any)["arguments"]; got != `{"x":1}` {
			t.Fatalf("first arguments = %v", got)
		}
		if got := second["function"].(map[string]any)["arguments"]; got != `{"y":2}` {
			t.Fatalf("second arguments = %v", got)
		}
	})
}

func TestChatCompletionsFinishReasonMapping(t *testing.T) {
	cases := []struct {
		name   string
		reason core.FinishReason
		want   string
	}{
		{"stop", core.FinishStop, "stop"},
		{"length", core.FinishLength, "length"},
		{"tool_calls", core.FinishToolCalls, "tool_calls"},
		{"content_filter", core.FinishContent, "content_filter"},
		{"missing defaults to stop", "", "stop"},
		{"unknown defaults to stop", core.FinishReason("mystery"), "stop"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name+"/non-stream", func(t *testing.T) {
			events := []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "cmpl-finish"},
				{Kind: core.EventFinish, FinishReason: tc.reason},
			}
			svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
			handler := NewChatCompletionsHandler(svc, "p")
			w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
			}
			_, finish := openAICompletionMessage(t, openAIDecodeMap(t, w.Body.Bytes()))
			if finish != tc.want {
				t.Fatalf("finish_reason = %q, want %q", finish, tc.want)
			}
		})
		t.Run(tc.name+"/stream", func(t *testing.T) {
			events := []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "cmpl-finish"},
				{Kind: core.EventFinish, FinishReason: tc.reason},
			}
			svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
			handler := NewChatCompletionsHandler(svc, "p")
			w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
			}
			chunks := openAISSEChunks(t, w.Body.String())
			if len(chunks) != 2 {
				t.Fatalf("chunks = %d, want start+finish", len(chunks))
			}
			choice := openAIStreamChoice(t, chunks[1])
			if choice["finish_reason"] != tc.want {
				t.Fatalf("finish_reason = %v, want %q", choice["finish_reason"], tc.want)
			}
			if delta := openAIStreamDelta(t, chunks[1]); len(delta) != 0 {
				t.Fatalf("finish delta = %#v, want empty object", delta)
			}
		})
	}
}

func TestChatCompletionsStreamSequenceWithIncludeUsage(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, Model: "upstream-model"},
		{Kind: core.EventReasoningDelta, Text: "think"},
		{Kind: core.EventTextDelta, Text: "hello"},
		{Kind: core.EventTextDelta, Text: " world"},
		{Kind: core.EventToolCallStart, ToolCallID: "call_1", ToolName: "weather"},
		{Kind: core.EventToolCallDelta, ToolCallID: "call_1", ArgsDelta: `{"city":`},
		{Kind: core.EventToolCallDelta, ToolCallID: "call_1", ArgsDelta: `"Paris"}`},
		{Kind: core.EventSignatureDelta, Text: "ignored-signature"},
		{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
	}
	svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
	handler := NewChatCompletionsHandler(svc, "p")
	body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`
	rec := httptest.NewRecorder()
	spy := &openAIHeaderSpy{ResponseRecorder: rec}
	handler.ServeHTTP(spy, openAINewRequest(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if spy.headerCalls != 1 || len(spy.headerTypes) != 1 || spy.headerTypes[0] != "text/event-stream" {
		t.Fatalf("WriteHeader calls/types = %d/%v, want one with text/event-stream", spy.headerCalls, spy.headerTypes)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}

	chunks := openAISSEChunks(t, rec.Body.String())
	if len(chunks) != 9 {
		t.Fatalf("chunks = %d, want start, reasoning, 2 text, tool start, 2 tool delta, finish, usage", len(chunks))
	}
	id, ok := chunks[0]["id"].(string)
	if !ok || !strings.HasPrefix(id, "chatcmpl-") || len(id) <= len("chatcmpl-") {
		t.Fatalf("generated id = %q, want chatcmpl-<unique>", chunks[0]["id"])
	}
	created, ok := chunks[0]["created"].(float64)
	if !ok || created <= 0 {
		t.Fatalf("created = %#v, want positive Unix seconds", chunks[0]["created"])
	}
	for i, chunk := range chunks {
		openAIAssertChunkIdentity(t, chunk, id, created, "hy3")
		if i != len(chunks)-1 {
			if _, ok := chunk["usage"]; ok {
				t.Fatalf("non-usage chunk %d unexpectedly has usage: %v", i, chunk)
			}
		}
	}

	// start: role + empty content
	startDelta := openAIStreamDelta(t, chunks[0])
	if startDelta["role"] != "assistant" || startDelta["content"] != "" {
		t.Fatalf("start delta = %#v, want role=assistant content=\"\"", startDelta)
	}
	// reasoning delta
	if got := openAIStreamDelta(t, chunks[1])["reasoning_content"]; got != "think" {
		t.Fatalf("reasoning_content = %v, want think", got)
	}
	// text deltas
	if got := openAIStreamDelta(t, chunks[2])["content"]; got != "hello" {
		t.Fatalf("text delta 0 = %v, want hello", got)
	}
	if got := openAIStreamDelta(t, chunks[3])["content"]; got != " world" {
		t.Fatalf("text delta 1 = %v, want ' world'", got)
	}
	// tool start
	startCall, ok := openAIStreamToolCalls(t, openAIStreamDelta(t, chunks[4]))[0].(map[string]any)
	if !ok {
		t.Fatalf("tool start call is not an object")
	}
	if startCall["index"] != float64(0) || startCall["id"] != "call_1" || startCall["type"] != "function" {
		t.Fatalf("tool start = %#v", startCall)
	}
	startFn, ok := startCall["function"].(map[string]any)
	if !ok || startFn["name"] != "weather" || startFn["arguments"] != "" {
		t.Fatalf("tool start function = %#v", startCall["function"])
	}
	// tool argument deltas
	var args strings.Builder
	for i := 5; i <= 6; i++ {
		call, ok := openAIStreamToolCalls(t, openAIStreamDelta(t, chunks[i]))[0].(map[string]any)
		if !ok || call["index"] != float64(0) {
			t.Fatalf("tool delta %d = %#v, want index 0", i, call)
		}
		fn, ok := call["function"].(map[string]any)
		if !ok {
			t.Fatalf("tool delta %d function = %#v", i, call["function"])
		}
		fragment, ok := fn["arguments"].(string)
		if !ok {
			t.Fatalf("tool delta %d arguments = %#v, want string", i, fn["arguments"])
		}
		args.WriteString(fragment)
	}
	if args.String() != `{"city":"Paris"}` {
		t.Fatalf("tool arguments = %q, want %q", args.String(), `{"city":"Paris"}`)
	}
	// finish
	finishChoice := openAIStreamChoice(t, chunks[7])
	if finishChoice["finish_reason"] != "tool_calls" {
		t.Fatalf("finish_reason = %v, want tool_calls", finishChoice["finish_reason"])
	}
	if delta := openAIStreamDelta(t, chunks[7]); len(delta) != 0 {
		t.Fatalf("finish delta = %#v, want empty object", delta)
	}
	// synthetic usage chunk
	usageChunk := chunks[8]
	choices, ok := usageChunk["choices"].([]any)
	if !ok || len(choices) != 0 {
		t.Fatalf("usage chunk choices = %#v, want empty array", usageChunk["choices"])
	}
	usageMap, ok := usageChunk["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage chunk missing usage: %v", usageChunk)
	}
	openAIAssertUsage(t, usageMap, tokens.CountInput(svc.lastReq), tokens.CountOutput(events))
	if svc.chatCalls != 1 || svc.countCalls != 1 {
		t.Fatalf("chat calls=%d count calls=%d, want 1/1", svc.chatCalls, svc.countCalls)
	}
}

func TestChatCompletionsStreamWithoutUsageChunk(t *testing.T) {
	cases := []struct {
		name  string
		extra string
	}{
		{name: "absent", extra: ""},
		{name: "explicit false", extra: `,"stream_options":{"include_usage":false}`},
		{name: "include_usage null", extra: `,"stream_options":{"include_usage":null}`},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			events := []core.StreamEvent{
				{Kind: core.EventStart, MessageID: "stream-no-usage"},
				{Kind: core.EventTextDelta, Text: "hi"},
				{Kind: core.EventFinish, FinishReason: core.FinishStop},
			}
			svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
			handler := NewChatCompletionsHandler(svc, "p")
			body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true` + tc.extra + `}`
			w := openAIPostChat(t, handler, body)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
			}
			chunks := openAISSEChunks(t, w.Body.String())
			if len(chunks) != 3 {
				t.Fatalf("chunks = %d, want start, text, finish", len(chunks))
			}
			id, _ := chunks[0]["id"].(string)
			if id != "stream-no-usage" {
				t.Fatalf("id = %q, want stream-no-usage", id)
			}
			created, _ := chunks[0]["created"].(float64)
			for i, chunk := range chunks {
				openAIAssertChunkIdentity(t, chunk, id, created, "hy3")
				if _, ok := chunk["usage"]; ok {
					t.Fatalf("chunk %d unexpectedly includes usage: %v", i, chunk)
				}
			}
			if got := openAIStreamDelta(t, chunks[1])["content"]; got != "hi" {
				t.Fatalf("content = %v, want hi", got)
			}
			if choice := openAIStreamChoice(t, chunks[2]); choice["finish_reason"] != "stop" {
				t.Fatalf("finish_reason = %v, want stop", choice["finish_reason"])
			}
		})
	}
}

func TestChatCompletionsStreamToolIndexAllocation(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart, MessageID: "cmpl-tool-index"},
		{Kind: core.EventToolCallStart, ToolCallID: "call_a", ToolName: "alpha"},
		{Kind: core.EventToolCallDelta, ToolCallID: "call_a", ArgsDelta: `{"x":1}`},
		{Kind: core.EventToolCallStart, ToolCallID: "call_b", ToolName: "beta"},
		{Kind: core.EventToolCallDelta, ToolCallID: "call_b", ArgsDelta: `{"y":2}`},
		{Kind: core.EventFinish, FinishReason: core.FinishToolCalls},
	}
	svc := &openAIFakeService{chat: openAIEmitEvents(events...)}
	handler := NewChatCompletionsHandler(svc, "p")
	w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	chunks := openAISSEChunks(t, w.Body.String())
	if len(chunks) != 6 {
		t.Fatalf("chunks = %d, want 6", len(chunks))
	}
	type wantCall struct {
		index any
		id    any
		name  any
		args  any
	}
	want := []wantCall{
		{index: float64(0), id: "call_a", name: "alpha", args: ""},
		{index: float64(0), id: nil, name: nil, args: `{"x":1}`},
		{index: float64(1), id: "call_b", name: "beta", args: ""},
		{index: float64(1), id: nil, name: nil, args: `{"y":2}`},
	}
	for i, wantCall := range want {
		call, ok := openAIStreamToolCalls(t, openAIStreamDelta(t, chunks[1+i]))[0].(map[string]any)
		if !ok {
			t.Fatalf("tool chunk %d call is not an object", i)
		}
		if call["index"] != wantCall.index {
			t.Fatalf("tool chunk %d index = %v, want %v", i, call["index"], wantCall.index)
		}
		if wantCall.id != nil && call["id"] != wantCall.id {
			t.Fatalf("tool chunk %d id = %v, want %v", i, call["id"], wantCall.id)
		}
		fn, ok := call["function"].(map[string]any)
		if !ok {
			t.Fatalf("tool chunk %d function = %#v", i, call["function"])
		}
		if wantCall.name != nil && fn["name"] != wantCall.name {
			t.Fatalf("tool chunk %d name = %v, want %v", i, fn["name"], wantCall.name)
		}
		if fn["arguments"] != wantCall.args {
			t.Fatalf("tool chunk %d arguments = %v, want %v", i, fn["arguments"], wantCall.args)
		}
	}
	if choice := openAIStreamChoice(t, chunks[5]); choice["finish_reason"] != "tool_calls" {
		t.Fatalf("finish_reason = %v, want tool_calls", choice["finish_reason"])
	}
}

func TestChatCompletionsPreStartErrorMapping(t *testing.T) {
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
				svc := &openAIFakeService{chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
					return &core.Error{Code: tc.code, Message: "mapped error message"}
				}}
				handler := NewChatCompletionsHandler(svc, "p")
				body := fmt.Sprintf(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
				rec := httptest.NewRecorder()
				spy := &openAIHeaderSpy{ResponseRecorder: rec}
				handler.ServeHTTP(spy, openAINewRequest(body))
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d, body=%s", rec.Code, tc.status, rec.Body.String())
				}
				if spy.headerCalls != 1 {
					t.Fatalf("WriteHeader calls = %d, want 1", spy.headerCalls)
				}
				if len(spy.headerTypes) != 1 || spy.headerTypes[0] != "application/json" {
					t.Fatalf("Content-Type at WriteHeader = %v, want application/json", spy.headerTypes)
				}
				if got := rec.Header().Get("Content-Type"); got != "application/json" {
					t.Fatalf("Content-Type = %q, want application/json", got)
				}
				detail := openAIDecodeError(t, rec.Body.Bytes())
				if detail.Message != "mapped error message" || detail.Type != tc.typ || detail.Code != string(tc.code) {
					t.Fatalf("error detail = %+v, want message/type=%s/code=%s", detail, tc.typ, tc.code)
				}
				if stream && strings.Contains(rec.Body.String(), "data:") {
					t.Fatalf("pre-start streaming error must be plain JSON, got %q", rec.Body.String())
				}
				if svc.chatCalls != 1 || svc.countCalls != 1 || len(svc.parseErrors) != 0 {
					t.Fatalf("service calls: chat=%d count=%d parseErrors=%d", svc.chatCalls, svc.countCalls, len(svc.parseErrors))
				}
			})
		}
	}
}

func TestChatCompletionsNonCoreAndSanitizedErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantType   string
		wantCode   string
		secret     string
		wantMarker string
	}{
		{
			name:       "non-core is internal and redacted",
			err:        errors.New(`boom Bearer super-secret-token sk-proj-abcdef1234567890 at C:\Users\alice\auth.json`),
			wantStatus: http.StatusInternalServerError,
			wantType:   "api_error",
			wantCode:   "internal",
			secret:     "super-secret-token",
			wantMarker: "Bearer ***",
		},
		{
			name:       "core error message is redacted too",
			err:        &core.Error{Code: core.CodeRateLimited, Message: "slow down Bearer core-secret-token"},
			wantStatus: http.StatusTooManyRequests,
			wantType:   "rate_limit_error",
			wantCode:   "rate_limited",
			secret:     "core-secret-token",
			wantMarker: "Bearer ***",
		},
		{
			name:       "unknown core code maps to internal",
			err:        &core.Error{Code: core.ErrorCode("mystery"), Message: "mystery error"},
			wantStatus: http.StatusInternalServerError,
			wantType:   "api_error",
			wantCode:   "internal",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &openAIFakeService{chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
				return tc.err
			}}
			handler := NewChatCompletionsHandler(svc, "p")
			w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			detail := openAIDecodeError(t, w.Body.Bytes())
			if detail.Type != tc.wantType || detail.Code != tc.wantCode {
				t.Fatalf("error type/code = %s/%s, want %s/%s", detail.Type, detail.Code, tc.wantType, tc.wantCode)
			}
			if tc.secret != "" && strings.Contains(detail.Message, tc.secret) {
				t.Fatalf("error message leaked secret %q: %q", tc.secret, detail.Message)
			}
			if tc.secret != "" && strings.Contains(detail.Message, "alice") {
				t.Fatalf("error message leaked local path: %q", detail.Message)
			}
			if tc.wantMarker != "" && !strings.Contains(detail.Message, tc.wantMarker) {
				t.Fatalf("error message missing redaction marker %q: %q", tc.wantMarker, detail.Message)
			}
		})
	}
}

func TestChatCompletionsNonStreamErrorDiscardsPartialEvents(t *testing.T) {
	svc := &openAIFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
		if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "cmpl-partial"}); err != nil {
			return err
		}
		if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "partial answer"}); err != nil {
			return err
		}
		return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream down"}
	}}
	handler := NewChatCompletionsHandler(svc, "p")
	rec := httptest.NewRecorder()
	spy := &openAIHeaderSpy{ResponseRecorder: rec}
	handler.ServeHTTP(spy, openAINewRequest(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":false}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502, body=%s", rec.Code, rec.Body.String())
	}
	if spy.headerCalls != 1 || spy.headerTypes[0] != "application/json" {
		t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
	}
	if strings.Contains(rec.Body.String(), "partial answer") {
		t.Fatalf("partial response leaked into error body: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"choices"`) {
		t.Fatalf("error body contains a completion choices field: %s", rec.Body.String())
	}
	detail := openAIDecodeError(t, rec.Body.Bytes())
	if detail.Type != "api_error" || detail.Code != "upstream_unavailable" || detail.Message != "upstream down" {
		t.Fatalf("error detail = %+v", detail)
	}
}

func TestChatCompletionsPostStartErrorStreamsErrorAndDone(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantType   string
		wantCode   string
		secret     string
		wantMarker string
	}{
		{
			name:       "core upstream error",
			err:        &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream failed Bearer upstream-secret"},
			wantType:   "api_error",
			wantCode:   "upstream_unavailable",
			secret:     "upstream-secret",
			wantMarker: "Bearer ***",
		},
		{
			name:       "non-core error is internal",
			err:        errors.New("boom Bearer boom-secret sk-boomsecret123"),
			wantType:   "api_error",
			wantCode:   "internal",
			secret:     "boom-secret",
			wantMarker: "Bearer ***",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &openAIFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
				if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "stream-error-id"}); err != nil {
					return err
				}
				if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "partial"}); err != nil {
					return err
				}
				return tc.err
			}}
			handler := NewChatCompletionsHandler(svc, "p")
			body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`
			w := openAIPostChat(t, handler, body)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 for post-start error, body=%s", w.Code, w.Body.String())
			}
			if got := w.Header().Get("Content-Type"); got != "text/event-stream" {
				t.Fatalf("Content-Type = %q, want text/event-stream", got)
			}
			chunks := openAISSEChunks(t, w.Body.String())
			if len(chunks) != 3 {
				t.Fatalf("chunks = %d, want start, text, error (no finish/usage)", len(chunks))
			}
			for i := 0; i < 2; i++ {
				created, ok := chunks[0]["created"].(float64)
				if !ok {
					t.Fatalf("created missing: %#v", chunks[0]["created"])
				}
				openAIAssertChunkIdentity(t, chunks[i], "stream-error-id", created, "hy3")
				if _, ok := chunks[i]["usage"]; ok {
					t.Fatalf("chunk %d unexpectedly has usage", i)
				}
			}
			if startDelta := openAIStreamDelta(t, chunks[0]); startDelta["role"] != "assistant" || startDelta["content"] != "" {
				t.Fatalf("start delta = %#v", startDelta)
			}
			if got := openAIStreamDelta(t, chunks[1])["content"]; got != "partial" {
				t.Fatalf("text delta = %v, want partial", got)
			}
			errorChunk := chunks[2]
			if _, hasChoices := errorChunk["choices"]; hasChoices {
				t.Fatalf("error chunk must not have choices: %v", errorChunk)
			}
			if _, hasUsage := errorChunk["usage"]; hasUsage {
				t.Fatalf("error chunk must not have usage: %v", errorChunk)
			}
			rawError, ok := errorChunk["error"].(map[string]any)
			if !ok {
				t.Fatalf("error chunk = %#v, want {error:{...}}", errorChunk)
			}
			message, _ := rawError["message"].(string)
			if rawError["type"] != tc.wantType || rawError["code"] != tc.wantCode {
				t.Fatalf("error type/code = %v/%v, want %s/%s", rawError["type"], rawError["code"], tc.wantType, tc.wantCode)
			}
			if !strings.Contains(message, tc.wantMarker) {
				t.Fatalf("error message missing redaction marker %q: %q", tc.wantMarker, message)
			}
			if strings.Contains(message, tc.secret) {
				t.Fatalf("error message leaked secret %q: %q", tc.secret, message)
			}
			if svc.chatCalls != 1 {
				t.Fatalf("chatCalls = %d, want 1", svc.chatCalls)
			}
		})
	}
}

func TestChatCompletionsFinishedStreamIgnoresLateProviderError(t *testing.T) {
	svc := &openAIFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
		for _, e := range []core.StreamEvent{
			{Kind: core.EventStart, MessageID: "cmpl-finished"},
			{Kind: core.EventTextDelta, Text: "done"},
			{Kind: core.EventFinish, FinishReason: core.FinishStop},
		} {
			if err := emit(e); err != nil {
				return err
			}
		}
		return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "late upstream failure"}
	}}
	handler := NewChatCompletionsHandler(svc, "p")
	body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`
	w := openAIPostChat(t, handler, body)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	chunks := openAISSEChunks(t, w.Body.String())
	if len(chunks) != 4 {
		t.Fatalf("chunks = %d, want start, text, finish, requested usage (no late error chunk): %s", len(chunks), w.Body.String())
	}
	if _, hasError := chunks[2]["error"]; hasError {
		t.Fatalf("late error chunk appended after finish: %+v", chunks[2])
	}
	if choices, _ := chunks[2]["choices"].([]any); len(choices) != 1 {
		t.Fatalf("finish chunk choices = %#v", chunks[2]["choices"])
	}
	choice := chunks[2]["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "stop" {
		t.Fatalf("finish_reason = %v, want stop", choice["finish_reason"])
	}
	usage, ok := chunks[3]["usage"].(map[string]any)
	if !ok || usage["prompt_tokens"] == nil || usage["completion_tokens"] == nil {
		t.Fatalf("requested usage chunk missing after late provider error: %#v", chunks[3])
	}
}

var (
	errOpenAITestWrite = errors.New("injected response write failure")
	errOpenAITestFlush = errors.New("injected response flush failure")
)

type openAIFailingWriter struct {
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

func newOpenAIFailingWriter(failWriteAt, failFlushAt int) *openAIFailingWriter {
	return &openAIFailingWriter{
		header:      make(http.Header),
		failWriteAt: failWriteAt,
		failFlushAt: failFlushAt,
	}
}

func (w *openAIFailingWriter) Header() http.Header { return w.header }

func (w *openAIFailingWriter) WriteHeader(code int) {
	w.headerCalls++
	w.status = code
	w.headerType = w.header.Get("Content-Type")
}

func (w *openAIFailingWriter) Write(p []byte) (int, error) {
	w.writeCalls++
	if w.failWriteAt > 0 && w.writeCalls >= w.failWriteAt {
		return 0, errOpenAITestWrite
	}
	return w.body.Write(p)
}

func (w *openAIFailingWriter) FlushError() error {
	w.flushCalls++
	if w.failFlushAt > 0 && w.flushCalls >= w.failFlushAt {
		return errOpenAITestFlush
	}
	return nil
}

func TestChatCompletionsClientWriteFailureStopsUpstream(t *testing.T) {
	body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`
	t.Run("write failure", func(t *testing.T) {
		writer := newOpenAIFailingWriter(3, 0)
		var sinkErr error
		attempts, delivered := 0, 0
		svc := &openAIFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "s-write"}); err != nil {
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
		handler := NewChatCompletionsHandler(svc, "p")
		handler.ServeHTTP(writer, openAINewRequest(body))
		if !errors.Is(sinkErr, errOpenAITestWrite) {
			t.Fatalf("EventSink error = %v, want injected write failure", sinkErr)
		}
		if attempts != 2 || delivered != 1 {
			t.Fatalf("text delta attempts/delivered = %d/%d, want 2/1 (must stop after sink error)", attempts, delivered)
		}
		if writer.writeCalls != 3 {
			t.Fatalf("response Write calls = %d, want 3 (start, d0, failed d1; no error/DONE retries)", writer.writeCalls)
		}
		if writer.headerCalls != 1 || writer.status != http.StatusOK || writer.headerType != "text/event-stream" {
			t.Fatalf("WriteHeader calls/status/type = %d/%d/%q", writer.headerCalls, writer.status, writer.headerType)
		}
		if got := writer.body.String(); !strings.Contains(got, `"content":"d0"`) || strings.Contains(got, "d1") || strings.Contains(got, "[DONE]") || strings.Contains(got, `"error"`) {
			t.Fatalf("body after write failure = %q, want only start and d0 frames", got)
		}
		if svc.chatCalls != 1 {
			t.Fatalf("chatCalls = %d, want 1", svc.chatCalls)
		}
	})

	t.Run("flush failure", func(t *testing.T) {
		writer := newOpenAIFailingWriter(0, 3)
		var sinkErr error
		attempts, delivered := 0, 0
		svc := &openAIFakeService{chat: func(_ context.Context, _ string, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "s-flush"}); err != nil {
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
		handler := NewChatCompletionsHandler(svc, "p")
		handler.ServeHTTP(writer, openAINewRequest(body))
		if !errors.Is(sinkErr, errOpenAITestFlush) {
			t.Fatalf("EventSink error = %v, want injected flush failure", sinkErr)
		}
		if attempts != 2 || delivered != 1 {
			t.Fatalf("text delta attempts/delivered = %d/%d, want 2/1", attempts, delivered)
		}
		if writer.writeCalls != 3 || writer.flushCalls != 3 {
			t.Fatalf("Write/Flush calls = %d/%d, want 3/3 (no error/DONE retries)", writer.writeCalls, writer.flushCalls)
		}
		if writer.headerCalls != 1 || writer.status != http.StatusOK || writer.headerType != "text/event-stream" {
			t.Fatalf("WriteHeader calls/status/type = %d/%d/%q", writer.headerCalls, writer.status, writer.headerType)
		}
		got := writer.body.String()
		if !strings.Contains(got, `"content":"d0"`) || !strings.Contains(got, `"content":"d1"`) || strings.Contains(got, "[DONE]") || strings.Contains(got, `"error"`) {
			t.Fatalf("body after flush failure = %q, want only the two written text frames", got)
		}
		if svc.chatCalls != 1 {
			t.Fatalf("chatCalls = %d, want 1", svc.chatCalls)
		}
	})
}

func TestChatCompletionsCountTokensErrorRecordsViaOptionalRecorder(t *testing.T) {
	for _, stream := range []bool{false, true} {
		stream := stream
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			countErr := &core.Error{Code: core.CodeRateLimited, Message: "count precheck failed"}
			svc := &openAIFakeService{
				countTokens: func(context.Context, string, core.ChatRequest) (int, error) {
					return 0, countErr
				},
				chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
					t.Error("CountTokens failure must not call Chat")
					return nil
				},
			}
			handler := NewChatCompletionsHandler(svc, "p")
			body := fmt.Sprintf(`{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
			rec := httptest.NewRecorder()
			spy := &openAIHeaderSpy{ResponseRecorder: rec}
			handler.ServeHTTP(spy, openAINewRequest(body))
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429, body=%s", rec.Code, rec.Body.String())
			}
			if spy.headerCalls != 1 || spy.headerTypes[0] != "application/json" {
				t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
			}
			if strings.Contains(rec.Body.String(), "data:") {
				t.Fatalf("CountTokens failure must not start an SSE stream: %s", rec.Body.String())
			}
			detail := openAIDecodeError(t, rec.Body.Bytes())
			if detail.Type != "rate_limit_error" || detail.Code != "rate_limited" || detail.Message != "count precheck failed" {
				t.Fatalf("error detail = %+v, want original CountTokens error", detail)
			}
			if svc.chatCalls != 0 || svc.countCalls != 1 {
				t.Fatalf("chatCalls=%d countCalls=%d, want 0/1", svc.chatCalls, svc.countCalls)
			}
			if len(svc.parseErrors) != 0 {
				t.Fatalf("CountTokens error must not be recorded as a parse error: %d", len(svc.parseErrors))
			}
			if len(svc.preflightErrors) != 1 {
				t.Fatalf("RecordPreflightError calls = %d, want 1", len(svc.preflightErrors))
			}
			recorded := svc.preflightErrors[0]
			if recorded.providerID != "p" || recorded.protocol != "openai" || recorded.requestedModel != "hy3" || recorded.err != countErr {
				t.Fatalf("preflight error record = %+v, want provider/protocol/model and original error", recorded)
			}
		})
	}
}

func TestChatCompletionsCountTokensErrorWithoutRecorderOnlyWritesError(t *testing.T) {
	countErr := &core.Error{Code: core.CodeUpstreamUnavailable, Message: "count precheck failed"}
	svc := &openAIFakeService{
		countTokens: func(context.Context, string, core.ChatRequest) (int, error) {
			return 0, countErr
		},
		chat: func(context.Context, string, core.ChatRequest, core.EventSink) error {
			t.Error("CountTokens failure must not call Chat")
			return nil
		},
	}
	handler := NewChatCompletionsHandler(openAIServiceOnly{Service: svc}, "p")
	w := openAIPostChat(t, handler, `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502, body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if strings.Contains(w.Body.String(), "data:") {
		t.Fatalf("CountTokens failure must not start an SSE stream: %s", w.Body.String())
	}
	detail := openAIDecodeError(t, w.Body.Bytes())
	if detail.Type != "api_error" || detail.Code != "upstream_unavailable" || detail.Message != "count precheck failed" {
		t.Fatalf("error detail = %+v, want original CountTokens error", detail)
	}
	if svc.chatCalls != 0 || svc.countCalls != 1 {
		t.Fatalf("chatCalls=%d countCalls=%d, want 0/1", svc.chatCalls, svc.countCalls)
	}
	if len(svc.preflightErrors) != 0 || len(svc.parseErrors) != 0 {
		t.Fatalf("no recorder/parse record expected: preflight=%d parse=%d", len(svc.preflightErrors), len(svc.parseErrors))
	}
}

func TestChatCompletionsParseErrorsRecordOnce(t *testing.T) {
	cases := []struct {
		name               string
		body               string
		wantCode           core.ErrorCode
		wantRequestedModel string
	}{
		{
			name:               "malformed JSON",
			body:               `{"model":"m",`,
			wantCode:           core.CodeInvalidRequest,
			wantRequestedModel: "",
		},
		{
			name:               "missing messages",
			body:               `{"model":"m","stream":false}`,
			wantCode:           core.CodeInvalidRequest,
			wantRequestedModel: "m",
		},
		{
			name:               "unsupported n",
			body:               `{"model":"m","messages":[{"role":"user","content":"hi"}],"n":2}`,
			wantCode:           core.CodeUnsupported,
			wantRequestedModel: "m",
		},
		{
			name:               "invalid stop",
			body:               `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop":1}`,
			wantCode:           core.CodeInvalidRequest,
			wantRequestedModel: "m",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			svc := &openAIFakeService{}
			handler := NewChatCompletionsHandler(svc, "p")
			rec := httptest.NewRecorder()
			spy := &openAIHeaderSpy{ResponseRecorder: rec}
			handler.ServeHTTP(spy, openAINewRequest(tc.body))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400, body=%s", rec.Code, rec.Body.String())
			}
			if spy.headerCalls != 1 || spy.headerTypes[0] != "application/json" {
				t.Fatalf("WriteHeader = %d/%v, want one application/json", spy.headerCalls, spy.headerTypes)
			}
			detail := openAIDecodeError(t, rec.Body.Bytes())
			if detail.Code != string(tc.wantCode) || detail.Type != "invalid_request_error" {
				t.Fatalf("error type/code = %s/%s, want invalid_request_error/%s", detail.Type, detail.Code, tc.wantCode)
			}
			if svc.chatCalls != 0 || svc.countCalls != 0 {
				t.Fatalf("parse error must not call Chat/CountTokens: chat=%d count=%d", svc.chatCalls, svc.countCalls)
			}
			if len(svc.parseErrors) != 1 {
				t.Fatalf("RecordParseError calls = %d, want 1", len(svc.parseErrors))
			}
			recorded := svc.parseErrors[0]
			if recorded.providerID != "p" || recorded.protocol != "openai" || recorded.requestedModel != tc.wantRequestedModel {
				t.Fatalf("parse error record = %+v", recorded)
			}
			openAIWantErrorCode(t, recorded.err, tc.wantCode)
		})
	}
}

const openAIBaseParseFields = `"model":"m","messages":[{"role":"user","content":"hi"}]`

func openAIChatWithExtra(extra string) string {
	if extra == "" {
		return "{" + openAIBaseParseFields + "}"
	}
	return "{" + openAIBaseParseFields + "," + extra + "}"
}

func openAIStreamBodyWithExtra(extra string) string {
	body := `{"model":"hy3","messages":[{"role":"user","content":"hi"}],"stream":true`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

func TestParseRequestStrictBoundaries(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode core.ErrorCode // empty means accepted
	}{
		// n: absent keeps the default; explicit n must be >=1, only >1 is unsupported.
		{"n absent", openAIChatWithExtra(""), ""},
		{"n null", openAIChatWithExtra(`"n":null`), ""},
		{"n zero", openAIChatWithExtra(`"n":0`), core.CodeInvalidRequest},
		{"n one", openAIChatWithExtra(`"n":1`), ""},
		{"n two unsupported", openAIChatWithExtra(`"n":2`), core.CodeUnsupported},
		{"n three unsupported", openAIChatWithExtra(`"n":3`), core.CodeUnsupported},
		{"n negative", openAIChatWithExtra(`"n":-1`), core.CodeInvalidRequest},
		{"n fractional", openAIChatWithExtra(`"n":1.5`), core.CodeInvalidRequest},
		{"n string", openAIChatWithExtra(`"n":"1"`), core.CodeInvalidRequest},

		// response_format: absent/null are no-ops, objects are unsupported, other shapes invalid.
		{"response_format null", openAIChatWithExtra(`"response_format":null`), ""},
		{"response_format false", openAIChatWithExtra(`"response_format":false`), core.CodeInvalidRequest},
		{"response_format object", openAIChatWithExtra(`"response_format":{"type":"json_object"}`), core.CodeUnsupported},
		{"response_format empty object", openAIChatWithExtra(`"response_format":{}`), core.CodeUnsupported},
		{"response_format true", openAIChatWithExtra(`"response_format":true`), core.CodeInvalidRequest},
		{"response_format array", openAIChatWithExtra(`"response_format":[]`), core.CodeInvalidRequest},
		{"response_format string", openAIChatWithExtra(`"response_format":"json_object"`), core.CodeInvalidRequest},
		{"response_format number", openAIChatWithExtra(`"response_format":1`), core.CodeInvalidRequest},
		// logprobs: absent/null/false are no-ops, true is unsupported, other shapes invalid.
		{"logprobs null", openAIChatWithExtra(`"logprobs":null`), ""},
		{"logprobs false", openAIChatWithExtra(`"logprobs":false`), ""},
		{"logprobs true", openAIChatWithExtra(`"logprobs":true`), core.CodeUnsupported},
		{"logprobs string", openAIChatWithExtra(`"logprobs":"true"`), core.CodeInvalidRequest},
		{"logprobs number", openAIChatWithExtra(`"logprobs":1`), core.CodeInvalidRequest},

		// tools: absent/null/empty array are fine; wrong JSON types are invalid_request, never unsupported.
		{"tools absent", openAIChatWithExtra(""), ""},
		{"tools null", openAIChatWithExtra(`"tools":null`), ""},
		{"tools empty", openAIChatWithExtra(`"tools":[]`), ""},
		{"tools false", openAIChatWithExtra(`"tools":false`), core.CodeInvalidRequest},
		{"tools object", openAIChatWithExtra(`"tools":{}`), core.CodeInvalidRequest},
		{"tools string", openAIChatWithExtra(`"tools":"x"`), core.CodeInvalidRequest},

		// stop
		{"stop absent", openAIChatWithExtra(""), ""},
		{"stop null", openAIChatWithExtra(`"stop":null`), ""},
		{"stop string", openAIChatWithExtra(`"stop":"END"`), ""},
		{"stop array", openAIChatWithExtra(`"stop":["a","b"]`), ""},
		{"stop empty array", openAIChatWithExtra(`"stop":[]`), ""},
		{"stop number", openAIChatWithExtra(`"stop":1`), core.CodeInvalidRequest},
		{"stop object", openAIChatWithExtra(`"stop":{}`), core.CodeInvalidRequest},
		{"stop bool", openAIChatWithExtra(`"stop":true`), core.CodeInvalidRequest},
		{"stop mixed array", openAIChatWithExtra(`"stop":["a",1]`), core.CodeInvalidRequest},
		{"stop null element", openAIChatWithExtra(`"stop":[null]`), core.CodeInvalidRequest},
		{"stop empty string", openAIChatWithExtra(`"stop":""`), core.CodeInvalidRequest},
		{"stop empty item", openAIChatWithExtra(`"stop":["a",""]`), core.CodeInvalidRequest},
		{"stop too many", openAIChatWithExtra(`"stop":["a","b","c","d","e"]`), core.CodeInvalidRequest},

		// messages
		{"messages missing", `{"model":"m"}`, core.CodeInvalidRequest},
		{"messages null", `{"model":"m","messages":null}`, core.CodeInvalidRequest},
		{"messages object", `{"model":"m","messages":{}}`, core.CodeInvalidRequest},
		{"messages string", `{"model":"m","messages":"hi"}`, core.CodeInvalidRequest},
		{"messages number", `{"model":"m","messages":1}`, core.CodeInvalidRequest},
		{"messages bool", `{"model":"m","messages":false}`, core.CodeInvalidRequest},
		{"messages empty array", `{"model":"m","messages":[]}`, ""},
		{"messages element null", `{"model":"m","messages":[null]}`, core.CodeInvalidRequest},
		{"messages element string", `{"model":"m","messages":["hi"]}`, core.CodeInvalidRequest},
		{"message missing role", `{"model":"m","messages":[{"content":"hi"}]}`, core.CodeInvalidRequest},
		{"message bad role", `{"model":"m","messages":[{"role":"wizard","content":"hi"}]}`, core.CodeInvalidRequest},
		{"message role number", `{"model":"m","messages":[{"role":1,"content":"hi"}]}`, core.CodeInvalidRequest},
		{"message role null", `{"model":"m","messages":[{"role":null,"content":"hi"}]}`, core.CodeInvalidRequest},
		{"message developer role", `{"model":"m","messages":[{"role":"developer","content":"hi"}]}`, ""},
		{"user content missing", `{"model":"m","messages":[{"role":"user"}]}`, core.CodeInvalidRequest},
		{"user content null", `{"model":"m","messages":[{"role":"user","content":null}]}`, core.CodeInvalidRequest},
		{"system content missing", `{"model":"m","messages":[{"role":"system"}]}`, core.CodeInvalidRequest},
		{"system content null", `{"model":"m","messages":[{"role":"system","content":null}]}`, core.CodeInvalidRequest},
		{"developer content missing", `{"model":"m","messages":[{"role":"developer"}]}`, core.CodeInvalidRequest},
		{"developer content null", `{"model":"m","messages":[{"role":"developer","content":null}]}`, core.CodeInvalidRequest},
		{"tool content missing", `{"model":"m","messages":[{"role":"tool","tool_call_id":"c"}]}`, core.CodeInvalidRequest},
		{"tool content null", `{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":null}]}`, core.CodeInvalidRequest},
		{"assistant content missing accepted", `{"model":"m","messages":[{"role":"assistant"}]}`, ""},
		{"assistant content null accepted", `{"model":"m","messages":[{"role":"assistant","content":null}]}`, ""},
		{"assistant missing content with tool_calls accepted", `{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`, ""},
		{"user with tool_calls array", `{"model":"m","messages":[{"role":"user","content":"hi","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`, core.CodeInvalidRequest},
		{"user with tool_calls empty array", `{"model":"m","messages":[{"role":"user","content":"hi","tool_calls":[]}]}`, core.CodeInvalidRequest},
		{"user with tool_calls null", `{"model":"m","messages":[{"role":"user","content":"hi","tool_calls":null}]}`, core.CodeInvalidRequest},
		{"system with tool_calls", `{"model":"m","messages":[{"role":"system","content":"hi","tool_calls":[]}]}`, core.CodeInvalidRequest},
		{"tool with tool_calls", `{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":"hi","tool_calls":[]}]}`, core.CodeInvalidRequest},

		// model
		{"model missing", `{"messages":[{"role":"user","content":"hi"}]}`, core.CodeInvalidRequest},
		{"model empty", `{"model":"","messages":[{"role":"user","content":"hi"}]}`, core.CodeInvalidRequest},
		{"model null", `{"model":null,"messages":[{"role":"user","content":"hi"}]}`, core.CodeInvalidRequest},
		{"model number", `{"model":1,"messages":[{"role":"user","content":"hi"}]}`, core.CodeInvalidRequest},

		// tool_choice and scalar types
		{"tool_choice null", openAIChatWithExtra(`"tool_choice":null`), ""},
		{"tool_choice auto", openAIChatWithExtra(`"tool_choice":"auto"`), ""},
		{"tool_choice none", openAIChatWithExtra(`"tool_choice":"none"`), ""},
		{"tool_choice required", openAIChatWithExtra(`"tool_choice":"required"`), ""},
		{"tool_choice bogus string", openAIChatWithExtra(`"tool_choice":"bogus"`), core.CodeInvalidRequest},
		{"tool_choice false", openAIChatWithExtra(`"tool_choice":false`), core.CodeInvalidRequest},
		{"tool_choice array", openAIChatWithExtra(`"tool_choice":[]`), core.CodeInvalidRequest},
		{"stream string", openAIChatWithExtra(`"stream":"true"`), core.CodeInvalidRequest},
		{"stream number", openAIChatWithExtra(`"stream":1`), core.CodeInvalidRequest},
		{"stream null", openAIChatWithExtra(`"stream":null`), ""},
		{"stream_options bool", openAIChatWithExtra(`"stream_options":true`), core.CodeInvalidRequest},
		{"stream_options array", openAIChatWithExtra(`"stream_options":[]`), core.CodeInvalidRequest},
		{"include_usage string", openAIChatWithExtra(`"stream_options":{"include_usage":"true"}`), core.CodeInvalidRequest},
		{"include_usage false", openAIChatWithExtra(`"stream_options":{"include_usage":false}`), ""},

		// request body itself
		{"invalid JSON", `{"model":"m",`, core.CodeInvalidRequest},
		{"empty body", ``, core.CodeInvalidRequest},
		{"top-level array", `[]`, core.CodeInvalidRequest},
		{"top-level null", `null`, core.CodeInvalidRequest},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, err := openAIParseRequest(t, tc.body)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			openAIWantErrorCode(t, err, tc.wantCode)
		})
	}
}

func TestOpenAINonObjectBodyErrorIsStable(t *testing.T) {
	for _, body := range []string{`[]`, `"text"`, `42`, `true`} {
		_, _, _, _, err := openAIParseRequest(t, body)
		if err == nil {
			t.Fatalf("body %s parsed unexpectedly", body)
		}
		openAIWantErrorCode(t, err, core.CodeInvalidRequest)
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Message != "request body must be a JSON object" {
			t.Fatalf("body %s error = %v, want stable non-object message", body, err)
		}
		if strings.Contains(err.Error(), "Go value") || strings.Contains(err.Error(), "json:") || strings.Contains(err.Error(), "jsontext") {
			t.Fatalf("body %s error leaked JSON implementation details: %v", body, err)
		}
	}
}

func TestParseRequestAcceptedScalarMappings(t *testing.T) {
	t.Run("sampling stop and stream options", func(t *testing.T) {
		body := `{
			"model":"alias-model",
			"messages":[{"role":"user","content":"hi"}],
			"stop":["a","b"],
			"max_tokens":12,
			"max_completion_tokens":34,
			"temperature":0.25,
			"top_p":0.75,
			"reasoning_effort":"high",
			"n":1,
			"stream":true,
			"stream_options":{"include_usage":true}
		}`
		req, stream, model, includeUsage, err := openAIParseRequest(t, body)
		if err != nil {
			t.Fatalf("parseRequest: %v", err)
		}
		if !stream || model != "alias-model" || !includeUsage {
			t.Fatalf("stream/model/includeUsage = %v/%q/%v", stream, model, includeUsage)
		}
		if !reflect.DeepEqual(req.Stop, []string{"a", "b"}) {
			t.Fatalf("stop = %#v", req.Stop)
		}
		if req.MaxTokens == nil || *req.MaxTokens != 12 || req.MaxCompletionTokens == nil || *req.MaxCompletionTokens != 34 {
			t.Fatalf("max tokens = %v/%v", req.MaxTokens, req.MaxCompletionTokens)
		}
		if req.Temperature == nil || *req.Temperature != 0.25 || req.TopP == nil || *req.TopP != 0.75 {
			t.Fatalf("temperature/top_p = %v/%v", req.Temperature, req.TopP)
		}
		if req.Reasoning == nil || req.Reasoning.Effort != "high" {
			t.Fatalf("reasoning = %#v", req.Reasoning)
		}
		if req.N != 1 || req.Model != "alias-model" || len(req.Messages) != 1 {
			t.Fatalf("request = %+v", req)
		}
	})

	t.Run("stop string", func(t *testing.T) {
		body := openAIChatWithExtra(`"stop":"END"`)
		req, _, _, _, err := openAIParseRequest(t, body)
		if err != nil {
			t.Fatalf("parseRequest: %v", err)
		}
		if !reflect.DeepEqual(req.Stop, []string{"END"}) {
			t.Fatalf("stop = %#v, want [END]", req.Stop)
		}
	})

	t.Run("reasoning effort off and empty", func(t *testing.T) {
		cases := []struct {
			extra      string
			wantEffort string
		}{
			{`"reasoning_effort":"low"`, "low"},
			{`"reasoning_effort":"off"`, ""},
			{`"reasoning_effort":null`, ""},
			{`"reasoning_effort":""`, ""},
		}
		for _, tc := range cases {
			req, _, _, _, err := openAIParseRequest(t, openAIChatWithExtra(tc.extra))
			if err != nil {
				t.Fatalf("%s: %v", tc.extra, err)
			}
			if tc.wantEffort == "" {
				if req.Reasoning != nil {
					t.Fatalf("%s: reasoning = %#v, want nil", tc.extra, req.Reasoning)
				}
				continue
			}
			if req.Reasoning == nil || req.Reasoning.Effort != tc.wantEffort {
				t.Fatalf("%s: reasoning = %#v, want effort %q", tc.extra, req.Reasoning, tc.wantEffort)
			}
		}
	})

	t.Run("tool_choice mappings", func(t *testing.T) {
		cases := []struct {
			extra string
			want  *core.ToolChoice
		}{
			{`"tool_choice":null`, nil},
			{`"tool_choice":"auto"`, &core.ToolChoice{Mode: core.ToolChoiceAuto}},
			{`"tool_choice":"none"`, &core.ToolChoice{Mode: core.ToolChoiceNone}},
			{`"tool_choice":"required"`, &core.ToolChoice{Mode: core.ToolChoiceRequired}},
			{`"tool_choice":{"type":"function","function":{"name":"lookup"}}`, &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "lookup"}},
		}
		for _, tc := range cases {
			req, _, _, _, err := openAIParseRequest(t, openAIChatWithExtra(tc.extra))
			if err != nil {
				t.Fatalf("%s: %v", tc.extra, err)
			}
			if !reflect.DeepEqual(req.ToolChoice, tc.want) {
				t.Fatalf("%s: tool_choice = %#v, want %#v", tc.extra, req.ToolChoice, tc.want)
			}
		}
	})
}

func TestParseRequestMessages(t *testing.T) {
	body := `{
		"model":"m",
		"messages":[
			{"role":"system","content":"sys"},
			{"role":"developer","content":"dev"},
			{"role":"user","content":[
				{"type":"text","text":"part1"},
				{"type":"image_url","image_url":{"url":"https://example.test/a.png"}},
				{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA","detail":"high"}},
				{"type":"text","text":"part2"}
			]},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}},
				{"id":"call_2","type":"function","function":{"name":"noargs"}},
				{"id":"call_3","type":"function","function":{"name":"empty","arguments":""}}
			]},
			{"role":"tool","tool_call_id":"call_1","content":"tool output"},
			{"role":"tool","tool_call_id":"call_2","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},
			{"role":"tool","tool_call_id":"call_3","content":""}
		]
	}`
	req, _, _, _, err := openAIParseRequest(t, body)
	if err != nil {
		t.Fatalf("parseRequest: %v", err)
	}
	messages := req.Messages
	if len(messages) != 7 {
		t.Fatalf("messages = %d, want 7", len(messages))
	}
	if messages[0].Role != core.RoleSystem || len(messages[0].Parts) != 1 || messages[0].Parts[0].Type != core.PartText || messages[0].Parts[0].Text != "sys" {
		t.Fatalf("system message = %+v", messages[0])
	}
	if messages[1].Role != core.RoleDeveloper || len(messages[1].Parts) != 1 || messages[1].Parts[0].Text != "dev" {
		t.Fatalf("developer message = %+v", messages[1])
	}
	user := messages[2]
	if user.Role != core.RoleUser || len(user.Parts) != 4 {
		t.Fatalf("user message = %+v", user)
	}
	if user.Parts[0].Type != core.PartText || user.Parts[0].Text != "part1" {
		t.Fatalf("user part 0 = %+v", user.Parts[0])
	}
	if user.Parts[1].Type != core.PartImage || user.Parts[1].Image == nil || user.Parts[1].Image.URL != "https://example.test/a.png" || user.Parts[1].Image.Detail != "" {
		t.Fatalf("user part 1 (missing detail) = %+v", user.Parts[1])
	}
	if user.Parts[2].Type != core.PartImage || user.Parts[2].Image == nil || user.Parts[2].Image.URL != "data:image/png;base64,AAA" || user.Parts[2].Image.Detail != "high" {
		t.Fatalf("user part 2 = %+v", user.Parts[2])
	}
	if user.Parts[3].Type != core.PartText || user.Parts[3].Text != "part2" {
		t.Fatalf("user part 3 = %+v", user.Parts[3])
	}
	for _, part := range user.Parts {
		if part.Type == core.PartImage && part.Image != nil && part.Image.Detail == "<nil>" {
			t.Fatalf("missing detail became <nil>: %+v", part.Image)
		}
	}
	assistant := messages[3]
	if assistant.Role != core.RoleAssistant || len(assistant.Parts) != 3 {
		t.Fatalf("assistant message = %+v", assistant)
	}
	for i, part := range assistant.Parts {
		if part.Type != core.PartToolCall || part.ToolCall == nil {
			t.Fatalf("assistant part %d = %+v, want tool call", i, part)
		}
	}
	if assistant.Parts[0].ToolCall.ID != "call_1" || assistant.Parts[0].ToolCall.Name != "lookup" || string(assistant.Parts[0].ToolCall.Arguments) != `{"q":"x"}` {
		t.Fatalf("assistant tool call 0 = %+v", assistant.Parts[0].ToolCall)
	}
	if assistant.Parts[1].ToolCall.ID != "call_2" || assistant.Parts[1].ToolCall.Name != "noargs" || string(assistant.Parts[1].ToolCall.Arguments) != "{}" {
		t.Fatalf("assistant tool call 1 = %+v", assistant.Parts[1].ToolCall)
	}
	if assistant.Parts[2].ToolCall.ID != "call_3" || assistant.Parts[2].ToolCall.Name != "empty" || string(assistant.Parts[2].ToolCall.Arguments) != "{}" {
		t.Fatalf("assistant tool call 2 = %+v", assistant.Parts[2].ToolCall)
	}

	toolMessage := messages[4]
	if toolMessage.Role != core.RoleUser || len(toolMessage.Parts) != 1 {
		t.Fatalf("tool message = %+v, want RoleUser with exactly one PartToolResult", toolMessage)
	}
	if toolMessage.Parts[0].Type != core.PartToolResult || toolMessage.Parts[0].ToolResult == nil {
		t.Fatalf("tool message part = %+v", toolMessage.Parts[0])
	}
	if toolMessage.Parts[0].ToolResult.CallID != "call_1" || toolMessage.Parts[0].ToolResult.Content != "tool output" {
		t.Fatalf("tool result = %+v", toolMessage.Parts[0].ToolResult)
	}
	for _, part := range toolMessage.Parts {
		if part.Type == core.PartText {
			t.Fatalf("tool message must not contain a duplicate PartText: %+v", toolMessage.Parts)
		}
	}
	toolParts := messages[5]
	if toolParts.Role != core.RoleUser || len(toolParts.Parts) != 1 || toolParts.Parts[0].Type != core.PartToolResult || toolParts.Parts[0].ToolResult.Content != "ab" {
		t.Fatalf("tool message with text parts = %+v", toolParts)
	}
	toolEmpty := messages[6]
	if toolEmpty.Role != core.RoleUser || len(toolEmpty.Parts) != 1 || toolEmpty.Parts[0].Type != core.PartToolResult || toolEmpty.Parts[0].ToolResult.Content != "" {
		t.Fatalf("tool message with empty content = %+v", toolEmpty)
	}
}

func TestParseRequestToolsMapping(t *testing.T) {
	body := `{
		"model":"m",
		"messages":[{"role":"user","content":"hi"}],
		"tools":[
			{"type":"function","function":{"name":"lookup","description":"desc","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}},
			{"type":"function","function":{"name":"plain","description":null,"parameters":null}}
		]
	}`
	req, _, _, _, err := openAIParseRequest(t, body)
	if err != nil {
		t.Fatalf("parseRequest: %v", err)
	}
	if len(req.Tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(req.Tools))
	}
	if req.Tools[0].Name != "lookup" || req.Tools[0].Description != "desc" {
		t.Fatalf("tool 0 = %+v", req.Tools[0])
	}
	var schema map[string]any
	if err := json.Unmarshal(req.Tools[0].Schema, &schema); err != nil {
		t.Fatalf("tool 0 schema is not valid JSON: %v: %s", err, req.Tools[0].Schema)
	}
	if schema["type"] != "object" {
		t.Fatalf("tool 0 schema = %v", schema)
	}
	if req.Tools[1].Name != "plain" || req.Tools[1].Description != "" || len(req.Tools[1].Schema) != 0 {
		t.Fatalf("tool 1 = %+v", req.Tools[1])
	}
}

func TestParseRequestRejectsMalformedContentAndToolCalls(t *testing.T) {
	messageBody := func(messages string) string {
		return `{"model":"m","messages":` + messages + `}`
	}
	cases := []struct {
		name string
		body string
	}{
		{"content number", messageBody(`[{"role":"user","content":123}]`)},
		{"content bool", messageBody(`[{"role":"user","content":true}]`)},
		{"content object", messageBody(`[{"role":"user","content":{"text":"hi"}}]`)},
		{"content array element non-object", messageBody(`[{"role":"user","content":[1]}]`)},
		{"text part missing text", messageBody(`[{"role":"user","content":[{"type":"text"}]}]`)},
		{"text part null text", messageBody(`[{"role":"user","content":[{"type":"text","text":null}]}]`)},
		{"text part numeric text", messageBody(`[{"role":"user","content":[{"type":"text","text":5}]}]`)},
		{"part missing type", messageBody(`[{"role":"user","content":[{"text":"hi"}]}]`)},
		{"part null", messageBody(`[{"role":"user","content":[null]}]`)},
		{"part unknown type", messageBody(`[{"role":"user","content":[{"type":"input_audio","input_audio":{}}]}]`)},
		{"image missing object", messageBody(`[{"role":"user","content":[{"type":"image_url"}]}]`)},
		{"image string", messageBody(`[{"role":"user","content":[{"type":"image_url","image_url":"https://x"}]}]`)},
		{"image missing url", messageBody(`[{"role":"user","content":[{"type":"image_url","image_url":{}}]}]`)},
		{"image numeric url", messageBody(`[{"role":"user","content":[{"type":"image_url","image_url":{"url":1}}]}]`)},
		{"image numeric detail", messageBody(`[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x","detail":1}}]}]`)},
		{"image object detail", messageBody(`[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x","detail":{}}}]}]`)},
		{"tool missing tool_call_id", messageBody(`[{"role":"tool","content":"x"}]`)},
		{"tool empty tool_call_id", messageBody(`[{"role":"tool","tool_call_id":"","content":"x"}]`)},
		{"tool numeric tool_call_id", messageBody(`[{"role":"tool","tool_call_id":1,"content":"x"}]`)},
		{"tool missing content", messageBody(`[{"role":"tool","tool_call_id":"c"}]`)},
		{"tool null content", messageBody(`[{"role":"tool","tool_call_id":"c","content":null}]`)},
		{"tool numeric content", messageBody(`[{"role":"tool","tool_call_id":"c","content":1}]`)},
		{"tool object content", messageBody(`[{"role":"tool","tool_call_id":"c","content":{}}]`)},
		{"tool array image content", messageBody(`[{"role":"tool","tool_call_id":"c","content":[{"type":"image_url","image_url":{"url":"https://x"}}]}]`)},
		{"tool_calls object", messageBody(`[{"role":"assistant","tool_calls":{}}]`)},
		{"tool_calls false", messageBody(`[{"role":"assistant","tool_calls":false}]`)},
		{"tool_calls element null", messageBody(`[{"role":"assistant","tool_calls":[null]}]`)},
		{"tool_calls element string", messageBody(`[{"role":"assistant","tool_calls":["x"]}]`)},
		{"tool call missing id", messageBody(`[{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"f"}}]}]`)},
		{"tool call empty id", messageBody(`[{"role":"assistant","tool_calls":[{"id":"","type":"function","function":{"name":"f"}}]}]`)},
		{"tool call numeric id", messageBody(`[{"role":"assistant","tool_calls":[{"id":1,"type":"function","function":{"name":"f"}}]}]`)},
		{"tool call missing type", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","function":{"name":"f","arguments":"{}"}}]}]`)},
		{"tool call empty type", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"","function":{"name":"f","arguments":"{}"}}]}]`)},
		{"tool call null type", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":null,"function":{"name":"f","arguments":"{}"}}]}]`)},
		{"tool call missing function", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function"}]}]`)},
		{"tool call null function", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":null}]}]`)},
		{"tool call string function", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":"x"}]}]`)},
		{"tool call missing name", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{}}]}]`)},
		{"tool call empty name", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":""}}]}]`)},
		{"tool call numeric name", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":1}}]}]`)},
		{"tool call invalid JSON arguments string", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{"}}]}]`)},
		{"tool call array arguments string", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"[]"}}]}]`)},
		{"tool call null arguments string", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"null"}}]}]`)},
		{"tool call numeric arguments", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":1}}]}]`)},
		{"tool call object arguments", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":{"q":"x"}}}]}]`)},
		{"tool call bool arguments", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":true}}]}]`)},
		{"tool call unexpected type", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":"other","function":{"name":"f"}}]}]`)},
		{"tool call numeric type", messageBody(`[{"role":"assistant","tool_calls":[{"id":"c","type":1,"function":{"name":"f"}}]}]`)},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, err := openAIParseRequest(t, tc.body)
			if err == nil {
				t.Fatalf("unexpected success for body %s", tc.body)
			}
			openAIWantErrorCode(t, err, core.CodeInvalidRequest)
		})
	}
}

func TestParseRequestRejectsMalformedToolsAndToolChoice(t *testing.T) {
	cases := []struct {
		name  string
		extra string
	}{
		{"tool element null", `"tools":[null]`},
		{"tool element string", `"tools":["x"]`},
		{"tool missing type", `"tools":[{"function":{"name":"f"}}]`},
		{"tool empty type", `"tools":[{"type":"","function":{"name":"f"}}]`},
		{"tool null type", `"tools":[{"type":null,"function":{"name":"f"}}]`},
		{"tool missing function", `"tools":[{"type":"function"}]`},
		{"tool null function", `"tools":[{"type":"function","function":null}]`},
		{"tool empty name", `"tools":[{"type":"function","function":{"name":""}}]`},
		{"tool numeric name", `"tools":[{"type":"function","function":{"name":1}}]`},
		{"tool numeric description", `"tools":[{"type":"function","function":{"name":"f","description":1}}]`},
		{"tool bool parameters", `"tools":[{"type":"function","function":{"name":"f","parameters":false}}]`},
		{"tool array parameters", `"tools":[{"type":"function","function":{"name":"f","parameters":[]}}]`},
		{"tool string parameters", `"tools":[{"type":"function","function":{"name":"f","parameters":"{}"}}]`},
		{"tool other type", `"tools":[{"type":"other","function":{"name":"f"}}]`},
		{"tool numeric type", `"tools":[{"type":1,"function":{"name":"f"}}]`},
		{"tool_choice missing type", `"tool_choice":{"function":{"name":"f"}}`},
		{"tool_choice empty type", `"tool_choice":{"type":"","function":{"name":"f"}}`},
		{"tool_choice null type", `"tool_choice":{"type":null,"function":{"name":"f"}}`},
		{"tool_choice missing function", `"tool_choice":{"type":"function"}`},
		{"tool_choice null function", `"tool_choice":{"type":"function","function":null}`},
		{"tool_choice missing name", `"tool_choice":{"type":"function","function":{}}`},
		{"tool_choice empty name", `"tool_choice":{"type":"function","function":{"name":""}}`},
		{"tool_choice numeric name", `"tool_choice":{"type":"function","function":{"name":1}}`},
		{"tool_choice other type", `"tool_choice":{"type":"other","function":{"name":"f"}}`},
		{"tool_choice numeric type", `"tool_choice":{"type":1,"function":{"name":"f"}}`},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, err := openAIParseRequest(t, openAIChatWithExtra(tc.extra))
			if err == nil {
				t.Fatalf("unexpected success for %s", tc.extra)
			}
			openAIWantErrorCode(t, err, core.CodeInvalidRequest)
		})
	}
}

func TestParseRequestLogsUnknownFieldsWithoutValues(t *testing.T) {
	old := slog.Default()
	defer slog.SetDefault(old)
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	body := `{
		"model":"m",
		"messages":[{"role":"user","content":"hi","mystery_message":"MESSAGE_SECRET_VALUE"}],
		"mystery_top":"TOP_SECRET_VALUE"
	}`
	if _, _, _, _, err := openAIParseRequest(t, body); err != nil {
		t.Fatalf("parseRequest: %v", err)
	}
	got := logs.String()
	for _, field := range []string{"mystery_top", "mystery_message"} {
		if !strings.Contains(got, field) {
			t.Fatalf("debug logs missing unknown field name %q: %s", field, got)
		}
	}
	for _, value := range []string{"TOP_SECRET_VALUE", "MESSAGE_SECRET_VALUE"} {
		if strings.Contains(got, value) {
			t.Fatalf("debug logs leaked unknown field value %q: %s", value, got)
		}
	}
	if !strings.Contains(got, "unknown") {
		t.Fatalf("debug logs do not describe an ignored unknown field: %s", got)
	}
}

func TestSanitizeErrorMessagePatterns(t *testing.T) {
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

func TestSanitizeErrorMessageTruncation(t *testing.T) {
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

type openAIGatewayProvider struct {
	meta        core.Meta
	cat         core.Catalog
	models      func(ctx context.Context) (core.Catalog, error)
	modelsCalls int
	chat        func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error
	chatCalls   int
}

func (p *openAIGatewayProvider) Meta() core.Meta { return p.meta }

func (p *openAIGatewayProvider) Status(context.Context) core.Status { return core.Status{} }

func (p *openAIGatewayProvider) Models(ctx context.Context) (core.Catalog, error) {
	p.modelsCalls++
	if p.models != nil {
		return p.models(ctx)
	}
	return p.cat, nil
}

func (p *openAIGatewayProvider) Chat(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
	p.chatCalls++
	if p.chat != nil {
		return p.chat(ctx, req, emit)
	}
	return nil
}

func (p *openAIGatewayProvider) Close() error { return nil }

func openAINewGatewayService(t *testing.T, provider core.Provider) (*gateway.Service, *usage.Store) {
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

func openAIGatewayCatalog() core.Catalog {
	return core.Catalog{Models: []core.Model{{
		ID:           "m1",
		Name:         "M1",
		MaxOutput:    4096,
		Capabilities: core.ModelCapabilities{Images: true, Tools: true, Reasoning: true, Efforts: []string{"low", "high"}},
	}}}
}

func TestChatCompletionsGatewayAccounting(t *testing.T) {
	cat := openAIGatewayCatalog()
	t.Run("CountTokens precheck failure records exactly one error", func(t *testing.T) {
		for _, stream := range []bool{false, true} {
			stream := stream
			t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
				provider := &openAIGatewayProvider{
					meta: core.Meta{ID: "p", Name: "P"},
					cat:  cat,
				}
				gw, store := openAINewGatewayService(t, provider)
				handler := NewChatCompletionsHandler(gw, "p")
				body := fmt.Sprintf(`{"model":"missing","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
				w := openAIPostChat(t, handler, body)
				if w.Code != http.StatusNotFound {
					t.Fatalf("status = %d, want 404, body=%s", w.Code, w.Body.String())
				}
				detail := openAIDecodeError(t, w.Body.Bytes())
				if detail.Type != "not_found_error" || detail.Code != "not_found" {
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
				if rec.Provider != "p" || rec.Protocol != "openai" || rec.RequestedModel != "missing" || rec.Model != "" {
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

	t.Run("CountTokens failure neither retries Models nor reaches Chat", func(t *testing.T) {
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
				wantCode:   "upstream_unavailable",
			},
			{
				name:       "non-core error is internal",
				modelErr:   errors.New("models temporarily unavailable"),
				wantStatus: http.StatusInternalServerError,
				wantType:   "api_error",
				wantCode:   "internal",
			},
		}
		for _, tc := range cases {
			tc := tc
			for _, stream := range []bool{false, true} {
				stream := stream
				t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
					provider := &openAIGatewayProvider{
						meta: core.Meta{ID: "p", Name: "P"},
						cat:  cat,
					}
					provider.models = func(context.Context) (core.Catalog, error) {
						if provider.modelsCalls == 1 {
							// 第二次若被调用就会成功：旧兜底会在此重新预检并触达 provider.Chat。
							return core.Catalog{}, tc.modelErr
						}
						return cat, nil
					}
					gw, store := openAINewGatewayService(t, provider)
					handler := NewChatCompletionsHandler(gw, "p")
					body := fmt.Sprintf(`{"model":"m1","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
					w := openAIPostChat(t, handler, body)
					if w.Code != tc.wantStatus {
						t.Fatalf("status = %d, want %d, body=%s", w.Code, tc.wantStatus, w.Body.String())
					}
					if got := w.Header().Get("Content-Type"); got != "application/json" {
						t.Fatalf("Content-Type = %q, want application/json", got)
					}
					detail := openAIDecodeError(t, w.Body.Bytes())
					if detail.Type != tc.wantType || detail.Code != tc.wantCode || detail.Message != "models temporarily unavailable" {
						t.Fatalf("error detail = %+v, want type=%s code=%s and CountTokens message", detail, tc.wantType, tc.wantCode)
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
					if rec.Provider != "p" || rec.Protocol != "openai" || rec.RequestedModel != "m1" || rec.Model != "" {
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
		for _, stream := range []bool{false, true} {
			stream := stream
			t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
				provider := &openAIGatewayProvider{
					meta: core.Meta{ID: "p", Name: "P"},
					cat:  cat,
					chat: openAIProviderEmitEvents(events...),
				}
				gw, store := openAINewGatewayService(t, provider)
				handler := NewChatCompletionsHandler(gw, "p")
				body := fmt.Sprintf(`{"model":"m1","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
				w := openAIPostChat(t, handler, body)
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
				}
				if stream {
					_ = openAISSEChunks(t, w.Body.String())
				} else if msg, _ := openAICompletionMessage(t, openAIDecodeMap(t, w.Body.Bytes())); msg["content"] != "hello" {
					t.Fatalf("message = %v", msg)
				}
				if provider.chatCalls != 1 {
					t.Fatalf("provider chat calls = %d, want 1", provider.chatCalls)
				}
				records := store.Records()
				if len(records) != 1 {
					t.Fatalf("usage records = %d, want exactly 1: %+v", len(records), records)
				}
				rec := records[0]
				if rec.Provider != "p" || rec.Protocol != "openai" || rec.RequestedModel != "m1" || rec.Model != "m1" {
					t.Fatalf("record identity = %+v", rec)
				}
				if rec.InputTokens != tokens.CountInput(core.ChatRequest{Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}}}) {
					t.Fatalf("input tokens = %d, want CountInput of request", rec.InputTokens)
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
		provider := &openAIGatewayProvider{meta: core.Meta{ID: "p", Name: "P"}, cat: cat}
		gw, store := openAINewGatewayService(t, provider)
		handler := NewChatCompletionsHandler(gw, "p")
		w := openAIPostChat(t, handler, `{"model":"m1","stream":false}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400, body=%s", w.Code, w.Body.String())
		}
		detail := openAIDecodeError(t, w.Body.Bytes())
		if detail.Type != "invalid_request_error" || detail.Code != "invalid_request" {
			t.Fatalf("error detail = %+v", detail)
		}
		if provider.chatCalls != 0 {
			t.Fatalf("parse error reached provider.Chat %d times", provider.chatCalls)
		}
		records := store.Records()
		if len(records) != 1 {
			t.Fatalf("usage records = %d, want exactly 1: %+v", len(records), records)
		}
		rec := records[0]
		if rec.Provider != "p" || rec.Protocol != "openai" || rec.RequestedModel != "m1" || rec.Model != "" {
			t.Fatalf("record identity = %+v", rec)
		}
		if rec.InputTokens != 0 || rec.OutputTokens != 0 || rec.Status != "error" || rec.ErrorCode != string(core.CodeInvalidRequest) || rec.HTTPStatus != http.StatusBadRequest || rec.ErrorSummary == "" {
			t.Fatalf("record status = %+v", rec)
		}
	})
}
