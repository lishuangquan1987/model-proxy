//go:build !js

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func updatesTestRouter(t *testing.T, apiKey string) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	cfg, err := gateway.LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if apiKey != "" {
		if err := cfg.Update(func(c *gateway.Config) error { c.Server.APIKey = apiKey; return nil }); err != nil {
			t.Fatalf("set api key: %v", err)
		}
	}
	st, err := usage.Open(dir, 90)
	if err != nil {
		t.Fatalf("usage.Open: %v", err)
	}
	return httptest.NewServer(NewRouter(cfg, st, nil, []string{}))
}

func updatesRequest(t *testing.T, srv *httptest.Server, method, path, host, bearer, xAPIKey string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if host != "" {
		req.Host = host
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if xAPIKey != "" {
		req.Header.Set("X-Api-Key", xAPIKey)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func decodeUpdatesView(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return body
}

// 开发构建（go test）下 Updater.Enabled()==false：GET/POST 都返回当前版本、
// autoCheck=false，且不暴露 availableVersion；响应必须始终带非空 currentVersion。
func TestUpdatesAPIDisabledDevBuild(t *testing.T) {
	srv := updatesTestRouter(t, "")
	defer srv.Close()

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/updates"},
		{http.MethodPost, "/api/updates/check"},
	} {
		body := decodeUpdatesView(t, updatesRequest(t, srv, tc.method, tc.path, "", "", ""))
		if body["currentVersion"] == nil || body["currentVersion"] == "" {
			t.Fatalf("%s %s body = %v, want non-empty currentVersion", tc.method, tc.path, body)
		}
		if body["autoCheck"] != false {
			t.Fatalf("%s %s autoCheck = %v, want false", tc.method, tc.path, body["autoCheck"])
		}
		if _, ok := body["availableVersion"]; ok {
			t.Fatalf("%s %s must omit availableVersion, body = %v", tc.method, tc.path, body)
		}
	}
}

// 更新端点走统一控制面鉴权：无 key 时校验回环 Host；server.apiKey 非空时只校验 key，不再校验 Host。
func TestUpdatesAPIAuth(t *testing.T) {
	noKey := updatesTestRouter(t, "")
	defer noKey.Close()
	resp := updatesRequest(t, noKey, http.MethodGet, "/api/updates", "example.com", "", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET with non-loopback Host and no key status = %d, want 403", resp.StatusCode)
	}

	srv := updatesTestRouter(t, "secret")
	defer srv.Close()
	for _, tc := range []struct {
		method, path, host, bearer, xAPIKey string
		want                                int
	}{
		{http.MethodGet, "/api/updates", "", "", "", http.StatusUnauthorized},
		{http.MethodPost, "/api/updates/check", "", "", "", http.StatusUnauthorized},
		{http.MethodGet, "/api/updates", "example.com", "secret", "", http.StatusOK},
		{http.MethodPost, "/api/updates/check", "example.com", "", "secret", http.StatusOK},
		{http.MethodGet, "/api/updates", "", "wrong", "", http.StatusUnauthorized},
		{http.MethodGet, "/api/updates", "", "", "wrong", http.StatusUnauthorized},
	} {
		resp := updatesRequest(t, srv, tc.method, tc.path, tc.host, tc.bearer, tc.xAPIKey)
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s %s (host=%q bearer=%q x-api-key=%q) status = %d, want %d",
				tc.method, tc.path, tc.host, tc.bearer, tc.xAPIKey, resp.StatusCode, tc.want)
		}
	}
}

// 打包构建 Enabled()==true 但 updater 插件尚未注册（例如 --headless 不注册、或
// 接线前/单测环境）时，/api/updates*
// 不得调用 updater.*（used() 会 panic），只返回当前版本；注册后才读写更新状态。
func TestUpdatesAPIEnabledRequiresRegisteredPlugin(t *testing.T) {
	oldEnabled := updaterEnabled
	oldAvailable := updaterAvailableVersion
	oldAuto := updaterAutomaticChecks
	oldCheck := updaterCheckForUpdates
	oldRegistered := updaterPluginRegistered.Load()
	defer func() {
		updaterEnabled = oldEnabled
		updaterAvailableVersion = oldAvailable
		updaterAutomaticChecks = oldAuto
		updaterCheckForUpdates = oldCheck
		updaterPluginRegistered.Store(oldRegistered)
	}()

	updaterEnabled = func() bool { return true }
	calls := map[string]int{}
	updaterAvailableVersion = func() string { calls["available"]++; return "9.9.9" }
	updaterAutomaticChecks = func() bool { calls["auto"]++; return true }
	updaterCheckForUpdates = func() { calls["check"]++ }
	updaterPluginRegistered.Store(false)

	srv := updatesTestRouter(t, "")
	defer srv.Close()
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/updates"},
		{http.MethodPost, "/api/updates/check"},
	} {
		body := decodeUpdatesView(t, updatesRequest(t, srv, tc.method, tc.path, "", "", ""))
		if body["currentVersion"] == nil || body["currentVersion"] == "" {
			t.Fatalf("%s %s body = %v, want non-empty currentVersion", tc.method, tc.path, body)
		}
		if _, ok := body["availableVersion"]; ok {
			t.Fatalf("%s %s must omit availableVersion before plugin registration, body = %v", tc.method, tc.path, body)
		}
		if body["autoCheck"] != false {
			t.Fatalf("%s %s autoCheck = %v, want false before plugin registration", tc.method, tc.path, body["autoCheck"])
		}
	}
	if len(calls) != 0 {
		t.Fatalf("unregistered plugin must not call updater APIs, calls = %v", calls)
	}

	MarkUpdaterPluginRegistered()
	body := decodeUpdatesView(t, updatesRequest(t, srv, http.MethodGet, "/api/updates", "", "", ""))
	if body["availableVersion"] != "9.9.9" || body["autoCheck"] != true {
		t.Fatalf("GET after registration body = %v, want availableVersion=9.9.9 autoCheck=true", body)
	}
	if calls["check"] != 0 {
		t.Fatalf("GET must not trigger a check, calls = %v", calls)
	}
	body = decodeUpdatesView(t, updatesRequest(t, srv, http.MethodPost, "/api/updates/check", "", "", ""))
	if calls["check"] != 1 {
		t.Fatalf("POST check after registration calls = %v, want one check", calls)
	}
	if body["availableVersion"] != "9.9.9" || body["autoCheck"] != true {
		t.Fatalf("POST check after registration body = %v, want availableVersion=9.9.9 autoCheck=true", body)
	}
}
