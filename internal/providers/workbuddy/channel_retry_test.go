package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

type wbRetryMessage struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
	ToolCallID string `json:"tool_call_id"`
}

func wbRetryMessages(t *testing.T, body []byte) []wbRetryMessage {
	t.Helper()
	raw := wbTask7DecodeJSON(t, body)
	var messages []wbRetryMessage
	if err := json.Unmarshal(raw["messages"], &messages); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	return messages
}

func wbRetryContent(t *testing.T, m wbRetryMessage) string {
	t.Helper()
	var content string
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return ""
	}
	if err := json.Unmarshal(m.Content, &content); err != nil {
		t.Fatalf("decode message content %s: %v", m.Content, err)
	}
	return content
}

func wbRetryRoles(messages []wbRetryMessage) []string {
	roles := make([]string, len(messages))
	for i, m := range messages {
		roles[i] = m.Role
	}
	return roles
}

type wbRetryRequestLog struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (l *wbRetryRequestLog) add(body []byte) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bodies = append(l.bodies, append([]byte(nil), body...))
	return len(l.bodies)
}

func (l *wbRetryRequestLog) snapshot() [][]byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([][]byte, len(l.bodies))
	for i := range l.bodies {
		out[i] = append([]byte(nil), l.bodies[i]...)
	}
	return out
}

const wbRetryChannelBody = `{"status":400,"code":11128,"msg":"Illegal API invocation from an unapproved channel","requestId":"rid-channel","retry_policy":{"retry":false},"displayMsg":{"en":"Request blocked"}}`

func wbRetryServer(t *testing.T, log *wbRetryRequestLog, failFirst bool, alwaysFail bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
			return
		}
		n := log.add(body)
		if alwaysFail || (failFirst && n == 1) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, wbRetryChannelBody)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, wbTask7SimpleSSE)
	}))
}

