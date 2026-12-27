package localagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

type testSource struct {
	mu     sync.Mutex
	snap   Snapshot
	err    error
	fields []core.ConfigField
	cfg    json.RawMessage
	loads  int
	sets   int
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (s *testSource) Load(context.Context) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	if s.err != nil {
		return s.snap, s.err
	}
	out := s.snap
	out.Models = append([]core.Model(nil), s.snap.Models...)
	out.Details = append([]core.Detail(nil), s.snap.Details...)
	return out, nil
}

func (s *testSource) ConfigFields() []core.ConfigField { return s.fields }
func (s *testSource) GetConfig() json.RawMessage       { return s.cfg }
func (s *testSource) SetConfig(_ context.Context, raw json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sets++
	s.cfg = append(json.RawMessage(nil), raw...)
	return nil
}

func testSnapshot(base string) Snapshot {
	return Snapshot{
		Models:   []core.Model{{ID: "m1", Name: "Model One", Capabilities: core.ModelCapabilities{Tools: true}}},
		Endpoint: Endpoint{Protocol: ProtocolOpenAIChat, BaseURL: base, APIKey: "secret-token-12345"},
		Account:  "local",
		Details:  []core.Detail{{Label: "配置", Value: "fixture"}, {Label: "模型数", Value: "1"}},
	}
}

func TestProviderWarmStatusModelsAndReload(t *testing.T) {
	src := &testSource{snap: testSnapshot("http://127.0.0.1:1")}
	p := New(core.Meta{ID: "dsh", Name: "DSH"}, http.DefaultClient, src)
	if got := p.Status(context.Background()).State; got != core.StateUnavailable {
		t.Fatalf("initial state = %q", got)
	}
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := p.Status(context.Background())
	if st.State != core.StateReady || st.Account != "local" || len(st.Details) != 2 || st.Message != "" {
		t.Fatalf("ready status = %#v", st)
	}
	cat, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Models) != 1 || cat.Models[0].ID != "m1" || cat.Source != core.SourceLive {
		t.Fatalf("catalog = %#v", cat)
	}
	cat.Models[0].ID = "mutated"
	again, _ := p.Models(context.Background())
	if again.Models[0].ID != "m1" {
		t.Fatal("Models returned an alias of the stored snapshot")
	}

	src.mu.Lock()
	src.snap.Models = []core.Model{{ID: "m2"}}
	src.mu.Unlock()
	again, err = p.Models(context.Background())
	if err != nil || again.Models[0].ID != "m2" {
		t.Fatalf("reloaded catalog = %#v, err=%v", again, err)
	}

	src.mu.Lock()
	src.err = LoadErrorf(core.StateNeedsLogin, "settings have no token")
	src.mu.Unlock()
	if err := p.Warm(context.Background()); err == nil {
		t.Fatal("Warm succeeded with missing login")
	} else {
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeNeedsLogin {
			t.Fatalf("Warm error = %v", err)
		}
	}
	st = p.Status(context.Background())
	if st.State != core.StateNeedsLogin || st.Message != "settings have no token" || st.Account != "" {
		t.Fatalf("login status = %#v", st)
	}
	if _, err := p.Models(context.Background()); err == nil {
		t.Fatal("Models returned a stale catalogue after failed reload")
	}
}

