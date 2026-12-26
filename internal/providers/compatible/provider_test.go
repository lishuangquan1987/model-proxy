package compatible

import (
	"context"
	"encoding/json"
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

const compatOpenAISSE = "data: {\"id\":\"c1\",\"model\":\"remote-openai\",\"choices\":[{\"delta\":{\"content\":\"openai\"}}]}\n\n" +
	"data: {\"id\":\"c1\",\"model\":\"remote-openai\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

const compatAnthropicSSE = "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"remote-anthropic\"}}\n\n" +
	"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\"}}\n\n" +
	"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"anthropic\"}}\n\n" +
	"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n" +
	"data: {\"type\":\"message_stop\"}\n\n"

const compatResponsesSSE = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"remote-responses\"}}\n\n" +
	"data: {\"type\":\"response.output_text.delta\",\"delta\":\"responses\"}\n\n" +
	"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\"}}\n\n"

func compatDriver(t *testing.T, driverType string) providers.Driver {
	t.Helper()
	for _, d := range Drivers() {
		if d.Type() == driverType {
			return d
		}
	}
	t.Fatalf("driver %q not found", driverType)
	return nil
}

func TestDriverChatRoutesEachProtocolToItsUpstream(t *testing.T) {
	cases := []struct {
		driverType   string
		id           string
		config       func(url string) string
		wantPath     string
		wantAuth     string
		wantXAPIKey  string
		wantModel    string
		wantText     string
		wantImages   bool
		wantResponse string
	}{
		{
			driverType: "openai-completions", id: "alpha", wantPath: "/v1/chat/completions", wantAuth: "Bearer openai-key", wantModel: "remote-openai", wantText: "openai", wantImages: true, wantResponse: compatOpenAISSE,
			config: func(url string) string {
				return `{"baseURL":"` + url + `/v1","apiKey":"openai-key","models":[{"id":"remote-openai","images":true}]}`
			},
		},
		{
			driverType: "anthropic-messages", id: "beta", wantPath: "/v1/messages", wantXAPIKey: "anthropic-key", wantModel: "remote-anthropic", wantText: "anthropic", wantResponse: compatAnthropicSSE,
			config: func(url string) string {
				return `{"baseURL":"` + url + `/v1","apiKey":"anthropic-key","models":[{"id":"remote-anthropic","name":"Anthropic Display"}]}`
			},
		},
		{
			driverType: "responses", id: "gamma", wantPath: "/responses", wantAuth: "Bearer responses-key", wantModel: "remote-responses", wantText: "responses", wantResponse: compatResponsesSSE,
			config: func(url string) string {
				return `{"baseURL":"` + url + `","apiKey":"responses-key","models":[{"id":"remote-responses"}]}`
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.driverType, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != tc.wantPath {
					t.Errorf("path = %q, want %q", r.URL.Path, tc.wantPath)
				}
				if got := r.Header.Get("Authorization"); got != tc.wantAuth {
					t.Errorf("Authorization = %q, want %q", got, tc.wantAuth)
				}
				if got := r.Header.Get("x-api-key"); got != tc.wantXAPIKey {
					t.Errorf("x-api-key = %q, want %q", got, tc.wantXAPIKey)
				}
				if tc.driverType == "anthropic-messages" {
					if got := r.Header.Get("anthropic-version"); got != "2023-06-01" {
						t.Errorf("anthropic-version = %q", got)
					}
				}
				body, _ := io.ReadAll(r.Body)
				var sent struct {
					Model  string `json:"model"`
					Stream bool   `json:"stream"`
				}
				if err := json.Unmarshal(body, &sent); err != nil {
					t.Errorf("decode body: %v", err)
				}
				if sent.Model != tc.wantModel || !sent.Stream {
					t.Errorf("upstream payload = %+v, want model=%q stream=true", sent, tc.wantModel)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.wantResponse)
			}))
			defer srv.Close()

			driver := compatDriver(t, tc.driverType)
			deps := providers.Deps{
				HTTPClient: srv.Client(),
				Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			p, err := driver.New(tc.id, deps, json.RawMessage(tc.config(srv.URL)))
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()

			cat, err := p.Models(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(cat.Models) != 1 || cat.Models[0].ID != tc.wantModel || !cat.Models[0].Capabilities.Tools || cat.Models[0].Capabilities.Images != tc.wantImages {
				t.Fatalf("catalog = %#v", cat)
			}

			var text strings.Builder
			err = p.Chat(context.Background(), core.ChatRequest{
				Model:    tc.wantModel,
				Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
			}, func(e core.StreamEvent) error {
				if e.Kind == core.EventTextDelta {
					text.WriteString(e.Text)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("chat: %v", err)
			}
			if text.String() != tc.wantText {
				t.Fatalf("text = %q, want %q", text.String(), tc.wantText)
			}
			if calls.Load() != 1 {
				t.Fatalf("upstream calls = %d, want 1", calls.Load())
			}

		})
	}
}

func TestDriverReadsCurrentConfigForReload(t *testing.T) {
	current := `{"baseURL":"https://one.example/v1","apiKey":"secret-one","models":[{"id":"m1"}]}`
	deps := providers.Deps{
		CurrentConfig: func() json.RawMessage { return json.RawMessage(current) },
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	p, err := compatDriver(t, "openai-completions").New("alpha", deps, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	cat, err := p.Models(context.Background())
	if err != nil || len(cat.Models) != 1 || cat.Models[0].ID != "m1" {
		t.Fatalf("first catalog = %#v, err=%v", cat, err)
	}
	current = `{"baseURL":"https://two.example/v1","apiKey":"secret-two","models":[{"id":"m2"}]}`
	cat, err = p.Models(context.Background())
	if err != nil || len(cat.Models) != 1 || cat.Models[0].ID != "m2" {
		t.Fatalf("second catalog = %#v, err=%v", cat, err)
	}
	if st := p.Status(context.Background()); st.State != core.StateReady || st.Message != "" || st.Account != "https://two.example" {
		t.Fatalf("status = %#v", st)
	}
	if _, ok := p.(interface {
		SetConfig(context.Context, json.RawMessage) error
	}); !ok {
		t.Fatal("localagent provider should still expose Configurable for future management API")
	}
}
