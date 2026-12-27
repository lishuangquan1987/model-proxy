// Command model-proxy 启动本地模型代理：默认创建桌面主窗口，--headless 时只运行 HTTP 网关。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/provideradmin"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/claudecode"
	"github.com/lishuangquan/model-proxy/internal/providers/codex"
	"github.com/lishuangquan/model-proxy/internal/providers/compatible"
	"github.com/lishuangquan/model-proxy/internal/providers/deepseek"
	"github.com/lishuangquan/model-proxy/internal/providers/dsh"
	"github.com/lishuangquan/model-proxy/internal/providers/opencode"
	"github.com/lishuangquan/model-proxy/internal/providers/qwen"
	"github.com/lishuangquan/model-proxy/internal/providers/workbuddy"
	"github.com/lishuangquan/model-proxy/internal/server"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		slog.Error("model-proxy failed", "err", err)
		os.Exit(1)
	}
}

type cliOptions struct {
	dataDir     string
	host        string
	port        int
	headless    bool
	showVersion bool
}

func run(args []string, stdout, stderr io.Writer) error {
	opts, err := parseCLI(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if opts.showVersion {
		_, err := fmt.Fprintln(stdout, "model-proxy "+server.Version)
		return err
	}
	// 单实例锁覆盖 headless 与桌面：headless 持有锁但不聚焦（A23）。放在参数/版本处理之后，
	// 让 --version/--help 不占用锁；第二实例在这里直接退出，由首实例处理参数。
	if !acquireSingleInstance() {
		return nil
	}
	dataDir, err := resolveDataDir(opts.dataDir)
	if err != nil {
		return err
	}
	opts.dataDir = dataDir
	if opts.headless {
		return runHeadless(opts)
	}
	return runDesktop(opts)
}

func parseCLI(args []string, stderr io.Writer) (cliOptions, error) {
	var opts cliOptions
	fs := flag.NewFlagSet("model-proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.dataDir, "data-dir", "", "data directory (default: $MODEL_PROXY_DATA_DIR or ~/.local-model-proxy)")
	fs.StringVar(&opts.host, "host", "", "listen host override")
	fs.IntVar(&opts.port, "port", 0, "listen port override")
	fs.BoolVar(&opts.headless, "headless", false, "run HTTP gateway without desktop window")
	fs.BoolVar(&opts.showVersion, "version", false, "print version and exit")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func resolveDataDir(raw string) (string, error) {
	if raw == "" {
		raw = os.Getenv("MODEL_PROXY_DATA_DIR")
	}
	if raw == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		raw = filepath.Join(home, ".local-model-proxy")
	}
	return raw, nil
}

// appRuntime 是 headless 与桌面两条入口共享的网关运行时；关闭顺序由调用方保证。
type appRuntime struct {
	dataDir    string
	cfg        *gateway.ConfigStore
	store      *usage.Store
	svc        *gateway.Service
	prov       map[string]core.Provider
	srv        *http.Server
	ln         net.Listener
	addr       string
	baseURL    string
	warmCancel context.CancelFunc
	warmWG     *sync.WaitGroup
	active     *activeRequests
	admin      *provideradmin.Manager
}

// activeRequests tracks in-flight HTTP handlers so a forced shutdown can wait for them
// (or at least report stragglers) before closing provider resources they may still use.
type activeRequests struct {
	mu      sync.Mutex
	active  int
	closing bool
}

func (a *activeRequests) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		if a.closing {
			a.mu.Unlock()
			http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
			return
		}
		a.active++
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			a.active--
			a.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

// wait stops accepting tracked handlers and waits up to timeout for the active ones to exit.
func (a *activeRequests) wait(timeout time.Duration) bool {
	a.mu.Lock()
	a.closing = true
	a.mu.Unlock()
	deadline := time.Now().Add(timeout)
	for {
		a.mu.Lock()
		n := a.active
		a.mu.Unlock()
		if n == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type providerWarmer interface {
	Warm(context.Context) error
}

const providerWarmTimeout = 25 * time.Second

// 仅测试调整：启动失败先等 5s 再逐次退避至 30s；成功后在后台每 30s 重新读取本地凭据，
// 让登录/换号无需先发模型请求也会反映到状态。这里只读本地凭据，不拉目录、不发上游。
var (
	providerWarmInitialRetry = 5 * time.Second
	providerWarmPollInterval = 30 * time.Second
)

// warmProviders 异步预热支持 Warm 的 Provider；只影响状态展示，不阻塞监听和窗口启动。
func warmProviders(ctx context.Context, providers map[string]core.Provider) *sync.WaitGroup {
	var wg sync.WaitGroup
	for id, provider := range providers {
		warmer, ok := provider.(providerWarmer)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(id string, warmer providerWarmer) {
			defer wg.Done()
			delay := providerWarmInitialRetry
			for {
				warmCtx, cancel := context.WithTimeout(ctx, providerWarmTimeout)
				err := warmer.Warm(warmCtx)
				cancel()
				if err == nil {
					delay = providerWarmPollInterval
				} else {
					// 已退休/关闭的实例（如动态 Provider 被替换或删除）报 provider_disabled：
					// 退出 worker，避免永久每 30s 唤醒一个不会再被使用的旧实例。
					var ce *core.Error
					if errors.As(err, &ce) && ce.Code == core.CodeProviderDisabled {
						return
					}
					slog.Debug("provider warmup failed", "provider", id)
				}
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if err != nil && delay < providerWarmPollInterval {
					delay *= 2
					if delay > providerWarmPollInterval {
						delay = providerWarmPollInterval
					}
				}
			}
		}(id, warmer)
	}
	return &wg
}

// setupRuntime 完成配置加载、CLI 覆盖校验与原子持久化、监听绑定、用量存储与 Provider 装配。
// 监听失败发生在写 config/打开 usage 之前，避免坏的 CLI 覆盖被持久化。
func setupRuntime(opts cliOptions) (*appRuntime, error) {
	if err := os.MkdirAll(opts.dataDir, 0700); err != nil {
		return nil, fmt.Errorf("create data directory %s: %w", opts.dataDir, err)
	}
	cfg, err := gateway.LoadConfig(opts.dataDir)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	_, configStatErr := os.Stat(filepath.Join(opts.dataDir, "config.json"))
	freshConfig := errors.Is(configStatErr, os.ErrNotExist)
	if configStatErr != nil && !freshConfig {
		return nil, fmt.Errorf("inspect config: %w", configStatErr)
	}
	cfgNow := cfg.Get()
	overrideHost, overridePort := "", 0
	if opts.host != "" {
		overrideHost = server.NormalizeHost(opts.host)
		if !gateway.ValidListenHost(overrideHost) {
			return nil, fmt.Errorf("invalid --host %q: must be a single hostname or IP address", opts.host)
		}
	}
	if opts.port != 0 {
		if opts.port < 1 || opts.port > 65535 {
			return nil, fmt.Errorf("invalid port %d", opts.port)
		}
		overridePort = opts.port
	}
	listenHost, listenPort := cfgNow.Server.Host, cfgNow.Server.Port
	if overrideHost != "" {
		listenHost = overrideHost
	}
	if overridePort != 0 {
		listenPort = overridePort
	}
	// 先按最终值校验并 bind；只有 bind 成功后才把 CLI 覆盖持久化。否则端口被占用等
	// 启动失败会把 config.json 改成后续启动同样失败的地址。
	generatedAccessToken, err := initialAccessToken(freshConfig, listenHost, cfgNow.Server.APIKey)
	if err != nil {
		return nil, err
	}
	normalizedHost := server.NormalizeHost(listenHost)
	addr := net.JoinHostPort(normalizedHost, strconv.Itoa(listenPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	bound := false
	defer func() {
		if !bound {
			_ = ln.Close()
		}
	}()
	// 首次生成的令牌在 bind 成功后才落盘：端口占用等启动失败不留下配置改动。
	if generatedAccessToken != "" {
		if err := cfg.Update(func(c *gateway.Config) error {
			c.Server.APIKey = generatedAccessToken
			return nil
		}); err != nil {
			return nil, fmt.Errorf("persist generated access token: %w", err)
		}
		cfgNow = cfg.Get()
	}
	if overrideHost != "" || overridePort != 0 {
		// CLI 覆盖走原子写与统一校验；Update 失败时关闭 listener 并保留磁盘旧配置。
		if err := cfg.Update(func(c *gateway.Config) error {
			if overrideHost != "" {
				c.Server.Host = overrideHost
			}
			if overridePort != 0 {
				c.Server.Port = overridePort
			}
			if !server.IsLoopback(c.Server.Host) && c.Server.APIKey == "" {
				return &core.Error{Code: core.CodeInvalidRequest, Message: "non-loopback host requires server.apiKey"}
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("apply listen override: %w", err)
		}
		cfgNow = cfg.Get()
	}

	store, err := usage.Open(opts.dataDir, cfgNow.Usage.RetentionDays)
	if err != nil {
		return nil, fmt.Errorf("open usage store: %w", err)
	}

	client := &http.Client{Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		ResponseHeaderTimeout: 60 * time.Second,
	}}
	plugins := []providers.Plugin{
		{Kind: workbuddy.Kind, New: workbuddy.New},
		{Kind: dsh.Kind, New: dsh.New},
		{Kind: claudecode.Kind, New: claudecode.New},
		{Kind: codex.Kind, New: codex.New},
		{Kind: deepseek.Kind, New: deepseek.New},
		{Kind: qwen.Kind, New: qwen.New},
		{Kind: opencode.Kind, New: opencode.New},
	}
	drivers, err := providers.DriverMap(compatible.Drivers()...)
	if err != nil {
		return nil, fmt.Errorf("provider drivers: %w", err)
	}
	builtinIDs := make(map[string]struct{}, len(plugins))
	for _, plugin := range plugins {
		builtinIDs[plugin.Kind.ID] = struct{}{}
	}
	instances, err := providers.ResolveDynamic(cfgNow.Providers, builtinIDs, drivers)
	if err != nil {
		return nil, fmt.Errorf("resolve config-declared providers: %w", err)
	}
	providerIDs := make([]string, 0, len(plugins))
	prov := make(map[string]core.Provider, len(plugins)+len(instances))
	for _, plugin := range plugins {
		id := plugin.Kind.ID
		providerIDs = append(providerIDs, id)
		if plugin.New == nil {
			continue
		}
		pluginDeps := providers.Deps{
			Logger:     slog.Default(),
			HTTPClient: client,
			DataDir:    filepath.Join(opts.dataDir, "providers", id),
			CurrentConfig: func() json.RawMessage {
				return providerConfigWithoutEnabled(cfg.Get().Providers[id])
			},
		}
		p, err := plugin.New(pluginDeps, providerConfigWithoutEnabled(cfgNow.Providers[id]))
		if err != nil {
			slog.Warn("provider unavailable", "provider", id, "err", err)
			continue
		}
		prov[id] = p
	}
	for _, instance := range instances {
		instance := instance
		providerIDs = append(providerIDs, instance.ID)
		instanceDeps := providers.Deps{
			Logger:     slog.Default(),
			HTTPClient: client,
			DataDir:    filepath.Join(opts.dataDir, "providers", instance.ID),
			CurrentConfig: func() json.RawMessage {
				return configDeclaredProviderConfig(cfg.Get().Providers[instance.ID])
			},
		}
		p, err := instance.Driver.New(instance.ID, instanceDeps, instance.Config)
		if err != nil {
			slog.Warn("provider unavailable", "provider", instance.ID, "err", err)
			continue
		}
		prov[instance.ID] = p
	}

	svc := gateway.NewService(cfg, store, prov)
	admin := provideradmin.NewManager(cfg, svc, client, opts.dataDir, builtinIDs, drivers, prov)
	router := server.NewRouterWithAddressAndAdmin(cfg, store, svc, providerIDs, normalizedHost, listenPort, admin)
	active := &activeRequests{}
	srv := &http.Server{
		Addr:    addr,
		Handler: active.wrap(router),
		// 不设置 WriteTimeout：数据面 SSE 长连接会被写超时误杀。
		ReadHeaderTimeout: 10 * time.Second,
	}
	warmCtx, warmCancel := context.WithCancel(context.Background())
	warmable := make(map[string]core.Provider, len(prov))
	for id, p := range prov {
		if gateway.CommonOf(cfgNow.Providers[id]).Enabled {
			warmable[id] = p
		}
	}
	warmWG := warmProviders(warmCtx, warmable)
	bound = true
	return &appRuntime{
		dataDir:    opts.dataDir,
		cfg:        cfg,
		store:      store,
		svc:        svc,
		prov:       prov,
		srv:        srv,
		ln:         ln,
		addr:       addr,
		baseURL:    apiBaseURL(cfgNow.Server.Host, cfgNow.Server.Port),
		warmCancel: warmCancel,
		warmWG:     warmWG,
		active:     active,
		admin:      admin,
	}, nil
}

// start 在 goroutine 中 Serve；意外退出时先调用 onUnexpected（桌面用它退出事件循环），
// 再把 Serve 结果写入通道供 shutdown/headless 消费。
func (rt *appRuntime) start(headless bool, onUnexpected func()) <-chan error {
	errCh := make(chan error, 1)
	go func() {
		slog.Info("gateway listening", "addr", rt.addr, "headless", headless, "dataDir", rt.dataDir)
		err := rt.srv.Serve(rt.ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) && onUnexpected != nil {
			onUnexpected()
		}
		errCh <- err
	}()
	return errCh
}

// shutdown 按当前配置的宽限时间等待在途请求，再关闭 Provider 并返回 Serve/Shutdown 错误。
func (rt *appRuntime) shutdown(errCh <-chan error) error {
	rt.warmCancel()
	graceMs := rt.cfg.Get().Server.ShutdownGraceMs
	if graceMs <= 0 {
		graceMs = 10000
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Duration(graceMs)*time.Millisecond)
	defer cancel()
	shutdownErr := rt.srv.Shutdown(shutdownCtx)
	handlersDone := true
	if shutdownErr != nil {
		// The grace period elapsed: forcibly close connections so in-flight handlers are
		// canceled and can finish before provider resources are released.
		_ = rt.srv.Close()
		if rt.active != nil {
			handlersDone = rt.active.wait(5 * time.Second)
		}
	}
	listenErr := <-errCh
	warmDone := waitGroupTimeout(rt.warmWG, 5*time.Second)
	rt.closeProvidersIfSafe(handlersDone, warmDone)
	if listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", listenErr)
	}
	if shutdownErr != nil && !errors.Is(shutdownErr, context.DeadlineExceeded) {
		return fmt.Errorf("graceful shutdown: %w", shutdownErr)
	}
	return nil
}

// closeProvidersIfSafe 在仍有不可取消的 handler/warm worker 时跳过 Close：进程随后退出，
// 由 OS 回收资源比在它们仍访问 provider 时并发释放更安全。
func (rt *appRuntime) closeProvidersIfSafe(handlersDone, warmDone bool) {
	if !handlersDone {
		slog.Warn("in-flight handlers did not finish after forced server close; skipping provider close")
		return
	}
	if !warmDone {
		slog.Warn("provider warmup workers did not stop within timeout; skipping provider close")
		return
	}
	closeProviders(rt.providersToClose())
}

func (rt *appRuntime) providersToClose() map[string]core.Provider {
	if rt.admin != nil {
		return rt.admin.Snapshot()
	}
	return rt.prov
}

func waitGroupTimeout(wg *sync.WaitGroup, timeout time.Duration) bool {
	if wg == nil {
		return true
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func runHeadless(opts cliOptions) error {
	rt, err := setupRuntime(opts)
	if err != nil {
		return err
	}
	errCh := rt.start(true, nil)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-errCh:
		rt.warmCancel()
		_ = rt.srv.Close()
		handlersDone := true
		if rt.active != nil {
			handlersDone = rt.active.wait(5 * time.Second)
		}
		rt.closeProvidersIfSafe(handlersDone, waitGroupTimeout(rt.warmWG, 5*time.Second))
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}
	return rt.shutdown(errCh)
}

// apiBaseURL 是桌面 UI 访问本进程控制面的地址：通配监听（0.0.0.0/::）改用回环，
// 其余监听地址保持原样，保证非回环/自定义端口下 UI 仍能连到网关。
func apiBaseURL(host string, port int) string {
	h := server.NormalizeHost(host)
	switch h {
	case "", "0.0.0.0":
		h = "127.0.0.1"
	case "::":
		h = "::1"
	}
	return "http://" + net.JoinHostPort(h, strconv.Itoa(port))
}

// configForUI 生成交给 UI 的脱敏配置快照：只保留 Server/Usage/UI，不向界面层传递
// provider 原始配置或真实访问令牌。UI 后续写入经 /api/config，响应本身已脱敏。
func configForUI(cfg gateway.Config) gateway.Config {
	if cfg.Server.APIKey != "" {
		cfg.Server.APIKey = "****"
	}
	cfg.Providers = nil
	cfg.Models = nil
	return cfg
}

// providerAPIKeyPresence 只给出哪些 Provider 配置了专属 apiKey，供接入片段选择正确的
// 占位符来源；不向 UI 传递原始配置或密钥。
func providerAPIKeyPresence(cfg gateway.Config) map[string]bool {
	out := make(map[string]bool, len(cfg.Providers))
	for id, raw := range cfg.Providers {
		out[id] = gateway.CommonOf(raw).APIKey != ""
	}
	return out
}

// providerConfigWithoutEnabled 按 interfaces.md §6 的约定，只把去掉 enabled 后的 provider 配置块交给插件。
func providerConfigWithoutEnabled(raw json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return raw
	}
	delete(fields, "enabled")
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

// configDeclaredProviderConfig 读取最新配置中配置声明型 provider 的 config 块；
// 配置无效或不再是声明实例时返回空对象，由 provider 自己在状态中呈现错误。
func configDeclaredProviderConfig(raw json.RawMessage) json.RawMessage {
	def, ok, err := providers.DecodeDefinition(raw)
	if err != nil || !ok {
		return json.RawMessage(`{}`)
	}
	return def.Config
}

func closeProviders(prov map[string]core.Provider) {
	for id, p := range prov {
		if err := p.Close(); err != nil {
			slog.Warn("close provider", "provider", id, "err", err)
		}
	}
}