func TestProviderConfigurableAndDiagnose(t *testing.T) {
	src := &testSource{
		snap:   testSnapshot("http://127.0.0.1:1"),
		fields: []core.ConfigField{{Name: "home", Label: "配置目录", Type: "string"}},
		cfg:    json.RawMessage(`{"home":"before"}`),
	}
	p := New(core.Meta{ID: "x"}, nil, src)
	if fields := p.ConfigFields(); len(fields) != 1 || fields[0].Name != "home" {
		t.Fatalf("fields = %#v", fields)
	}
	if got := string(p.GetConfig()); got != `{"home":"before"}` {
		t.Fatalf("GetConfig = %s", got)
	}
	if err := p.SetConfig(context.Background(), json.RawMessage(`{"home":"after"}`)); err != nil {
		t.Fatal(err)
	}
	if src.sets != 1 || string(src.cfg) != `{"home":"after"}` {
		t.Fatalf("SetConfig did not delegate: %d %s", src.sets, src.cfg)
	}
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if details := p.Diagnose(context.Background()); len(details) != 2 || details[0].Value != "fixture" {
		t.Fatalf("diagnose = %#v", details)
	}
	src.mu.Lock()
	src.err = LoadErrorf(core.StateDegraded, "bad local config")
	src.mu.Unlock()
	_ = p.Warm(context.Background())
	details := p.Diagnose(context.Background())
	if len(details) == 0 || details[len(details)-1].Label != "最近错误" {
		t.Fatalf("diagnose after error = %#v", details)
	}

	_ = p.Close()
	if st := p.Status(context.Background()); st.State != core.StateUnavailable {
		t.Fatalf("status after Close = %#v", st)
	}
	if err := p.Warm(context.Background()); err == nil {
		t.Fatal("Warm after Close succeeded")
	}
	if _, err := p.Models(context.Background()); err == nil {
		t.Fatal("Models after Close succeeded")
	}
}

func TestProviderRejectsEmptySnapshot(t *testing.T) {
	snap := testSnapshot("http://127.0.0.1:1")
	snap.Models = nil
	p := New(core.Meta{ID: "x"}, nil, &testSource{snap: snap})
	err := p.Warm(context.Background())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUnsupported {
		t.Fatalf("error = %v", err)
	}
	if st := p.Status(context.Background()); st.State != core.StateDegraded || st.Message == "" {
		t.Fatalf("status = %#v", st)
	}
}

func TestUpstreamURL(t *testing.T) {
	cases := []struct {
		protocol Protocol
		base     string
		want     string
	}{
		{ProtocolOpenAIChat, "https://router.example", "https://router.example/chat/completions"},
		{ProtocolOpenAIChat, "https://router.example/v1/", "https://router.example/v1/chat/completions"},
		{ProtocolAnthropic, "https://api.deepseek.com/anthropic", "https://api.deepseek.com/anthropic/v1/messages"},
		{ProtocolAnthropic, "https://api.anthropic.com/v1", "https://api.anthropic.com/v1/messages"},
		{ProtocolResponses, "https://api.deepseek.com/", "https://api.deepseek.com/responses"},
		{ProtocolResponses, "http://127.0.0.1:1234/api/v1", "http://127.0.0.1:1234/api/v1/responses"},
	}
	for _, tc := range cases {
		got, err := upstreamURL(tc.protocol, tc.base)
		if err != nil || got != tc.want {
			t.Errorf("upstreamURL(%q, %q) = %q, %v; want %q", tc.protocol, tc.base, got, err, tc.want)
		}
	}
	for _, base := range []string{"", "not-a-url", "ftp://host/file"} {
		if _, err := upstreamURL(ProtocolOpenAIChat, base); err == nil {
			t.Errorf("upstreamURL accepted %q", base)
		}
	}
	if _, err := upstreamURL("unknown", "https://host"); err == nil {
		t.Fatal("upstreamURL accepted unknown protocol")
	}
}

func streamBody(w http.ResponseWriter, text string, finish string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, text)
	if finish != "" {
		_, _ = io.WriteString(w, finish)
	}
}

