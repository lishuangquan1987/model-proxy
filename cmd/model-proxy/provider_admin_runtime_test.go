package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/provideradmin"
)

func TestSetupRuntimeProviderAdminCreateRoutesAndClosesDynamicProvider(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.json"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	var mu sync.Mutex
	var sawAuth, sawModel, sawPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		mu.Lock()
		sawAuth = r.Header.Get("Authorization")
		sawModel = sent.Model
		sawPath = r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"up1\",\"model\":\"test-model\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"hello-from-ui\"}}]}\n\n"+
			"data: {\"id\":\"up1\",\"model\":\"test-model\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer upstream.Close()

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
		closeProviders(rt.providersToClose())
	}()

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

	tools := true
	body, err := json.Marshal(provideradmin.Definition{
		ID: "dynamic", Type: "openai-completions", Enabled: true,
		Config: provideradmin.Config{
			BaseURL: upstream.URL + "/v1", APIKey: "upstream-secret",
			Models: []provideradmin.ModelSpec{{ID: "test-model", Name: "Test Model", Tools: &tools}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := serve(http.MethodPost, "/api/providers", string(body)); rec.Code != http.StatusCreated {
		t.Fatalf("create via runtime API = %d %s", rec.Code, rec.Body.String())
	}
	if rec := serve(http.MethodGet, "/dynamic/v1/models", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"test-model"`) {
		t.Fatalf("dynamic models route = %d %s", rec.Code, rec.Body.String())
	}
	state := serve(http.MethodGet, "/api/state", "")
	if state.Code != http.StatusOK || !strings.Contains(state.Body.String(), `"id":"dynamic"`) || !strings.Contains(state.Body.String(), `"custom":true`) {
		t.Fatalf("state after create = %d %s", state.Code, state.Body.String())
	}
	req := serve(http.MethodPost, "/dynamic/v1/chat/completions", `{"model":"test-model","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	if req.Code != http.StatusOK || !strings.Contains(req.Body.String(), "hello-from-ui") {
		t.Fatalf("dynamic chat route = %d %s", req.Code, req.Body.String())
	}
	mu.Lock()
	auth, model, path := sawAuth, sawModel, sawPath
	mu.Unlock()
	if auth != "Bearer upstream-secret" || model != "test-model" || path != "/v1/chat/completions" {
		t.Fatalf("upstream call = auth %q model %q path %q", auth, model, path)
	}
	// 启动后新增的实例必须进入退出快照，避免仅关闭启动时的 Provider 表。
	snapshot := rt.providersToClose()
	if _, ok := snapshot["dynamic"]; !ok {
		t.Fatal("shutdown snapshot does not include the dynamically added provider")
	}
	// 主配置即时持久化，重启加载仍能看到该动态实例。
	reloaded, err := gateway.LoadConfig(rt.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Get().Providers["dynamic"]; !ok {
		t.Fatal("dynamically added provider was not persisted")
	}
}
