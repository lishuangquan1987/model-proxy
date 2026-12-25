package claudecode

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
	"sync/atomic"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

type claudeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f claudeRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func claudeDiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestClaudeCodeProviderWarmsFromSettingsWithoutHTTP(t *testing.T) {
	writeClaudeSettings(t, claudeSettings)
	var network int32
	deps := providers.Deps{
		Logger: claudeDiscardLogger(),
		HTTPClient: &http.Client{Transport: claudeRoundTripFunc(func(*http.Request) (*http.Response, error) {
			atomic.AddInt32(&network, 1)
			return nil, errors.New("unexpected network")
		})},
	}
	provider, err := New(deps, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if provider.Meta().ID != "claude-code" || provider.Meta().Name != "Claude Code" {
		t.Fatalf("meta = %#v", provider.Meta())
	}
	warm, ok := provider.(interface{ Warm(context.Context) error })
	if !ok {
		t.Fatal("Claude Code provider does not support Warm")
	}
	if err := warm.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := provider.Status(context.Background())
	if st.State != core.StateReady || st.Account != "https://claude.example" {
		t.Fatalf("status = %#v", st)
	}
	cat, err := provider.Models(context.Background())
	if err != nil || len(cat.Models) != 4 {
		t.Fatalf("catalog = %#v, err=%v", cat, err)
	}
	if got := atomic.LoadInt32(&network); got != 0 {
		t.Fatalf("Warm or Models made %d HTTP requests", got)
	}
	encoded, _ := json.Marshal(st)
	if strings.Contains(string(encoded), "claude-token-123") {
		t.Fatalf("status leaked token: %s", encoded)
	}
}

func TestClaudeCodeProviderConfigDirOverrideAndBadConfig(t *testing.T) {
	dir := writeClaudeSettings(t, claudeSettings)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	raw, _ := json.Marshal(map[string]string{"configDir": dir})
	provider, err := New(providers.Deps{Logger: claudeDiscardLogger()}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.(interface{ Warm(context.Context) error }).Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	cat, err := provider.Models(context.Background())
	if err != nil || len(cat.Models) != 4 {
		t.Fatalf("initial catalog = %#v, err=%v", cat, err)
	}
	nextDir := t.TempDir()
	nextSettings := strings.Replace(claudeSettings, `"ANTHROPIC_MODEL": "deepseek-v4-pro"`, `"ANTHROPIC_MODEL": "new-model"`, 1)
	if err := os.WriteFile(filepath.Join(nextDir, "settings.json"), []byte(nextSettings), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := provider.(core.Configurable)
	nextRaw, _ := json.Marshal(map[string]string{"configDir": nextDir})
	if err := cfg.SetConfig(context.Background(), nextRaw); err != nil {
		t.Fatal(err)
	}
	if st := provider.Status(context.Background()); st.State != core.StateReady {
		t.Fatalf("status = %#v", st)
	}
	cat, err = provider.Models(context.Background())
	if err != nil || cat.Models[0].ID != "new-model" {
		t.Fatalf("models after configDir change = %#v, err=%v", cat, err)
	}
	if _, err := New(providers.Deps{Logger: claudeDiscardLogger()}, json.RawMessage(`not-json`)); err == nil {
		t.Fatal("malformed provider config accepted")
	}
}

func TestClaudeCodeProviderChatAnthropicStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/anthropic/v1/messages" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer claude-chat-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("anthropic-version"); got != "2023-06-01" {
			t.Errorf("anthropic-version = %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if body["stream"] != true || body["model"] != "deepseek-v4-pro" ||
			body["max_tokens"] != float64(1024) {
			t.Errorf("body = %#v", body)
		}
		tools, _ := body["tools"].([]any)
		if len(tools) != 1 || tools[0].(map[string]any)["name"] != "weather" {
			t.Errorf("tools = %#v", body["tools"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w,
			"data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"deepseek-v4-pro\"}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()
	settingsBytes, _ := json.Marshal(map[string]any{"env": map[string]string{
		"ANTHROPIC_BASE_URL":   srv.URL + "/anthropic",
		"ANTHROPIC_AUTH_TOKEN": "claude-chat-token",
		"ANTHROPIC_MODEL":      "deepseek-v4-pro",
	}})
	writeClaudeSettings(t, string(settingsBytes))
	provider, err := New(providers.Deps{Logger: claudeDiscardLogger(), HTTPClient: srv.Client()}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.(interface{ Warm(context.Context) error }).Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	maxTokens := 1024
	req := core.ChatRequest{
		Model: "deepseek-v4-pro", MaxTokens: &maxTokens,
		Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
		Tools:    []core.Tool{{Name: "weather", Schema: json.RawMessage(`{"type":"object"}`)}},
	}
	var events []core.StreamEvent
	if err := provider.Chat(context.Background(), req, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[0].Kind != core.EventStart || events[1].Kind != core.EventTextDelta ||
		events[1].Text != "OK" || events[2].Kind != core.EventFinish {
		t.Fatalf("events = %#v", events)
	}
}
