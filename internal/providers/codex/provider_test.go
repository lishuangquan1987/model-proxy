package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

type codexRoundTripFunc func(*http.Request) (*http.Response, error)

func (f codexRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func codexDiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestCodexProviderWarmsFromFilesWithoutHTTP(t *testing.T) {
	writeCodexFixture(t, codexConfigText, codexCatalog)
	var network int32
	deps := providers.Deps{
		Logger: codexDiscardLogger(),
		HTTPClient: &http.Client{Transport: codexRoundTripFunc(func(*http.Request) (*http.Response, error) {
			atomic.AddInt32(&network, 1)
			return nil, errors.New("unexpected network")
		})},
	}
	provider, err := New(deps, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if provider.Meta().ID != "codex" || provider.Meta().Name != "Codex" {
		t.Fatalf("meta = %#v", provider.Meta())
	}
	warm, ok := provider.(interface{ Warm(context.Context) error })
	if !ok {
		t.Fatal("Codex provider does not support Warm")
	}
	if err := warm.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := provider.Status(context.Background())
	if st.State != core.StateReady || st.Account != "deepseek" {
		t.Fatalf("status = %#v", st)
	}
	cat, err := provider.Models(context.Background())
	if err != nil || len(cat.Models) != 2 {
		t.Fatalf("catalog = %#v, err=%v", cat, err)
	}
	if got := atomic.LoadInt32(&network); got != 0 {
		t.Fatalf("Warm or Models made %d HTTP requests", got)
	}
	encoded, _ := json.Marshal(st)
	if strings.Contains(string(encoded), "codex-token-123") {
		t.Fatalf("status leaked token: %s", encoded)
	}
}

func TestCodexProviderHomeOverrideAndBadConfig(t *testing.T) {
	home := writeCodexFixture(t, codexConfigText, codexCatalog)
	t.Setenv("CODEX_HOME", "")
	raw, _ := json.Marshal(map[string]string{"home": home})
	provider, err := New(providers.Deps{Logger: codexDiscardLogger()}, raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := provider.(core.Configurable)
	if err := cfg.SetConfig(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if st := provider.Status(context.Background()); st.State != core.StateReady {
		t.Fatalf("status = %#v", st)
	}
	if _, err := New(providers.Deps{Logger: codexDiscardLogger()}, json.RawMessage(`not-json`)); err == nil {
		t.Fatal("malformed provider config accepted")
	}
}

func TestCodexProviderChatResponsesStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer codex-chat-token" {
			t.Errorf("Authorization = %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if body["stream"] != true || body["store"] != false || body["model"] != "deepseek-v4-flash" {
			t.Errorf("body = %#v", body)
		}
		tools, _ := body["tools"].([]any)
		if len(tools) != 1 || tools[0].(map[string]any)["type"] != "function" ||
			tools[0].(map[string]any)["name"] != "weather" {
			t.Errorf("tools = %#v", body["tools"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w,
			"data: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"deepseek-v4-flash\"}}\n\n"+
				"data: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\"}}\n\n")
	}))
	defer srv.Close()
	config := strings.Replace(codexConfigText, "https://api.deepseek.com/", srv.URL+"/", 1)
	config = strings.Replace(config, "codex-token-123", "codex-chat-token", 1)
	writeCodexFixture(t, config, codexCatalog)
	provider, err := New(providers.Deps{Logger: codexDiscardLogger(), HTTPClient: srv.Client()}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.(interface{ Warm(context.Context) error }).Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	req := core.ChatRequest{
		Model: "deepseek-v4-flash",
		Messages: []core.Message{{
			Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}},
		}},
		Tools: []core.Tool{{Name: "weather", Schema: json.RawMessage(`{"type":"object"}`)}},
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
