//go:build !js

package ui

import (
	"strings"
	"sync"
	"testing"

	mgo "github.com/egoist/mygo/ui"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func newTestUI(t *testing.T) *App {
	t.Helper()
	cfg := gateway.DefaultConfig()
	cfg.UI.Theme = "light"
	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = 5678
	a := NewApp(Options{
		BaseURL:       "http://127.0.0.1:5678",
		DataDir:       `C:\test-data`,
		Version:       "9.9.9-test",
		InitialConfig: cfg,
	})
	a.stateLoaded = true
	a.state = stateView{
		Gateway: gatewayState{Running: true, Host: "127.0.0.1", Port: 5678, State: "running"},
		Providers: []providerState{{
			ID:      "workbuddy",
			Enabled: true,
			Status: core.Status{
				State:   core.StateReady,
				Account: "180****0331",
				Message: "已登录并可调用",
				Details: []core.Detail{{Label: "凭据来源", Value: "本机缓存"}},
			},
		}},
		Today: todayMetrics{
			InputTokens:  12345,
			OutputTokens: 6789,
			TotalTokens:  19134,
			Requests:     42,
			Errors:       1,
			Counter:      "heuristic-v1",
		},
	}
	return a
}

func containsAll(t *testing.T, texts []string, wants ...string) {
	t.Helper()
	joined := strings.Join(texts, " | ")
	for _, want := range wants {
		if !strings.Contains(joined, want) {
			t.Fatalf("view missing %q; texts = %s", want, joined)
		}
	}
}

func stubUpdatesForTest(t *testing.T) {
	t.Helper()
	oldOnChange, oldAuto, oldAvailable, oldSet, oldEnabled := updaterOnChange, updaterAutoChecks, updaterAvailableVersion, updaterSetAutomaticChecks, updaterEnabled
	oldOnce, oldAutoSig, oldAvailSig := updatesStateOnce, updatesAuto, updatesAvailable
	updatesStateOnce = new(sync.Once)
	updatesAuto, updatesAvailable = nil, nil
	updaterOnChange = func(fn func()) func() { return func() {} }
	updaterAutoChecks = func() bool { return true }
	updaterAvailableVersion = func() string { return "0.2.0" }
	updaterSetAutomaticChecks = func(bool) {}
	updaterEnabled = func() bool { return true }
	t.Cleanup(func() {
		updaterOnChange, updaterAutoChecks, updaterAvailableVersion, updaterSetAutomaticChecks, updaterEnabled = oldOnChange, oldAuto, oldAvailable, oldSet, oldEnabled
		updatesStateOnce, updatesAuto, updatesAvailable = oldOnce, oldAutoSig, oldAvailSig
	})
}

func TestViewOverviewAndProviderPages(t *testing.T) {
	a := newTestUI(t)
	tt := mgo.NewTester(a.View, 1240, 820)
	defer tt.Close()
	tt.Frame()
	containsAll(t, tt.Texts(),
		"Model Proxy", "网关运行中 · 127.0.0.1:5678", "概览", "WorkBuddy", "就绪",
		"今日合计 token", "19.1K", "今日请求", "42", "账号 180****0331",
	)
	// Provider 卡片在 820 高度下需要滚动才能点到；Tester 不自动滚动，放大视口模拟滚动后可见。
	tt.Resize(1240, 1400)
	tt.Frame()
	if err := tt.Click("查看详情"); err != nil {
		t.Fatalf("click provider detail: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(),
		"返回概览", "WorkBuddy", "接入地址", "状态", "已启用",
		"http://127.0.0.1:5678/workbuddy/v1", "http://127.0.0.1:5678/workbuddy",
		"凭据来源", "本机缓存", "仅本机回环监听、未设置网关访问令牌且该 Provider 未配置专属 apiKey 时免鉴权",
	)
	if err := tt.Click("接入"); err != nil {
		t.Fatalf("click access tab: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(),
		"接入片段", "ANTHROPIC_BASE_URL=http://127.0.0.1:5678/workbuddy",
		"ANTHROPIC_AUTH_TOKEN=sk-local",
	)
}

func TestProviderAccessUsesGatewayTokenWhenConfigured(t *testing.T) {
	a := newTestUI(t)
	a.config.Server.Host = "0.0.0.0"
	a.config.Server.APIKey = "****"
	a.opts.Token = func() string { return "super-secret-token-value" }
	a.state.Gateway.Host = "0.0.0.0"
	a.stateRev.Set(a.stateRev.Peek() + 1)

	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()
	containsAll(t, tt.Texts(), "网关运行中 · 0.0.0.0:5678")
	if err := tt.Click("查看详情"); err != nil {
		t.Fatalf("click provider detail: %v", err)
	}
	tt.Frame()
	texts := strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(), "仅本机回环监听、未设置网关访问令牌且该 Provider 未配置专属 apiKey 时免鉴权", "新配置默认监听 0.0.0.0 并生成访问令牌")
	if strings.Contains(texts, "回环环境下默认免鉴权") {
		t.Fatalf("overview still claims loopback is unauthenticated by default: %s", texts)
	}
	if err := tt.Click("接入"); err != nil {
		t.Fatalf("click access tab: %v", err)
	}
	tt.Frame()
	texts = strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(),
		"ANTHROPIC_AUTH_TOKEN=<网关访问令牌>",
		"在“设置 → 网关”点击“复制访问令牌”",
		"不能用 sk-local 等任意占位符",
		"OpenAI SDK 的 api_key",
	)
	if strings.Contains(texts, "ANTHROPIC_AUTH_TOKEN=sk-local") || strings.Contains(texts, "填任意非空占位符") {
		t.Fatalf("access tab still recommends a placeholder despite configured token: %s", texts)
	}
	if strings.Contains(texts, "super-secret-token-value") {
		t.Fatal("access tab rendered the real gateway token")
	}
}

func TestProviderAccessUsesProviderKeyWhenConfigured(t *testing.T) {
	for _, serverKey := range []string{"", "****"} {
		a := newTestUI(t)
		a.config.Server.APIKey = serverKey
		a.opts.ProviderAPIKeys = map[string]bool{"workbuddy": true}
		a.state.Providers[0].HasRouteAPIKey = true
		a.opts.Token = func() string { return "super-secret-token-value" }

		tt := mgo.NewTester(a.View, 1240, 1400)
		if err := tt.Click("查看详情"); err != nil {
			tt.Close()
			t.Fatalf("serverKey=%q: click provider detail: %v", serverKey, err)
		}
		tt.Frame()
		if err := tt.Click("接入"); err != nil {
			tt.Close()
			t.Fatalf("serverKey=%q: click access tab: %v", serverKey, err)
		}
		tt.Frame()
		texts := strings.Join(tt.Texts(), " | ")
		containsAll(t, tt.Texts(),
			"ANTHROPIC_AUTH_TOKEN=<该 Provider 的专属 apiKey>",
			"该 Provider 已配置专属 apiKey，它优先于网关访问令牌",
			"界面不回显真实密钥",
		)
		for _, unwanted := range []string{"ANTHROPIC_AUTH_TOKEN=sk-local", "<网关访问令牌>", "super-secret-token-value"} {
			if strings.Contains(texts, unwanted) {
				tt.Close()
				t.Fatalf("serverKey=%q access tab contains %q: %s", serverKey, unwanted, texts)
			}
		}
		tt.Close()
	}
}

func TestViewSettingsAndUpdatesCard(t *testing.T) {
	stubUpdatesForTest(t)
	a := newTestUI(t)
	tt := mgo.NewTester(a.View, 1240, 1800)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("click settings nav: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(),
		"设置", "网关", "监听地址", "保存网关设置", "用量统计", "保留天数（1–3650）",
		"外观", "跟随系统", "浅色", "深色", "数据目录", `C:\test-data`,
		"应用更新", "当前版本", "自动检查更新", "检查更新", "可用版本", "0.2.0",
		"关于", "9.9.9-test", "heuristic-v1",
	)
}

func TestUpdatesCardExplainsUnavailableUpdater(t *testing.T) {
	stubUpdatesForTest(t)
	updaterEnabled = func() bool { return false }
	a := newTestUI(t)
	tt := mgo.NewTester(a.View, 1240, 1800)
	defer tt.Close()
	a.page.Set(pageSettings)
	tt.Frame()
	containsAll(t, tt.Texts(), "应用更新", "当前构建不支持自动更新（开发构建，或当前安装目录不可写）。")
}

func TestUpdatesSubscriptionDoesNotAccumulateOnThemeRebuild(t *testing.T) {
	oldOnChange, oldAuto, oldAvailable, oldSet, oldEnabled := updaterOnChange, updaterAutoChecks, updaterAvailableVersion, updaterSetAutomaticChecks, updaterEnabled
	oldOnce, oldAutoSig, oldAvailSig := updatesStateOnce, updatesAuto, updatesAvailable
	defer func() {
		updaterOnChange, updaterAutoChecks, updaterAvailableVersion, updaterSetAutomaticChecks, updaterEnabled = oldOnChange, oldAuto, oldAvailable, oldSet, oldEnabled
		updatesStateOnce, updatesAuto, updatesAvailable = oldOnce, oldAutoSig, oldAvailSig
	}()
	updatesStateOnce = new(sync.Once)
	updatesAuto, updatesAvailable = nil, nil
	subscribes := 0
	updaterOnChange = func(fn func()) func() {
		subscribes++
		return func() {}
	}
	updaterAutoChecks = func() bool { return true }
	updaterAvailableVersion = func() string { return "0.2.0" }
	updaterSetAutomaticChecks = func(bool) {}
	updaterEnabled = func() bool { return true }

	a := newTestUI(t)
	tt := mgo.NewTester(a.View, 1240, 1800)
	defer tt.Close()
	a.page.Set(pageSettings)
	tt.Frame()
	if subscribes != 1 {
		t.Fatalf("after first settings build: subscriptions = %d, want 1", subscribes)
	}
	// 主题切换重建整个根视图（View 的 DynamicOn themeRev）。
	a.themeMode = "dark"
	a.themeRev.Set(a.themeRev.Peek() + 1)
	tt.Frame()
	if subscribes != 1 {
		t.Fatalf("after theme rebuild: subscriptions = %d, want 1", subscribes)
	}
	// 离开设置页再回来（页面重建）。
	a.page.Set(pageOverview)
	tt.Frame()
	a.page.Set(pageSettings)
	tt.Frame()
	if subscribes != 1 {
		t.Fatalf("after page rebuild: subscriptions = %d, want 1", subscribes)
	}
	containsAll(t, tt.Texts(), "应用更新", "自动检查更新", "0.2.0")
}

// 主题重建必须同时重新 ant.Apply：只重建旧主题的树会在系统外观变化时仍显示旧配色。
func TestThemeRevAppliesNewTheme(t *testing.T) {
	a := newTestUI(t)
	tt := mgo.NewTester(a.View, 1240, 820)
	defer tt.Close()
	tt.Frame()
	before := tt.Image().RGBAAt(1200, 780)
	if before.R < 180 {
		t.Fatalf("light theme background = %v, want light page background", before)
	}
	a.themeMode = "dark"
	a.themeRev.Set(a.themeRev.Peek() + 1)
	tt.Frame()
	after := tt.Image().RGBAAt(1200, 780)
	if after.R > 60 {
		t.Fatalf("dark theme not applied after rebuild: before=%v after=%v", before, after)
	}
}

// 概览卡片对非就绪状态不回退成“状态正常”；未登录且无 Message 时显示标签与说明，不误导。
func TestOverviewCardDoesNotClaimNormalForNonReadyProvider(t *testing.T) {
	a := newTestUI(t)
	a.state.Providers = []providerState{{
		ID: "workbuddy", Enabled: true,
		Status: core.Status{State: core.StateNeedsLogin},
	}}
	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()
	joined := strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(), "未登录")
	if strings.Contains(joined, "状态正常") {
		t.Fatalf("overview claims 状态正常 for needs_login provider: %s", joined)
	}
}