func TestProviderChatDispatchesThreeProtocols(t *testing.T) {
	cases := []struct {
		name      string
		protocol  Protocol
		basePath  string
		auth      AuthMode
		wantPath  string
		handler   func(*testing.T, *http.Request) string
		bodyCheck func(*testing.T, map[string]any)
	}{
		{
			name: "openai chat", protocol: ProtocolOpenAIChat, wantPath: "/chat/completions", auth: AuthBearer,
			handler: func(t *testing.T, r *http.Request) string {
				if got := r.Header.Get("Authorization"); got != "Bearer secret-token-12345" {
					t.Errorf("Authorization = %q", got)
				}
				return "data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
					"data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
					"data: [DONE]\n\n"
			},
			bodyCheck: func(t *testing.T, body map[string]any) {
				if body["stream"] != true || body["model"] != "m1" {
					t.Errorf("openai body = %#v", body)
				}
			},
		},
		{
			name: "anthropic", protocol: ProtocolAnthropic, basePath: "/anthropic", wantPath: "/anthropic/v1/messages", auth: AuthXAPIKey,
			handler: func(t *testing.T, r *http.Request) string {
				if got := r.Header.Get("x-api-key"); got != "secret-token-12345" {
					t.Errorf("x-api-key = %q", got)
				}
				if got := r.Header.Get("Authorization"); got != "" {
					t.Errorf("unexpected Authorization = %q", got)
				}
				if got := r.Header.Get("anthropic-version"); got != "2023-06-01" {
					t.Errorf("anthropic-version = %q", got)
				}
				return "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"m1\"}}\n\n" +
					"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\"}}\n\n" +
					"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
					"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n" +
					"data: {\"type\":\"message_stop\"}\n\n"
			},
			bodyCheck: func(t *testing.T, body map[string]any) {
				if body["stream"] != true || body["max_tokens"].(float64) < 1 {
					t.Errorf("anthropic body = %#v", body)
				}
			},
		},
		{
			name: "responses", protocol: ProtocolResponses, basePath: "/v1", wantPath: "/v1/responses", auth: AuthBearer,
			handler: func(t *testing.T, r *http.Request) string {
				if got := r.Header.Get("Authorization"); got != "Bearer secret-token-12345" {
					t.Errorf("Authorization = %q", got)
				}
				return "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"m1\"}}\n\n" +
					"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
					"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\"}}\n\n"
			},
			bodyCheck: func(t *testing.T, body map[string]any) {
				if body["stream"] != true || body["store"] != false || body["model"] != "m1" {
					t.Errorf("responses body = %#v", body)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.wantPath {
					t.Errorf("path = %q, want %q", r.URL.Path, tc.wantPath)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read body: %v", err)
				}
				var decoded map[string]any
				if err := json.Unmarshal(body, &decoded); err != nil {
					t.Errorf("decode body: %v", err)
				}
				tc.bodyCheck(t, decoded)
				streamBody(w, tc.handler(t, r), "")
			}))
			defer srv.Close()
			snap := testSnapshot(srv.URL + tc.basePath)
			snap.Endpoint.Protocol = tc.protocol
			snap.Endpoint.Auth = tc.auth
			p := New(core.Meta{ID: "x"}, srv.Client(), &testSource{snap: snap})
			if err := p.Warm(context.Background()); err != nil {
				t.Fatal(err)
			}
			var events []core.StreamEvent
			if err := p.Chat(context.Background(), core.ChatRequest{Model: "m1"}, func(e core.StreamEvent) error {
				events = append(events, e)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(events) < 3 || events[0].Kind != core.EventStart || events[len(events)-1].Kind != core.EventFinish {
				t.Fatalf("events = %#v", events)
			}
			foundText := false
			for _, e := range events {
				if e.Kind == core.EventTextDelta && e.Text == "hi" {
					foundText = true
				}
			}
			if !foundText {
				t.Fatalf("missing text event: %#v", events)
			}
		})
	}
}

