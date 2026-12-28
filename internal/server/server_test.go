package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

const (
	testChatBody      = `{"model":"hy3","messages":[{"role":"user","content":"hi"}]}`
	testAnthropicBody = `{"model":"hy3","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
)

type parseErrorCall struct {
	provider       string
	protocol       string
	requestedModel string
	err            error
}

// stubService 实现 core.Service 与 core.PreflightErrorRecorder，只记录调用并按测试需要返回错误。
type stubService struct {
	catalog      core.Catalog
	catalogErr   error
	catalogCalls int
	status       core.Status
	statusErr    error
	chatErr      error
	countErr     error
	countValue   int

	chatCalls           int
	countCalls          int
	lastChatProvider    string
	lastChatReq         core.ChatRequest
	lastCatalogProvider string
	lastCountProvider   string
	lastCountReq        core.ChatRequest
	parseErrors         []parseErrorCall
	preflightErrors     []parseErrorCall
}

func (s *stubService) Chat(_ context.Context, providerID string, req core.ChatRequest, _ core.EventSink) error {
	s.chatCalls++
	s.lastChatProvider = providerID
	s.lastChatReq = req
	if s.chatErr != nil {
		return s.chatErr
	}
	return &core.Error{Code: core.CodeProviderDisabled, Message: "provider disabled: " + providerID}
}

func (s *stubService) Catalog(_ context.Context, providerID string) (core.Catalog, error) {
	s.lastCatalogProvider = providerID
	s.catalogCalls++
	if s.catalogErr != nil {
		return core.Catalog{}, s.catalogErr
	}
	return s.catalog, nil
}

func (s *stubService) Status(_ context.Context, _ string) (core.Status, error) {
	if s.statusErr != nil {
		return core.Status{}, s.statusErr
	}
	return s.status, s.statusErr
}

func (s *stubService) CountTokens(_ context.Context, providerID string, req core.ChatRequest) (int, error) {
	s.countCalls++
	s.lastCountProvider = providerID
	s.lastCountReq = req
	if s.countErr != nil {
		return 0, s.countErr
	}
	return s.countValue, nil
}

func (s *stubService) CountOutput([]core.StreamEvent) int { return 0 }

func (s *stubService) CounterName() string { return "heuristic-v1" }

func (s *stubService) RecordParseError(_ context.Context, providerID, protocol, requestedModel string, err error) {
	s.parseErrors = append(s.parseErrors, parseErrorCall{providerID, protocol, requestedModel, err})
}

func (s *stubService) RecordPreflightError(_ context.Context, providerID, protocol, requestedModel string, err error) {
	s.preflightErrors = append(s.preflightErrors, parseErrorCall{providerID, protocol, requestedModel, err})
}

type testEnv struct {
	dir    string
	cfg    *gateway.ConfigStore
	store  *usage.Store
	svc    *stubService
	router http.Handler
}

func newTestEnv(t *testing.T, providerIDs ...string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfg, err := gateway.LoadConfig(dir)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if err := cfg.Update(func(c *gateway.Config) error {
		c.Server.Host = "127.0.0.1"
		return nil
	}); err != nil {
		t.Fatalf("pin loopback host: %v", err)
	}
	store, err := usage.Open(dir, 90)
	if err != nil {
		t.Fatalf("open usage store: %v", err)
	}
	if len(providerIDs) == 0 {
		providerIDs = []string{"workbuddy"}
	}
	svc := &stubService{
		catalog: core.Catalog{
			Models:    []core.Model{{ID: "hy3", Name: "HY3"}, {ID: "glm-4.6", Name: "GLM 4.6"}},
			Source:    core.SourceLive,
			FetchedAt: time.Unix(1700000000, 0).UTC(),
		},
		status: core.Status{State: core.StateReady, Account: "tester"},
	}
	return &testEnv{
		dir:    dir,
		cfg:    cfg,
		store:  store,
		svc:    svc,
		router: NewRouter(cfg, store, svc, providerIDs),
	}
}

// serve 发送测试请求；host 为空时使用回环 Host，避免 no-key 测试被 DNS rebinding 规则误伤。
func serve(h http.Handler, method, target, body, host string, headers map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if host == "" {
		req.Host = "127.0.0.1:5678"
	} else {
		req.Host = host
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func bearer(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}

func apiKeyHeader(key string) map[string]string {
	return map[string]string{"x-api-key": key}
}

type apiErrorBody struct {
	Error struct {
		Code      string   `json:"code"`
		Message   string   `json:"message"`
		Type      string   `json:"type"`
		Providers []string `json:"providers"`
	} `json:"error"`
}

type anthropicErrorBody struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeJSON(t *testing.T, w *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
		t.Fatalf("decode response body %q: %v", w.Body.String(), err)
	}
}

func assertAPIError(t *testing.T, w *httptest.ResponseRecorder, wantStatus int, wantCode string) apiErrorBody {
	t.Helper()
	if w.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body = %s", w.Code, wantStatus, w.Body.String())
	}
	var body apiErrorBody
	decodeJSON(t, w, &body)
	if body.Error.Code != wantCode {
		t.Fatalf("error.code = %q, want %q; body = %s", body.Error.Code, wantCode, w.Body.String())
	}
	if body.Error.Message == "" {
		t.Fatalf("error.message is empty; body = %s", w.Body.String())
	}
	return body
}

func assertAnthropicError(t *testing.T, w *httptest.ResponseRecorder, wantStatus int, wantType string) anthropicErrorBody {
	t.Helper()
	if w.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body = %s", w.Code, wantStatus, w.Body.String())
	}
	var body anthropicErrorBody
	decodeJSON(t, w, &body)
	if body.Type != "error" {
		t.Fatalf("type = %q, want %q; body = %s", body.Type, "error", w.Body.String())
	}
	if body.Error.Type != wantType {
		t.Fatalf("error.type = %q, want %q; body = %s", body.Error.Type, wantType, w.Body.String())
	}
	if body.Error.Message == "" {
		t.Fatalf("error.message is empty; body = %s", w.Body.String())
	}
	return body
}

func updateConfig(t *testing.T, cfg *gateway.ConfigStore, fn func(*gateway.Config)) {
	t.Helper()
	if err := cfg.Update(func(c *gateway.Config) error {
		fn(c)
		return nil
	}); err != nil {
		t.Fatalf("update config: %v", err)
	}
}

func setProviderFields(t *testing.T, cfg *gateway.ConfigStore, id string, fields map[string]any) {
	t.Helper()
	err := cfg.Update(func(c *gateway.Config) error {
		obj := map[string]any{}
		if raw, ok := c.Providers[id]; ok {
			if err := json.Unmarshal(raw, &obj); err != nil {
				return fmt.Errorf("decode providers.%s: %w", id, err)
			}
		}
		for key, value := range fields {
			obj[key] = value
		}
		raw, err := json.Marshal(obj)
		if err != nil {
			return err
		}
		c.Providers[id] = raw
		return nil
	})
	if err != nil {
		t.Fatalf("update provider %s: %v", id, err)
	}
}

func readConfigFile(t *testing.T, dir string) gateway.Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var cfg gateway.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("decode config.json: %v", err)
	}
	return cfg
}

func TestAuthWithServerKey(t *testing.T) {
	env := newTestEnv(t)
	updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "secret" })

	t.Run("healthz without key is unauthorized", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/healthz", "", "", nil)
		body := assertAPIError(t, w, http.StatusUnauthorized, "needs_login")
		if body.Error.Message != "invalid access token" {
			t.Fatalf("message = %q", body.Error.Message)
		}
	})

	t.Run("healthz with wrong key is unauthorized", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/healthz", "", "", bearer("wrong"))
		assertAPIError(t, w, http.StatusUnauthorized, "needs_login")
	})

	t.Run("healthz accepts bearer", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/healthz", "", "", bearer("secret"))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		var body struct {
			Status  string `json:"status"`
			Version string `json:"version"`
			Time    string `json:"time"`
		}
		decodeJSON(t, w, &body)
		if body.Status != "ok" || body.Version != Version {
			t.Fatalf("healthz body = %+v", body)
		}
		if _, err := time.Parse(time.RFC3339, body.Time); err != nil {
			t.Fatalf("healthz time %q is not RFC3339: %v", body.Time, err)
		}
	})

	t.Run("healthz accepts x-api-key", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/healthz", "", "", apiKeyHeader("secret"))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
	})

	t.Run("server key disables Host check", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/healthz", "", "example.com", bearer("secret"))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
	})

	t.Run("management and data plane require key", func(t *testing.T) {
		cases := []struct {
			name   string
			method string
			path   string
			body   string
		}{
			{"state", http.MethodGet, "/api/state", ""},
			{"config", http.MethodGet, "/api/config", ""},
			{"logs", http.MethodGet, "/api/logs", ""},
			{"usage", http.MethodGet, "/api/usage", ""},
			{"usage export", http.MethodGet, "/api/usage/export", ""},
			{"usage reload", http.MethodPost, "/api/usage/reload", ""},
			{"models", http.MethodGet, "/workbuddy/v1/models", ""},
			{"chat", http.MethodPost, "/workbuddy/v1/chat/completions", testChatBody},
			{"messages", http.MethodPost, "/workbuddy/v1/messages", testAnthropicBody},
			{"count_tokens", http.MethodPost, "/workbuddy/v1/messages/count_tokens", testAnthropicBody},
		}
		for _, tc := range cases {
			w := serve(env.router, tc.method, tc.path, tc.body, "example.com", nil)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s without key: status = %d; body = %s", tc.name, w.Code, w.Body.String())
			}
		}
		if env.svc.chatCalls != 0 || env.svc.countCalls != 0 {
			t.Fatalf("unauthorized data-plane request reached service: chat=%d count=%d", env.svc.chatCalls, env.svc.countCalls)
		}
	})

	t.Run("authorized requests reach handlers", func(t *testing.T) {
		if w := serve(env.router, http.MethodGet, "/api/state", "", "example.com", bearer("secret")); w.Code != http.StatusOK {
			t.Fatalf("state status = %d; body = %s", w.Code, w.Body.String())
		}
		if w := serve(env.router, http.MethodGet, "/api/config", "", "example.com", bearer("secret")); w.Code != http.StatusOK {
			t.Fatalf("config status = %d; body = %s", w.Code, w.Body.String())
		}
		if w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "example.com", bearer("secret")); w.Code != http.StatusOK {
			t.Fatalf("models status = %d; body = %s", w.Code, w.Body.String())
		}
		// 鉴权通过后到达协议层；stub Chat 返回 provider_disabled，因此是 404 而不是 401。
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/chat/completions", testChatBody, "example.com", bearer("secret"))
		if w.Code != http.StatusNotFound {
			t.Fatalf("chat status = %d; body = %s", w.Code, w.Body.String())
		}
		if env.svc.chatCalls != 1 {
			t.Fatalf("chat calls = %d, want 1", env.svc.chatCalls)
		}
	})
}

func TestAuthLoopbackHosts(t *testing.T) {
	env := newTestEnv(t)

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		host       string
		wantStatus int
		wantCode   string
	}{
		{"ipv4 with port", http.MethodGet, "/healthz", "", "127.0.0.1:5678", http.StatusOK, ""},
		{"localhost with port", http.MethodGet, "/healthz", "", "localhost:5678", http.StatusOK, ""},
		{"ipv6 with port", http.MethodGet, "/healthz", "", "[::1]:5678", http.StatusOK, ""},
		{"localhost without port", http.MethodGet, "/healthz", "", "localhost", http.StatusOK, ""},
		{"ipv6 without port", http.MethodGet, "/healthz", "", "[::1]", http.StatusOK, ""},
		{"state loopback", http.MethodGet, "/api/state", "", "127.0.0.1:6000", http.StatusOK, ""},
		{"models loopback", http.MethodGet, "/workbuddy/v1/models", "", "127.0.0.1:5678", http.StatusOK, ""},
		{"foreign host", http.MethodGet, "/healthz", "", "example.com", http.StatusForbidden, "permission"},
		{"foreign host with port", http.MethodGet, "/healthz", "", "example.com:5678", http.StatusForbidden, "permission"},
		{"lookalike domain", http.MethodGet, "/healthz", "", "localhost.evil.test:5678", http.StatusForbidden, "permission"},
		{"lookalike ip", http.MethodGet, "/healthz", "", "127.0.0.1.evil.test:5678", http.StatusForbidden, "permission"},
		{"state foreign host", http.MethodGet, "/api/state", "", "example.com", http.StatusForbidden, "permission"},
		{"models foreign host", http.MethodGet, "/workbuddy/v1/models", "", "example.com", http.StatusForbidden, "permission"},
		{"chat foreign host", http.MethodPost, "/workbuddy/v1/chat/completions", testChatBody, "example.com", http.StatusForbidden, "permission"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := serve(env.router, tc.method, tc.path, tc.body, tc.host, nil)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantCode != "" {
				body := assertAPIError(t, w, tc.wantStatus, tc.wantCode)
				if body.Error.Message != "invalid Host header" {
					t.Fatalf("message = %q", body.Error.Message)
				}
			}
		})
	}
	if env.svc.chatCalls != 0 || env.svc.countCalls != 0 {
		t.Fatalf("rejected foreign-Host request reached service: chat=%d count=%d", env.svc.chatCalls, env.svc.countCalls)
	}
}

func TestAuthLoopbackRejectsCrossSiteOrigin(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		name       string
		host       string
		origin     string
		wantStatus int
	}{
		{"no origin", "127.0.0.1:5678", "", http.StatusOK},
		{"same origin ipv4", "127.0.0.1:5678", "http://127.0.0.1:5678", http.StatusOK},
		{"same origin localhost", "localhost:5678", "http://localhost:5678", http.StatusOK},
		{"same origin ipv6", "[::1]:5678", "http://[::1]:5678", http.StatusOK},
		{"foreign origin", "127.0.0.1:5678", "https://attacker.example", http.StatusForbidden},
		{"loopback other host", "127.0.0.1:5678", "http://localhost:5678", http.StatusForbidden},
		{"loopback other port", "127.0.0.1:5678", "http://127.0.0.1:9999", http.StatusForbidden},
		{"opaque origin", "127.0.0.1:5678", "null", http.StatusForbidden},
		{"userinfo origin", "127.0.0.1:5678", "http://evil@127.0.0.1:5678", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{}
			if tc.origin != "" {
				headers["Origin"] = tc.origin
			}
			w := serve(env.router, http.MethodGet, "/api/state", "", tc.host, headers)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantStatus == http.StatusForbidden {
				body := assertAPIError(t, w, http.StatusForbidden, "permission")
				if body.Error.Message != "invalid Origin header" {
					t.Fatalf("message = %q", body.Error.Message)
				}
			}
		})
	}

	// A cross-site POST with a CORS-safelisted content type must not spend quota or reach a provider.
	headers := map[string]string{"Origin": "https://attacker.example", "Content-Type": "text/plain;charset=UTF-8"}
	w := serve(env.router, http.MethodPost, "/workbuddy/v1/chat/completions", testChatBody, "127.0.0.1:5678", headers)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site chat status = %d; body = %s", w.Code, w.Body.String())
	}
	if env.svc.chatCalls != 0 {
		t.Fatalf("rejected cross-site request reached service: chat=%d", env.svc.chatCalls)
	}

	// Once a gateway or provider key is configured, a browser must present it; Origin is irrelevant.
	updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "secret" })
	headers = map[string]string{"Origin": "https://attacker.example"}
	headers["Authorization"] = "Bearer secret"
	w = serve(env.router, http.MethodGet, "/api/state", "", "example.com", headers)
	if w.Code != http.StatusOK {
		t.Fatalf("token-authenticated cross-origin request status = %d; body = %s", w.Code, w.Body.String())
	}
}

func TestProviderAPIKeyOverride(t *testing.T) {
	env := newTestEnv(t, "workbuddy", "other")
	updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "server-key" })
	setProviderFields(t, env.cfg, "workbuddy", map[string]any{"apiKey": "wb-key"})
	setProviderFields(t, env.cfg, "other", map[string]any{"enabled": true, "apiKey": ""})

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		host       string
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{"workbuddy accepts provider key via x-api-key", http.MethodGet, "/workbuddy/v1/models", "", "example.com", apiKeyHeader("wb-key"), http.StatusOK, ""},
		{"workbuddy accepts provider key via bearer", http.MethodGet, "/workbuddy/v1/models", "", "example.com", bearer("wb-key"), http.StatusOK, ""},
		{"workbuddy rejects server key when override exists", http.MethodGet, "/workbuddy/v1/models", "", "example.com", bearer("server-key"), http.StatusUnauthorized, "needs_login"},
		{"workbuddy override does not fall back to loopback host", http.MethodGet, "/workbuddy/v1/models", "", "127.0.0.1:5678", nil, http.StatusUnauthorized, "needs_login"},
		{"other provider rejects workbuddy key", http.MethodGet, "/other/v1/models", "", "example.com", apiKeyHeader("wb-key"), http.StatusUnauthorized, "needs_login"},
		{"other provider accepts server key", http.MethodGet, "/other/v1/models", "", "example.com", bearer("server-key"), http.StatusOK, ""},
		{"api state rejects provider key", http.MethodGet, "/api/state", "", "example.com", apiKeyHeader("wb-key"), http.StatusUnauthorized, "needs_login"},
		{"api state accepts server key", http.MethodGet, "/api/state", "", "example.com", bearer("server-key"), http.StatusOK, ""},
		{"healthz rejects provider key", http.MethodGet, "/healthz", "", "example.com", apiKeyHeader("wb-key"), http.StatusUnauthorized, "needs_login"},
		{"healthz accepts server key", http.MethodGet, "/healthz", "", "example.com", bearer("server-key"), http.StatusOK, ""},
		{"api config rejects provider key", http.MethodGet, "/api/config", "", "example.com", apiKeyHeader("wb-key"), http.StatusUnauthorized, "needs_login"},
		{"api config accepts server key", http.MethodGet, "/api/config", "", "example.com", bearer("server-key"), http.StatusOK, ""},
		{"unknown provider path falls back to server key", http.MethodGet, "/ghost/v1/models", "", "example.com", apiKeyHeader("wb-key"), http.StatusUnauthorized, "needs_login"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := serve(env.router, tc.method, tc.path, tc.body, tc.host, tc.headers)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantCode != "" {
				assertAPIError(t, w, tc.wantStatus, tc.wantCode)
			}
		})
	}

	// 没有 server key 时，provider override 仍应只作用于该 provider 的数据面。
	updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "" })
	noServerKeyCases := []struct {
		name       string
		method     string
		path       string
		host       string
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{"workbuddy override accepts key on foreign host", http.MethodGet, "/workbuddy/v1/models", "example.com", apiKeyHeader("wb-key"), http.StatusOK, ""},
		{"workbuddy override requires key even on loopback", http.MethodGet, "/workbuddy/v1/models", "127.0.0.1:5678", nil, http.StatusUnauthorized, "needs_login"},
		{"provider key does not unlock api state", http.MethodGet, "/api/state", "example.com", apiKeyHeader("wb-key"), http.StatusForbidden, "permission"},
		{"api state allowed on loopback without key", http.MethodGet, "/api/state", "127.0.0.1:5678", nil, http.StatusOK, ""},
		{"other provider rejects foreign host without key", http.MethodGet, "/other/v1/models", "example.com", nil, http.StatusForbidden, "permission"},
		{"other provider allows loopback without key", http.MethodGet, "/other/v1/models", "127.0.0.1:5678", nil, http.StatusOK, ""},
		{"healthz still requires loopback without server key", http.MethodGet, "/healthz", "example.com", apiKeyHeader("wb-key"), http.StatusForbidden, "permission"},
	}
	for _, tc := range noServerKeyCases {
		t.Run(tc.name, func(t *testing.T) {
			w := serve(env.router, tc.method, tc.path, "", tc.host, tc.headers)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantCode != "" {
				assertAPIError(t, w, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestStateView(t *testing.T) {
	env := newTestEnv(t)
	env.svc.status = core.Status{State: core.StateReady, Account: "acct", Message: "ready"}
	now := time.Now()
	for _, rec := range []usage.UsageRecord{
		{ID: "ok", Time: now, Provider: "workbuddy", Protocol: "openai", Model: "hy3", InputTokens: 10, OutputTokens: 5, Status: "ok"},
		{ID: "err", Time: now, Provider: "workbuddy", Protocol: "anthropic", Model: "hy3", InputTokens: 3, OutputTokens: 2, Status: "error"},
	} {
		if err := env.store.Append(rec); err != nil {
			t.Fatalf("append usage: %v", err)
		}
	}

	type stateView struct {
		Gateway struct {
			Running bool   `json:"running"`
			Host    string `json:"host"`
			Port    int    `json:"port"`
			State   string `json:"state"`
		} `json:"gateway"`
		Providers []struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
			Status  struct {
				State   string `json:"State"`
				Account string `json:"Account"`
				Message string `json:"Message"`
			} `json:"status"`
		} `json:"providers"`
		Today struct {
			InputTokens  int    `json:"inputTokens"`
			OutputTokens int    `json:"outputTokens"`
			TotalTokens  int    `json:"totalTokens"`
			Requests     int    `json:"requests"`
			Errors       int    `json:"errors"`
			Counter      string `json:"counter"`
		} `json:"today"`
	}

	w := serve(env.router, http.MethodGet, "/api/state", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	var got stateView
	decodeJSON(t, w, &got)
	if !got.Gateway.Running || got.Gateway.Host != "127.0.0.1" || got.Gateway.Port != 5678 || got.Gateway.State != "running" {
		t.Fatalf("gateway = %+v", got.Gateway)
	}
	if len(got.Providers) != 1 {
		t.Fatalf("providers = %+v", got.Providers)
	}
	p := got.Providers[0]
	if p.ID != "workbuddy" || !p.Enabled || p.Status.State != "ready" || p.Status.Account != "acct" {
		t.Fatalf("provider view = %+v", p)
	}
	if got.Today.Requests != 2 || got.Today.Errors != 1 || got.Today.InputTokens != 13 ||
		got.Today.OutputTokens != 7 || got.Today.TotalTokens != 20 || got.Today.Counter != "heuristic-v1" {
		t.Fatalf("today = %+v", got.Today)
	}

	// 禁用只影响 enabled 展示，路由仍常驻；禁用后的数据面返回 provider_disabled 由协议层/stub 决定。
	setProviderFields(t, env.cfg, "workbuddy", map[string]any{"enabled": false})
	w = serve(env.router, http.MethodGet, "/api/state", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("state after disable: status = %d; body = %s", w.Code, w.Body.String())
	}
	got = stateView{}
	decodeJSON(t, w, &got)
	if got.Providers[0].Enabled {
		t.Fatalf("provider still enabled in state: %+v", got.Providers[0])
	}

	// Status 查询失败时 /api/state 仍可用（只读快照，尽力而为）。
	env.svc.statusErr = errors.New("status unavailable")
	w = serve(env.router, http.MethodGet, "/api/state", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("state with status error: status = %d; body = %s", w.Code, w.Body.String())
	}
	got = stateView{}
	decodeJSON(t, w, &got)
	if got.Providers[0].Status.State != "" {
		t.Fatalf("status = %+v, want zero status on error", got.Providers[0].Status)
	}
}

// 设置页保存新 host/port 只写入配置、不重绑当前监听；/api/state 必须继续报告实际绑定地址，
// 不能把尚未生效的新端口显示为“正在运行”。
func TestStateReportsBoundAddressNotPendingConfig(t *testing.T) {
	env := newTestEnv(t)
	// env.router 以默认配置（127.0.0.1:5678）创建，模拟当时实际绑定的地址。
	updateConfig(t, env.cfg, func(c *gateway.Config) {
		c.Server.Host = "0.0.0.0"
		c.Server.Port = 6001
	})
	w := serve(env.router, http.MethodGet, "/api/state", "", "127.0.0.1:5678", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var view struct {
		Gateway struct {
			Running bool   `json:"running"`
			Host    string `json:"host"`
			Port    int    `json:"port"`
		} `json:"gateway"`
	}
	decodeJSON(t, w, &view)
	if view.Gateway.Host != "127.0.0.1" || view.Gateway.Port != 5678 {
		t.Fatalf("state gateway = %+v, want the bound 127.0.0.1:5678", view.Gateway)
	}

	// 显式传入的绑定地址优先于配置（例如 0.0.0.0 监听时界面仍显示通配地址）。
	router := NewRouterWithAddress(env.cfg, env.store, env.svc, []string{"workbuddy"}, "0.0.0.0", 6001)
	w = serve(router, http.MethodGet, "/api/state", "", "127.0.0.1:6001", nil)
	view.Gateway.Running, view.Gateway.Host, view.Gateway.Port = false, "", 0
	decodeJSON(t, w, &view)
	if view.Gateway.Host != "0.0.0.0" || view.Gateway.Port != 6001 {
		t.Fatalf("explicit bound state = %+v", view.Gateway)
	}
}

func TestConfigGetMasksKeys(t *testing.T) {
	env := newTestEnv(t, "workbuddy", "other", "plain", "empty")
	updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "server-secret" })
	setProviderFields(t, env.cfg, "workbuddy", map[string]any{"apiKey": "wb-secret"})
	setProviderFields(t, env.cfg, "other", map[string]any{"enabled": true, "apiKey": "other-secret"})
	setProviderFields(t, env.cfg, "plain", map[string]any{"enabled": true})
	setProviderFields(t, env.cfg, "empty", map[string]any{"enabled": true, "apiKey": ""})

	w := serve(env.router, http.MethodGet, "/api/config", "", "example.com", bearer("server-secret"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	var view struct {
		SchemaVersion int                            `json:"schemaVersion"`
		Server        gateway.ServerConfig           `json:"server"`
		Usage         gateway.UsageConfig            `json:"usage"`
		Providers     map[string]map[string]any      `json:"providers"`
		UI            gateway.UIConfig               `json:"ui"`
		Models        map[string]gateway.ModelPolicy `json:"models"`
	}
	decodeJSON(t, w, &view)
	if view.SchemaVersion != 1 {
		t.Fatalf("schemaVersion = %d", view.SchemaVersion)
	}
	if view.Server.APIKey != "****" {
		t.Fatalf("server.apiKey = %q, want masked", view.Server.APIKey)
	}
	if view.Server.Host != "127.0.0.1" || view.Server.Port != 5678 || view.Server.ShutdownGraceMs != 10000 {
		t.Fatalf("server = %+v", view.Server)
	}
	if view.Providers["workbuddy"]["apiKey"] != "****" {
		t.Fatalf("providers.workbuddy.apiKey = %v", view.Providers["workbuddy"]["apiKey"])
	}
	if view.Providers["other"]["apiKey"] != "****" {
		t.Fatalf("providers.other.apiKey = %v", view.Providers["other"]["apiKey"])
	}
	if view.Providers["other"]["enabled"] != true {
		t.Fatalf("providers.other.enabled = %v", view.Providers["other"]["enabled"])
	}
	if v, ok := view.Providers["empty"]["apiKey"]; !ok || v != "" {
		t.Fatalf("providers.empty.apiKey = %v, present=%v; want empty string", v, ok)
	}
	if _, ok := view.Providers["plain"]["apiKey"]; ok {
		t.Fatalf("providers.plain unexpectedly has apiKey: %v", view.Providers["plain"])
	}
	for _, secret := range []string{"server-secret", "wb-secret", "other-secret"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("GET /api/config leaked %q: %s", secret, w.Body.String())
		}
	}
	// 脱敏只发生在响应副本上，内存配置仍是真实 key。
	if got := env.cfg.Get().Server.APIKey; got != "server-secret" {
		t.Fatalf("stored server.apiKey = %q", got)
	}
	if raw := string(env.cfg.Get().Providers["workbuddy"]); !strings.Contains(raw, "wb-secret") {
		t.Fatalf("stored providers.workbuddy = %s", raw)
	}
}

func TestConfigGetMasksNestedProviderAPIKeys(t *testing.T) {
	env := newTestEnv(t, "alpha", "beta", "gamma")
	setProviderFields(t, env.cfg, "alpha", map[string]any{
		"enabled": true,
		"apiKey":  "alpha-gateway-secret",
		"type":    "openai-completions",
		"config": map[string]any{
			"baseURL": "https://alpha.example/v1",
			"apiKey":  "alpha-upstream-secret",
			"models":  []any{map[string]any{"id": "m1"}},
			"extra": map[string]any{
				"APIKEY": "alpha-extra-secret",
				"nested": []any{map[string]any{"ApiKey": "alpha-list-secret"}},
			},
		},
	})
	setProviderFields(t, env.cfg, "beta", map[string]any{
		"enabled": true,
		"type":    "anthropic-messages",
		"config":  map[string]any{"baseURL": "https://beta.example", "apiKey": "", "models": []any{map[string]any{"id": "m"}}},
	})
	setProviderFields(t, env.cfg, "gamma", map[string]any{
		"enabled": true,
		"type":    "responses",
		"config":  map[string]any{"baseURL": "https://gamma.example", "models": []any{map[string]any{"id": "m"}}},
	})

	w := serve(env.router, http.MethodGet, "/api/config", "", "127.0.0.1:5678", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	for _, secret := range []string{"alpha-gateway-secret", "alpha-upstream-secret", "alpha-extra-secret", "alpha-list-secret"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("GET /api/config leaked %q: %s", secret, w.Body.String())
		}
	}
	var view struct {
		Providers map[string]json.RawMessage `json:"providers"`
	}
	decodeJSON(t, w, &view)
	var alpha struct {
		APIKey string `json:"apiKey"`
		Config struct {
			APIKey string `json:"apiKey"`
		} `json:"config"`
	}
	if err := json.Unmarshal(view.Providers["alpha"], &alpha); err != nil {
		t.Fatalf("decode alpha: %v", err)
	}
	if alpha.APIKey != maskedAPIKey || alpha.Config.APIKey != maskedAPIKey {
		t.Fatalf("masked alpha = %#v", alpha)
	}
	var alphaExtra struct {
		Config struct {
			Extra map[string]any `json:"extra"`
		} `json:"config"`
	}
	if err := json.Unmarshal(view.Providers["alpha"], &alphaExtra); err != nil {
		t.Fatalf("decode alpha extra: %v", err)
	}
	if got := alphaExtra.Config.Extra["APIKEY"]; got != maskedAPIKey {
		t.Fatalf("nested uppercase APIKEY = %v, want masked", got)
	}
	nested, ok := alphaExtra.Config.Extra["nested"].([]any)
	if !ok || len(nested) != 1 {
		t.Fatalf("nested array = %#v", alphaExtra.Config.Extra["nested"])
	}
	nestedObj, ok := nested[0].(map[string]any)
	if !ok || nestedObj["ApiKey"] != maskedAPIKey {
		t.Fatalf("nested array ApiKey = %#v, want masked", nested)
	}
	var beta struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(view.Providers["beta"], &beta); err != nil {
		t.Fatalf("decode beta: %v", err)
	}
	var betaKey string
	if err := json.Unmarshal(beta.Config["apiKey"], &betaKey); err != nil || betaKey != "" {
		t.Fatalf("empty beta config.apiKey should stay empty: %s", beta.Config["apiKey"])
	}
	var gamma struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(view.Providers["gamma"], &gamma); err != nil {
		t.Fatalf("decode gamma: %v", err)
	}
	if _, present := gamma.Config["apiKey"]; present {
		t.Fatalf("absent gamma config.apiKey was added: %s", view.Providers["gamma"])
	}
	// 脱敏只发生在响应副本上，真实存储不改。
	raw := string(env.cfg.Get().Providers["alpha"])
	for _, secret := range []string{"alpha-gateway-secret", "alpha-upstream-secret", "alpha-extra-secret", "alpha-list-secret"} {
		if !strings.Contains(raw, secret) {
			t.Fatalf("stored alpha provider lost %q: %s", secret, raw)
		}
	}
}

func TestConfigGetMasksDuplicateJSONAPIKeys(t *testing.T) {
	env := newTestEnv(t, "alpha")
	raw := json.RawMessage(`{"enabled":true,"apiKey":"duplicate-gateway-secret","apiKey":"","config":{"baseURL":"https://alpha.example/v1","apiKey":"duplicate-upstream-secret","apiKey":"","models":[{"id":"m"}],"extra":[{"apiKey":"duplicate-list-secret","apiKey":""}]}}`)
	if err := env.cfg.Update(func(c *gateway.Config) error {
		c.Providers["alpha"] = raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Duplicate keys are preserved in the stored raw block (Go's map decoding would keep only the last one).
	if stored := string(env.cfg.Get().Providers["alpha"]); !strings.Contains(stored, "duplicate-gateway-secret") || !strings.Contains(stored, "duplicate-upstream-secret") {
		t.Fatalf("stored duplicate-key provider lost data: %s", stored)
	}

	w := serve(env.router, http.MethodGet, "/api/config", "", "127.0.0.1:5678", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	for _, secret := range []string{"duplicate-gateway-secret", "duplicate-upstream-secret", "duplicate-list-secret"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("GET /api/config leaked duplicate-key secret %q: %s", secret, w.Body.String())
		}
	}
	if got := strings.Count(w.Body.String(), `"apiKey":"`+maskedAPIKey+`"`); got != 3 {
		t.Fatalf("masked apiKey occurrences = %d, want 3; body = %s", got, w.Body.String())
	}
	// Masking only changes the response copy; the stored provider block keeps its real keys.
	if stored := string(env.cfg.Get().Providers["alpha"]); !strings.Contains(stored, "duplicate-list-secret") || !strings.Contains(stored, "duplicate-upstream-secret") {
		t.Fatalf("masking mutated stored duplicate-key provider: %s", stored)
	}
}

func TestConfigGetWithoutKeys(t *testing.T) {
	env := newTestEnv(t)
	w := serve(env.router, http.MethodGet, "/api/config", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	var view struct {
		Server    gateway.ServerConfig      `json:"server"`
		Providers map[string]map[string]any `json:"providers"`
	}
	decodeJSON(t, w, &view)
	if view.Server.APIKey != "" {
		t.Fatalf("server.apiKey = %q, want empty", view.Server.APIKey)
	}
	if _, ok := view.Providers["workbuddy"]["apiKey"]; ok {
		t.Fatalf("absent apiKey should stay absent: %v", view.Providers["workbuddy"])
	}
	if strings.Contains(w.Body.String(), "****") {
		t.Fatalf("empty keys should not be masked: %s", w.Body.String())
	}
}

func TestConfigPutPartialMerge(t *testing.T) {
	env := newTestEnv(t)
	loopback := "127.0.0.1:5678"

	// 非法请求体：必须 400 invalid_request，且不得改动配置。
	for _, tc := range []struct {
		name string
		body string
	}{
		{"broken JSON", `{"usage":`},
		{"array", `[]`},
		{"null", `null`},
		{"empty body", ``},
		{"wrong field type", `{"usage":{"enabled":"yes"}}`},
	} {
		t.Run("bad body "+tc.name, func(t *testing.T) {
			w := serve(env.router, http.MethodPut, "/api/config", tc.body, loopback, nil)
			assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		})
	}
	if got := env.cfg.Get(); got.Usage != (gateway.UsageConfig{Enabled: true, RetentionDays: 90, DebugDetails: false}) {
		t.Fatalf("usage changed by rejected requests: %+v", got.Usage)
	}

	put := func(t *testing.T, body string, headers map[string]string) (int, string) {
		t.Helper()
		w := serve(env.router, http.MethodPut, "/api/config", body, loopback, headers)
		return w.Code, w.Body.String()
	}
	decodeConfig := func(t *testing.T, raw string) (gateway.ServerConfig, gateway.UsageConfig) {
		t.Helper()
		var view struct {
			Server gateway.ServerConfig `json:"server"`
			Usage  gateway.UsageConfig  `json:"usage"`
		}
		if err := json.Unmarshal([]byte(raw), &view); err != nil {
			t.Fatalf("decode config response %q: %v", raw, err)
		}
		return view.Server, view.Usage
	}

	// usage 逐字段合并：只改 enabled 时 retentionDays/debugDetails 保持现值。
	code, body := put(t, `{"usage":{"enabled":false}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("usage enabled: status = %d; body = %s", code, body)
	}
	if _, usageCfg := decodeConfig(t, body); usageCfg != (gateway.UsageConfig{Enabled: false, RetentionDays: 90, DebugDetails: false}) {
		t.Fatalf("usage after enabled patch = %+v", usageCfg)
	}

	code, body = put(t, `{"usage":{"retentionDays":30}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("usage retention: status = %d; body = %s", code, body)
	}
	if _, usageCfg := decodeConfig(t, body); usageCfg != (gateway.UsageConfig{Enabled: false, RetentionDays: 30, DebugDetails: false}) {
		t.Fatalf("usage after retention patch = %+v", usageCfg)
	}

	code, body = put(t, `{"usage":{"debugDetails":true}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("usage debug: status = %d; body = %s", code, body)
	}
	if _, usageCfg := decodeConfig(t, body); usageCfg != (gateway.UsageConfig{Enabled: false, RetentionDays: 30, DebugDetails: true}) {
		t.Fatalf("usage after debug patch = %+v", usageCfg)
	}

	// server 部分字段更新：port 单独改、其他字段保持。
	code, body = put(t, `{"server":{"port":6001}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("server port: status = %d; body = %s", code, body)
	}
	if serverCfg, _ := decodeConfig(t, body); serverCfg.Host != "127.0.0.1" || serverCfg.Port != 6001 ||
		serverCfg.APIKey != "" || serverCfg.ShutdownGraceMs != 10000 {
		t.Fatalf("server after port patch = %+v", serverCfg)
	}

	// 同一请求里切到非回环并提供 key：最终值合法，允许保存；响应必须脱敏。
	code, body = put(t, `{"server":{"host":"0.0.0.0","apiKey":"new-key"}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("server host+key: status = %d; body = %s", code, body)
	}
	if serverCfg, _ := decodeConfig(t, body); serverCfg.Host != "0.0.0.0" || serverCfg.Port != 6001 || serverCfg.APIKey != "****" {
		t.Fatalf("server after host+key patch = %+v", serverCfg)
	}
	if strings.Contains(body, "new-key") {
		t.Fatalf("PUT response leaked new key: %s", body)
	}
	if got := env.cfg.Get().Server.APIKey; got != "new-key" {
		t.Fatalf("stored apiKey = %q, want new-key", got)
	}

	// 空值/零值/"****" 不改变最终值；此时必须带已设置的 key 才能通过鉴权。
	auth := bearer("new-key")
	code, body = put(t, `{"server":{"port":0,"host":"","shutdownGraceMs":0,"apiKey":"****"}}`, auth)
	if code != http.StatusOK {
		t.Fatalf("zero-value patch: status = %d; body = %s", code, body)
	}
	if serverCfg, _ := decodeConfig(t, body); serverCfg.Host != "0.0.0.0" || serverCfg.Port != 6001 ||
		serverCfg.APIKey != "****" || serverCfg.ShutdownGraceMs != 10000 {
		t.Fatalf("server after zero-value patch = %+v", serverCfg)
	}
	if got := env.cfg.Get().Server.APIKey; got != "new-key" {
		t.Fatalf("stored apiKey after **** = %q, want new-key", got)
	}

	code, body = put(t, `{"server":{"apiKey":""}}`, auth)
	if code != http.StatusOK {
		t.Fatalf("empty apiKey patch: status = %d; body = %s", code, body)
	}
	if got := env.cfg.Get().Server.APIKey; got != "new-key" {
		t.Fatalf("stored apiKey after empty = %q, want new-key", got)
	}

	// 非回环 + 已有 key 时，仅改 usage 仍允许保存。
	code, body = put(t, `{"usage":{"retentionDays":45}}`, auth)
	if code != http.StatusOK {
		t.Fatalf("usage-only under non-loopback: status = %d; body = %s", code, body)
	}
	if _, usageCfg := decodeConfig(t, body); usageCfg != (gateway.UsageConfig{Enabled: false, RetentionDays: 45, DebugDetails: true}) {
		t.Fatalf("usage after final patch = %+v", usageCfg)
	}

	// 落盘内容应与内存一致（key 在配置文件中是明文，只在 API 响应中脱敏）。
	onDisk := readConfigFile(t, env.dir)
	if onDisk.Server.Host != "0.0.0.0" || onDisk.Server.Port != 6001 || onDisk.Server.APIKey != "new-key" {
		t.Fatalf("persisted server = %+v", onDisk.Server)
	}
	if onDisk.Usage != (gateway.UsageConfig{Enabled: false, RetentionDays: 45, DebugDetails: true}) {
		t.Fatalf("persisted usage = %+v", onDisk.Usage)
	}
}

func TestConfigPutMasksProviderKeys(t *testing.T) {
	env := newTestEnv(t, "workbuddy", "other")
	updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "server-secret" })
	setProviderFields(t, env.cfg, "workbuddy", map[string]any{"apiKey": "wb-secret"})
	setProviderFields(t, env.cfg, "other", map[string]any{"enabled": true, "apiKey": "other-secret"})

	w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"port":6001}}`, "example.com", bearer("server-secret"))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	var view struct {
		Server    gateway.ServerConfig      `json:"server"`
		Providers map[string]map[string]any `json:"providers"`
	}
	decodeJSON(t, w, &view)
	if view.Server.Port != 6001 {
		t.Fatalf("port = %d, want 6001", view.Server.Port)
	}
	if view.Server.APIKey != "****" {
		t.Fatalf("server.apiKey = %q, want masked", view.Server.APIKey)
	}
	if view.Providers["workbuddy"]["apiKey"] != "****" || view.Providers["other"]["apiKey"] != "****" {
		t.Fatalf("provider keys not masked: %v", view.Providers)
	}
	for _, secret := range []string{"server-secret", "wb-secret", "other-secret"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("PUT /api/config leaked %q: %s", secret, w.Body.String())
		}
	}
	// 实际配置仍然保留真实 key 与 provider key。
	cfgNow := env.cfg.Get()
	if cfgNow.Server.APIKey != "server-secret" || cfgNow.Server.Port != 6001 {
		t.Fatalf("stored server = %+v", cfgNow.Server)
	}
	if raw := string(cfgNow.Providers["workbuddy"]); !strings.Contains(raw, "wb-secret") {
		t.Fatalf("stored providers.workbuddy = %s", raw)
	}
	if raw := string(cfgNow.Providers["other"]); !strings.Contains(raw, "other-secret") {
		t.Fatalf("stored providers.other = %s", raw)
	}
	if _, ok := cfgNow.Providers["other"]; !ok {
		t.Fatal("providers.other disappeared after PUT")
	}
}

func TestConfigPutRejectsNonLoopbackWithoutKey(t *testing.T) {
	loopback := "127.0.0.1:5678"

	t.Run("loopback to non-loopback with empty key is rejected", func(t *testing.T) {
		env := newTestEnv(t)
		path := filepath.Join(env.dir, "config.json")
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"host":"0.0.0.0"}}`, loopback, nil)
		assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		got := env.cfg.Get()
		if got.Server.Host != "127.0.0.1" || got.Server.APIKey != "" {
			t.Fatalf("server = %+v, want unchanged loopback config", got.Server)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatalf("rejected PUT changed config.json: err=%v", err)
		}
	})

	t.Run("non-loopback with key rejects __clear__", func(t *testing.T) {
		env := newTestEnv(t)
		updateConfig(t, env.cfg, func(c *gateway.Config) {
			c.Server.Host = "0.0.0.0"
			c.Server.Port = 6001
			c.Server.APIKey = "server-secret"
		})
		w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"apiKey":"__clear__"}}`, "example.com", bearer("server-secret"))
		assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		got := env.cfg.Get()
		if got.Server.Host != "0.0.0.0" || got.Server.Port != 6001 || got.Server.APIKey != "server-secret" {
			t.Fatalf("server = %+v, want old non-loopback config preserved", got.Server)
		}
		// 旧配置仍可通过 GET 读取，且 key 脱敏。
		w = serve(env.router, http.MethodGet, "/api/config", "", "example.com", bearer("server-secret"))
		var view struct {
			Server gateway.ServerConfig `json:"server"`
		}
		decodeJSON(t, w, &view)
		if view.Server.APIKey != "****" || view.Server.Host != "0.0.0.0" {
			t.Fatalf("config view = %+v", view.Server)
		}
	})

	t.Run("failed update keeps previous persisted config", func(t *testing.T) {
		env := newTestEnv(t)
		w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"apiKey":"server-secret"}}`, loopback, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("set key: status = %d; body = %s", w.Code, w.Body.String())
		}
		w = serve(env.router, http.MethodPut, "/api/config", `{"server":{"host":"0.0.0.0","apiKey":"__clear__"}}`, "example.com", bearer("server-secret"))
		assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		onDisk := readConfigFile(t, env.dir)
		if onDisk.Server.Host != "127.0.0.1" || onDisk.Server.APIKey != "server-secret" {
			t.Fatalf("persisted server = %+v, want previous config", onDisk.Server)
		}
	})

	t.Run("usage-only patch rejected when stored config is non-loopback without key", func(t *testing.T) {
		env := newTestEnv(t)
		// 模拟手工改坏的文件：非回环且无 key；保存任何配置前都必须先修复它。
		updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.Host = "0.0.0.0" })
		w := serve(env.router, http.MethodPut, "/api/config", `{"usage":{"retentionDays":10}}`, loopback, nil)
		assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		got := env.cfg.Get()
		if got.Usage.RetentionDays != 90 {
			t.Fatalf("usage retention = %d, want unchanged 90", got.Usage.RetentionDays)
		}
		if got.Server.Host != "0.0.0.0" || got.Server.APIKey != "" {
			t.Fatalf("server = %+v", got.Server)
		}
		// 同一份配置先补上 key 后，usage-only 更新即可保存。
		w = serve(env.router, http.MethodPut, "/api/config", `{"server":{"apiKey":"fix-key"}}`, loopback, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("add key: status = %d; body = %s", w.Code, w.Body.String())
		}
		w = serve(env.router, http.MethodPut, "/api/config", `{"usage":{"retentionDays":10}}`, loopback, bearer("fix-key"))
		if w.Code != http.StatusOK {
			t.Fatalf("usage-only after fix: status = %d; body = %s", w.Code, w.Body.String())
		}
		if got := env.cfg.Get().Usage.RetentionDays; got != 10 {
			t.Fatalf("usage retention after fix = %d, want 10", got)
		}
	})

	t.Run("clearing key is allowed on loopback", func(t *testing.T) {
		env := newTestEnv(t)
		updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "server-secret" })
		w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"apiKey":"__clear__"}}`, loopback, bearer("server-secret"))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		if got := env.cfg.Get().Server.APIKey; got != "" {
			t.Fatalf("stored apiKey = %q, want cleared", got)
		}
		var view struct {
			Server gateway.ServerConfig `json:"server"`
		}
		decodeJSON(t, w, &view)
		if view.Server.APIKey != "" {
			t.Fatalf("response apiKey = %q, want empty", view.Server.APIKey)
		}
	})

	t.Run("invalid ports are rejected", func(t *testing.T) {
		env := newTestEnv(t)
		for _, body := range []string{`{"server":{"port":-1}}`, `{"server":{"port":65536}}`} {
			w := serve(env.router, http.MethodPut, "/api/config", body, loopback, nil)
			assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		}
		if got := env.cfg.Get().Server.Port; got != 5678 {
			t.Fatalf("port = %d, want unchanged 5678", got)
		}
	})
}

func TestLogsFilteringAndTotal(t *testing.T) {
	env := newTestEnv(t)
	now := time.Now()
	records := []usage.UsageRecord{
		{ID: "r1", Time: now.Add(-5 * time.Minute), Provider: "workbuddy", Protocol: "openai", Model: "hy3", Status: "ok"},
		{ID: "r2", Time: now.Add(-4 * time.Minute), Provider: "workbuddy", Protocol: "anthropic", Model: "hy3", Status: "error"},
		{ID: "r3", Time: now.Add(-3 * time.Minute), Provider: "workbuddy", Protocol: "openai", Model: "glm", Status: "ok"},
		{ID: "r4", Time: now.Add(-2 * time.Minute), Provider: "other", Protocol: "openai", Model: "hy3", Status: "ok"},
		{ID: "r5", Time: now.Add(-1 * time.Minute), Provider: "workbuddy", Protocol: "openai", Model: "hy3", Status: "ok"},
	}
	for _, rec := range records {
		if err := env.store.Append(rec); err != nil {
			t.Fatalf("append usage: %v", err)
		}
	}

	cases := []struct {
		name      string
		query     string
		wantIDs   []string
		wantTotal int
	}{
		{"all", "", []string{"r5", "r4", "r3", "r2", "r1"}, 5},
		{"limit", "?limit=2", []string{"r5", "r4"}, 5},
		{"limit and offset", "?limit=2&offset=1", []string{"r4", "r3"}, 5},
		{"offset past end", "?limit=2&offset=10", []string{}, 5},
		{"provider filter", "?provider=workbuddy", []string{"r5", "r3", "r2", "r1"}, 4},
		{"provider filter paged", "?provider=workbuddy&limit=1&offset=1", []string{"r3"}, 4},
		{"status filter", "?status=error", []string{"r2"}, 1},
		{"protocol filter", "?protocol=anthropic", []string{"r2"}, 1},
		{"model filter", "?model=glm", []string{"r3"}, 1},
		{"combined filters", "?provider=workbuddy&model=hy3&status=ok&protocol=openai", []string{"r5", "r1"}, 2},
		{"limit zero falls back to default", "?limit=0", []string{"r5", "r4", "r3", "r2", "r1"}, 5},
		{"limit negative falls back to default", "?limit=-3", []string{"r5", "r4", "r3", "r2", "r1"}, 5},
		{"limit non-numeric falls back to default", "?limit=abc", []string{"r5", "r4", "r3", "r2", "r1"}, 5},
		{"offset negative treated as zero", "?offset=-2", []string{"r5", "r4", "r3", "r2", "r1"}, 5},
		{"offset non-numeric treated as zero", "?offset=abc", []string{"r5", "r4", "r3", "r2", "r1"}, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := serve(env.router, http.MethodGet, "/api/logs"+tc.query, "", "", nil)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
			}
			var got struct {
				Items []usage.UsageRecord `json:"items"`
				Total int                 `json:"total"`
			}
			decodeJSON(t, w, &got)
			ids := make([]string, 0, len(got.Items))
			for _, item := range got.Items {
				ids = append(ids, item.ID)
			}
			if fmt.Sprint(ids) != fmt.Sprint(tc.wantIDs) {
				t.Fatalf("items = %v, want %v", ids, tc.wantIDs)
			}
			if got.Total != tc.wantTotal {
				t.Fatalf("total = %d, want %d", got.Total, tc.wantTotal)
			}
			if strings.Contains(w.Body.String(), `"items":null`) {
				t.Fatalf("items must be [] not null: %s", w.Body.String())
			}
		})
	}
}

func TestLogsLimitBounds(t *testing.T) {
	env := newTestEnv(t)
	const count = 1005
	// 直接写一份 JSONL 再 Reload，避免逐条 Append 在 Windows 文件系统上产生上千次落盘。
	now := time.Now().UTC()
	var lines strings.Builder
	for i := count - 1; i >= 0; i-- {
		rec := usage.UsageRecord{
			ID:       fmt.Sprintf("r%04d", i),
			Time:     now,
			Provider: "workbuddy",
			Protocol: "openai",
			Model:    "hy3",
			Status:   "ok",
		}
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("encode usage %d: %v", i, err)
		}
		lines.Write(line)
		lines.WriteByte('\n')
	}
	path := filepath.Join(env.dir, "usage", now.In(time.Local).Format(dateLayout)+".jsonl")
	if err := os.WriteFile(path, []byte(lines.String()), 0600); err != nil {
		t.Fatalf("write usage JSONL: %v", err)
	}
	if err := env.store.Reload(); err != nil {
		t.Fatalf("reload usage store: %v", err)
	}
	if got := len(env.store.Records()); got != count {
		t.Fatalf("loaded records = %d, want %d", got, count)
	}

	cases := []struct {
		name      string
		query     string
		wantLen   int
		wantFirst string
		wantLast  string
	}{
		{"default limit 200", "", 200, "r1004", "r0805"},
		{"limit zero uses default 200", "?limit=0", 200, "r1004", "r0805"},
		{"limit negative uses default 200", "?limit=-10", 200, "r1004", "r0805"},
		{"limit invalid uses default 200", "?limit=not-a-number", 200, "r1004", "r0805"},
		{"explicit limit", "?limit=50", 50, "r1004", "r0955"},
		{"limit capped at 1000", "?limit=5000", 1000, "r1004", "r0005"},
		{"limit 1001 capped at 1000", "?limit=1001", 1000, "r1004", "r0005"},
		{"limit 1000 exact", "?limit=1000", 1000, "r1004", "r0005"},
		{"config limit cannot disable paging", "?limit=100000", 1000, "r1004", "r0005"},
		{"invalid offset treated as zero", "?limit=3&offset=abc", 3, "r1004", "r1002"},
		{"negative offset treated as zero", "?limit=3&offset=-5", 3, "r1004", "r1002"},
		{"offset near end", "?offset=1004&limit=10", 1, "r0000", "r0000"},
		{"offset past end", "?offset=1005&limit=10", 0, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := serve(env.router, http.MethodGet, "/api/logs"+tc.query, "", "", nil)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
			}
			var got struct {
				Items []usage.UsageRecord `json:"items"`
				Total int                 `json:"total"`
			}
			decodeJSON(t, w, &got)
			if got.Total != count {
				t.Fatalf("total = %d, want %d (must be pre-pagination)", got.Total, count)
			}
			if len(got.Items) != tc.wantLen {
				t.Fatalf("len(items) = %d, want %d", len(got.Items), tc.wantLen)
			}
			if tc.wantLen > 0 {
				if got.Items[0].ID != tc.wantFirst || got.Items[len(got.Items)-1].ID != tc.wantLast {
					t.Fatalf("items first/last = %s/%s, want %s/%s", got.Items[0].ID, got.Items[len(got.Items)-1].ID, tc.wantFirst, tc.wantLast)
				}
			}
			if tc.wantLen == 0 && strings.Contains(w.Body.String(), `"items":null`) {
				t.Fatalf("items must be [] not null: %s", w.Body.String())
			}
		})
	}
}

func TestUsageValidationAndRange(t *testing.T) {
	env := newTestEnv(t)
	now := time.Now().In(time.Local)
	day := func(offset int) string {
		return now.AddDate(0, 0, offset).Format(dateLayout)
	}
	today := day(0)
	add := func(id string, offset, input, output int) {
		t.Helper()
		rec := usage.UsageRecord{
			ID: id, Time: now.AddDate(0, 0, offset), Provider: "workbuddy", Protocol: "openai",
			Model: "hy3", Counter: "heuristic-v1", Status: "ok", InputTokens: input, OutputTokens: output,
		}
		if err := env.store.Append(rec); err != nil {
			t.Fatalf("append usage %s: %v", id, err)
		}
	}
	// 边界记录：7d 含 -6 天、不含 -7 天；30d 含 -7 天、不含 -40 天。
	add("today", 0, 10, 5)
	add("d3", -3, 7, 3)
	add("d6", -6, 5, 2)
	add("d7", -7, 3, 1)
	add("d40", -40, 1, 1)

	type bucket struct {
		Date     string `json:"date"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Protocol string `json:"protocol"`
		Counter  string `json:"counter"`
	}
	type usageView struct {
		Total struct {
			Requests     int `json:"requests"`
			Errors       int `json:"errors"`
			InputTokens  int `json:"inputTokens"`
			OutputTokens int `json:"outputTokens"`
			TotalTokens  int `json:"totalTokens"`
		} `json:"total"`
		ByDay      []bucket `json:"byDay"`
		ByProvider []bucket `json:"byProvider"`
		Items      []bucket `json:"items"`
	}
	get := func(t *testing.T, query string) usageView {
		t.Helper()
		w := serve(env.router, http.MethodGet, "/api/usage"+query, "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/usage%s: status = %d; body = %s", query, w.Code, w.Body.String())
		}
		var view usageView
		decodeJSON(t, w, &view)
		return view
	}
	dates := func(items []bucket) []string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.Date)
		}
		return out
	}

	rangeCases := []struct {
		name         string
		query        string
		wantRequests int
		wantInput    int
		wantOutput   int
		wantDates    []string
	}{
		{"default today", "", 1, 10, 5, []string{today}},
		{"range today", "?range=today", 1, 10, 5, []string{today}},
		{"range 7d", "?range=7d", 3, 22, 10, []string{day(-6), day(-3), today}},
		{"range 30d", "?range=30d", 4, 25, 11, []string{day(-7), day(-6), day(-3), today}},
		{"from and to inclusive", "?from=" + day(-6) + "&to=" + day(-3), 2, 12, 5, []string{day(-6), day(-3)}},
		{"from only is open ended", "?from=" + day(-6), 3, 22, 10, []string{day(-6), day(-3), today}},
		{"to only is open ended", "?to=" + day(-7), 2, 4, 2, []string{day(-40), day(-7)}},
		{"from/to win over range", "?range=30d&from=" + today + "&to=" + today, 1, 10, 5, []string{today}},
		{"invalid range ignored when from/to present", "?range=bogus&from=" + today + "&to=" + today, 1, 10, 5, []string{today}},
	}
	for _, tc := range rangeCases {
		t.Run(tc.name, func(t *testing.T) {
			view := get(t, tc.query)
			if view.Total.Requests != tc.wantRequests || view.Total.InputTokens != tc.wantInput ||
				view.Total.OutputTokens != tc.wantOutput || view.Total.TotalTokens != tc.wantInput+tc.wantOutput {
				t.Fatalf("total = %+v", view.Total)
			}
			if got := dates(view.Items); fmt.Sprint(got) != fmt.Sprint(tc.wantDates) {
				t.Fatalf("items dates = %v, want %v", got, tc.wantDates)
			}
		})
	}

	t.Run("groupBy provider", func(t *testing.T) {
		view := get(t, "?groupBy=provider&range=7d")
		if len(view.Items) != 1 || view.Items[0].Provider != "workbuddy" || view.Items[0].Date != "*" {
			t.Fatalf("items = %+v", view.Items)
		}
		if len(view.ByProvider) != 1 || view.ByProvider[0].Provider != "workbuddy" {
			t.Fatalf("byProvider = %+v", view.ByProvider)
		}
	})
	t.Run("groupBy model", func(t *testing.T) {
		view := get(t, "?groupBy=model&range=7d")
		if len(view.Items) != 1 || view.Items[0].Model != "hy3" {
			t.Fatalf("items = %+v", view.Items)
		}
	})
	t.Run("groupBy protocol", func(t *testing.T) {
		view := get(t, "?groupBy=protocol")
		if len(view.Items) != 1 || view.Items[0].Protocol != "openai" {
			t.Fatalf("items = %+v", view.Items)
		}
	})
	t.Run("groupBy counter", func(t *testing.T) {
		view := get(t, "?groupBy=counter&range=7d")
		if len(view.Items) != 1 || view.Items[0].Counter != "heuristic-v1" {
			t.Fatalf("items = %+v", view.Items)
		}
	})
	t.Run("groupBy day explicit and empty", func(t *testing.T) {
		for _, query := range []string{"?groupBy=day", "?groupBy="} {
			view := get(t, query)
			if got := dates(view.Items); fmt.Sprint(got) != fmt.Sprint([]string{today}) {
				t.Fatalf("%s items dates = %v", query, got)
			}
		}
	})

	invalidCases := []struct {
		name  string
		query string
	}{
		{"from non-padded", "?from=2026-1-1"},
		{"from impossible day", "?from=2026-02-30"},
		{"to impossible month", "?to=2026-13-01"},
		{"from not a date", "?from=2026/01/02"},
		{"from with timestamp", "?from=2026-01-02T00:00:00Z"},
		{"from after to", "?from=" + today + "&to=" + day(-1)},
		{"range invalid", "?range=90d"},
		{"groupBy invalid", "?groupBy=week"},
	}
	for _, tc := range invalidCases {
		t.Run("invalid "+tc.name, func(t *testing.T) {
			w := serve(env.router, http.MethodGet, "/api/usage"+tc.query, "", "", nil)
			assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		})
	}
}

