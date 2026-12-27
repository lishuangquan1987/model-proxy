//go:build !js

// Package ui 是 model-proxy 的原生桌面界面：只负责展示与收集输入，控制面一律通过
// /api/* 访问（后台 goroutine 请求，窗口 Update 回写主线程状态）。
package ui

import (
	"context"
	"net/http"
	"sync"
	"time"

	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/server"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

const (
	pageOverview     = "overview"
	pageUsage        = "usage"
	pageLogs         = "logs"
	pageSettings     = "settings"
	pageProvider     = "provider"
	pageProviderEdit = "provider-edit"

	pollInterval = 2 * time.Second
)

// themeModes 与 ui.theme 配置值一一对应，下标同时用于设置页 Segmented。
var themeModes = []string{"system", "light", "dark"}

// Options 是桌面 UI 的启动参数。InitialConfig 只应包含已脱敏的配置快照
// （server.apiKey 为 "****" 或空），避免持有真实访问令牌。
type Options struct {
	BaseURL       string
	DataDir       string
	Version       string
	InitialConfig gateway.Config
	Token         func() string
	// ProviderAPIKeys 只记录哪些 Provider 配置了专属 apiKey，不传递密钥本身。
	// 数据面请求配置了专属 apiKey 时会优先于网关访问令牌。
	ProviderAPIKeys map[string]bool
}

type gatewayState struct {
	Running bool   `json:"running"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	State   string `json:"state"`
}

type providerState struct {
	ID      string      `json:"id"`
	Enabled bool        `json:"enabled"`
	Status  core.Status `json:"status"`
	Custom  bool        `json:"custom,omitempty"`
	// HasRouteAPIKey 表示该 Provider 配置了专属数据面 apiKey（只回传布尔标记，不含密钥）。
	HasRouteAPIKey bool `json:"hasRouteAPIKey,omitempty"`
}

type todayMetrics struct {
	InputTokens  int    `json:"inputTokens"`
	OutputTokens int    `json:"outputTokens"`
	TotalTokens  int    `json:"totalTokens"`
	Requests     int    `json:"requests"`
	Errors       int    `json:"errors"`
	Counter      string `json:"counter"`
}

type stateView struct {
	Gateway   gatewayState    `json:"gateway"`
	Providers []providerState `json:"providers"`
	Today     todayMetrics    `json:"today"`
}

type logsView struct {
	Items []usage.UsageRecord `json:"items"`
	Total int                 `json:"total"`
}

// App 持有跨页面的 UI 状态。除信号外的字段只在主线程读写（后台结果经 postUI 回写）。
type App struct {
	opts   Options
	client *apiClient
	win    *mygo.Window
	ctx    context.Context
	// postUIHook 允许测试拦截后台结果回写（真实运行走窗口 Update）。
	postUIHook func(func())

	page        *mgo.Signal[string]
	providerID  *mgo.Signal[string]
	providerTab *mgo.Signal[int]

	stateRev    *mgo.Signal[int]
	state       stateView
	stateLoaded bool
	stateErr    string

	providerEdit       *providerEditForm
	providerEditRev    *mgo.Signal[int]
	providerEditGen    int
	providerDeleteOpen *mgo.Signal[bool]

	usageRev     *mgo.Signal[int]
	usageRange   *mgo.Signal[int]
	usageData    usage.UsageSummaryView
	usageLoaded  bool
	usageLoading bool
	usageErr     string
	usageGen     int

	logsRev     *mgo.Signal[int]
	logsData    logsView
	logsLoaded  bool
	logsLoading bool
	logsErr     string
	logsGen     int

	modelsRev     *mgo.Signal[int]
	modelsFor     string
	modelsData    providerModelsView
	modelsLoaded  bool
	modelsLoading bool
	modelsErr     string
	modelsGen     int

	config          gateway.Config
	configRev       *mgo.Signal[int]
	configWriteTail chan struct{}
	themeMode       string
	themeSeg        *mgo.Signal[int]
	themeGen        int
	themeRev        *mgo.Signal[int]
	themeWatch      sync.Once
	hostEdit        *mgo.Signal[string]
	portEdit        *mgo.Signal[float64]
	apiKeyEdit      *mgo.Signal[string]
	usageEnabled    *mgo.Signal[bool]
	retentionEdit   *mgo.Signal[float64]
	debugDetails    *mgo.Signal[bool]
	clearOpen       *mgo.Signal[bool]
}

// NewApp 用初始配置快照创建 UI 状态；不会发起任何网络请求，Start 后才开始轮询。
func NewApp(opts Options) *App {
	if opts.Version == "" {
		opts.Version = server.Version
	}
	cfg := opts.InitialConfig
	if cfg.UI.Theme == "" {
		cfg.UI.Theme = "system"
	}
	a := &App{
		opts:               opts,
		client:             newAPIClient(opts.BaseURL, opts.Token),
		page:               mgo.NewSignal(pageOverview),
		providerID:         mgo.NewSignal(""),
		providerTab:        mgo.NewSignal(0),
		stateRev:           mgo.NewSignal(0),
		providerEditRev:    mgo.NewSignal(0),
		providerDeleteOpen: mgo.NewSignal(false),
		usageRev:           mgo.NewSignal(0),
		usageRange:         mgo.NewSignal(1),
		logsRev:            mgo.NewSignal(0),
		modelsRev:          mgo.NewSignal(0),
		config:             cfg,
		configRev:          mgo.NewSignal(0),
		themeMode:          cfg.UI.Theme,
		themeSeg:           mgo.NewSignal(themeIndex(cfg.UI.Theme)),
		themeRev:           mgo.NewSignal(0),
		hostEdit:           mgo.NewSignal(cfg.Server.Host),
		portEdit:           mgo.NewSignal(float64(cfg.Server.Port)),
		apiKeyEdit:         mgo.NewSignal(""),
		usageEnabled:       mgo.NewSignal(cfg.Usage.Enabled),
		retentionEdit:      mgo.NewSignal(float64(cfg.Usage.RetentionDays)),
		debugDetails:       mgo.NewSignal(cfg.Usage.DebugDetails),
		clearOpen:          mgo.NewSignal(false),
	}
	return a
}

// AttachWindow 绑定主窗口；后台 fetch 结果之后经窗口 Update 回到主线程。
func (a *App) AttachWindow(win *mygo.Window) { a.win = win }

// ShowWindow 恢复、显示并聚焦主窗口（托盘点击 / 第二实例 / macOS 激活共用）。
func (a *App) ShowWindow() {
	w := a.win
	if w == nil || w.IsDestroyed() {
		return
	}
	if w.IsMinimized() {
		w.Restore()
	}
	w.Show()
	w.Focus()
}

// Start 启动 2s 状态轮询；ctx 取消后停止（桌面退出时调用方负责取消）。
func (a *App) Start(ctx context.Context) {
	a.ctx = ctx
	go func() {
		a.fetchState(ctx)
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.fetchState(ctx)
			}
		}
	}()
}

// View 构建窗口根视图：主题变化（用户切换或 system 跟随系统）时重建整棵树，
// 让 ant 控件按新主题的度量重新构建。
func (a *App) View() {
	a.watchTheme()
	mgo.DynamicOn(a.themeRev.Get, func(int) {
		// ant.Apply 需要窗口构建上下文；放进 DynamicOn 的 effect 里，系统外观变化
		// 触发 themeRev 重建时才能用新主题重新 apply，而不是只重建旧主题的树。
		a.applyTheme()
		a.shell()
	})
}

// postUI 把后台结果投递回窗口主线程；窗口尚未附着时走 MyGo 主线程队列。
func (a *App) postUI(fn func()) {
	if a.postUIHook != nil {
		a.postUIHook(fn)
		return
	}
	if a.win == nil {
		mygo.RunOnMain(fn)
		return
	}
	postWindowUpdate(a.win, fn)
}

// windowUpdater 是 Window.Update 的最小使用面，便于测试销毁竞态。
type windowUpdater interface {
	IsDestroyed() bool
	Update(func())
}

// postWindowUpdate 在真正于主线程执行前再次检查窗口是否已销毁。只在调用线程检查
// IsDestroyed 存在竞态：窗口可能在入队后销毁，Update 仍会执行回调，而 MyGo 在内容句柄
// 已卸载时会直接调用 fn；此时没有 ui.Current，调用 ant.Message 等需要 UI 上下文的
// 方法会失败。应用退出时直接丢弃后台结果，避免在已销毁窗口上回写。
func postWindowUpdate(w windowUpdater, fn func()) {
	if w == nil || w.IsDestroyed() {
		return
	}
	w.Update(func() {
		if w.IsDestroyed() {
			return
		}
		fn()
	})
}

func (a *App) providerHasOwnAPIKey(id string) bool {
	// 优先使用 /api/state 随配置变化刷新回来的非敏感标记；启动快照仅在状态尚未加载时兜底。
	if a.stateLoaded {
		for _, p := range a.state.Providers {
			if p.ID == id {
				return p.HasRouteAPIKey
			}
		}
	}
	return a.opts.ProviderAPIKeys[id]
}

func (a *App) fetchState(ctx context.Context) {
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var snapshot stateView
	err := a.client.doJSON(reqCtx, http.MethodGet, "/api/state", nil, &snapshot)
	if ctx.Err() != nil {
		return
	}
	a.postUI(func() {
		if err != nil {
			a.stateErr = err.Error()
			a.stateRev.Set(a.stateRev.Peek() + 1)
			return
		}
		a.state = snapshot
		a.stateLoaded = true
		a.stateErr = ""
		a.stateRev.Set(a.stateRev.Peek() + 1)
	})
}

func (a *App) refreshState() {
	if a.ctx != nil {
		go a.fetchState(a.ctx)
	}
}

// navigate 切换主页面；统计/日志进入时拉取最新数据（状态由 2s 轮询刷新）。
func (a *App) navigate(page string) {
	if page != pageProviderEdit && a.blockProviderEditWhileSaving() {
		return
	}
	if page != pageProviderEdit && a.blockUnsavedProviderEdit() {
		return
	}
	if page != pageProviderEdit {
		a.clearProviderEdit()
	}
	if page != pageProvider && a.page.Peek() == pageProvider {
		a.resetProviderModels()
	}
	a.page.Set(page)
	switch page {
	case pageUsage:
		a.requestUsage()
	case pageLogs:
		a.requestLogs()
	}
}

func (a *App) openProvider(id string) {
	if a.blockProviderEditWhileSaving() {
		return
	}
	if a.blockUnsavedProviderEdit() {
		return
	}
	a.clearProviderEdit()
	a.resetProviderModels()
	a.providerID.Set(id)
	a.providerTab.Set(0)
	a.page.Set(pageProvider)
}

func (a *App) requestUsage() {
	if a.ctx == nil {
		return
	}
	a.usageGen++
	gen := a.usageGen
	a.usageLoading = true
	a.usageErr = ""
	a.usageRev.Set(a.usageRev.Peek() + 1)
	rangeParam := []string{"today", "7d", "30d"}[a.usageRange.Peek()]
	go func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		var sum usage.UsageSummaryView
		err := a.client.doJSON(reqCtx, http.MethodGet, "/api/usage?range="+rangeParam+"&groupBy=day", nil, &sum)
		a.postUI(func() {
			if gen != a.usageGen {
				return
			}
			a.usageLoading = false
			if err != nil {
				a.usageErr = err.Error()
			} else {
				a.usageErr = ""
				a.usageData = sum
				a.usageLoaded = true
			}
			a.usageRev.Set(a.usageRev.Peek() + 1)
		})
	}()
}

func (a *App) requestLogs() {
	if a.ctx == nil {
		return
	}
	a.logsGen++
	gen := a.logsGen
	a.logsLoading = true
	a.logsErr = ""
	a.logsRev.Set(a.logsRev.Peek() + 1)
	go func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		var view logsView
		err := a.client.doJSON(reqCtx, http.MethodGet, "/api/logs?limit=200", nil, &view)
		a.postUI(func() {
			if gen != a.logsGen {
				return
			}
			a.logsLoading = false
			if err != nil {
				a.logsErr = err.Error()
			} else {
				a.logsErr = ""
				a.logsData = view
				a.logsLoaded = true
			}
			a.logsRev.Set(a.logsRev.Peek() + 1)
		})
	}()
}

// applyConfig 记录服务端返回的脱敏配置并通知设置页刷新“令牌已设置”等派生显示。
// 表单草稿由各保存动作自己更新，避免一个卡片保存时覆盖另一个卡片尚未保存的输入。
func (a *App) applyConfig(cfg gateway.Config) {
	a.config = cfg
	a.configRev.Set(a.configRev.Peek() + 1)
}

// enqueueConfigWrite 把配置写入串行化，保证请求按用户操作顺序发出并回写：
// 快速切换主题或连续保存时，不会因为后发的响应先到而被旧响应覆盖。写操作仍由
// 后台 goroutine 执行；UI 状态只在 postUI 回到主线程后更新。
func (a *App) enqueueConfigWrite(fn func()) {
	prev := a.configWriteTail
	done := make(chan struct{})
	a.configWriteTail = done
	go func() {
		if prev != nil {
			<-prev
		}
		defer close(done)
		fn()
	}()
}

func (a *App) watchTheme() {
	a.themeWatch.Do(func() {
		mygo.Theme.OnUpdated(func() {
			// themeToken 对所有模式都 WithFollowSystem()：强调色/高对比/文字缩放
			// 等桌面偏好变化也要重建，不能只在 system 明暗模式时刷新。
			a.themeRev.Set(a.themeRev.Peek() + 1)
		})
	})
}

func (a *App) darkNow() bool {
	switch a.themeMode {
	case "dark":
		return true
	case "light":
		return false
	default:
		return mygo.Theme.IsDark()
	}
}

func (a *App) themeToken() *ant.AntToken {
	if a.darkNow() {
		return ant.Dark(ant.WithFollowSystem())
	}
	return ant.Light(ant.WithFollowSystem())
}

func (a *App) applyTheme() { ant.Apply(a.themeToken()) }

// pageBackground 是 antd 的 colorBgLayout：AntToken.Apply 只设置窗口容器底色，
// 页面灰底由应用自己铺（ant.Apply 文档约定）。
func (a *App) pageBackground() style.Color {
	if a.darkNow() {
		return ant.Dark().BgLayout
	}
	return ant.Light().BgLayout
}

func themeIndex(mode string) int {
	for i, m := range themeModes {
		if m == mode {
			return i
		}
	}
	return 0
}

// clipboardWrite 可在测试中替换；实际桌面实现仍走 MyGo 剪贴板并在无窗口上下文时兜底失败。
var clipboardWrite = func(text string) bool {
	copied := false
	func() {
		defer func() { _ = recover() }()
		mygo.Clipboard.WriteText(text)
		copied = true
	}()
	return copied
}

func (a *App) copyTextWithNotice(text, notice string) {
	if text == "" {
		return
	}
	if clipboardWrite(text) {
		ant.Message(notice, ant.MessageType(ant.StatusSuccess), ant.MessageDuration(1500*time.Millisecond))
	}
}

func (a *App) copyText(text string) {
	a.copyTextWithNotice(text, "已复制")
}

func (a *App) copyAccessToken() {
	if a.opts.Token == nil {
		return
	}
	a.copyTextWithNotice(a.opts.Token(), "已复制访问令牌")
}