func TestProviderChatHTTPErrorCodesAndRedaction(t *testing.T) {
	cases := []struct {
		status int
		code   core.ErrorCode
	}{
		{http.StatusUnauthorized, core.CodeNeedsLogin},
		{http.StatusPaymentRequired, core.CodeRateLimited},
		{http.StatusTooManyRequests, core.CodeRateLimited},
		{http.StatusForbidden, core.CodePermission},
		{http.StatusBadRequest, core.CodeInvalidRequest},
		{http.StatusUnprocessableEntity, core.CodeInvalidRequest},
		{http.StatusNotFound, core.CodeNotFound},
		{http.StatusInternalServerError, core.CodeUpstreamUnavailable},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":{"message":"bad secret-token-12345 Bearer abc ?token=xyz sk-abcdef"}}`)
			}))
			defer srv.Close()
			snap := testSnapshot(srv.URL)
			p := New(core.Meta{ID: "x"}, srv.Client(), &testSource{snap: snap})
			if err := p.Warm(context.Background()); err != nil {
				t.Fatal(err)
			}
			err := p.Chat(context.Background(), core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error { return nil })
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != tc.code {
				t.Fatalf("error = %v, want %q", err, tc.code)
			}
			for _, needle := range []string{"secret-token-12345", "Bearer abc", "?token=xyz", "sk-abcdef"} {
				if strings.Contains(err.Error(), needle) || strings.Contains(p.Status(context.Background()).Message, needle) {
					t.Fatalf("error leaked %q: %v", needle, err)
				}
			}
		})
	}
}

func TestProviderChatCanceledAndEmitFailure(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	p := New(core.Meta{ID: "x"}, srv.Client(), &testSource{snap: testSnapshot(srv.URL)})
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- p.Chat(ctx, core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error { return nil })
	}()
	<-started
	cancel()
	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error = %v", err)
	}

	// The server sends one text delta; the caller's sink stops and that error must be returned.
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamBody(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"m1\"}}\n\n"+
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n", "")
	}))
	defer streamSrv.Close()
	snap := testSnapshot(streamSrv.URL)
	snap.Endpoint.Protocol = ProtocolResponses
	p = New(core.Meta{ID: "x"}, streamSrv.Client(), &testSource{snap: snap})
	_ = p.Warm(context.Background())
	sentinel := errors.New("sink stopped")
	err = p.Chat(context.Background(), core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("sink error = %v", err)
	}
}

func TestSanitizeText(t *testing.T) {
	in := `Bearer abc.def x-api-key: topsecret ?token=inline sk-123456
Authorization: Basic dXNlcjpwYXNz
Authorization: Digest username="user", response="deadbeefsecret"
Authorization: Token synthetic-token-value
{"password":"jsonsecret","authorization":"authsecret"}
{"client_secret":"synthetic-client-value","private_key":"privsecret"}
https://user:pass@example.test/path?client_secret=clientvalue&x=anyvalue
https://tokenonly@example.test/path
password=plainsecret`
	got := sanitizeText(in, "abc.def")
	for _, bad := range []string{
		"abc.def", "topsecret", "inline", "sk-123456", "dXNlcjpwYXNz",
		"deadbeefsecret", "synthetic-token-value", "jsonsecret", "authsecret",
		"synthetic-client-value", "privsecret", "user:pass", "clientvalue",
		"anyvalue", "tokenonly", "plainsecret",
	} {
		if strings.Contains(got, bad) {
			t.Fatalf("sanitized text still contains %q: %q", bad, got)
		}
	}
}

type blockingFailureSource struct {
	started chan struct{}
	release chan struct{}
	snap    Snapshot
	err     error
}

func (s *blockingFailureSource) Load(context.Context) (Snapshot, error) {
	close(s.started)
	<-s.release
	return s.snap, s.err
}

func (s *blockingFailureSource) ConfigFields() []core.ConfigField { return nil }
func (s *blockingFailureSource) GetConfig() json.RawMessage       { return nil }
func (s *blockingFailureSource) SetConfig(context.Context, json.RawMessage) error {
	return nil
}

func TestCloseWinsOverInFlightFailedLoad(t *testing.T) {
	snap := testSnapshot("http://127.0.0.1:1")
	snap.Endpoint.APIKey = "new-secret-token"
	src := &blockingFailureSource{
		started: make(chan struct{}), release: make(chan struct{}), snap: snap,
		err: &LoadError{
			State: core.StateDegraded, Message: "bad new-secret-token",
			Details: []core.Detail{{Label: "调试", Value: "new-secret-token"}},
		},
	}
	p := New(core.Meta{ID: "x"}, nil, src)
	done := make(chan error, 1)
	go func() { done <- p.Warm(context.Background()) }()
	<-src.started
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	close(src.release)
	<-done
	if st := p.Status(context.Background()); st.State != core.StateUnavailable ||
		st.Message != "provider closed" || len(st.Details) != 0 {
		t.Fatalf("Close was overwritten by failed reload: %#v", st)
	}
	src2 := &testSource{snap: testSnapshot("http://127.0.0.1:1")}
	p2 := New(core.Meta{ID: "x"}, nil, src2)
	_ = p2.Warm(context.Background())
	_ = p2.Close()
	if err := p2.SetConfig(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("SetConfig after Close succeeded")
	}
}