func TestUsageExport(t *testing.T) {
	env := newTestEnv(t)
	now := time.Now().In(time.Local)
	day := func(offset int) string {
		return now.AddDate(0, 0, offset).Format(dateLayout)
	}
	for _, rec := range []usage.UsageRecord{
		{
			ID: "exp1", Time: now, Provider: "workbuddy", Protocol: "openai", RequestedModel: "hy3", Model: "hy3",
			InputTokens: 10, OutputTokens: 5, Counter: "heuristic-v1", Status: "ok", HTTPStatus: 200, DurationMs: 5,
		},
		{
			ID: "exp2", Time: now.AddDate(0, 0, -3), Provider: "workbuddy", Protocol: "anthropic",
			RequestedModel: "claude", Model: "hy3", InputTokens: 7, OutputTokens: 3, Counter: "heuristic-v1",
			Status: "error", HTTPStatus: 500, ErrorCode: "internal", ErrorSummary: "boom", DurationMs: 10,
		},
	} {
		if err := env.store.Append(rec); err != nil {
			t.Fatalf("append usage: %v", err)
		}
	}

	detailHeader := "id,time,provider,protocol,requestedModel,model,inputTokens,outputTokens,counter,stream,status,httpStatus,errorCode,errorSummary,durationMs,firstTokenMs"
	aggregateHeader := "date,provider,model,protocol,counter,requests,input_tokens,output_tokens,total_tokens,avg_duration_ms,avg_first_token_ms"

	t.Run("detail CSV", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/api/usage/export", "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
			t.Fatalf("Content-Type = %q", got)
		}
		rows, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
		if err != nil {
			t.Fatalf("parse CSV: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("CSV rows = %d, want 3: %s", len(rows), w.Body.String())
		}
		if strings.Join(rows[0], ",") != detailHeader {
			t.Fatalf("header = %v", rows[0])
		}
		if rows[1][0] != "exp1" || rows[1][2] != "workbuddy" || rows[1][4] != "hy3" || rows[1][6] != "10" || rows[1][7] != "5" {
			t.Fatalf("first detail row = %v", rows[1])
		}
		if rows[2][0] != "exp2" || rows[2][11] != "500" || rows[2][12] != "internal" {
			t.Fatalf("second detail row = %v", rows[2])
		}
	})

	t.Run("aggregate CSV by provider", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/api/usage/export?groupBy=provider", "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
			t.Fatalf("Content-Type = %q", got)
		}
		rows, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
		if err != nil {
			t.Fatalf("parse CSV: %v", err)
		}
		if len(rows) != 2 {
			t.Fatalf("aggregate rows = %d, want 2: %s", len(rows), w.Body.String())
		}
		if strings.Join(rows[0], ",") != aggregateHeader {
			t.Fatalf("header = %v", rows[0])
		}
		want := []string{"*", "workbuddy", "*", "*", "*", "2", "17", "8", "25"}
		if fmt.Sprint(rows[1][:len(want)]) != fmt.Sprint(want) {
			t.Fatalf("aggregate row = %v, want prefix %v", rows[1], want)
		}
	})

	t.Run("aggregate CSV by day", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/api/usage/export?groupBy=day", "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		rows, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
		if err != nil {
			t.Fatalf("parse CSV: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("rows = %d, want 3: %s", len(rows), w.Body.String())
		}
		if rows[1][0] != day(-3) || rows[2][0] != day(0) {
			t.Fatalf("day rows = %v, %v", rows[1][0], rows[2][0])
		}
	})

	t.Run("date filters", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/api/usage/export?from="+day(-3)+"&to="+day(-3), "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		rows, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
		if err != nil {
			t.Fatalf("parse CSV: %v", err)
		}
		if len(rows) != 2 || rows[1][0] != "exp2" {
			t.Fatalf("rows = %v", rows)
		}
		// from 单边：开区间到最新。
		w = serve(env.router, http.MethodGet, "/api/usage/export?from="+day(-3), "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("from-only status = %d; body = %s", w.Code, w.Body.String())
		}
		rows, err = csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
		if err != nil {
			t.Fatalf("parse CSV: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("from-only rows = %d, want 3: %s", len(rows), w.Body.String())
		}
	})

	t.Run("validation errors are JSON 400", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			query string
		}{
			{"invalid from", "?from=2026-1-1"},
			{"impossible date", "?to=2026-02-30"},
			{"from after to", "?from=" + day(0) + "&to=" + day(-1)},
			{"invalid groupBy", "?groupBy=week"},
			{"invalid groupBy day typo", "?groupBy=days"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := serve(env.router, http.MethodGet, "/api/usage/export"+tc.query, "", "", nil)
				assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
				if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
					t.Fatalf("Content-Type = %q, want JSON", ct)
				}
			})
		}
	})
}