func TestChatRelocatesInstructionsAndRetriesChannelRejectionOnce(t *testing.T) {
	isolateAuthEnv(t)
	log := &wbRetryRequestLog{}
	srv := wbRetryServer(t, log, true, false)
	defer srv.Close()
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("retry-token", "")))

	systemText := "You are DeepSeek Harness. " + strings.Repeat("Follow workspace rules carefully. ", 10)
	assistantText := "Earlier assistant response with DeepSeek Harness and " + strings.Repeat("details that matter ", 6)
	userText := "current question"
	toolArgs := `{"path":"notes.txt"}`
	req := core.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []core.Message{
			wbChannelMessage(core.RoleSystem, systemText),
			wbChannelMessage(core.RoleUser, userText),
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartText, Text: assistantText},
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "call_1", Name: "read", Arguments: json.RawMessage(toolArgs)}},
			}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_1", Content: "file body"}}}},
		},
		Tools: []core.Tool{{
			Name:        "read",
			Description: "Read a workspace file " + strings.Repeat("carefully ", 8),
			Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
		ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceAuto},
	}

	var events []core.StreamEvent
	err := p.Chat(context.Background(), req, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatalf("channel-rejected request should recover after one retry: %v", err)
	}
	if len(events) == 0 || events[len(events)-1].Kind != core.EventFinish {
		t.Fatalf("events after successful retry = %#v", events)
	}
	bodies := log.snapshot()
	if len(bodies) != 2 {
		t.Fatalf("upstream attempts = %d, want exactly 2", len(bodies))
	}

	first := wbRetryMessages(t, bodies[0])
	if got, want := strings.Join(wbRetryRoles(first), ","), "system,user,user,assistant,tool"; got != want {
		t.Fatalf("first attempt roles = %s, want %s", got, want)
	}
	if got := wbRetryContent(t, first[0]); got != workBuddySystemPlaceholder {
		t.Fatalf("first system = %q", got)
	}
	if got, want := wbRetryContent(t, first[1]), workBuddyInstructionFrame+systemText; got != want {
		t.Fatalf("first attempt instructions are not relocated verbatim (got %d bytes, want %d)", len(got), len(want))
	}
	if got := wbRetryContent(t, first[2]); got != userText {
		t.Fatalf("first attempt changed user text: %q", got)
	}
	if got := wbRetryContent(t, first[3]); got != assistantText {
		t.Fatalf("first attempt changed assistant text: %q", got)
	}
	if len(first[3].ToolCalls) != 1 || first[3].ToolCalls[0].Function.Name != "read" || first[3].ToolCalls[0].Function.Arguments != toolArgs {
		t.Fatalf("first attempt tool calls = %#v", first[3].ToolCalls)
	}
	if first[4].ToolCallID != "call_1" || wbRetryContent(t, first[4]) != "file body" {
		t.Fatalf("first attempt tool result = %#v", first[4])
	}

	second := wbRetryMessages(t, bodies[1])
	if got, want := strings.Join(wbRetryRoles(second), ","), "system,user,user,assistant,tool"; got != want {
		t.Fatalf("retry roles = %s, want %s", got, want)
	}
	if got := wbRetryContent(t, second[0]); got != workBuddySystemPlaceholder {
		t.Fatalf("retry system = %q", got)
	}
	frame := wbRetryContent(t, second[1])
	if !strings.HasPrefix(frame, workBuddyInstructionFrame) {
		t.Fatalf("retry frame prefix missing: %q", frame[:min(len(frame), 80)])
	}
	frameBody := strings.TrimPrefix(frame, workBuddyInstructionFrame)
	if !strings.Contains(frameBody, workBuddyChannelSeparator) || strings.Contains(frameBody, "DeepSeek Harness") {
		t.Fatalf("retry frame not visibly separated / neutralized: %q", frameBody[:min(len(frameBody), 200)])
	}
	if got := wbChannelRestoreMarked(frameBody); got != systemText {
		t.Fatalf("retry frame content changed beyond visible markers: got %q want %q", got, systemText)
	}
	assistant := wbRetryContent(t, second[3])
	if !strings.Contains(assistant, workBuddyChannelSeparator) || strings.Contains(assistant, "DeepSeek Harness") {
		t.Fatalf("retry assistant text not visibly separated / neutralized: %q", assistant)
	}
	if got := wbChannelRestoreMarked(assistant); got != assistantText {
		t.Fatalf("retry assistant content changed beyond visible markers: got %q want %q", got, assistantText)
	}
	if got := wbRetryContent(t, second[2]); got != userText {
		t.Fatalf("retry changed ordinary user text: %q", got)
	}
	if len(second[3].ToolCalls) != 1 || second[3].ToolCalls[0].Function.Name != "read" || second[3].ToolCalls[0].Function.Arguments != toolArgs {
		t.Fatalf("retry changed tool calls: %#v", second[3].ToolCalls)
	}
	if second[4].ToolCallID != "call_1" || wbRetryContent(t, second[4]) != "file body" {
		t.Fatalf("retry changed tool result: %#v", second[4])
	}

	firstRaw := wbTask7DecodeJSON(t, bodies[0])
	secondRaw := wbTask7DecodeJSON(t, bodies[1])
	for _, field := range []string{"model", "tools", "tool_choice", "stream"} {
		if !bytes.Equal(firstRaw[field], secondRaw[field]) {
			t.Fatalf("retry changed top-level field %q: %s -> %s", field, firstRaw[field], secondRaw[field])
		}
	}
	if model, _ := wbTask7StringField(t, firstRaw, "model"); model != "deepseek-v4.1-flash" {
		t.Fatalf("upstream model = %q", model)
	}
	for _, declaration := range [][]byte{firstRaw["tools"], secondRaw["tools"]} {
		if !bytes.Contains(declaration, []byte("Read a workspace file")) {
			t.Fatalf("tools declaration unexpectedly altered: %s", declaration)
		}
	}
}