func TestProviderFailedLoadRedactsNewAPIKey(t *testing.T) {
	snap := testSnapshot("http://127.0.0.1:1")
	snap.Endpoint.APIKey = "new-secret-token"
	src := &testSource{
		snap: snap,
		err: &LoadError{
			State: core.StateDegraded, Message: "bad new-secret-token",
			Details: []core.Detail{{Label: "调试", Value: "new-secret-token"}},
		},
	}
	p := New(core.Meta{ID: "x"}, nil, src)
	_ = p.Warm(context.Background())
	st := p.Status(context.Background())
	all := st.Message
	for _, d := range st.Details {
		all += d.Label + d.Value
	}
	if strings.Contains(all, "new-secret-token") {
		t.Fatalf("failed load leaked new API key: %#v", st)
	}
}

func TestProviderRejectsSuccessWithoutSSEContentType(t *testing.T) {
	for _, contentType := range []string{"text/html", "application/problem+json", "application/json", ""} {
		t.Run(contentType, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if contentType != "" {
					w.Header().Set("Content-Type", contentType)
				} else {
					w.Header()["Content-Type"] = nil
				}
				w.WriteHeader(http.StatusOK)
				if contentType != "" {
					_, _ = io.WriteString(w, "<html>not an event stream</html>")
				}
			}))
			defer srv.Close()
			p := New(core.Meta{ID: "x"}, srv.Client(), &testSource{snap: testSnapshot(srv.URL)})
			if err := p.Warm(context.Background()); err != nil {
				t.Fatal(err)
			}
			err := p.Chat(context.Background(), core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error { return nil })
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable ||
				!strings.Contains(ce.Message, "Content-Type") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestProviderInvalidBaseURLDegradesAtWarm(t *testing.T) {
	snap := testSnapshot("not-a-url")
	p := New(core.Meta{ID: "x"}, nil, &testSource{snap: snap})
	if err := p.Warm(context.Background()); err == nil {
		t.Fatal("Warm accepted invalid base URL")
	}
	if st := p.Status(context.Background()); st.State != core.StateDegraded || st.Message == "" {
		t.Fatalf("status = %#v", st)
	}
	if _, err := p.Models(context.Background()); err == nil {
		t.Fatal("Models accepted invalid base URL")
	}
}

func TestProviderStreamErrorsAreNormalizedAndSanitized(t *testing.T) {
	t.Run("responses failed message", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			streamBody(w, "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"r\",\"error\":{\"code\":\"server_error\",\"message\":\"bad secret-token-12345\"}}}\n\n", "")
		}))
		defer srv.Close()
		snap := testSnapshot(srv.URL)
		snap.Endpoint.Protocol = ProtocolResponses
		p := New(core.Meta{ID: "x"}, srv.Client(), &testSource{snap: snap})
		if err := p.Warm(context.Background()); err != nil {
			t.Fatal(err)
		}
		err := p.Chat(context.Background(), core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error { return nil })
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
			t.Fatalf("error = %v", err)
		}
		if strings.Contains(ce.Message, "secret-token-12345") {
			t.Fatalf("error leaked token: %s", ce.Message)
		}
	})
	t.Run("malformed openai sse", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			streamBody(w, "data: {not-json}\n\n", "")
		}))
		defer srv.Close()
		p := New(core.Meta{ID: "x"}, srv.Client(), &testSource{snap: testSnapshot(srv.URL)})
		if err := p.Warm(context.Background()); err != nil {
			t.Fatal(err)
		}
		err := p.Chat(context.Background(), core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error { return nil })
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestProviderEmitErrorWinsOverCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamBody(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"m1\"}}\n\n", "")
	}))
	defer srv.Close()
	snap := testSnapshot(srv.URL)
	snap.Endpoint.Protocol = ProtocolResponses
	p := New(core.Meta{ID: "x"}, srv.Client(), &testSource{snap: snap})
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sentinel := errors.New("sink stopped")
	err := p.Chat(ctx, core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error {
		cancel()
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want sink error", err)
	}
}