// IPv6 监听地址在侧栏与概览用 net.JoinHostPort 展示，不能拼成 ::1:5678。
func TestIPv6GatewayAddressIsBracketed(t *testing.T) {
	a := newTestUI(t)
	a.state.Gateway = gatewayState{Running: true, Host: "::1", Port: 5678, State: "running"}
	a.opts.BaseURL = "http://[::1]:5678"
	a.stateRev.Set(a.stateRev.Peek() + 1)
	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()
	joined := strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(), "网关运行中 · [::1]:5678", "[::1]:5678")
	if strings.Contains(joined, "::1:5678") && !strings.Contains(joined, "[::1]:5678") {
		t.Fatalf("IPv6 address not bracketed: %s", joined)
	}
}

// 状态尚未加载或连接失败时，侧栏不能同时显示“尚未注册 Provider”这样的确定性文案。
func TestSidebarDoesNotClaimNoProvidersBeforeStateLoaded(t *testing.T) {
	a := newTestUI(t)
	a.stateLoaded = false
	a.state.Providers = nil
	tt := mgo.NewTester(a.View, 1240, 820)
	defer tt.Close()
	tt.Frame()
	joined := strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(), "正在连接网关…")
	if strings.Contains(joined, "尚未注册 Provider") {
		t.Fatalf("sidebar claims no providers while disconnected: %s", joined)
	}
}

