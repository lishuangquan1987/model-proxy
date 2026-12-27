package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/provideradmin"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/compatible"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

var defaultBuiltinIDsForAdmin = []string{
	"workbuddy", "dsh", "claude-code", "codex", "deepseek", "qwen", "opencode",
}

func newProviderAdminTestEnv(t *testing.T, initialDefs ...provideradmin.Definition) (*testEnv, *provideradmin.Manager) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := gateway.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *gateway.Config) error {
		c.Server.Host = "127.0.0.1"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store, err := usage.Open(dir, 90)
	if err != nil {
		t.Fatal(err)
	}
	drivers, err := providers.DriverMap(compatible.Drivers()...)
	if err != nil {
		t.Fatal(err)
	}
	builtins := make(map[string]struct{}, len(defaultBuiltinIDsForAdmin))
	for _, id := range defaultBuiltinIDsForAdmin {
		builtins[id] = struct{}{}
	}
	svc := gateway.NewService(cfg, store, nil)
	admin := provideradmin.NewManager(cfg, svc, &http.Client{}, dir, builtins, drivers, nil)
	initialIDs := append([]string{}, defaultBuiltinIDsForAdmin...)
	for _, def := range initialDefs {
		id, err := admin.Create(context.Background(), def)
		if err != nil {
			t.Fatal(err)
		}
		initialIDs = append(initialIDs, id)
	}
	env := &testEnv{
		dir: dir, cfg: cfg, store: store,
		router: NewRouterWithAddressAndAdmin(cfg, store, svc, initialIDs, "127.0.0.1", 5678, admin),
	}
	return env, admin
}