func TestProviderNetworkErrorDropsURLSecrets(t *testing.T) {
	// URL 内嵌 userinfo 会在快照校验阶段被拒绝，不再进入网络请求；query 中的敏感参数仍被
	// 发送到上游，网络错误摘要必须脱敏。
	badSnap := testSnapshot("https://user:pa%24%24@example.test/v1?client_secret=clientvalue&x=anyvalue")
	badProvider := New(core.Meta{ID: "x"}, &http.Client{}, &testSource{snap: badSnap})
	if err := badProvider.Warm(context.Background()); err == nil || !strings.Contains(err.Error(), "user info") {
		t.Fatalf("userinfo base URL should be rejected, got %v", err)
	}

	snap := testSnapshot("https://example.test/v1?client_secret=clientvalue&x=anyvalue")
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: r.URL.String(), Err: errors.New("dial failed")}
	})}
	p := New(core.Meta{ID: "x"}, client, &testSource{snap: snap})
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := p.Chat(context.Background(), core.ChatRequest{Model: "m1"}, func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUpstreamUnavailable {
		t.Fatalf("error = %v", err)
	}
	for _, bad := range []string{"client_secret", "clientvalue", "anyvalue"} {
		if strings.Contains(ce.Message, bad) {
			t.Fatalf("network error leaked %q: %s", bad, ce.Message)
		}
	}
}

func TestProviderClonesEffortsAndSanitizesDetailsWithKey(t *testing.T) {
	snap := testSnapshot("http://127.0.0.1:1")
	snap.Models[0].Capabilities.Efforts = []string{"low"}
	snap.Details = append(snap.Details, core.Detail{Label: "调试", Value: "raw secret-token-12345"})
	p := New(core.Meta{ID: "x"}, nil, &testSource{snap: snap})
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	cat, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cat.Models[0].Capabilities.Efforts[0] = "changed"
	again, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if again.Models[0].Capabilities.Efforts[0] != "low" {
		t.Fatalf("Models alias allowed caller to mutate snapshot: %#v", again.Models)
	}
	for _, d := range p.Status(context.Background()).Details {
		if strings.Contains(d.Value, "secret-token-12345") {
			t.Fatalf("status detail leaked API key: %#v", d)
		}
	}
}

func TestProviderDerivesCodeForDirectLoadError(t *testing.T) {
	p := New(core.Meta{ID: "x"}, nil, &testSource{
		snap: testSnapshot("http://127.0.0.1:1"),
		err:  &LoadError{State: core.StateNeedsLogin, Message: "missing login"},
	})
	err := p.Warm(context.Background())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeNeedsLogin {
		t.Fatalf("error = %v", err)
	}
}