// 轮询失败后侧栏必须换成错误徽标并提示是旧数据，而不是继续显示绿色“网关运行中”。
func TestSidebarShowsStateErrorInsteadOfStaleRunning(t *testing.T) {
	a := newTestUI(t)
	tt := mgo.NewTester(a.View, 1240, 820)
	defer tt.Close()
	tt.Frame()
	containsAll(t, tt.Texts(), "网关运行中 · 127.0.0.1:5678")

	a.stateErr = "internal: boom"
	a.stateRev.Set(a.stateRev.Peek() + 1)
	tt.Frame()
	joined := strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(), "控制面连接失败", "显示的是上次状态；界面会自动重试。")
	if strings.Contains(joined, "网关运行中 · 127.0.0.1:5678") {
		t.Fatalf("sidebar still shows stale running badge: %s", joined)
	}
}

func TestViewUsageAndLogsPages(t *testing.T) {
	a := newTestUI(t)
	a.usageLoaded = true
	a.usageData = usage.UsageSummaryView{
		Total: usage.UsageAggregate{Requests: 3, Errors: 1, InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
		ByDay: []usage.UsageBucket{{
			Date: "2026-12-25",
			UsageAggregate: usage.UsageAggregate{
				Requests: 3, Errors: 1, InputTokens: 100, OutputTokens: 50, TotalTokens: 150,
			},
		}},
		ByProvider: []usage.UsageBucket{{
			Provider: "workbuddy",
			UsageAggregate: usage.UsageAggregate{
				Requests: 3, Errors: 1, InputTokens: 100, OutputTokens: 50, TotalTokens: 150,
			},
		}},
		ByModel: []usage.UsageBucket{{
			Model: "hy3",
			UsageAggregate: usage.UsageAggregate{
				Requests: 3, Errors: 1, InputTokens: 100, OutputTokens: 50, TotalTokens: 150,
			},
		}},
	}
	a.logsLoaded = true
	a.logsData = logsView{
		Total: 1,
		Items: []usage.UsageRecord{{
			Provider: "workbuddy", Protocol: "anthropic", RequestedModel: "claude-sonnet-4-5",
			Model: "hy3", InputTokens: 20, OutputTokens: 10, DurationMs: 321, Status: "error",
			ErrorSummary: "upstream_unavailable: timeout",
		}},
	}
	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("统计"); err != nil {
		t.Fatalf("click usage nav: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(), "按日", "2026-12-25", "按 Provider", "按模型", "hy3", "合计 token")
	if err := tt.Click("日志"); err != nil {
		t.Fatalf("click logs nav: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(), "claude-sonnet-4-5 → hy3", "upstream_unavailable: timeout", "耗时 ms")
}
