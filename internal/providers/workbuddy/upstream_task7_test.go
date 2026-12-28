package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
)

const wbTask7SimpleSSE = "data: {\"id\":\"c-simple\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
	"data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

func wbTask7FreshAuth(access, refresh string) *Auth {
	return &Auth{
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresAt:    time.Now().Add(time.Hour).UnixMilli(),
	}
}

func wbTask7Provider(srv *httptest.Server, auth *AuthStore) *Provider {
	return &Provider{
		client:  srv.Client(),
		auth:    auth,
		baseURL: srv.URL,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func wbTask7AuthStoreForServer(srv *httptest.Server, cache *Auth) *AuthStore {
	return &AuthStore{client: srv.Client(), baseURL: srv.URL, cache: cache}
}

func wbTask7DecodeJSON(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode JSON %q: %v", b, err)
	}
	return m
}

func wbTask7IntField(t *testing.T, raw map[string]json.RawMessage, name string) (int, bool) {
	t.Helper()
	v, ok := raw[name]
	if !ok {
		return 0, false
	}
	var n int
	if err := json.Unmarshal(v, &n); err != nil {
		t.Fatalf("field %s: %v", name, err)
	}
	return n, true
}

func wbTask7StringField(t *testing.T, raw map[string]json.RawMessage, name string) (string, bool) {
	t.Helper()
	v, ok := raw[name]
	if !ok {
		return "", false
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		t.Fatalf("field %s: %v", name, err)
	}
	return s, true
}

func wbTask7BoolField(t *testing.T, raw map[string]json.RawMessage, name string) (bool, bool) {
	t.Helper()
	v, ok := raw[name]
	if !ok {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(v, &b); err != nil {
		t.Fatalf("field %s: %v", name, err)
	}
	return b, true
}

func TestTask7ChatTextReasoningToolsParallelSSEAndUsageIgnored(t *testing.T) {
	isolateAuthEnv(t)
	bodyCh := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		bodyCh <- b
		w.Header().Set("Content-Type", "text/event-stream")
		stream := strings.Join([]string{
			`data: {"id":"chatcmpl-7","model":"hy3","choices":[{"delta":{"role":"assistant"}}]}`,
			`data: {"choices":[{"delta":{"reasoning_content":"先想"}}]}`,
			`data: {"choices":[{"delta":{"content":"你"}}]}`,
			`data: {"choices":[{"delta":{"content":"好"}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_weather","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_time","type":"function","function":{"name":"get_time","arguments":"{\"tz\":\"UTC\"}"}}]}}]}`,
			`data: {"choices":[{"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":999,"completion_tokens":888}}`,
			`data: [DONE]`,
			``,
		}, "\n\n")
		_, _ = w.Write([]byte(stream))
	}))
	defer srv.Close()
	auth := wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("tool-token", ""))
	p := wbTask7Provider(srv, auth)
	req := core.ChatRequest{
		Model: "hy3",
		Messages: []core.Message{
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "weather and time"}}},
		},
	}
	var events []core.StreamEvent
	err := p.Chat(context.Background(), req, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 10 {
		t.Fatalf("event count=%d (usage chunk must be ignored): %+v", len(events), events)
	}
	if events[0].Kind != core.EventStart || events[0].MessageID != "chatcmpl-7" || events[0].Model != "hy3" {
		t.Fatalf("start event: %+v", events[0])
	}
	if events[len(events)-1].Kind != core.EventFinish || events[len(events)-1].FinishReason != core.FinishToolCalls {
		t.Fatalf("finish event: %+v", events[len(events)-1])
	}
	var text, reasoning strings.Builder
	starts := map[int]core.StreamEvent{}
	args := map[int]string{}
	for _, e := range events {
		switch e.Kind {
		case core.EventTextDelta:
			text.WriteString(e.Text)
		case core.EventReasoningDelta:
			reasoning.WriteString(e.Text)
		case core.EventToolCallStart:
			if e.Index == nil {
				t.Fatalf("tool call start missing index: %+v", e)
			}
			starts[*e.Index] = e
		case core.EventToolCallDelta:
			if e.Index == nil {
				t.Fatalf("tool call delta missing index: %+v", e)
			}
			args[*e.Index] += e.ArgsDelta
		}
	}
	if text.String() != "你好" || reasoning.String() != "先想" {
		t.Fatalf("text=%q reasoning=%q", text.String(), reasoning.String())
	}
	if len(starts) != 2 || starts[0].ToolCallID != "call_weather" || starts[0].ToolName != "get_weather" ||
		starts[1].ToolCallID != "call_time" || starts[1].ToolName != "get_time" {
		t.Fatalf("parallel tool starts: %+v", starts)
	}
	if args[0] != `{"city":"Paris"}` || args[1] != `{"tz":"UTC"}` {
		t.Fatalf("parallel tool argument fragments: %+v", args)
	}
	if !json.Valid([]byte(args[0])) || !json.Valid([]byte(args[1])) {
		t.Fatalf("tool arguments are not complete JSON: %+v", args)
	}
	sent := wbTask7DecodeJSON(t, <-bodyCh)
	if stream, _ := wbTask7BoolField(t, sent, "stream"); !stream {
		t.Fatalf("stream field: %s", sent["stream"])
	}
	if model, _ := wbTask7StringField(t, sent, "model"); model != "hy3" {
		t.Fatalf("model field: %q", model)
	}
}

