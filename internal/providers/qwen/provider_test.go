package qwen

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

func TestProviderRoutesModelsByProtocolAndUpstreamID(t *testing.T) {
	t.Setenv("CHAT_KEY", "")
	t.Setenv("AN_KEY", "")
	var mu sync.Mutex
	requests := map[string]struct{ path, bearer, xAPIKey, model string }{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &sent)
		mu.Lock()
		requests[r.URL.Path] = struct{ path, bearer, xAPIKey, model string }{
			path: r.URL.Path, bearer: r.Header.Get("Authorization"), xAPIKey: r.Header.Get("x-api-key"), model: sent.Model,
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/openai/v1/chat/completions":
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"shared\",\"choices\":[{\"delta\":{\"content\":\"qwen-chat\"}}]}\n\n"+
				"data: {\"id\":\"c1\",\"model\":\"shared\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: [DONE]\n\n")
		case "/anthropic/v1/messages":
			_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"shared\"}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"qwen-anthropic\"}}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	writeQwenFile(t, dir, "settings.json", `{
  "env": {"CHAT_KEY": "chat-secret", "AN_KEY": "anthropic-secret"},
  "modelProviders": {
    "openai": [{"id": "shared", "envKey": "CHAT_KEY", "baseUrl": "`+srv.URL+`/openai/v1"}],
    "anthropic": [{"id": "shared", "envKey": "AN_KEY", "baseUrl": "`+srv.URL+`/anthropic/v1"}],
  },
}`)
	raw, _ := json.Marshal(map[string]string{"configDir": dir})
	p, err := New(providers.Deps{
		HTTPClient: srv.Client(),
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	cat, err := p.Models(context.Background())
	if err != nil || len(cat.Models) != 2 {
		t.Fatalf("catalog = %#v err=%v", cat, err)
	}
	for _, tc := range []struct{ exposed, wantPath, wantText string }{
		{"openai-shared", "/openai/v1/chat/completions", "qwen-chat"},
		{"anthropic-shared", "/anthropic/v1/messages", "qwen-anthropic"},
	} {
		var text strings.Builder
		err := p.Chat(context.Background(), core.ChatRequest{
			Model:    tc.exposed,
			Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
		}, func(e core.StreamEvent) error {
			if e.Kind == core.EventTextDelta {
				text.WriteString(e.Text)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.exposed, err)
		}
		if text.String() != tc.wantText {
			t.Fatalf("%s text = %q, want %q", tc.exposed, text.String(), tc.wantText)
		}
		mu.Lock()
		got, ok := requests[tc.wantPath]
		mu.Unlock()
		if !ok || got.model != "shared" {
			t.Fatalf("%s upstream request = %#v (ok=%v)", tc.exposed, got, ok)
		}
		if tc.exposed == "openai-shared" && (got.bearer != "Bearer chat-secret" || got.xAPIKey != "") {
			t.Fatalf("openai auth = %#v", got)
		}
		if tc.exposed == "anthropic-shared" && (got.xAPIKey != "anthropic-secret" || got.bearer != "") {
			t.Fatalf("anthropic auth = %#v", got)
		}
	}
	// unknown exposed id must not silently fall through to a route
	err = p.Chat(context.Background(), core.ChatRequest{Model: "shared"}, func(core.StreamEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown model error = %v", err)
	}
}