func TestUsageReload(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		env := newTestEnv(t)
		if err := env.store.Append(usage.UsageRecord{ID: "r1", Time: time.Now(), Provider: "workbuddy", Status: "ok"}); err != nil {
			t.Fatalf("append usage: %v", err)
		}
		w := serve(env.router, http.MethodPost, "/api/usage/reload", "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		var body struct {
			Status string `json:"status"`
		}
		decodeJSON(t, w, &body)
		if body.Status != "ok" {
			t.Fatalf("body = %+v", body)
		}
		if got := len(env.store.Records()); got != 1 {
			t.Fatalf("records after reload = %d, want 1", got)
		}
	})

	t.Run("I/O failure maps to 500 internal", func(t *testing.T) {
		env := newTestEnv(t)
		if err := os.RemoveAll(filepath.Join(env.dir, "usage")); err != nil {
			t.Fatalf("remove usage dir: %v", err)
		}
		w := serve(env.router, http.MethodPost, "/api/usage/reload", "", "", nil)
		body := assertAPIError(t, w, http.StatusInternalServerError, "internal")
		// 非 core.Error 的 500 对外只给固定文案，不把本机路径等底层细节回显给客户端。
		if body.Error.Message != "internal server error" {
			t.Fatalf("message = %q, want fixed internal error text", body.Error.Message)
		}
	})
}

