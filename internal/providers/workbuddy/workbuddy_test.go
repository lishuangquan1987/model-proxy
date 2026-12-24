package workbuddy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func TestParseCatalogAndCLIWhitelist(t *testing.T) {
	body := []byte(`{"data":{"models":[
		{"id":"hy3","name":"hy3","maxInputTokens":1000,"maxOutputTokens":100},
		{"id":"bad","name":"bad","maxInputTokens":1000,"maxOutputTokens":100,"disabled":true},
		{"id":"noio","name":"noio"}
	],"agents":[{"name":"cli","models":["hy3"]}]}}`)
	models, err := parseCatalog(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "hy3" {
		t.Fatalf("models: %+v", models)
	}
}

func TestFallbackCatalogHasFourModels(t *testing.T) {
	cat := fallbackCatalog()
	if cat.Source != core.SourceFallback {
		t.Fatalf("source=%q", cat.Source)
	}
	if len(cat.Models) != 4 {
		t.Fatalf("models=%d: %+v", len(cat.Models), cat.Models)
	}
}

func TestUpstreamChatAnd401Retry(t *testing.T) {
	isolateAuthEnv(t)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			_, _ = w.Write([]byte(`{"data":{"accessToken":"new-token","expiresIn":3600}}`))
			return
		}
		if r.Header.Get("Authorization") == "Bearer old-token" && calls == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"expired"}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()
	p := &Provider{
		client: srv.Client(), baseURL: srv.URL,
		auth: &AuthStore{client: srv.Client(), cache: &Auth{
			AccessToken: "old-token", RefreshToken: "rt", ExpiresAt: 1 << 60,
		}, baseURL: srv.URL},
	}
	var events []core.StreamEvent
	err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3", Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}}}, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[1].Text != "你好" || calls != 3 {
		t.Fatalf("events=%+v calls=%d", events, calls)
	}
}