func TestTask7ChatRequestRulesAndHeaders(t *testing.T) {
	isolateAuthEnv(t)
	headerCh := make(chan http.Header, 1)
	bodyCh := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headerCh <- r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		bodyCh <- b
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(wbTask7SimpleSSE))
	}))
	defer srv.Close()
	auth := &Auth{
		AccessToken: "header-token", RefreshToken: "",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
		UID:       "uid-header", EnterpriseID: "ent-header", Domain: "domain-header",
	}
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, auth))
	p.appVersion = "7.8.9"
	p.cliVersion = "1.2.3"
	maxTokens := 321
	temp := 0.7
	req := core.ChatRequest{
		Model: "hy3",
		Messages: []core.Message{
			{Role: core.RoleDeveloper, Parts: []core.Part{{Type: core.PartText, Text: "be helpful"}}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}},
		},
		Tools:       []core.Tool{{Name: "calc", Description: "calculator", Schema: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice:  &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "calc"},
		MaxTokens:   &maxTokens,
		Temperature: &temp,
		Reasoning:   &core.Reasoning{Effort: "high"},
	}
	var events []core.StreamEvent
	if err := p.Chat(context.Background(), req, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[0].Kind != core.EventStart {
		t.Fatalf("events: %+v", events)
	}
	headers := <-headerCh
	wantHeaders := map[string]string{
		"Content-Type":    "application/json",
		"Authorization":   "Bearer header-token",
		"User-Agent":      "WorkBuddy/7.8.9 WorkBuddy/7.8.9 CLI/1.2.3",
		"X-IDE-Type":      "WorkBuddy",
		"X-IDE-Name":      "WorkBuddy",
		"X-IDE-Version":   "7.8.9",
		"X-Product":       "SaaS",
		"X-User-Id":       "uid-header",
		"X-Enterprise-Id": "ent-header",
		"X-Domain":        "domain-header",
	}
	for name, want := range wantHeaders {
		if got := headers.Get(name); got != want {
			t.Errorf("header %s = %q, want %q", name, got, want)
		}
	}
	seenUUID := map[string]bool{}
	for _, name := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Conversation-Message-ID"} {
		value := headers.Get(name)
		if _, err := uuid.Parse(value); err != nil || seenUUID[value] {
			t.Errorf("header %s must be a fresh valid UUID: %q", name, value)
		}
		seenUUID[value] = true
	}

	sent := wbTask7DecodeJSON(t, <-bodyCh)
	if stream, _ := wbTask7BoolField(t, sent, "stream"); !stream {
		t.Fatalf("stream: %s", sent["stream"])
	}
	if _, ok := sent["max_tokens"]; ok {
		t.Fatal("max_tokens must not be sent by WorkBuddy")
	}
	if got, ok := wbTask7IntField(t, sent, "max_completion_tokens"); !ok || got != 321 {
		t.Fatalf("max_completion_tokens = %d present=%v", got, ok)
	}
	var messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(sent["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 3 || messages[0].Role != "system" || messages[0].Content != workBuddySystemPlaceholder ||
		messages[1].Role != "user" || messages[1].Content != workBuddyInstructionFrame+"be helpful" ||
		messages[2].Role != "user" || messages[2].Content != "hi" {
		t.Fatalf("developer instructions must be relocated into the leading user message: %+v", messages)
	}
	var toolChoice string
	if err := json.Unmarshal(sent["tool_choice"], &toolChoice); err != nil || toolChoice != "required" {
		t.Fatalf("tool_choice = %q err=%v", toolChoice, err)
	}
	if effort, _ := wbTask7StringField(t, sent, "reasoning_effort"); effort != "high" {
		t.Fatalf("reasoning_effort = %q", effort)
	}
	if _, ok := sent["tools"]; !ok {
		t.Fatal("tools must remain when tool_choice is required")
	}

	// 缺省身份和版本必须采用保守常量，且不得混入空身份头。
	defaultReq := httptest.NewRequest(http.MethodPost, "http://example.invalid/v2/chat/completions", nil)
	setCommonHeaders(defaultReq, &Auth{AccessToken: "t"}, "", "", "")
	if got := defaultReq.Header.Get("User-Agent"); got != "WorkBuddy/5.9.3 WorkBuddy/5.9.3" {
		t.Fatalf("default chat UA = %q", got)
	}
	if defaultReq.Header.Get("X-IDE-Version") != "5.9.3" ||
		defaultReq.Header.Get("X-No-User-Id") != "1" ||
		defaultReq.Header.Get("X-No-Enterprise-Id") != "1" ||
		defaultReq.Header.Get("X-No-Department-Info") != "1" {
		t.Fatalf("default chat identity headers: %v", defaultReq.Header)
	}
	if defaultReq.Header.Get("X-User-Id") != "" || defaultReq.Header.Get("X-Enterprise-Id") != "" || defaultReq.Header.Get("X-Domain") != "" {
		t.Fatalf("unexpected concrete identity headers: %v", defaultReq.Header)
	}
}

func TestTask7ChatMaxTokenNormalization(t *testing.T) {
	isolateAuthEnv(t)
	bodyCh := make(chan []byte, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodyCh <- b
		_, _ = w.Write([]byte(wbTask7SimpleSSE))
	}))
	defer srv.Close()
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("max-token", "")))
	cases := []struct {
		name          string
		maxTokens     *int
		maxCompletion *int
		want          int
	}{
		{name: "max_tokens becomes max_completion_tokens", maxTokens: wbTestInt(123), want: 123},
		{name: "max_completion_tokens only", maxCompletion: wbTestInt(456), want: 456},
		{name: "both keeps max_completion_tokens", maxTokens: wbTestInt(111), maxCompletion: wbTestInt(222), want: 222},
		{name: "neither sends none", want: -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := core.ChatRequest{Model: "hy3", MaxTokens: tc.maxTokens, MaxCompletionTokens: tc.maxCompletion}
			if err := p.Chat(context.Background(), req, func(core.StreamEvent) error { return nil }); err != nil {
				t.Fatal(err)
			}
			sent := wbTask7DecodeJSON(t, <-bodyCh)
			if _, ok := sent["max_tokens"]; ok {
				t.Fatalf("max_tokens present: %s", sent["max_tokens"])
			}
			got, ok := wbTask7IntField(t, sent, "max_completion_tokens")
			if tc.want < 0 {
				if ok {
					t.Fatalf("unexpected max_completion_tokens=%d", got)
				}
			} else if !ok || got != tc.want {
				t.Fatalf("max_completion_tokens=%d present=%v want=%d", got, ok, tc.want)
			}
		})
	}
}

