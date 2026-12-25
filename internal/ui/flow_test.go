//go:build !js

package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	mgo "github.com/egoist/mygo/ui"

	"github.com/lishuangquan/model-proxy/internal/gateway"
)

func newBareTestUI() *App {
	cfg := gateway.DefaultConfig()
	cfg.UI.Theme = "light"
	return NewApp(Options{
		BaseURL:       "http://127.0.0.1:5678",
		DataDir:       `C:\test-data`,
		Version:       "test",
		InitialConfig: cfg,
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestFetchStateUsageLogsFromControlPlane(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/state":
			_, _ = w.Write([]byte(`{
				"gateway":{"running":true,"host":"127.0.0.1","port":5678,"state":"running"},
				"providers":[{"id":"workbuddy","enabled":true,"status":{"State":"ready","Account":"180****0331","Message":"ok","Details":[{"Label":"x","Value":"y"}]}}],
				"today":{"inputTokens":11,"outputTokens":7,"totalTokens":18,"requests":2,"errors":1,"counter":"heuristic-v1"}
			}`))
		case "/api/usage":
			if r.URL.Query().Get("range") != "30d" || r.URL.Query().Get("groupBy") != "day" {
				t.Errorf("usage query = %q, want range=30d&groupBy=day", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"total":{"requests":4,"errors":1,"inputTokens":100,"outputTokens":50,"totalTokens":150},"byDay":[{"date":"2026-12-25","requests":4,"inputTokens":100,"outputTokens":50,"totalTokens":150}]}`))
		case "/api/logs":
			if r.URL.Query().Get("limit") != "200" {
				t.Errorf("logs query = %q, want limit=200", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"total":1,"items":[{"id":"r1","provider":"workbuddy","protocol":"anthropic","requestedModel":"claude-sonnet-4-5","model":"hy3","inputTokens":3,"outputTokens":2,"status":"ok","durationMs":12}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.postUIHook = func(fn func()) { fn() }
	a.ctx = context.Background()

	a.fetchState(context.Background())
	if !a.stateLoaded || a.stateErr != "" {
		t.Fatalf("state: loaded=%v err=%q", a.stateLoaded, a.stateErr)
	}
	if a.state.Gateway.Port != 5678 || len(a.state.Providers) != 1 || a.state.Providers[0].Status.Account != "180****0331" {
		t.Fatalf("state decoded = %+v", a.state)
	}
	if a.state.Today.TotalTokens != 18 || a.state.Today.Errors != 1 {
		t.Fatalf("today = %+v", a.state.Today)
	}

	a.usageRange.Set(2) // 30d
	a.requestUsage()
	waitFor(t, "usage loaded", func() bool { return a.usageLoaded && !a.usageLoading })
	if a.usageErr != "" || a.usageData.Total.TotalTokens != 150 || len(a.usageData.ByDay) != 1 {
		t.Fatalf("usage = err:%q data:%+v", a.usageErr, a.usageData)
	}

	a.requestLogs()
	waitFor(t, "logs loaded", func() bool { return a.logsLoaded && !a.logsLoading })
	if a.logsErr != "" || a.logsData.Total != 1 || len(a.logsData.Items) != 1 {
		t.Fatalf("logs = err:%q data:%+v", a.logsErr, a.logsData)
	}
	if got := a.logsData.Items[0].Model; got != "hy3" {
		t.Fatalf("log model = %q", got)
	}
}

type capturedRequest struct {
	method string
	path   string
	auth   string
	body   map[string]any
}

func captureConfigServer(t *testing.T, got chan<- capturedRequest) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		got <- capturedRequest{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body}
		// 与真实控制面一样返回脱敏后的配置；UI 在测试中吞掉成功回调，这里只验证请求形状。
		cfg := gateway.DefaultConfig()
		cfg.Server.APIKey = "****"
		_ = json.NewEncoder(w).Encode(cfg)
	}))
}

func TestSaveFlowsSendExpectedConfigPatches(t *testing.T) {
	got := make(chan capturedRequest, 4)
	srv := captureConfigServer(t, got)
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "ui-token" })
	// 真实运行在窗口 Update 上下文里弹 Message；这里只验证请求，成功回写由服务端/真实窗口覆盖。
	a.postUIHook = func(func()) {}
	a.ctx = context.Background()

	a.hostEdit.Set("127.0.0.1")
	a.portEdit.Set(6001)
	a.apiKeyEdit.Set("new-secret")
	a.saveGateway()
	req := <-got
	server := req.body["server"].(map[string]any)
	if req.method != http.MethodPut || req.path != "/api/config" || req.auth != "Bearer ui-token" {
		t.Fatalf("gateway request = %+v", req)
	}
	if server["host"] != "127.0.0.1" || server["port"] != float64(6001) || server["apiKey"] != "new-secret" {
		t.Fatalf("gateway patch = %#v", server)
	}

	a.clearToken()
	req = <-got
	server = req.body["server"].(map[string]any)
	if len(server) != 1 || server["apiKey"] != "__clear__" {
		t.Fatalf("clear token patch = %#v", server)
	}

	a.usageEnabled.Set(false)
	a.retentionEdit.Set(30)
	a.debugDetails.Set(true)
	a.saveUsage()
	req = <-got
	usagePatch := req.body["usage"].(map[string]any)
	if usagePatch["enabled"] != false || usagePatch["retentionDays"] != float64(30) || usagePatch["debugDetails"] != true {
		t.Fatalf("usage patch = %#v", usagePatch)
	}

	a.selectTheme(2) // dark
	req = <-got
	uiPatch := req.body["ui"].(map[string]any)
	if uiPatch["theme"] != "dark" {
		t.Fatalf("theme patch = %#v", uiPatch)
	}
}

func TestFetchStateErrorPreservesData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":"internal","message":"boom"}}`, http.StatusInternalServerError)
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.postUIHook = func(fn func()) { fn() }
	a.fetchState(context.Background())
	if a.stateLoaded {
		t.Fatal("state must not report loaded on error")
	}
	if a.stateErr != "internal: boom" {
		t.Fatalf("stateErr = %q", a.stateErr)
	}
}

// 连续切主题必须按操作顺序串行写入/回写：第一个请求故意更慢，若并发发出则第二个
// （light）先回写、旧的 dark 回写覆盖，最终就会停在 dark；串行化后最终应为 light。
func TestThemeWritesAreSerializedInCallOrder(t *testing.T) {
	slowStarted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			UI struct {
				Theme string `json:"theme"`
			} `json:"ui"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode theme request: %v", err)
		}
		if body.UI.Theme == "dark" {
			slowStarted <- struct{}{}
			time.Sleep(200 * time.Millisecond)
		} else {
			time.Sleep(10 * time.Millisecond)
		}
		cfg := gateway.DefaultConfig()
		cfg.UI.Theme = body.UI.Theme
		_ = json.NewEncoder(w).Encode(cfg)
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	pending := make(chan func(), 8)
	a.postUIHook = func(fn func()) { pending <- fn }

	// 回调里的 ant.Message/ant.Apply 需要窗口上下文：Tester 里用快捷键在事件处理
	// 上下文里执行排队回调，模拟真实 win.Update 的执行环境。
	tt := mgo.NewTester(func() {
		a.View()
		mgo.Shortcut(mgo.Cmd, mgo.KeyF12, func() {
			select {
			case fn := <-pending:
				fn()
			default:
			}
		})
	}, 1240, 1800)
	defer tt.Close()
	tt.Frame()

	a.themeSeg.Set(2) // dark，先发但故意慢
	a.selectTheme(2)
	a.themeSeg.Set(1) // light，后发但必须等前一个写完
	a.selectTheme(1)
	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("slow dark request never started")
	}
	waitFor(t, "both theme callbacks", func() bool { return len(pending) == 2 })
	tt.Key(mgo.Cmd, mgo.KeyF12)
	tt.Frame()
	tt.Key(mgo.Cmd, mgo.KeyF12)
	tt.Frame()

	if a.themeMode != "light" || a.themeSeg.Peek() != 1 || a.config.UI.Theme != "light" {
		t.Fatalf("final theme state = mode:%q seg:%d config:%q, want light/1/light",
			a.themeMode, a.themeSeg.Peek(), a.config.UI.Theme)
	}
}

// 旧主题请求失败不能回滚用户之后的选择：light → dark(A, 将失败) → light(B) → dark(C)。
// 若 A 的失败回调用 themeSeg==idx 判断，会把 C 已选中的 dark 分段改回 light；
// 引入 themeGen 后旧回调全部忽略，最终应一致为 dark。
func TestThemeFailureDoesNotRollbackNewerSelection(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			UI struct {
				Theme string `json:"theme"`
			} `json:"ui"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := calls.Add(1)
		if n == 1 {
			time.Sleep(100 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"boom"}}`))
			return
		}
		cfg := gateway.DefaultConfig()
		cfg.UI.Theme = body.UI.Theme
		_ = json.NewEncoder(w).Encode(cfg)
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	pending := make(chan func(), 8)
	a.postUIHook = func(fn func()) { pending <- fn }
	tt := mgo.NewTester(func() {
		a.View()
		mgo.Shortcut(mgo.Cmd, mgo.KeyF12, func() {
			select {
			case fn := <-pending:
				fn()
			default:
			}
		})
	}, 1240, 1800)
	defer tt.Close()
	tt.Frame()

	a.themeSeg.Set(2)
	a.selectTheme(2) // A: dark, 第一个请求，将失败
	a.themeSeg.Set(1)
	a.selectTheme(1) // B: light，成功
	a.themeSeg.Set(2)
	a.selectTheme(2) // C: dark，成功且是最新选择
	waitFor(t, "three theme callbacks", func() bool { return len(pending) == 3 })
	for i := 0; i < 3; i++ {
		tt.Key(mgo.Cmd, mgo.KeyF12)
		tt.Frame()
	}
	if a.themeMode != "dark" || a.themeSeg.Peek() != 2 || a.config.UI.Theme != "dark" {
		t.Fatalf("final state = mode:%q seg:%d config:%q, want dark/2/dark",
			a.themeMode, a.themeSeg.Peek(), a.config.UI.Theme)
	}
}