func customProviderBody(t *testing.T, id, modelName, apiKey string) string {
	t.Helper()
	tools := true
	b, err := json.Marshal(provideradmin.Definition{
		ID: id, Type: "openai-completions", Enabled: true,
		Config: provideradmin.Config{
			BaseURL: "https://api.example.test/v1", APIKey: apiKey,
			Models: []provideradmin.ModelSpec{{ID: "m1", Name: modelName, ContextWindow: 128000, MaxOutput: 4096, Tools: &tools}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestProviderAdminLifecycleAndDynamicRoutes(t *testing.T) {
	env, _ := newProviderAdminTestEnv(t)
	// 添加前：动态 ID 是未知路由，不进入 service。
	w := serve(env.router, http.MethodGet, "/local/v1/models", "", "", nil)
	assertAPIError(t, w, http.StatusNotFound, "not_found")
	if w := serve(env.router, http.MethodGet, "/api/providers/local/definition", "", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("definition before create status = %d", w.Code)
	}

	w = serve(env.router, http.MethodPost, "/api/providers", customProviderBody(t, "local", "First", "secret-one"), "", nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create status = %d; body = %s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID != "local" {
		t.Fatalf("create response = %s (%v)", w.Body.String(), err)
	}

	// 新增后无需重启：状态列表、管理模型 API、标准数据面 /v1/models 都立即可见。
	w = serve(env.router, http.MethodGet, "/api/state", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("state status = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "secret-one") {
		t.Fatalf("state leaked provider config apiKey: %s", w.Body.String())
	}
	var state struct {
		Providers []struct {
			ID             string `json:"id"`
			Custom         bool   `json:"custom"`
			HasRouteAPIKey bool   `json:"hasRouteAPIKey"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	foundCustom := false
	for _, p := range state.Providers {
		if p.ID == "local" {
			if p.Custom {
				foundCustom = true
			}
			// 只配置了 config.apiKey（上游凭据）的自定义实例没有专属数据面 apiKey。
			if p.HasRouteAPIKey {
				t.Fatalf("provider with only config.apiKey reported hasRouteAPIKey=true: %s", w.Body.String())
			}
		}
	}
	if !foundCustom {
		t.Fatalf("new provider not listed as custom in state: %s", w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/local/v1/models", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("dynamic /local/v1/models status = %d; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"m1"`) {
		t.Fatalf("dynamic models response missing model: %s", w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/api/providers/local/models", "", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"First"`) {
		t.Fatalf("admin models status=%d body=%s", w.Code, w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/api/providers/local/definition", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("definition status = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "secret-one") || !strings.Contains(w.Body.String(), `"apiKey":"****"`) ||
		!strings.Contains(w.Body.String(), `"hasApiKey":true`) {
		t.Fatalf("definition was not masked properly: %s", w.Body.String())
	}

	// 编辑：留空 API Key 表示保留原密钥；模型名称和 URL 立即生效。
	updateBody := customProviderBody(t, "local", "Renamed", "")
	w = serve(env.router, http.MethodPut, "/api/providers/local", updateBody, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("update status = %d; body = %s", w.Code, w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/api/providers/local/models", "", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"Renamed"`) {
		t.Fatalf("updated model not visible: %d %s", w.Code, w.Body.String())
	}
	raw, _ := json.Marshal(env.cfg.Get().Providers["local"])
	if !strings.Contains(string(raw), "secret-one") {
		t.Fatalf("blank API key in update lost stored key: %s", raw)
	}

	// 内置 Provider 不能通过自定义管理接口修改/删除。
	w = serve(env.router, http.MethodPut, "/api/providers/dsh", customProviderBody(t, "dsh", "X", "k"), "", nil)
	assertAPIError(t, w, http.StatusBadRequest, "unsupported")
	w = serve(env.router, http.MethodDelete, "/api/providers/workbuddy", "", "", nil)
	assertAPIError(t, w, http.StatusBadRequest, "unsupported")

	// 删除立即撤销路由；不再出现在状态和管理模型 API。
	w = serve(env.router, http.MethodDelete, "/api/providers/local", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("delete status = %d; body = %s", w.Code, w.Body.String())
	}
	if _, ok := env.cfg.Get().Providers["local"]; ok {
		t.Fatal("deleted provider still present in config")
	}
	w = serve(env.router, http.MethodGet, "/local/v1/models", "", "", nil)
	assertAPIError(t, w, http.StatusNotFound, "not_found")
	if strings.Contains(w.Body.String(), `"local"`) {
		t.Fatalf("deleted provider still advertised as available: %s", w.Body.String())
	}
}

func TestProviderAdminRejectsBadBodiesAndRespectsGatewayAuth(t *testing.T) {
	env, _ := newProviderAdminTestEnv(t)
	if err := env.cfg.Update(func(c *gateway.Config) error {
		c.Server.APIKey = "gateway-secret"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 管理 API 受网关全局令牌保护，不能用新 Provider 的上游 API Key 冒充。
	w := serve(env.router, http.MethodPost, "/api/providers", customProviderBody(t, "local", "First", "secret-one"), "", nil)
	assertAPIError(t, w, http.StatusUnauthorized, "needs_login")
	w = serve(env.router, http.MethodPost, "/api/providers", `[]`, "", map[string]string{"Authorization": "Bearer gateway-secret"})
	assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
	w = serve(env.router, http.MethodPost, "/api/providers", `{"id":"local","type":"openai-completions","enabled":true,"config":{"baseURL":"ftp://bad","models":[{"id":"m1"}]}}`, "", map[string]string{"Authorization": "Bearer gateway-secret"})
	assertAPIError(t, w, http.StatusBadRequest, "invalid_request")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", w.Code)
	}
	// 合法创建后，数据面入口也要求网关令牌；带对令牌即可访问目录。
	w = serve(env.router, http.MethodPost, "/api/providers", customProviderBody(t, "local", "First", "secret-one"), "", map[string]string{"Authorization": "Bearer gateway-secret"})
	if w.Code != http.StatusCreated {
		t.Fatalf("authorized create status = %d body=%s", w.Code, w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/local/v1/models", "", "", nil)
	assertAPIError(t, w, http.StatusUnauthorized, "needs_login")
	w = serve(env.router, http.MethodGet, "/local/v1/models", "", "", map[string]string{"Authorization": "Bearer gateway-secret"})
	if w.Code != http.StatusOK {
		t.Fatalf("authorized dynamic models status = %d body=%s", w.Code, w.Body.String())
	}
	// 管理 API 中不泄露上游 Key。
	w = serve(env.router, http.MethodGet, "/api/config", "", "", map[string]string{"Authorization": "Bearer gateway-secret"})
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "secret-one") {
		t.Fatalf("config leaked provider key: %d %s", w.Code, w.Body.String())
	}
}

func TestUnknownProviderModelsDoesNotReachService(t *testing.T) {
	env := newTestEnv(t)
	w := serve(env.router, http.MethodGet, "/api/providers/ghost/models", "", "", nil)
	assertAPIError(t, w, http.StatusNotFound, string(core.CodeNotFound))
	if env.svc.catalogCalls != 0 {
		t.Fatalf("unknown provider reached Catalog %d times", env.svc.catalogCalls)
	}
}

func TestProviderAdminDeletesProviderLoadedAtStartup(t *testing.T) {
	var def provideradmin.Definition
	if err := json.Unmarshal([]byte(customProviderBody(t, "legacy", "Legacy", "secret-legacy")), &def); err != nil {
		t.Fatal(err)
	}
	env, _ := newProviderAdminTestEnv(t, def)
	// 该实例在路由初始化时就已存在（同时出现在启动 providerIDs 中）。
	w := serve(env.router, http.MethodGet, "/api/state", "", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"legacy"`) {
		t.Fatalf("preloaded custom provider missing from state: %d %s", w.Code, w.Body.String())
	}
	w = serve(env.router, http.MethodDelete, "/api/providers/legacy", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("delete status = %d body = %s", w.Code, w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/api/state", "", "", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"id":"legacy"`) {
		t.Fatalf("deleted preloaded provider still listed in state: %d %s", w.Code, w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/legacy/v1/models", "", "", nil)
	assertAPIError(t, w, http.StatusNotFound, "not_found")
	if !strings.Contains(w.Body.String(), `"message":"unknown route"`) || strings.Contains(w.Body.String(), `"legacy"`) {
		t.Fatalf("deleted preloaded provider still routed/advertised: %s", w.Body.String())
	}
	w = serve(env.router, http.MethodGet, "/api/providers/legacy/models", "", "", nil)
	assertAPIError(t, w, http.StatusNotFound, "not_found")
	if strings.Contains(w.Body.String(), `"legacy"`) {
		t.Fatalf("deleted preloaded provider still advertised by models API: %s", w.Body.String())
	}
}

// 专属数据面 apiKey 只在 /api/state 以非敏感标记 hasRouteAPIKey 暴露；不返回密钥本身。
func TestStateReportsHasRouteAPIKey(t *testing.T) {
	env, _ := newProviderAdminTestEnv(t)
	if err := env.cfg.Update(func(c *gateway.Config) error {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(c.Providers["workbuddy"], &raw); err != nil {
			return err
		}
		raw["apiKey"] = json.RawMessage(`"route-key-synthetic"`)
		encoded, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		c.Providers["workbuddy"] = encoded
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := serve(env.router, http.MethodGet, "/api/state", "", "", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "route-key-synthetic") {
		t.Fatalf("state after route key: status=%d body=%s", w.Code, w.Body.String())
	}
	var state struct {
		Providers []struct {
			ID             string `json:"id"`
			HasRouteAPIKey bool   `json:"hasRouteAPIKey"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range state.Providers {
		if p.ID == "workbuddy" {
			found = true
			if !p.HasRouteAPIKey {
				t.Fatalf("hasRouteAPIKey not reported after setting route key: %s", w.Body.String())
			}
		} else if p.HasRouteAPIKey {
			t.Fatalf("unexpected hasRouteAPIKey on %s: %s", p.ID, w.Body.String())
		}
	}
	if !found {
		t.Fatalf("workbuddy missing from state: %s", w.Body.String())
	}
}

func TestProviderAdminRejectsOversizedBodyWith413(t *testing.T) {
	env, _ := newProviderAdminTestEnv(t)
	body := `{"padding":"` + strings.Repeat("a", int(maxConfigBodyBytes)) + `"}`
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/providers"},
		{http.MethodPut, "/api/providers/local"},
	} {
		w := serve(env.router, tc.method, tc.path, body, "", nil)
		assertAPIError(t, w, http.StatusRequestEntityTooLarge, "invalid_request")
		if !strings.Contains(w.Body.String(), "request body too large") {
			t.Fatalf("%s %s oversized body = %s", tc.method, tc.path, w.Body.String())
		}
	}
}