func wbTestInt(v int) *int { return &v }

func TestTask7ChatNilClientUsesDefault(t *testing.T) {
	isolateAuthEnv(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(wbTask7SimpleSSE))
	}))
	defer srv.Close()
	p := &Provider{
		auth:    &AuthStore{cache: wbTask7FreshAuth("nil-client-token", "")},
		baseURL: srv.URL,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestTask7EffortForBudgetBoundariesAndUnknownSupported(t *testing.T) {
	full := []string{"low", "medium", "high", "xhigh", "max"}
	cases := []struct {
		budget    int
		supported []string
		want      string
	}{
		{0, full, ""},
		{-1, full, ""},
		{1, full, "low"},
		{2000, full, "low"},
		{2001, full, "medium"},
		{8000, full, "medium"},
		{8001, full, "high"},
		{24000, full, "high"},
		{24001, full, "xhigh"},
		{64000, full, "xhigh"},
		{64001, full, "max"},
		{100000, full, "max"},
		{5000, nil, ""},
		{5000, []string{"mystery"}, ""},
		{1000, []string{"high", "max"}, "high"},
		{3000, []string{"unknown", "low", "max"}, "low"},
		{100000, []string{"mystery", "xhigh"}, "xhigh"},
	}
	for _, tc := range cases {
		if got := effortForBudget("hy3", tc.budget, tc.supported); got != tc.want {
			t.Errorf("effortForBudget(budget=%d supported=%v) = %q, want %q", tc.budget, tc.supported, got, tc.want)
		}
	}
}

func TestTask7ChatReasoningBudgetIntegration(t *testing.T) {
	isolateAuthEnv(t)
	bodyCh := make(chan []byte, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodyCh <- b
		_, _ = w.Write([]byte(wbTask7SimpleSSE))
	}))
	defer srv.Close()
	auth := wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("reasoning-token", ""))
	p := wbTask7Provider(srv, auth)
	models := []core.Model{
		{ID: "high-only", Capabilities: core.ModelCapabilities{Reasoning: true, Tools: true, Efforts: []string{"high"}}},
		{ID: "empty-efforts", Capabilities: core.ModelCapabilities{Reasoning: true, Tools: true}},
		{ID: "non-reasoning", Capabilities: core.ModelCapabilities{Reasoning: false, Tools: true, Efforts: []string{"high"}}},
		{ID: "unknown-supported", Capabilities: core.ModelCapabilities{Reasoning: true, Tools: true, Efforts: []string{"mystery", "xhigh"}}},
		{ID: "tie-low-high", Capabilities: core.ModelCapabilities{Reasoning: true, Tools: true, Efforts: []string{"low", "high"}}},
		{ID: "normal", Capabilities: core.ModelCapabilities{Reasoning: true, Tools: true, Efforts: []string{"low", "medium", "high", "xhigh", "max"}}},
	}
	p.catalog = &CatalogStore{
		mem:   &core.Catalog{Models: models, Source: core.SourceLive, FetchedAt: time.Now().UTC()},
		memAt: time.Now(),
	}
	cases := []struct {
		name   string
		model  string
		budget int
		effort string
		want   string
	}{
		{"nearest available effort", "high-only", 1000, "", "high"},
		{"reasoning with no supported efforts", "empty-efforts", 5000, "high", ""},
		{"non-reasoning model", "non-reasoning", 5000, "", ""},
		{"unknown supported ignored", "unknown-supported", 100000, "", "xhigh"},
		{"tie picks first supported", "tie-low-high", 3000, "", "low"},
		{"boundary high", "normal", 8500, "", "high"},
		{"boundary max", "normal", 64001, "", "max"},
		{"off is removed without budget", "normal", 0, "off", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := core.ChatRequest{
				Model: "hy3",
				Reasoning: &core.Reasoning{
					Effort:       tc.effort,
					BudgetTokens: tc.budget,
				},
			}
			req.Model = tc.model
			if err := p.Chat(context.Background(), req, func(core.StreamEvent) error { return nil }); err != nil {
				t.Fatal(err)
			}
			sent := wbTask7DecodeJSON(t, <-bodyCh)
			got, present := wbTask7StringField(t, sent, "reasoning_effort")
			if tc.want == "" {
				if present {
					t.Fatalf("reasoning_effort must be absent, got %q", got)
				}
			} else if !present || got != tc.want {
				t.Fatalf("reasoning_effort = %q present=%v want %q", got, present, tc.want)
			}
		})
	}
}

