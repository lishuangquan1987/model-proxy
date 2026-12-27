package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func writeMainTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSetupRuntimeExposesLocalAgentModelLists(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.json"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	dshHome := t.TempDir()
	writeMainTestFile(t, filepath.Join(dshHome, "profiles", "desktop", "cordis.patch.yml"), `
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      fixture:
        apiKeyEnv: FIXTURE_KEY
        api: openai-completions
        baseURL: https://dsh.example
        models:
          - id: dsh-test-model
`)
	writeMainTestFile(t, filepath.Join(dshHome, ".credentials.yaml"), "refs:\n  FIXTURE_KEY: synthetic-dsh-token\n")
	t.Setenv("DSH_HOME", dshHome)
	t.Setenv("DSH_PROFILE", "")

	claudeDir := t.TempDir()
	claudeSettings, _ := json.Marshal(map[string]any{"env": map[string]string{
		"ANTHROPIC_BASE_URL":   "https://claude.example",
		"ANTHROPIC_AUTH_TOKEN": "synthetic-claude-token",
		"ANTHROPIC_MODEL":      "claude-test-model",
	}})
	writeMainTestFile(t, filepath.Join(claudeDir, "settings.json"), string(claudeSettings))
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)

	codexHome := t.TempDir()
	writeMainTestFile(t, filepath.Join(codexHome, "config.toml"), `
model = "codex-test-model"
model_provider = "fixture"

[model_providers.fixture]
base_url = "https://codex.example"
wire_api = "responses"
experimental_bearer_token = "synthetic-codex-token"
`)
	writeMainTestFile(t, filepath.Join(codexHome, "models.json"),
		`{"models":[{"slug":"codex-test-model","display_name":"Codex Test","visibility":"list"}]}`)
	t.Setenv("CODEX_HOME", codexHome)

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: t.TempDir(), host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	for _, id := range []string{"dsh", "claude-code", "codex"} {
		waitMainTestStatus(t, rt, id, core.StateReady, id)
	}
	for path, model := range map[string]string{
		"/dsh/v1/models":         "dsh-test-model",
		"/claude-code/v1/models": "claude-test-model",
		"/codex/v1/models":       "codex-test-model",
	} {
		request := httptest.NewRequest(http.MethodGet, "http://"+rt.addr+path, nil)
		recorder := httptest.NewRecorder()
		rt.srv.Handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), model) {
			t.Fatalf("%s = %d %s", path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestSetupRuntimeLocalAgentsMissingConfig(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.json"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: t.TempDir(), host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	for _, id := range []string{"dsh", "claude-code", "codex", "deepseek", "qwen", "opencode"} {
		deadline := time.Now().Add(2 * time.Second)
		for {
			st, err := rt.svc.Status(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if st.State == core.StateNeedsLogin {
				if st.Message == "" {
					t.Fatalf("%s needs_login without a message", id)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s missing config status = %#v", id, st)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestSetupRuntimeExposesConfigDeclaredProviders(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.json"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	type upstreamCall struct {
		path        string
		auth        string
		xAPIKey     string
		model       string
		contentType string
	}
	calls := make(chan upstreamCall, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &sent)
		calls <- upstreamCall{
			path:        r.URL.Path,
			auth:        r.Header.Get("Authorization"),
			xAPIKey:     r.Header.Get("x-api-key"),
			model:       sent.Model,
			contentType: r.Header.Get("Content-Type"),
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/alpha/v1/chat/completions":
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"shared-alpha\",\"choices\":[{\"delta\":{\"content\":\"from-alpha\"}}]}\n\n"+
				"data: {\"id\":\"c1\",\"model\":\"shared-alpha\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: [DONE]\n\n")
		case "/beta/v1/messages":
			_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"shared-beta\"}}\n\n"+
				"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\"}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"from-beta\"}}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	dataDir := t.TempDir()
	configJSON := `{"providers":{
		"alpha":{"enabled":true,"type":"openai-completions","config":{"baseURL":"` + upstream.URL + `/alpha/v1","apiKey":"alpha-upstream-key","models":[{"id":"shared-alpha","name":"Alpha Shared"}]}},
		"beta":{"enabled":true,"type":"anthropic-messages","config":{"baseURL":"` + upstream.URL + `/beta/v1","apiKey":"beta-upstream-key","models":[{"id":"shared-beta","name":"Beta Shared"}]}}
	}}`
	writeMainTestFile(t, filepath.Join(dataDir, "config.json"), configJSON)

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: dataDir, host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	waitMainTestStatus(t, rt, "alpha", core.StateReady, upstream.URL)
	waitMainTestStatus(t, rt, "beta", core.StateReady, upstream.URL)

	serve := func(method, path, body string) *httptest.ResponseRecorder {
		var reader io.Reader
		if body != "" {
			reader = bytes.NewBufferString(body)
		}
		req := httptest.NewRequest(method, "http://"+rt.addr+path, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		rt.srv.Handler.ServeHTTP(rec, req)
		return rec
	}

	state := serve(http.MethodGet, "/api/state", "")
	if state.Code != http.StatusOK || !strings.Contains(state.Body.String(), `"id":"alpha"`) || !strings.Contains(state.Body.String(), `"id":"beta"`) {
		t.Fatalf("/api/state = %d %s", state.Code, state.Body.String())
	}
	if got := serve(http.MethodGet, "/alpha/v1/models", ""); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"shared-alpha"`) || strings.Contains(got.Body.String(), "alpha-shared-alpha") {
		t.Fatalf("/alpha/v1/models = %d %s", got.Code, got.Body.String())
	}
	if got := serve(http.MethodGet, "/beta/v1/models", ""); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"shared-beta"`) {
		t.Fatalf("/beta/v1/models = %d %s", got.Code, got.Body.String())
	}
	if got := serve(http.MethodGet, "/custom/v1/models", ""); got.Code != http.StatusNotFound {
		t.Fatalf("there must not be a fixed custom provider route: /custom/v1/models = %d %s", got.Code, got.Body.String())
	}

	alphaRec := serve(http.MethodPost, "/alpha/v1/chat/completions", `{"model":"shared-alpha","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	if alphaRec.Code != http.StatusOK || !strings.Contains(alphaRec.Body.String(), "from-alpha") {
		t.Fatalf("/alpha/v1/chat/completions = %d %s", alphaRec.Code, alphaRec.Body.String())
	}
	betaRec := serve(http.MethodPost, "/beta/v1/messages", `{"model":"shared-beta","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`)
	if betaRec.Code != http.StatusOK || !strings.Contains(betaRec.Body.String(), "from-beta") {
		t.Fatalf("/beta/v1/messages = %d %s", betaRec.Code, betaRec.Body.String())
	}

	alphaCall := <-calls
	if alphaCall.path != "/alpha/v1/chat/completions" || alphaCall.auth != "Bearer alpha-upstream-key" || alphaCall.xAPIKey != "" || alphaCall.model != "shared-alpha" {
		t.Fatalf("alpha upstream call = %+v", alphaCall)
	}
	betaCall := <-calls
	if betaCall.path != "/beta/v1/messages" || betaCall.auth != "" || betaCall.xAPIKey != "beta-upstream-key" || betaCall.model != "shared-beta" {
		t.Fatalf("beta upstream call = %+v", betaCall)
	}
}

func TestSetupRuntimeRejectsInvalidConfigDeclaredProviders(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"invalid instance id", `{"bad/name":{"enabled":true,"type":"openai-completions","config":{}}}`, "provider id"},
		{"unknown type", `{"manual":{"enabled":true,"type":"grpc","config":{}}}`, "unknown provider type"},
		{"non-string type", `{"manual":{"enabled":true,"type":123,"config":{}}}`, "must be a string"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			writeMainTestFile(t, filepath.Join(dataDir, "config.json"), `{"providers":`+tc.raw+`}`)
			portListener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := portListener.Addr().(*net.TCPAddr).Port
			if err := portListener.Close(); err != nil {
				t.Fatal(err)
			}
			_, err = setupRuntime(cliOptions{dataDir: dataDir, host: "127.0.0.1", port: port, headless: true})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("setupRuntime error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestSetupRuntimeRoutesAdditionalLocalAgentProvidersToTheirUpstreams(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.json"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	type upstreamCall struct {
		auth    string
		xAPIKey string
		model   string
	}
	var mu sync.Mutex
	calls := make(map[string]upstreamCall)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &sent)
		mu.Lock()
		calls[r.URL.Path] = upstreamCall{auth: r.Header.Get("Authorization"), xAPIKey: r.Header.Get("x-api-key"), model: sent.Model}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/ds/v1/chat/completions":
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"ds-up\",\"choices\":[{\"delta\":{\"content\":\"from-ds\"}}]}\n\n"+
				"data: {\"id\":\"c1\",\"model\":\"ds-up\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
				"data: [DONE]\n\n")
		case "/qwen/responses":
			_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"qwen-up\"}}\n\n"+
				"data: {\"type\":\"response.output_text.delta\",\"delta\":\"from-qwen\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\"}}\n\n")
		case "/oc/v1/messages":
			_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"claude-up\"}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"from-oc\"}}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	deepseekPath := filepath.Join(t.TempDir(), "config.toml")
	writeMainTestFile(t, deepseekPath, fmt.Sprintf(`
api_key = "ds-upstream-secret"
base_url = "%s/ds/v1"
default_text_model = "ds-up"
provider = "openai"
`, upstream.URL))
	t.Setenv("DEEPSEEK_CONFIG_PATH", deepseekPath)

	qwenDir := t.TempDir()
	writeMainTestFile(t, filepath.Join(qwenDir, "settings.json"), fmt.Sprintf(`{
  "env": {"QWEN_RUNTIME_KEY": "qwen-upstream-secret"},
  "modelProviders": {
    "openai": [{"id": "qwen-up", "wireApi": "responses", "baseUrl": "%s/qwen", "envKey": "QWEN_RUNTIME_KEY"}]
  }
}`, upstream.URL))
	t.Setenv("QWEN_HOME", qwenDir)

	openCodePath := filepath.Join(t.TempDir(), "opencode.json")
	writeMainTestFile(t, openCodePath, fmt.Sprintf(`{
  "provider": {
    "gateway": {
      "npm": "@ai-sdk/anthropic",
      "options": {"baseURL": "%s/oc/v1", "apiKey": "oc-upstream-secret"},
      "models": {"claude-up": {"name": "Claude Up", "limit": {"context": 200000, "output": 8192}}}
    }
  }
}`, upstream.URL))
	t.Setenv("OPENCODE_CONFIG", openCodePath)

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: t.TempDir(), host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	for _, id := range []string{"deepseek", "qwen", "opencode"} {
		waitMainTestStatus(t, rt, id, core.StateReady, id)
	}

	serve := func(method, path, body string) *httptest.ResponseRecorder {
		var reader io.Reader
		if body != "" {
			reader = bytes.NewBufferString(body)
		}
		req := httptest.NewRequest(method, "http://"+rt.addr+path, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		rt.srv.Handler.ServeHTTP(rec, req)
		return rec
	}

	state := serve(http.MethodGet, "/api/state", "")
	if state.Code != http.StatusOK {
		t.Fatalf("/api/state = %d %s", state.Code, state.Body.String())
	}
	for _, want := range []string{`"id":"deepseek"`, `"id":"qwen"`, `"id":"opencode"`} {
		if !strings.Contains(state.Body.String(), want) {
			t.Fatalf("/api/state missing %s: %s", want, state.Body.String())
		}
	}
	for _, secret := range []string{"ds-upstream-secret", "qwen-upstream-secret", "oc-upstream-secret"} {
		if strings.Contains(state.Body.String(), secret) {
			t.Fatalf("/api/state leaked %q: %s", secret, state.Body.String())
		}
	}
	for path, model := range map[string]string{
		"/deepseek/v1/models": "ds-up",
		"/qwen/v1/models":     "qwen-up",
		"/opencode/v1/models": "claude-up",
	} {
		got := serve(http.MethodGet, path, "")
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"`+model+`"`) {
			t.Fatalf("%s = %d %s", path, got.Code, got.Body.String())
		}
	}

	chatBody := func(model string) string {
		return `{"model":"` + model + `","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	}
	cases := []struct{ path, body, wantText, upstreamPath, wantAuth, wantXAPIKey, wantModel string }{
		{"/deepseek/v1/chat/completions", chatBody("ds-up"), "from-ds", "/ds/v1/chat/completions", "Bearer ds-upstream-secret", "", "ds-up"},
		{"/qwen/v1/chat/completions", chatBody("qwen-up"), "from-qwen", "/qwen/responses", "Bearer qwen-upstream-secret", "", "qwen-up"},
		{"/opencode/v1/messages", `{"model":"claude-up","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`, "from-oc", "/oc/v1/messages", "", "oc-upstream-secret", "claude-up"},
	}
	for _, tc := range cases {
		rec := serve(http.MethodPost, tc.path, tc.body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.wantText) {
			t.Fatalf("%s = %d %s", tc.path, rec.Code, rec.Body.String())
		}
		mu.Lock()
		got, ok := calls[tc.upstreamPath]
		mu.Unlock()
		if !ok {
			t.Fatalf("%s did not reach upstream %s", tc.path, tc.upstreamPath)
		}
		if got.auth != tc.wantAuth || got.xAPIKey != tc.wantXAPIKey || got.model != tc.wantModel {
			t.Fatalf("%s upstream call = %#v", tc.path, got)
		}
	}
}