func TestProviderConcurrentWarmAndModels(t *testing.T) {
	p := New(core.Meta{ID: "x"}, nil, &testSource{snap: testSnapshot("http://127.0.0.1:1")})
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if (worker+j)%2 == 0 {
					if err := p.Warm(context.Background()); err != nil {
						t.Errorf("Warm: %v", err)
					}
				} else if _, err := p.Models(context.Background()); err != nil {
					t.Errorf("Models: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
}

func multiRouteSnapshot(baseA, baseB string) Snapshot {
	return Snapshot{
		Models: []core.Model{
			{ID: "site-a-shared-model", Name: "site-a-shared-model", Capabilities: core.ModelCapabilities{Tools: true}},
			{ID: "site-b-shared-model", Name: "site-b-shared-model", Capabilities: core.ModelCapabilities{Images: true}},
		},
		Routes: map[string]Route{
			"site-a-shared-model": {
				Endpoint:      Endpoint{Protocol: ProtocolOpenAIChat, BaseURL: baseA, APIKey: "secret-a-key"},
				UpstreamModel: "shared-model-a",
			},
			"site-b-shared-model": {
				Endpoint:      Endpoint{Protocol: ProtocolOpenAIChat, BaseURL: baseB, APIKey: "secret-b-key"},
				UpstreamModel: "shared-model-b",
			},
		},
		Account: "site-a, site-b",
		Details: []core.Detail{{Label: "站点", Value: "site-a, site-b"}},
	}
}

func TestProviderRoutesEachModelToItsSiteEndpoint(t *testing.T) {
	type call struct {
		site, auth, model string
	}
	var mu sync.Mutex
	var calls []call
	handler := func(site string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read %s body: %v", site, err)
				return
			}
			var decoded struct {
				Model string `json:"model"`
			}
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Errorf("decode %s body: %v", site, err)
			}
			mu.Lock()
			calls = append(calls, call{site: site, auth: r.Header.Get("Authorization"), model: decoded.Model})
			mu.Unlock()
			streamBody(w, "data: {\"id\":\"c1\",\"model\":\""+decoded.Model+"\",\"choices\":[{\"delta\":{\"content\":\""+site+"\"}}]}\n\n"+
				"data: {\"id\":\"c1\",\"model\":\""+decoded.Model+"\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: [DONE]\n\n", "")
		}
	}
	srvA := httptest.NewServer(handler("a"))
	defer srvA.Close()
	srvB := httptest.NewServer(handler("b"))
	defer srvB.Close()

	p := New(core.Meta{ID: "dsh"}, nil, &testSource{snap: multiRouteSnapshot(srvA.URL, srvB.URL)})
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := p.Status(context.Background()); st.State != core.StateReady || st.Account != "site-a, site-b" {
		t.Fatalf("status = %#v", st)
	}
	cat, err := p.Models(context.Background())
	if err != nil || len(cat.Models) != 2 || cat.Models[0].ID != "site-a-shared-model" || cat.Models[1].ID != "site-b-shared-model" {
		t.Fatalf("catalog = %#v, err=%v", cat, err)
	}

	cases := []struct {
		model     string
		wantSite  string
		wantAuth  string
		wantModel string
		wantCalls int
	}{
		{"site-a-shared-model", "a", "Bearer secret-a-key", "shared-model-a", 1},
		{"site-b-shared-model", "b", "Bearer secret-b-key", "shared-model-b", 2},
	}
	for _, tc := range cases {
		var text strings.Builder
		err := p.Chat(context.Background(), core.ChatRequest{Model: tc.model}, func(e core.StreamEvent) error {
			if e.Kind == core.EventTextDelta {
				text.WriteString(e.Text)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("chat %s: %v", tc.model, err)
		}
		if text.String() != tc.wantSite {
			t.Fatalf("chat %s text = %q, want %q", tc.model, text.String(), tc.wantSite)
		}
		mu.Lock()
		gotCalls := append([]call(nil), calls...)
		mu.Unlock()
		if len(gotCalls) != tc.wantCalls {
			t.Fatalf("chat %s calls = %#v, want %d", tc.model, gotCalls, tc.wantCalls)
		}
		last := gotCalls[len(gotCalls)-1]
		if last.site != tc.wantSite || last.auth != tc.wantAuth || last.model != tc.wantModel {
			t.Fatalf("chat %s routed to %#v, want site=%s auth=%s model=%s", tc.model, last, tc.wantSite, tc.wantAuth, tc.wantModel)
		}
	}

	before := len(calls)
	err = p.Chat(context.Background(), core.ChatRequest{Model: "site-a-missing"}, func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeNotFound {
		t.Fatalf("unknown model error = %#v", err)
	}
	if len(calls) != before {
		t.Fatalf("unknown model dispatched an upstream request: %#v", calls)
	}
}

func TestProviderSanitizesEveryRouteSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"bad secret-a-key and secret-b-key"}}`)
	}))
	defer srv.Close()
	snap := multiRouteSnapshot(srv.URL, srv.URL)
	snap.Details = append(snap.Details, core.Detail{Label: "调试", Value: "raw secret-a-key raw secret-b-key"})
	p := New(core.Meta{ID: "dsh"}, srv.Client(), &testSource{snap: snap})
	if err := p.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, st := range []core.Status{p.Status(context.Background())} {
		all := st.Message
		for _, d := range st.Details {
			all += d.Label + d.Value
		}
		for _, secret := range []string{"secret-a-key", "secret-b-key"} {
			if strings.Contains(all, secret) {
				t.Fatalf("status leaked %q: %#v", secret, st)
			}
		}
	}
	err := p.Chat(context.Background(), core.ChatRequest{Model: "site-b-shared-model"}, func(core.StreamEvent) error { return nil })
	if err == nil {
		t.Fatal("expected upstream error")
	}
	for _, secret := range []string{"secret-a-key", "secret-b-key"} {
		if strings.Contains(err.Error(), secret) || strings.Contains(p.Status(context.Background()).Message, secret) {
			t.Fatalf("error/status leaked %q: %v / %#v", secret, err, p.Status(context.Background()))
		}
	}
}

func TestSnapshotSingleEndpointRejectsUnknownModel(t *testing.T) {
	snap := Snapshot{
		Models:   []core.Model{{ID: "declared-model"}},
		Endpoint: Endpoint{Protocol: ProtocolOpenAIChat, BaseURL: "http://127.0.0.1:1/v1"},
	}
	endpoint, upstreamModel, err := snap.routeFor("declared-model")
	if err != nil || endpoint != snap.Endpoint || upstreamModel != "declared-model" {
		t.Fatalf("declared model route = %+v, %q, %v", endpoint, upstreamModel, err)
	}
	_, _, err = snap.routeFor("undeclared-model")
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeNotFound {
		t.Fatalf("undeclared model error = %v, want not_found", err)
	}
}

func TestProviderRejectsInvalidRoutes(t *testing.T) {
	validEndpoint := Endpoint{Protocol: ProtocolOpenAIChat, BaseURL: "http://127.0.0.1:1", APIKey: "k"}
	base := func() Snapshot {
		return Snapshot{
			Models: []core.Model{{ID: "site-a-m1"}},
			Routes: map[string]Route{
				"site-a-m1": {Endpoint: validEndpoint, UpstreamModel: "m1"},
			},
		}
	}
	cases := map[string]func(*Snapshot){
		"missing route": func(s *Snapshot) { delete(s.Routes, "site-a-m1") },
		"extra route": func(s *Snapshot) {
			s.Routes["site-b-extra"] = Route{Endpoint: validEndpoint, UpstreamModel: "extra"}
		},
		"empty upstream model": func(s *Snapshot) {
			s.Routes["site-a-m1"] = Route{Endpoint: validEndpoint}
		},
		"invalid endpoint URL": func(s *Snapshot) {
			ep := validEndpoint
			ep.BaseURL = "not-a-url"
			s.Routes["site-a-m1"] = Route{Endpoint: ep, UpstreamModel: "m1"}
		},
		"unsupported endpoint protocol": func(s *Snapshot) {
			ep := validEndpoint
			ep.Protocol = "unknown"
			s.Routes["site-a-m1"] = Route{Endpoint: ep, UpstreamModel: "m1"}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			snap := base()
			mutate(&snap)
			p := New(core.Meta{ID: "dsh"}, nil, &testSource{snap: snap})
			err := p.Warm(context.Background())
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUnsupported {
				t.Fatalf("Warm error = %#v", err)
			}
			if st := p.Status(context.Background()); st.State != core.StateDegraded || st.Message == "" {
				t.Fatalf("status = %#v", st)
			}
		})
	}
}