// core.Error 的 CodeInternal 消息同样不应回显内部细节；管理 API 统一固定文案。
func TestInternalCoreErrorUsesFixedMessage(t *testing.T) {
	env := newTestEnv(t)
	env.svc.catalogErr = &core.Error{Code: core.CodeInternal, Message: "private internal detail"}
	w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", nil)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "private internal detail") {
		t.Fatalf("internal core message leaked: %s", w.Body.String())
	}
	env.svc.catalogErr = &core.Error{Code: core.ErrorCode("unknown-code"), Message: "unknown internal detail"}
	w = serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", nil)
	if strings.Contains(w.Body.String(), "unknown internal detail") {
		t.Fatalf("unknown-code internal message leaked: %s", w.Body.String())
	}
}

func TestModelsShapes(t *testing.T) {
	env := newTestEnv(t)
	env.svc.catalog = core.Catalog{
		Models:    []core.Model{{ID: "hy3", Name: "HY3"}, {ID: "glm-4.6", Name: "GLM 4.6"}},
		Source:    core.SourceLive,
		FetchedAt: time.Unix(1700000000, 0).UTC(),
	}

	t.Run("OpenAI list shape", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		var view struct {
			Object string `json:"object"`
			Data   []struct {
				ID      string `json:"id"`
				Object  string `json:"object"`
				Created int64  `json:"created"`
				OwnedBy string `json:"owned_by"`
			} `json:"data"`
		}
		decodeJSON(t, w, &view)
		if view.Object != "list" {
			t.Fatalf("object = %q", view.Object)
		}
		if len(view.Data) != 2 {
			t.Fatalf("data = %+v", view.Data)
		}
		want := []struct {
			id, object string
			created    int64
			ownedBy    string
		}{
			{"hy3", "model", 1700000000, "local"},
			{"glm-4.6", "model", 1700000000, "local"},
		}
		for i, item := range view.Data {
			if item.ID != want[i].id || item.Object != want[i].object || item.Created != want[i].created || item.OwnedBy != want[i].ownedBy {
				t.Fatalf("data[%d] = %+v, want %+v", i, item, want[i])
			}
		}
	})

	t.Run("Anthropic list shape with anthropic-version", func(t *testing.T) {
		w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", map[string]string{"anthropic-version": "2023-06-01"})
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		var view struct {
			Object string `json:"object"`
			Data   []struct {
				ID          string `json:"id"`
				Type        string `json:"type"`
				DisplayName string `json:"display_name"`
				CreatedAt   int64  `json:"created_at"`
			} `json:"data"`
			FirstID string `json:"first_id"`
			LastID  string `json:"last_id"`
			HasMore bool   `json:"has_more"`
		}
		decodeJSON(t, w, &view)
		if view.Object != "list" || view.FirstID != "hy3" || view.LastID != "glm-4.6" || view.HasMore {
			t.Fatalf("view = object:%q first:%q last:%q has_more:%v", view.Object, view.FirstID, view.LastID, view.HasMore)
		}
		if len(view.Data) != 2 {
			t.Fatalf("data = %+v", view.Data)
		}
		if view.Data[0].ID != "hy3" || view.Data[0].Type != "model" || view.Data[0].DisplayName != "HY3" || view.Data[0].CreatedAt != 1700000000 {
			t.Fatalf("data[0] = %+v", view.Data[0])
		}
		if view.Data[1].ID != "glm-4.6" || view.Data[1].DisplayName != "GLM 4.6" {
			t.Fatalf("data[1] = %+v", view.Data[1])
		}
		if strings.Contains(w.Body.String(), `"owned_by"`) || strings.Contains(w.Body.String(), `"first_id":null`) {
			t.Fatalf("unexpected OpenAI field in Anthropic shape: %s", w.Body.String())
		}
	})

	t.Run("empty catalog", func(t *testing.T) {
		env.svc.catalog = core.Catalog{FetchedAt: time.Unix(1700000000, 0).UTC()}
		w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"data":[]`) {
			t.Fatalf("OpenAI empty: status = %d; body = %s", w.Code, w.Body.String())
		}
		w = serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", map[string]string{"anthropic-version": "2023-06-01"})
		if w.Code != http.StatusOK {
			t.Fatalf("Anthropic empty: status = %d; body = %s", w.Code, w.Body.String())
		}
		var view struct {
			Data    []json.RawMessage `json:"data"`
			FirstID string            `json:"first_id"`
			LastID  string            `json:"last_id"`
			HasMore bool              `json:"has_more"`
		}
		decodeJSON(t, w, &view)
		if len(view.Data) != 0 || view.FirstID != "" || view.LastID != "" || view.HasMore {
			t.Fatalf("Anthropic empty view = %+v", view)
		}
	})
}

func TestModelsErrorShapes(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantType   string
	}{
		{"provider_disabled", &core.Error{Code: core.CodeProviderDisabled, Message: "provider disabled: workbuddy"}, http.StatusNotFound, "provider_disabled", "not_found_error"},
		{"not_found", &core.Error{Code: core.CodeNotFound, Message: "unknown provider: workbuddy"}, http.StatusNotFound, "not_found", "not_found_error"},
		{"needs_login", &core.Error{Code: core.CodeNeedsLogin, Message: "WorkBuddy login required"}, http.StatusUnauthorized, "needs_login", "authentication_error"},
		{"permission", &core.Error{Code: core.CodePermission, Message: "permission denied"}, http.StatusForbidden, "permission", "permission_error"},
		{"rate_limited", &core.Error{Code: core.CodeRateLimited, Message: "slow down"}, http.StatusTooManyRequests, "rate_limited", "rate_limit_error"},
		{"upstream_unavailable", &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream down"}, http.StatusBadGateway, "upstream_unavailable", "api_error"},
		{"internal", &core.Error{Code: core.CodeInternal, Message: "internal failure"}, http.StatusInternalServerError, "internal", "api_error"},
		{"plain error", errors.New("catalog exploded"), http.StatusInternalServerError, "internal", "api_error"},
		{"unknown code", &core.Error{Code: core.ErrorCode("mystery"), Message: "odd code"}, http.StatusInternalServerError, "internal", "api_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name+" OpenAI", func(t *testing.T) {
			env.svc.catalogErr = tc.err
			w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", nil)
			body := assertAPIError(t, w, tc.wantStatus, tc.wantCode)
			if body.Error.Type != tc.wantType {
				t.Fatalf("error.type = %q, want %q; body = %s", body.Error.Type, tc.wantType, w.Body.String())
			}
		})
		t.Run(tc.name+" Anthropic", func(t *testing.T) {
			env.svc.catalogErr = tc.err
			w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "", map[string]string{"anthropic-version": "2023-06-01"})
			body := assertAnthropicError(t, w, tc.wantStatus, tc.wantType)
			if tc.wantCode != "internal" && strings.Contains(w.Body.String(), `"code"`) {
				t.Fatalf("Anthropic error must not include OpenAI code field: %s", w.Body.String())
			}
			if body.Error.Message == "" {
				t.Fatalf("empty message: %s", w.Body.String())
			}
		})
	}
}

func TestProviderDisabledProtocolBodies(t *testing.T) {
	t.Run("OpenAI chat", func(t *testing.T) {
		env := newTestEnv(t)
		env.svc.chatErr = &core.Error{Code: core.CodeProviderDisabled, Message: "provider disabled: workbuddy"}
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/chat/completions", testChatBody, "", nil)
		body := assertAPIError(t, w, http.StatusNotFound, "provider_disabled")
		if body.Error.Type != "not_found_error" {
			t.Fatalf("error.type = %q", body.Error.Type)
		}
		if env.svc.chatCalls != 1 || env.svc.lastChatProvider != "workbuddy" {
			t.Fatalf("chat calls/provider = %d/%q, want 1/workbuddy", env.svc.chatCalls, env.svc.lastChatProvider)
		}
		if env.svc.lastChatReq.Model != "hy3" || len(env.svc.lastChatReq.Messages) != 1 {
			t.Fatalf("chat request = %+v", env.svc.lastChatReq)
		}
		if env.svc.countCalls != 1 || env.svc.lastCountProvider != "workbuddy" {
			t.Fatalf("count calls/provider = %d/%q, want 1/workbuddy", env.svc.countCalls, env.svc.lastCountProvider)
		}
		if len(env.svc.parseErrors) != 0 || len(env.svc.preflightErrors) != 0 {
			t.Fatalf("unexpected parse/preflight error records: %d/%d", len(env.svc.parseErrors), len(env.svc.preflightErrors))
		}
	})

	t.Run("Anthropic messages", func(t *testing.T) {
		env := newTestEnv(t)
		env.svc.chatErr = &core.Error{Code: core.CodeProviderDisabled, Message: "provider disabled: workbuddy"}
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/messages", testAnthropicBody, "", nil)
		body := assertAnthropicError(t, w, http.StatusNotFound, "not_found_error")
		if body.Error.Message != "provider disabled: workbuddy" {
			t.Fatalf("message = %q", body.Error.Message)
		}
		if env.svc.chatCalls != 1 || env.svc.lastChatProvider != "workbuddy" {
			t.Fatalf("chat calls/provider = %d/%q, want 1/workbuddy", env.svc.chatCalls, env.svc.lastChatProvider)
		}
		if env.svc.countCalls != 1 || env.svc.lastCountProvider != "workbuddy" {
			t.Fatalf("count calls/provider = %d/%q, want 1/workbuddy", env.svc.countCalls, env.svc.lastCountProvider)
		}
		if env.svc.lastChatReq.Model != "hy3" || env.svc.lastChatReq.MaxTokens == nil || *env.svc.lastChatReq.MaxTokens != 16 {
			t.Fatalf("chat request = %+v", env.svc.lastChatReq)
		}
		if strings.Contains(w.Body.String(), `"code"`) {
			t.Fatalf("Anthropic error body must not include OpenAI code field: %s", w.Body.String())
		}
	})

	t.Run("unknown provider route returns NoRoute with available providers", func(t *testing.T) {
		env := newTestEnv(t)
		w := serve(env.router, http.MethodPost, "/ghost/v1/chat/completions", testChatBody, "", nil)
		body := assertAPIError(t, w, http.StatusNotFound, "not_found")
		if body.Error.Message != "unknown route" {
			t.Fatalf("message = %q", body.Error.Message)
		}
		if fmt.Sprint(body.Error.Providers) != "[workbuddy]" {
			t.Fatalf("providers = %v", body.Error.Providers)
		}
		if env.svc.chatCalls != 0 || env.svc.countCalls != 0 {
			t.Fatalf("unknown provider must not reach service: chat=%d count=%d", env.svc.chatCalls, env.svc.countCalls)
		}
	})
}

func TestCountTokensRoute(t *testing.T) {
	t.Run("success is read-only and returns input_tokens", func(t *testing.T) {
		env := newTestEnv(t)
		env.svc.countValue = 7
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/messages/count_tokens", testAnthropicBody, "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		var body struct {
			InputTokens int `json:"input_tokens"`
		}
		decodeJSON(t, w, &body)
		if body.InputTokens != 7 {
			t.Fatalf("input_tokens = %d, want 7", body.InputTokens)
		}
		if env.svc.chatCalls != 0 {
			t.Fatalf("count_tokens must not call Chat, calls = %d", env.svc.chatCalls)
		}
		if env.svc.countCalls != 1 || env.svc.lastCountProvider != "workbuddy" || env.svc.lastCountReq.Model != "hy3" {
			t.Fatalf("count calls/provider/model = %d/%q/%q", env.svc.countCalls, env.svc.lastCountProvider, env.svc.lastCountReq.Model)
		}
		if len(env.svc.parseErrors) != 0 || len(env.svc.preflightErrors) != 0 {
			t.Fatalf("count_tokens must not record usage: parse=%d preflight=%d", len(env.svc.parseErrors), len(env.svc.preflightErrors))
		}
	})

	t.Run("parse error returns Anthropic 400 without recording", func(t *testing.T) {
		env := newTestEnv(t)
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/messages/count_tokens", `{"model":"hy3"}`, "", nil)
		assertAnthropicError(t, w, http.StatusBadRequest, "invalid_request_error")
		if env.svc.countCalls != 0 || env.svc.chatCalls != 0 {
			t.Fatalf("parse error must not reach service: count=%d chat=%d", env.svc.countCalls, env.svc.chatCalls)
		}
		if len(env.svc.parseErrors) != 0 || len(env.svc.preflightErrors) != 0 {
			t.Fatalf("count_tokens parse error must not record usage: parse=%d preflight=%d", len(env.svc.parseErrors), len(env.svc.preflightErrors))
		}
	})

	t.Run("preflight error returns Anthropic error without recording", func(t *testing.T) {
		env := newTestEnv(t)
		env.svc.countErr = &core.Error{Code: core.CodeProviderDisabled, Message: "provider disabled: workbuddy"}
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/messages/count_tokens", testAnthropicBody, "", nil)
		body := assertAnthropicError(t, w, http.StatusNotFound, "not_found_error")
		if body.Error.Message != "provider disabled: workbuddy" {
			t.Fatalf("message = %q", body.Error.Message)
		}
		if env.svc.chatCalls != 0 || env.svc.countCalls != 1 {
			t.Fatalf("preflight error calls: chat=%d count=%d", env.svc.chatCalls, env.svc.countCalls)
		}
		if len(env.svc.parseErrors) != 0 || len(env.svc.preflightErrors) != 0 {
			t.Fatalf("count_tokens preflight error must not record usage: parse=%d preflight=%d", len(env.svc.parseErrors), len(env.svc.preflightErrors))
		}
	})
}

func TestNoRoute(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		name   string
		method string
		path   string
	}{
		{"unknown provider", http.MethodGet, "/nope/v1/models"},
		{"unknown path under provider", http.MethodGet, "/workbuddy/v1/unknown"},
		{"unknown api", http.MethodGet, "/api/unknown"},
		{"root", http.MethodPost, "/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := serve(env.router, tc.method, tc.path, "", "", nil)
			body := assertAPIError(t, w, http.StatusNotFound, "not_found")
			if body.Error.Message != "unknown route" {
				t.Fatalf("message = %q", body.Error.Message)
			}
			if fmt.Sprint(body.Error.Providers) != "[workbuddy]" {
				t.Fatalf("providers = %v, want [workbuddy]", body.Error.Providers)
			}
		})
	}

	t.Run("NoRoute still requires auth when server key is set", func(t *testing.T) {
		updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "secret" })
		w := serve(env.router, http.MethodGet, "/nope/v1/models", "", "example.com", nil)
		assertAPIError(t, w, http.StatusUnauthorized, "needs_login")
		w = serve(env.router, http.MethodGet, "/nope/v1/models", "", "example.com", bearer("secret"))
		body := assertAPIError(t, w, http.StatusNotFound, "not_found")
		if fmt.Sprint(body.Error.Providers) != "[workbuddy]" {
			t.Fatalf("providers = %v", body.Error.Providers)
		}
	})
}

func TestBodyLimits(t *testing.T) {
	t.Run("config PUT over 1 MiB returns 413 JSON and keeps config", func(t *testing.T) {
		env := newTestEnv(t)
		huge := `{"server":{"host":"` + strings.Repeat("a", int(maxConfigBodyBytes)) + `"}}`
		path := filepath.Join(env.dir, "config.json")
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		w := serve(env.router, http.MethodPut, "/api/config", huge, "", nil)
		body := assertAPIError(t, w, http.StatusRequestEntityTooLarge, "invalid_request")
		if !strings.Contains(body.Error.Message, "too large") {
			t.Fatalf("message = %q, want body too large hint", body.Error.Message)
		}
		if got := env.cfg.Get().Server.Host; got != "127.0.0.1" {
			t.Fatalf("host changed by oversized request: %q", got)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatalf("oversized PUT changed config.json: err=%v", err)
		}
	})

	t.Run("OpenAI chat over 32 MiB returns 400 invalid_request and records one parse error", func(t *testing.T) {
		env := newTestEnv(t)
		huge := strings.Repeat("a", int(maxDataPlaneBodyBytes)+1)
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/chat/completions", huge, "", nil)
		body := assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		if body.Error.Type != "invalid_request_error" {
			t.Fatalf("error.type = %q", body.Error.Type)
		}
		if !strings.Contains(body.Error.Message, "too large") {
			t.Fatalf("message = %q, want too-large hint", body.Error.Message)
		}
		if env.svc.chatCalls != 0 || env.svc.countCalls != 0 {
			t.Fatalf("oversized body reached service: chat=%d count=%d", env.svc.chatCalls, env.svc.countCalls)
		}
		if len(env.svc.parseErrors) != 1 {
			t.Fatalf("parse errors = %d, want 1", len(env.svc.parseErrors))
		}
		if len(env.svc.preflightErrors) != 0 {
			t.Fatalf("preflight errors = %d, want 0", len(env.svc.preflightErrors))
		}
	})

	t.Run("Anthropic messages over 32 MiB returns 400 invalid_request and records one parse error", func(t *testing.T) {
		env := newTestEnv(t)
		huge := strings.Repeat("a", int(maxDataPlaneBodyBytes)+1)
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/messages", huge, "", nil)
		body := assertAnthropicError(t, w, http.StatusBadRequest, "invalid_request_error")
		if !strings.Contains(body.Error.Message, "too large") {
			t.Fatalf("message = %q, want too-large hint", body.Error.Message)
		}
		if env.svc.chatCalls != 0 || env.svc.countCalls != 0 {
			t.Fatalf("oversized body reached service: chat=%d count=%d", env.svc.chatCalls, env.svc.countCalls)
		}
		if len(env.svc.parseErrors) != 1 {
			t.Fatalf("parse errors = %d, want 1", len(env.svc.parseErrors))
		}
		if len(env.svc.preflightErrors) != 0 {
			t.Fatalf("preflight errors = %d, want 0", len(env.svc.preflightErrors))
		}
	})

	t.Run("oversized count_tokens is rejected without recording", func(t *testing.T) {
		env := newTestEnv(t)
		huge := strings.Repeat("a", int(maxDataPlaneBodyBytes)+1)
		w := serve(env.router, http.MethodPost, "/workbuddy/v1/messages/count_tokens", huge, "", nil)
		assertAnthropicError(t, w, http.StatusBadRequest, "invalid_request_error")
		if env.svc.countCalls != 0 || env.svc.chatCalls != 0 {
			t.Fatalf("oversized count_tokens reached service: count=%d chat=%d", env.svc.countCalls, env.svc.chatCalls)
		}
		if len(env.svc.parseErrors) != 0 || len(env.svc.preflightErrors) != 0 {
			t.Fatalf("count_tokens must not record usage: parse=%d preflight=%d", len(env.svc.parseErrors), len(env.svc.preflightErrors))
		}
	})
}

func TestProviderDataPlaneRoutesPerProvider(t *testing.T) {
	env := newTestEnv(t, "workbuddy", "other")
	env.svc.catalog = core.Catalog{
		Models:    []core.Model{{ID: "m1", Name: "M1"}},
		Source:    core.SourceFallback,
		FetchedAt: time.Unix(1700000000, 0).UTC(),
	}
	// 每个 providerID 都必须注册 models/chat/messages/count_tokens，且把对应 id 传给 service。
	for _, id := range []string{"workbuddy", "other"} {
		t.Run(id+" routes", func(t *testing.T) {
			w := serve(env.router, http.MethodGet, "/"+id+"/v1/models", "", "", nil)
			if w.Code != http.StatusOK {
				t.Fatalf("models status = %d; body = %s", w.Code, w.Body.String())
			}
			env.svc.chatCalls = 0
			w = serve(env.router, http.MethodPost, "/"+id+"/v1/chat/completions", testChatBody, "", nil)
			if w.Code != http.StatusNotFound {
				t.Fatalf("chat status = %d; body = %s", w.Code, w.Body.String())
			}
			if env.svc.chatCalls != 1 || env.svc.lastChatProvider != id {
				t.Fatalf("chat provider = %q (calls %d), want %q", env.svc.lastChatProvider, env.svc.chatCalls, id)
			}
			env.svc.chatCalls = 0
			w = serve(env.router, http.MethodPost, "/"+id+"/v1/messages", testAnthropicBody, "", nil)
			if w.Code != http.StatusNotFound {
				t.Fatalf("messages status = %d; body = %s", w.Code, w.Body.String())
			}
			if env.svc.lastChatProvider != id {
				t.Fatalf("messages provider = %q, want %q", env.svc.lastChatProvider, id)
			}
			env.svc.chatCalls = 0
			w = serve(env.router, http.MethodPost, "/"+id+"/v1/messages/count_tokens", testAnthropicBody, "", nil)
			if w.Code != http.StatusOK {
				t.Fatalf("count_tokens status = %d; body = %s", w.Code, w.Body.String())
			}
			if env.svc.lastCountProvider != id || env.svc.chatCalls != 0 {
				t.Fatalf("count provider = %q, chat calls = %d, want %q/0", env.svc.lastCountProvider, env.svc.chatCalls, id)
			}
		})
	}
}

// provider 配置里的 apiKey 大小写变体（CommonOf 按大小写不敏感解析）既用于鉴权，
// 也必须在 GET/PUT 响应中脱敏，不能明文回显。
func TestProviderAPIKeyMaskCaseInsensitive(t *testing.T) {
	env := newTestEnv(t, "workbuddy")
	setProviderFields(t, env.cfg, "workbuddy", map[string]any{"enabled": true, "APIKey": "case-secret"})

	w := serve(env.router, http.MethodGet, "/workbuddy/v1/models", "", "example.com", apiKeyHeader("case-secret"))
	if w.Code != http.StatusOK {
		t.Fatalf("case-variant provider key auth: status = %d body = %s", w.Code, w.Body.String())
	}

	w = serve(env.router, http.MethodGet, "/api/config", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/config status = %d body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "case-secret") {
		t.Fatalf("GET /api/config leaked case-variant provider key: %s", w.Body.String())
	}
	var view struct {
		Providers map[string]map[string]any `json:"providers"`
	}
	decodeJSON(t, w, &view)
	if view.Providers["workbuddy"]["APIKey"] != "****" {
		t.Fatalf("providers.workbuddy.APIKey = %v, want masked", view.Providers["workbuddy"]["APIKey"])
	}
	if view.Providers["workbuddy"]["enabled"] != true {
		t.Fatalf("provider fields changed: %v", view.Providers["workbuddy"])
	}

	w = serve(env.router, http.MethodPut, "/api/config", `{"usage":{"enabled":true}}`, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /api/config status = %d body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "case-secret") {
		t.Fatalf("PUT /api/config leaked case-variant provider key: %s", w.Body.String())
	}
	if raw := string(env.cfg.Get().Providers["workbuddy"]); !strings.Contains(raw, "case-secret") {
		t.Fatalf("stored provider key changed: %s", raw)
	}
}

// 配置/CLI 里的 "[::1]" 归一化为 "::1"，避免 net.JoinHostPort 拼出 "[[::1]]:port"。
func TestConfigPutNormalizesBracketedIPv6Host(t *testing.T) {
	env := newTestEnv(t)
	w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"host":"[::1]"}}`, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body = %s", w.Code, w.Body.String())
	}
	if got := env.cfg.Get().Server.Host; got != "::1" {
		t.Fatalf("stored host = %q, want ::1", got)
	}
	w = serve(env.router, http.MethodGet, "/api/state", "", "[::1]:5678", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("state with [::1] host: status = %d body = %s", w.Code, w.Body.String())
	}
	// 畸形双层方括号必须被拒绝，不能被归一化成可保存的 host。
	w = serve(env.router, http.MethodPut, "/api/config", `{"server":{"host":"[[::1]]"}}`, "", nil)
	assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
}