func TestTask7Chat401RetryUsesNextAfterPersistErrorAndFreshUUIDs(t *testing.T) {
	isolateAuthEnv(t)
	var chatCalls, refreshCalls atomic.Int32
	headersCh := make(chan http.Header, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/plugin/auth/token/refresh":
			refreshCalls.Add(1)
			if r.Header.Get("X-Refresh-Token") != "synthetic-refresh" {
				t.Errorf("refresh header = %q", r.Header.Get("X-Refresh-Token"))
			}
			_, _ = w.Write([]byte(`{"data":{"accessToken":"new-access","refreshToken":"new-refresh","expiresIn":3600}}`))
		case "/v2/chat/completions":
			chatCalls.Add(1)
			headersCh <- r.Header.Clone()
			if r.Header.Get("Authorization") == "Bearer old-access" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"expired"}`))
				return
			}
			if r.Header.Get("Authorization") != "Bearer new-access" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(wbTask7SimpleSSE))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	blocker := filepath.Join(t.TempDir(), "blocked-cache")
	if err := os.WriteFile(blocker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	cache := &Auth{
		AccessToken: "old-access", RefreshToken: "synthetic-refresh",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}
	// 先证明 fixture 本身确实返回 (next, error)：缓存目录不可写时新凭据仍在内存可用。
	probe := &AuthStore{client: srv.Client(), baseURL: srv.URL, cacheDir: blocker, cache: cache}
	probeNext, probeErr := probe.Refresh(context.Background())
	if probeNext == nil || probeNext.AccessToken != "new-access" || probeErr == nil {
		t.Fatalf("fixture must exercise next+err: next=%+v err=%v", probeNext, probeErr)
	}

	auth := &AuthStore{client: srv.Client(), baseURL: srv.URL, cacheDir: blocker, cache: cache}
	p := wbTask7Provider(srv, auth)
	var events []core.StreamEvent
	err := p.Chat(context.Background(), core.ChatRequest{
		Model:    "hy3",
		Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
	}, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if chatCalls.Load() != 2 || refreshCalls.Load() != 2 {
		t.Fatalf("chatCalls=%d refreshCalls=%d (probe + chat refresh expected)", chatCalls.Load(), refreshCalls.Load())
	}
	foundText := false
	for _, e := range events {
		if e.Kind == core.EventTextDelta && e.Text == "ok" {
			foundText = true
		}
	}
	if !foundText {
		t.Fatalf("retried request did not emit successful stream: %+v", events)
	}
	firstHeaders := <-headersCh
	secondHeaders := <-headersCh
	if firstHeaders.Get("Authorization") != "Bearer old-access" || secondHeaders.Get("Authorization") != "Bearer new-access" {
		t.Fatalf("authorization sequence: %q -> %q", firstHeaders.Get("Authorization"), secondHeaders.Get("Authorization"))
	}
	seen := map[string]bool{}
	for i, h := range []http.Header{firstHeaders, secondHeaders} {
		local := map[string]bool{}
		for _, name := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Conversation-Message-ID"} {
			v := h.Get(name)
			if _, parseErr := uuid.Parse(v); parseErr != nil {
				t.Errorf("request %d header %s is not UUID: %q", i, name, v)
			}
			if local[v] || seen[v] {
				t.Errorf("request %d header %s UUID reused: %q", i, name, v)
			}
			local[v] = true
			seen[v] = true
		}
	}
	if b, _ := os.ReadFile(blocker); string(b) != "keep" {
		t.Fatalf("blocked cache path was changed: %q", b)
	}
}

func TestTask7Chat401RetriesAtMostOnce(t *testing.T) {
	isolateAuthEnv(t)
	var chatCalls, refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/plugin/auth/token/refresh":
			refreshCalls.Add(1)
			_, _ = w.Write([]byte(`{"data":{"accessToken":"new-access","expiresIn":3600}}`))
		case "/v2/chat/completions":
			chatCalls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"still denied","accessToken":"body-secret","apiKey":"body-key"}`))
		}
	}))
	defer srv.Close()
	auth := &AuthStore{
		client: srv.Client(), baseURL: srv.URL,
		cache: wbTask7FreshAuth("old-access", "synthetic-refresh"),
	}
	p := wbTask7Provider(srv, auth)
	emitted := 0
	err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error {
		emitted++
		return nil
	})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeNeedsLogin {
		t.Fatalf("err = %#v, want needs_login", err)
	}
	if chatCalls.Load() != 2 || refreshCalls.Load() != 1 {
		t.Fatalf("chatCalls=%d refreshCalls=%d", chatCalls.Load(), refreshCalls.Load())
	}
	if emitted != 0 {
		t.Fatalf("401 must be handled before SSE events, emitted=%d", emitted)
	}
	if strings.Contains(ce.Message, "body-secret") || strings.Contains(ce.Message, "body-key") {
		t.Fatalf("upstream 401 summary leaked secret: %q", ce.Message)
	}
}