func TestChatDoesNotRetryNonChannelBadRequest(t *testing.T) {
	isolateAuthEnv(t)
	log := &wbRetryRequestLog{}
	var calls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		log.add(body)
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"status":400,"code":12345,"msg":"context length exceeded","requestId":"rid-other"}`)
	}))
	defer srv.Close()
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("retry-token", "")))
	err := p.Chat(context.Background(), core.ChatRequest{
		Model:    "deepseek-v4.1-flash",
		Messages: []core.Message{wbChannelMessage(core.RoleSystem, "be helpful"), wbChannelMessage(core.RoleUser, "hi")},
	}, func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeInvalidRequest {
		t.Fatalf("non-channel 400 error = %#v", err)
	}
	if len(log.snapshot()) != 1 || calls != 1 {
		t.Fatalf("non-channel 400 was retried: bodies=%d calls=%d", len(log.snapshot()), calls)
	}
	if !strings.Contains(err.Error(), "context length exceeded") {
		t.Fatalf("original 400 message lost: %v", err)
	}
}

func TestChatRetriesChannelRejectionOnlyOnce(t *testing.T) {
	isolateAuthEnv(t)
	log := &wbRetryRequestLog{}
	srv := wbRetryServer(t, log, false, true)
	defer srv.Close()
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("retry-token", "")))
	var events []core.StreamEvent
	err := p.Chat(context.Background(), core.ChatRequest{
		Model:    "deepseek-v4.1-flash",
		Messages: []core.Message{wbChannelMessage(core.RoleSystem, strings.Repeat("guard me ", 8)), wbChannelMessage(core.RoleUser, "hi")},
	}, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeInvalidRequest {
		t.Fatalf("second channel rejection error = %#v", err)
	}
	if len(log.snapshot()) != 2 {
		t.Fatalf("upstream attempts = %d, want exactly 2", len(log.snapshot()))
	}
	if len(events) != 0 {
		t.Fatalf("events were emitted despite failed attempts: %#v", events)
	}
	if !strings.Contains(err.Error(), "11128") {
		t.Fatalf("final error lost upstream channel summary: %v", err)
	}
}

func TestChatRetriesChannelRejectionFromAssistantText(t *testing.T) {
	isolateAuthEnv(t)
	log := &wbRetryRequestLog{}
	srv := wbRetryServer(t, log, true, false)
	defer srv.Close()
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("retry-token", "")))
	assistantText := "Earlier assistant text with DeepSeek Harness and " + strings.Repeat("content that upstream inspects ", 5)
	req := core.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []core.Message{
			wbChannelMessage(core.RoleUser, "follow-up question"),
			wbChannelMessage(core.RoleAssistant, assistantText),
		},
	}
	err := p.Chat(context.Background(), req, func(core.StreamEvent) error { return nil })
	if err != nil {
		t.Fatalf("assistant-text channel rejection should recover: %v", err)
	}
	bodies := log.snapshot()
	if len(bodies) != 2 {
		t.Fatalf("upstream attempts = %d, want 2", len(bodies))
	}
	first := wbRetryMessages(t, bodies[0])
	if got := wbRetryContent(t, first[1]); got != assistantText {
		t.Fatalf("first attempt without system instructions should keep assistant text unchanged: %q", got)
	}
	second := wbRetryMessages(t, bodies[1])
	assistant := wbRetryContent(t, second[1])
	if !strings.Contains(assistant, workBuddyChannelSeparator) || strings.Contains(assistant, "DeepSeek Harness") {
		t.Fatalf("retry did not mark inspected assistant text: %q", assistant)
	}
	if got := wbChannelRestoreMarked(assistant); got != assistantText {
		t.Fatalf("assistant text changed beyond markers: got %q want %q", got, assistantText)
	}
	if got := wbRetryContent(t, second[0]); got != "follow-up question" {
		t.Fatalf("ordinary user text changed: %q", got)
	}
}
