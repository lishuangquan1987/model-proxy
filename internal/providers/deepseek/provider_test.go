package deepseek

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

func TestProviderChatUsesDeepSeekConfigEndpoint(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		var sent struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.Unmarshal(body, &sent)
		gotModel = sent.Model
		if sent.Model != "deepseek-v4-flash" {
			t.Errorf("upstream model = %q", sent.Model)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"deepseek-v4-flash\",\"choices\":[{\"delta\":{\"content\":\"ds-ok\"}}]}\n\n"+
			"data: {\"id\":\"c1\",\"model\":\"deepseek-v4-flash\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()

	path := writeDeepSeekConfig(t, t.TempDir(), "config.toml", `
api_key = "deepseek-secret-key"
base_url = "`+srv.URL+`/v1"
default_text_model = "deepseek-v4-flash"
provider = "openai"
`)
	raw, _ := json.Marshal(map[string]string{"configPath": path})
	p, err := New(providers.Deps{
		HTTPClient: srv.Client(),
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	cat, err := p.Models(context.Background())
	if err != nil || len(cat.Models) != 1 || cat.Models[0].ID != "deepseek-v4-flash" {
		t.Fatalf("catalog = %#v, err=%v", cat, err)
	}
	var text strings.Builder
	err = p.Chat(context.Background(), core.ChatRequest{
		Model:    "deepseek-v4-flash",
		Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
	}, func(e core.StreamEvent) error {
		if e.Kind == core.EventTextDelta {
			text.WriteString(e.Text)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if text.String() != "ds-ok" || gotPath != "/v1/chat/completions" || gotAuth != "Bearer deepseek-secret-key" || gotModel != "deepseek-v4-flash" {
		t.Fatalf("text=%q path=%q auth=%q model=%q", text.String(), gotPath, gotAuth, gotModel)
	}
}