func TestTask7Chat401RefreshFailure(t *testing.T) {
	cases := []struct {
		name         string
		refreshToken string
		refreshOK    bool
		wantRefresh  int32
	}{
		{name: "refresh endpoint fails", refreshToken: "rt", refreshOK: false, wantRefresh: 1},
		{name: "no refresh token", refreshToken: "", refreshOK: true, wantRefresh: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateAuthEnv(t)
			var chatCalls, refreshCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v2/plugin/auth/token/refresh" {
					refreshCalls.Add(1)
					if !tc.refreshOK {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					_, _ = w.Write([]byte(`{"data":{"accessToken":"new-access","expiresIn":3600}}`))
					return
				}
				chatCalls.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`upstream says unauthorized`))
			}))
			defer srv.Close()
			auth := &AuthStore{
				client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir(),
				cache: wbTask7FreshAuth("old-access", tc.refreshToken),
			}
			p := wbTask7Provider(srv, auth)
			err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error { return nil })
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeNeedsLogin {
				t.Fatalf("err = %#v, want needs_login", err)
			}
			if chatCalls.Load() != 1 || refreshCalls.Load() != tc.wantRefresh {
				t.Fatalf("chatCalls=%d refreshCalls=%d wantRefresh=%d", chatCalls.Load(), refreshCalls.Load(), tc.wantRefresh)
			}
			if strings.Contains(ce.Message, "old-access") || len(ce.Message) > maxErrorSummaryByteCount {
				t.Fatalf("refresh failure summary unsafe: %q", ce.Message)
			}
		})
	}
}