// 关闭尾斜杠自动重定向：受保护路径带尾斜杠时不能跳过鉴权返回 301。
func TestTrailingSlashDoesNotBypassAuth(t *testing.T) {
	env := newTestEnv(t)
	for _, path := range []string{"/api/state/", "/healthz/", "/api/config/"} {
		w := serve(env.router, http.MethodGet, path, "", "example.com", nil)
		if w.Code == http.StatusMovedPermanently || w.Code == http.StatusTemporaryRedirect {
			t.Fatalf("%s received redirect %d without auth (Location=%q)", path, w.Code, w.Header().Get("Location"))
		}
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403 from auth middleware, body = %s", path, w.Code, w.Body.String())
		}
	}
}

// shutdownGraceMs 必须有上界，避免换算为时间后溢出成负值。
func TestConfigPutRejectsExcessiveShutdownGrace(t *testing.T) {
	env := newTestEnv(t)
	w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"shutdownGraceMs":9223372036854775807}}`, "", nil)
	assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
	if got := env.cfg.Get().Server.ShutdownGraceMs; got != 10000 {
		t.Fatalf("ShutdownGraceMs changed to %d after rejected PUT", got)
	}
}

// PUT /api/config 修改 usage.retentionDays 后立即同步到 Store 的内存保留期（下一次 Reload/跨日生效）；
// 0 等非法值按配置归一化后的 90 天生效。
func TestConfigPutAppliesUsageRetention(t *testing.T) {
	env := newTestEnv(t)
	if got := env.store.RetentionDays(); got != 90 {
		t.Fatalf("initial retention = %d, want 90", got)
	}
	w := serve(env.router, http.MethodPut, "/api/config", `{"usage":{"retentionDays":30}}`, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body = %s", w.Code, w.Body.String())
	}
	if got := env.store.RetentionDays(); got != 30 {
		t.Fatalf("retention after PUT 30 = %d, want 30", got)
	}
	w = serve(env.router, http.MethodPut, "/api/config", `{"usage":{"retentionDays":0}}`, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT 0 status = %d body = %s", w.Code, w.Body.String())
	}
	if got := env.store.RetentionDays(); got != 90 {
		t.Fatalf("retention after PUT 0 = %d, want normalized 90", got)
	}
}

// PUT /api/config 只应用 ui.theme；ui.autoCheckUpdates 是保留字段（由 updater 插件偏好管理），
// 请求里出现也不得改动它；非法主题返回 400 且内存与磁盘都不变。
func TestConfigPutUIPartialMergeAndValidation(t *testing.T) {
	env := newTestEnv(t)
	if got := env.cfg.Get().UI; got != (gateway.UIConfig{Theme: "system", AutoCheckUpdates: true}) {
		t.Fatalf("default ui = %+v", got)
	}

	w := serve(env.router, http.MethodPut, "/api/config", `{"ui":{"theme":"dark"}}`, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("theme patch: status = %d body = %s", w.Code, w.Body.String())
	}
	var view struct {
		UI gateway.UIConfig `json:"ui"`
	}
	decodeJSON(t, w, &view)
	if view.UI != (gateway.UIConfig{Theme: "dark", AutoCheckUpdates: true}) {
		t.Fatalf("ui after theme patch = %+v", view.UI)
	}

	// 保留字段不通过本端点应用：不能出现“PUT 写 false 但 updater 仍自动检查”的假象。
	w = serve(env.router, http.MethodPut, "/api/config", `{"ui":{"autoCheckUpdates":false}}`, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("autoCheck patch: status = %d body = %s", w.Code, w.Body.String())
	}
	view.UI = gateway.UIConfig{}
	decodeJSON(t, w, &view)
	if view.UI != (gateway.UIConfig{Theme: "dark", AutoCheckUpdates: true}) {
		t.Fatalf("reserved autoCheckUpdates must stay unchanged, ui = %+v", view.UI)
	}
	if onDisk := readConfigFile(t, env.dir); onDisk.UI != (gateway.UIConfig{Theme: "dark", AutoCheckUpdates: true}) {
		t.Fatalf("persisted ui = %+v", onDisk.UI)
	}

	for _, body := range []string{
		`{"ui":{"theme":"neon"}}`,
		`{"ui":{"theme":""}}`,
		`{"ui":{"theme":"DARK"}}`,
	} {
		w = serve(env.router, http.MethodPut, "/api/config", body, "", nil)
		assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
	}
	if got := env.cfg.Get().UI; got != (gateway.UIConfig{Theme: "dark", AutoCheckUpdates: true}) {
		t.Fatalf("ui changed by rejected request = %+v", got)
	}
	if onDisk := readConfigFile(t, env.dir); onDisk.UI != (gateway.UIConfig{Theme: "dark", AutoCheckUpdates: true}) {
		t.Fatalf("persisted ui changed by rejected request = %+v", onDisk.UI)
	}

	w = serve(env.router, http.MethodPut, "/api/config", `{"ui":{"theme":"system"}}`, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("restore ui: status = %d body = %s", w.Code, w.Body.String())
	}
	if got := env.cfg.Get().UI; got != (gateway.UIConfig{Theme: "system", AutoCheckUpdates: true}) {
		t.Fatalf("ui after restore = %+v", got)
	}
}

func TestConfigPutRejectsInvalidListenHostAndUnusableAPIKey(t *testing.T) {
	env := newTestEnv(t)
	before := env.cfg.Get().Server
	invalid := []string{
		`{"server":{"host":"127.0.0.1:5678"}}`,
		`{"server":{"host":"bad host"}}`,
		`{"server":{"host":"https://proxy.example"}}`,
		`{"server":{"host":"127.0.0.1/path"}}`,
		`{"server":{"apiKey":"   "}}`,
		`{"server":{"apiKey":" token "}}`,
		`{"server":{"apiKey":"bad\tkey"}}`,
		`{"server":{"apiKey":"bad\nkey"}}`,
	}
	for _, body := range invalid {
		w := serve(env.router, http.MethodPut, "/api/config", body, "127.0.0.1:5678", nil)
		assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
		if got := env.cfg.Get().Server; got != before {
			t.Fatalf("rejected request %s changed server config: %+v", body, got)
		}
	}
	for _, tc := range []struct{ body, wantHost string }{
		{`{"server":{"host":"localhost"}}`, "localhost"},
		{`{"server":{"host":"::1"}}`, "::1"},
		{`{"server":{"host":"[::1]"}}`, "::1"},
		{`{"server":{"host":"127.0.0.1"}}`, "127.0.0.1"},
	} {
		w := serve(env.router, http.MethodPut, "/api/config", tc.body, "127.0.0.1:5678", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("valid host patch %s: status=%d body=%s", tc.body, w.Code, w.Body.String())
		}
		if got := env.cfg.Get().Server.Host; got != tc.wantHost {
			t.Fatalf("host after %s = %q, want %q", tc.body, got, tc.wantHost)
		}
	}

	// A usable token together with a non-loopback host can be saved and is then accepted as bearer.
	w := serve(env.router, http.MethodPut, "/api/config", `{"server":{"host":"example.com","apiKey":"valid-token"}}`, "127.0.0.1:5678", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("valid token + non-loopback host: status=%d body=%s", w.Code, w.Body.String())
	}
	if got := env.cfg.Get().Server; got.Host != "example.com" || got.APIKey != "valid-token" {
		t.Fatalf("saved server = %+v", got)
	}
	w = serve(env.router, http.MethodGet, "/api/state", "", "example.com", bearer("valid-token"))
	if w.Code != http.StatusOK {
		t.Fatalf("saved token did not authenticate: status=%d body=%s", w.Code, w.Body.String())
	}
	w = serve(env.router, http.MethodPut, "/api/config", `{"server":{"host":"bad host"}}`, "example.com", bearer("valid-token"))
	assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
}
