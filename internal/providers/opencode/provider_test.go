package opencode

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

func TestProviderRoutesModelsByNPMProtocolAndUpstreamID(t *testing.T) {
	isolateEnv(t)
	type observed struct {
		bearer  string
		xAPIKey string
		model   string
	}
	var mu sync.Mutex
	got := map[string]observed{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &sent)
		mu.Lock()
		got[r.URL.Path] = observed{bearer: r.Header.Get("Authorization"), xAPIKey: r.Header.Get("x-api-key"), model: sent.Model}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/chat/v1/chat/completions":
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"gpt-up\",\"choices\":[{\"delta\":{\"content\":\"oc-chat\"}}]}\n\n"+
				"data: {\"id\":\"c1\",\"model\":\"gpt-up\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: [DONE]\n\n")
		case "/resp/responses":
			_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"gpt-up\"}}\n\n"+
				"data: {\"type\":\"response.output_text.delta\",\"delta\":\"oc-responses\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\"}}\n\n")
		case "/anth/v1/messages":
			_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"claude-up\"}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"oc-anthropic\"}}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	writeOpencodeFile(t, dir, "opencode.json", `{
  "provider": {
    "chat": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "`+srv.URL+`/chat/v1", "apiKey": "chat-secret"}, "models": {"gpt-up": {}}},
    "resp": {"npm": "@ai-sdk/openai", "options": {"baseURL": "`+srv.URL+`/resp", "apiKey": "resp-secret"}, "models": {"gpt-up": {}}},
    "anth": {"npm": "@ai-sdk/anthropic", "options": {"baseURL": "`+srv.URL+`/anth/v1", "apiKey": "anth-secret"}, "models": {"claude-up": {"name": "Claude Up"}}},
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
	if err != nil || len(cat.Models) != 3 {
		t.Fatalf("catalog = %#v err=%v", cat, err)
	}
	for _, tc := range []struct{ exposed, wantPath, wantText, wantBearer, wantXAPIKey, wantModel string }{
		{"chat-gpt-up", "/chat/v1/chat/completions", "oc-chat", "Bearer chat-secret", "", "gpt-up"},
		{"resp-gpt-up", "/resp/responses", "oc-responses", "Bearer resp-secret", "", "gpt-up"},
		{"anth-claude-up", "/anth/v1/messages", "oc-anthropic", "", "anth-secret", "claude-up"},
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
		o, ok := got[tc.wantPath]
		mu.Unlock()
		if !ok {
			t.Fatalf("%s did not hit %s", tc.exposed, tc.wantPath)
		}
		if o.model != tc.wantModel || o.bearer != tc.wantBearer || o.xAPIKey != tc.wantXAPIKey {
			t.Fatalf("%s upstream observed = %#v", tc.exposed, o)
		}
	}

	// multi-provider configurations expose prefixed IDs only
	err = p.Chat(context.Background(), core.ChatRequest{Model: "claude-up"}, func(core.StreamEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown model error = %v", err)
	}
}