func TestTask7ChatExpiryRules(t *testing.T) {
	type tcCase struct {
		name            string
		access          string
		refresh         string
		expiresOffset   time.Duration
		refreshOK       bool
		acceptedToken   string
		wantChatCalls   int32
		wantRefreshCall int32
		wantCode        core.ErrorCode
	}
	cases := []tcCase{
		{"not near expiry does not refresh", "old-access", "", time.Hour, true, "old-access", 1, 0, ""},
		{"near expiry refresh failure uses current token", "old-access", "rt", time.Minute, false, "old-access", 1, 1, ""},
		{"near expiry refresh success uses next", "old-access", "rt", time.Minute, true, "fresh-access", 1, 1, ""},
		{"expired refresh failure needs login", "old-access", "rt", -time.Minute, false, "old-access", 0, 1, core.CodeNeedsLogin},
		{"expired without refresh needs login", "old-access", "", -time.Minute, true, "old-access", 0, 0, core.CodeNeedsLogin},
		{"expired refresh success uses next", "old-access", "rt", -time.Hour, true, "fresh-access", 1, 1, ""},
		{"missing access refreshes", "", "rt", 0, true, "fresh-access", 1, 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateAuthEnv(t)
			var chatCalls, refreshCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v2/plugin/auth/token/refresh" {
					refreshCalls.Add(1)
					if !tc.refreshOK {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					_, _ = w.Write([]byte(`{"data":{"accessToken":"fresh-access","refreshToken":"fresh-refresh","expiresIn":3600}}`))
					return
				}
				chatCalls.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+tc.acceptedToken {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte("unexpected token"))
					return
				}
				_, _ = w.Write([]byte(wbTask7SimpleSSE))
			}))
			defer srv.Close()
			expiresMs := int64(0)
			if tc.expiresOffset != 0 {
				expiresMs = time.Now().Add(tc.expiresOffset).UnixMilli()
			}
			authDir := t.TempDir()
			authPath := filepath.Join(authDir, "workbuddy-desktop.info")
			writeAuthFile(t, authPath, map[string]any{
				"auth": map[string]any{
					"accessToken": tc.access, "refreshToken": tc.refresh, "expiresAt": expiresMs,
				},
				"account": map[string]any{"uid": "expiry-uid"},
			}, time.Time{})
			auth := &AuthStore{client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir()}
			auth.setConfig(authPath, "")
			p := wbTask7Provider(srv, auth)
			err := p.Chat(context.Background(), core.ChatRequest{
				Model:    "hy3",
				Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
			}, func(core.StreamEvent) error { return nil })
			if tc.wantCode != "" {
				var ce *core.Error
				if !errors.As(err, &ce) || ce.Code != tc.wantCode {
					t.Fatalf("err = %#v, want code %q", err, tc.wantCode)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if chatCalls.Load() != tc.wantChatCalls || refreshCalls.Load() != tc.wantRefreshCall {
				t.Fatalf("chatCalls=%d refreshCalls=%d, want %d/%d", chatCalls.Load(), refreshCalls.Load(), tc.wantChatCalls, tc.wantRefreshCall)
			}
			if tc.wantCode == "" {
				auth.mu.Lock()
				cached := auth.cache
				auth.mu.Unlock()
				if cached == nil || cached.AccessToken != tc.acceptedToken {
					t.Fatalf("credential cache token = %+v, want %q", cached, tc.acceptedToken)
				}
			}
		})
	}
}

func TestTask7ChatUpstreamHTTPErrorMappingAndSanitization(t *testing.T) {
	isolateAuthEnv(t)
	longBody := `{"error":"denied","apiKey":"secret-api-key","authorization":"Bearer secret-bearer","x-api-key: header-secret-key","token":"json-token-secret","path":"/Users/alice/private/file","win":"C:\\Users\\alice\\secret.txt","url":"https://example.test/x?token=query-token-secret&x=1","code":"sk-proj-secretkey","padding":"` + strings.Repeat("p", 600) + `"}`
	raw := `{"error":"denied","apiKey":"secret-api-key","authorization":"Bearer secret-bearer","x-api-key: header-secret-key","token":"json-token-secret","path":"/Users/alice/private/file","win":"C:\\Users\\alice\\secret.txt","url":"https://example.test/x?token=query-token-secret&x=1","code":"sk-proj-secretkey"}`
	sanitized := sanitizeSummary(raw)
	for _, secret := range []string{"secret-api-key", "secret-bearer", "header-secret-key", "json-token-secret", "query-token-secret", "sk-proj-secretkey", "alice", "secret.txt"} {
		if strings.Contains(sanitized, secret) {
			t.Errorf("sanitizeSummary leaked %q: %s", secret, sanitized)
		}
	}
	for _, marker := range []string{"sk-***", "<path>", "***"} {
		if !strings.Contains(sanitized, marker) {
			t.Errorf("sanitizeSummary missing redaction marker %q: %s", marker, sanitized)
		}
	}
	if bearerOnly := sanitizeSummary("call failed with Bearer standalone-secret"); strings.Contains(bearerOnly, "standalone-secret") || !strings.Contains(bearerOnly, "Bearer ***") {
		t.Errorf("standalone bearer redaction: %s", bearerOnly)
	}

	var mu sync.Mutex
	status := http.StatusInternalServerError
	body := longBody
	retryAfter := "17"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st, b, ra := status, body, retryAfter
		mu.Unlock()
		if ra != "" {
			w.Header().Set("Retry-After", ra)
		}
		w.WriteHeader(st)
		_, _ = w.Write([]byte(b))
	}))
	defer srv.Close()
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("mapping-token", "")))
	cases := []struct {
		status int
		code   core.ErrorCode
	}{
		{http.StatusBadRequest, core.CodeInvalidRequest},
		{http.StatusUnauthorized, core.CodeNeedsLogin},
		{http.StatusPaymentRequired, core.CodeRateLimited},
		{http.StatusForbidden, core.CodePermission},
		{http.StatusTooManyRequests, core.CodeRateLimited},
		{http.StatusInternalServerError, core.CodeUpstreamUnavailable},
		{http.StatusServiceUnavailable, core.CodeUpstreamUnavailable},
		{http.StatusNotFound, core.CodeUpstreamUnavailable},
	}
	for _, tc := range cases {
		mu.Lock()
		status = tc.status
		body = longBody
		retryAfter = "17"
		mu.Unlock()
		err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error { return nil })
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != tc.code {
			t.Errorf("status %d: err=%#v want code %q", tc.status, err, tc.code)
			continue
		}
		if len(ce.Message) > maxErrorSummaryByteCount || !utf8.ValidString(ce.Message) {
			t.Errorf("status %d: summary length/invalid utf8: %d %q", tc.status, len(ce.Message), ce.Message)
		}
		if !strings.Contains(ce.Message, "retry-after: 17") {
			t.Errorf("status %d: retry-after lost: %q", tc.status, ce.Message)
		}
		for _, secret := range []string{"secret-api-key", "secret-bearer", "header-secret-key", "json-token-secret", "query-token-secret", "sk-proj-secretkey", "alice"} {
			if strings.Contains(ce.Message, secret) {
				t.Errorf("status %d: leaked %q in %q", tc.status, secret, ce.Message)
			}
		}
	}

	ce := mapHTTPError(http.StatusInternalServerError, []byte(strings.Repeat("界", 300)), "30")
	if len(ce.Message) > maxErrorSummaryByteCount || !utf8.ValidString(ce.Message) || !strings.Contains(ce.Message, "retry-after: 30") {
		t.Fatalf("unicode truncation/retry-after: len=%d valid=%v msg=%q", len(ce.Message), utf8.ValidString(ce.Message), ce.Message)
	}

	// 上游正文可能原样回显当前凭据但没有任何标记；错误摘要必须按实际 token 精确脱敏。
	bare := mapHTTPError(http.StatusUnauthorized, []byte(`{"message":"invalid token ACCESS-TOKEN-SYNTHETIC-REVIEW-123"}`), "",
		"ACCESS-TOKEN-SYNTHETIC-REVIEW-123", "REFRESH-TOKEN-SYNTHETIC-REVIEW-456")
	if strings.Contains(bare.Message, "ACCESS-TOKEN-SYNTHETIC-REVIEW-123") || strings.Contains(bare.Message, "REFRESH-TOKEN-SYNTHETIC-REVIEW-456") {
		t.Fatalf("bare token leaked in error summary: %q", bare.Message)
	}
	if !strings.Contains(bare.Message, "invalid token") {
		t.Fatalf("non-secret context removed from error summary: %q", bare.Message)
	}
	// 一个 token 是另一个 token 的前缀时，长串必须优先替换，不能把长串的剩余部分留在摘要里。
	for _, secrets := range [][]string{{"token", "token-extra"}, {"token-extra", "token"}} {
		got := sanitizeSummary("echo token-extra done", secrets...)
		if strings.Contains(got, "-extra") {
			t.Fatalf("secrets %v: prefix token leaked the suffix: %q", secrets, got)
		}
	}
}

func TestTask7ChatReadsOnlyFourKiBErrorBody(t *testing.T) {
	isolateAuthEnv(t)
	readBytes := 0
	client := &http.Client{Transport: wbTask7RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Status:     "500 Internal Server Error",
			Header:     http.Header{"Retry-After": []string{"30"}},
			Body:       &wbTask7CountingReadCloser{r: strings.NewReader(strings.Repeat("a", 5000) + "tail-secret"), n: &readBytes},
			Request:    r,
		}, nil
	})}
	p := &Provider{
		client: client,
		auth: &AuthStore{
			cache:  wbTask7FreshAuth("read-limit-token", ""),
			client: client,
		},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
		t.Fatalf("err = %#v", err)
	}
	if readBytes != 4<<10 {
		t.Fatalf("read bytes = %d, want exactly 4096", readBytes)
	}
	if strings.Contains(ce.Message, "tail-secret") || len(ce.Message) > maxErrorSummaryByteCount {
		t.Fatalf("message=%q", ce.Message)
	}
	if !strings.Contains(ce.Message, "retry-after: 30") {
		t.Fatalf("retry-after lost: %q", ce.Message)
	}
}

type wbTask7CountingReadCloser struct {
	r io.Reader
	n *int
}

func (c *wbTask7CountingReadCloser) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	*c.n += n
	return n, err
}

func (c *wbTask7CountingReadCloser) Close() error { return nil }

func TestTask7ChatNetworkContextAndDecoderErrors(t *testing.T) {
	t.Run("network error is sanitized upstream_unavailable", func(t *testing.T) {
		isolateAuthEnv(t)
		client := &http.Client{Transport: wbTask7RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("dial failed for https://example.test/x?token=network-secret sk-network-secret /home/alice/private")
		})}
		p := &Provider{
			client: client,
			auth:   &AuthStore{cache: wbTask7FreshAuth("network-token", ""), client: client},
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error { return nil })
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
			t.Fatalf("err = %#v", err)
		}
		for _, secret := range []string{"network-secret", "sk-network-secret", "alice"} {
			if strings.Contains(ce.Message, secret) {
				t.Fatalf("network error leaked %q: %q", secret, ce.Message)
			}
		}
		if ce.Cause == nil {
			t.Fatal("network error must preserve cause")
		}
	})

	t.Run("caller cancellation is respected while streaming", func(t *testing.T) {
		isolateAuthEnv(t)
		started := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer func() {
			close(release)
			srv.Close()
		}()
		p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("cancel-token", "")))
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			errCh <- p.Chat(ctx, core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error { return nil })
		}()
		<-started
		cancel()
		select {
		case err := <-errCh:
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
				t.Fatalf("cancel err = %#v", err)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel err must unwrap context.Canceled: %#v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Chat did not observe context cancellation")
		}
	})

	t.Run("decoder error after first event is upstream_unavailable without retry", func(t *testing.T) {
		isolateAuthEnv(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"stream-id\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {not-json}\n\n"))
		}))
		defer srv.Close()
		p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("decode-token", "")))
		var events []core.StreamEvent
		err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(e core.StreamEvent) error {
			events = append(events, e)
			return nil
		})
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
			t.Fatalf("decoder err = %#v, want upstream_unavailable", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d, decoder error must not retry", calls.Load())
		}
		if len(events) < 2 {
			t.Fatalf("events before malformed chunk: %+v", events)
		}
	})
}

func TestTask7ChatCancelDuringFlushedStreamStopsUpstream(t *testing.T) {
	isolateAuthEnv(t)
	var calls atomic.Int32
	firstSent := make(chan struct{})
	upstreamClosed := make(chan struct{})
	release := make(chan struct{})
	var firstOnce, closedOnce, releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("streaming response is not flushable")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"cancel-stream\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n"))
		flusher.Flush()
		firstOnce.Do(func() { close(firstSent) })
		select {
		case <-r.Context().Done():
			closedOnce.Do(func() { close(upstreamClosed) })
		case <-release:
		}
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("cancel-stream-token", "")))
	ctx, cancel := context.WithCancel(context.Background())
	emitted := make(chan core.StreamEvent, 8)
	errCh := make(chan error, 1)
	go func() {
		errCh <- p.Chat(ctx, core.ChatRequest{Model: "hy3"}, func(e core.StreamEvent) error {
			emitted <- e
			return nil
		})
	}()
	select {
	case <-firstSent:
	case <-time.After(2 * time.Second):
		t.Fatal("first streamed chunk was not sent")
	}
	firstTextSeen := false
	for !firstTextSeen {
		select {
		case e := <-emitted:
			firstTextSeen = e.Kind == core.EventTextDelta && e.Text == "first"
		case <-time.After(2 * time.Second):
			t.Fatal("Chat did not emit the first text delta before cancellation")
		}
	}
	start := time.Now()
	cancel()
	var err error
	select {
	case err = <-errCh:
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("Chat took %s to return after cancellation", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Chat did not return after context cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %#v, want errors.Is(context.Canceled)", err)
	}
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
		t.Fatalf("canceled stream err = %#v, want upstream_unavailable transport error", err)
	}
	select {
	case <-upstreamClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream connection was not closed after cancellation")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, cancellation must not retry", calls.Load())
	}
}

func TestTask7ChatEventSinkErrorStopsStreamAndPreservesCause(t *testing.T) {
	isolateAuthEnv(t)
	var calls atomic.Int32
	firstSent := make(chan struct{})
	upstreamClosed := make(chan struct{})
	release := make(chan struct{})
	var firstOnce, closedOnce, releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("streaming response is not flushable")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"sink-stream\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"sink-stream\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"content\":\"second-after-sink-error\"}}]}\n\n"))
		flusher.Flush()
		firstOnce.Do(func() { close(firstSent) })
		select {
		case <-r.Context().Done():
			closedOnce.Do(func() { close(upstreamClosed) })
		case <-release:
		}
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})
	p := wbTask7Provider(srv, wbTask7AuthStoreForServer(srv, wbTask7FreshAuth("sink-stream-token", "")))
	sentinel := errors.New("synthetic sink write failure")
	var events []core.StreamEvent
	errCh := make(chan error, 1)
	start := time.Now()
	go func() {
		errCh <- p.Chat(context.Background(), core.ChatRequest{Model: "hy3"}, func(e core.StreamEvent) error {
			events = append(events, e)
			if e.Kind == core.EventTextDelta {
				return sentinel
			}
			return nil
		})
	}()
	select {
	case <-firstSent:
	case <-time.After(2 * time.Second):
		t.Fatal("first streamed chunk was not sent")
	}
	var err error
	select {
	case err = <-errCh:
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("Chat took %s to return after EventSink error", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Chat did not return after EventSink error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("sink err = %#v, want errors.Is(original sentinel)", err)
	}
	var ce *core.Error
	if errors.As(err, &ce) {
		t.Fatalf("EventSink error must not be wrapped as core.Error/upstream_unavailable: %#v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events after first sink error = %+v, want only start + first text", events)
	}
	for _, e := range events {
		if strings.Contains(e.Text, "second-after-sink-error") {
			t.Fatalf("Chat kept reading after EventSink error: %+v", events)
		}
	}
	select {
	case <-upstreamClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream connection was not closed after EventSink error")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, EventSink error must not retry", calls.Load())
	}
}
