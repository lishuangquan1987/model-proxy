package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

// Provider 实现 WorkBuddy 国内版的模型目录、流式聊天、凭据刷新与配置接口。
type Provider struct {
	meta        core.Meta
	client      *http.Client
	auth        *AuthStore
	catalog     *CatalogStore
	locator     *ElectronLocator
	baseURL     string
	appVersion  string
	cliVersion  string
	authFile    string
	electronBin string
	lastErr     string
	lastErrKind lastErrKind
	logger      *slog.Logger

	mu            sync.RWMutex
	closed        bool
	refreshMu     sync.Mutex
	refreshFlight *providerRefreshFlight
	// lifecycleCtx/lifecycleCancel 由 Close 取消，用于终止本实例的后台刷新；保留
	// context.WithoutCancel 的语义，使调用方断开不终止已在进行的 token 轮换。
	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc
}

type lastErrKind uint8

const (
	lastErrNone lastErrKind = iota
	lastErrAuth
	lastErrOther
)

type providerRefreshFlight struct {
	done chan struct{}
	err  error
}

// isClosed reports whether Close has shut the provider down.
func (p *Provider) isClosed() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.closed
}

type providerConfig struct {
	AuthFile    string `json:"authFile"`
	ElectronBin string `json:"electronBin"`
	AppVersion  string `json:"appVersion"`
	CLIVersion  string `json:"cliVersion"`
}

var knownWorkbuddyConfigFields = map[string]struct{}{
	"enabled": {}, "port": {}, "apiKey": {}, "candidate": {},
	"authFile": {}, "electronBin": {}, "appVersion": {}, "cliVersion": {},
}

func parseProviderConfig(raw json.RawMessage, logger *slog.Logger) (providerConfig, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte("{}")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return providerConfig{}, fmt.Errorf("parse WorkBuddy config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, ok := knownWorkbuddyConfigFields[key]; !ok {
			logger.Warn("unknown WorkBuddy config field ignored", "field", key)
		}
	}
	var cfg providerConfig
	if err := json.Unmarshal(trimmed, &cfg); err != nil {
		return providerConfig{}, fmt.Errorf("parse WorkBuddy config: %w", err)
	}
	return cfg, nil
}

// New 根据 providers.Deps 与 WorkBuddy 配置块构造 provider。
func New(deps providers.Deps, raw json.RawMessage) (core.Provider, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg, err := parseProviderConfig(raw, logger)
	if err != nil {
		return nil, err
	}
	client := deps.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	locator := &ElectronLocator{}
	auth := &AuthStore{
		locator:    locator,
		client:     client,
		cacheDir:   deps.DataDir,
		appVersion: cfg.AppVersion,
		cliVersion: cfg.CLIVersion,
	}
	// authFile/electronBin 只能经受 task 6 新增的 setConfig 入口修改。
	auth.setConfig(cfg.AuthFile, cfg.ElectronBin)
	catalog := &CatalogStore{client: client, cacheDir: deps.DataDir}
	lifecycleCtx, lifecycleCancel := context.WithCancel(context.Background())
	auth.lifecycleCtx = lifecycleCtx
	auth.lifecycleCancel = lifecycleCancel
	return &Provider{
		meta:            core.Meta{ID: Kind.ID, Name: Kind.Name, Description: Kind.Description},
		client:          client,
		auth:            auth,
		catalog:         catalog,
		locator:         locator,
		appVersion:      cfg.AppVersion,
		cliVersion:      cfg.CLIVersion,
		authFile:        cfg.AuthFile,
		electronBin:     cfg.ElectronBin,
		logger:          logger,
		lifecycleCtx:    lifecycleCtx,
		lifecycleCancel: lifecycleCancel,
	}, nil
}

// Meta 返回 WorkBuddy 的静态标识信息。
func (p *Provider) Meta() core.Meta { return p.meta }

func (p *Provider) httpClient() *http.Client {
	if p.client != nil {
		return p.client
	}
	return http.DefaultClient
}

func (p *Provider) versionSnapshot() (appVersion, cliVersion string) {
	p.mu.RLock()
	appVersion, cliVersion = p.appVersion, p.cliVersion
	p.mu.RUnlock()
	return appVersion, cliVersion
}

func (p *Provider) settingsSnapshot() (baseURL, appVersion, cliVersion string) {
	p.mu.RLock()
	baseURL, appVersion, cliVersion = p.baseURL, p.appVersion, p.cliVersion
	p.mu.RUnlock()
	return baseURL, appVersion, cliVersion
}

func (p *Provider) statusSnapshot() (authFile, electronBin, lastErr string) {
	p.mu.RLock()
	authFile, electronBin, lastErr = p.authFile, p.electronBin, p.lastErr
	p.mu.RUnlock()
	return authFile, electronBin, lastErr
}

func (p *Provider) observedPaths(authFile, electronBin string) (string, string) {
	if p.auth != nil {
		if path := p.auth.loadedSourcePath(); path != "" {
			authFile = path
		}
	}
	resolved := ""
	if p.locator != nil {
		resolved = p.locator.resolvedBinaryPath()
	}
	if resolved == "" && p.auth != nil {
		p.auth.mu.Lock()
		locator := p.auth.locator
		p.auth.mu.Unlock()
		if locator != nil {
			resolved = locator.resolvedBinaryPath()
		}
	}
	if resolved != "" {
		electronBin = resolved
	}
	return authFile, electronBin
}

func (p *Provider) setLastErr(message string) {
	cleaned := truncateSummaryBytes(strings.TrimSpace(sanitizeSummary(message)), maxErrorSummaryByteCount)
	p.mu.Lock()
	p.lastErr = cleaned
	p.lastErrKind = lastErrOther
	p.mu.Unlock()
}

func (p *Provider) clearLastErr() {
	p.mu.Lock()
	p.lastErr = ""
	p.lastErrKind = lastErrNone
	p.mu.Unlock()
}

// setAuthErr 只替换空状态或已经过期的凭据错误，避免后台预热覆盖随后发生的模型/聊天错误。
func (p *Provider) setAuthErr(message string) {
	cleaned := truncateSummaryBytes(strings.TrimSpace(sanitizeSummary(message)), maxErrorSummaryByteCount)
	p.mu.Lock()
	if p.lastErrKind == lastErrNone || p.lastErrKind == lastErrAuth {
		p.lastErr = cleaned
		p.lastErrKind = lastErrAuth
	}
	p.mu.Unlock()
}

// clearAuthErr 仅在最近错误来自凭据读取时清除；其它操作的错误由该操作自己的成功结果清除。
func (p *Provider) clearAuthErr() {
	p.mu.Lock()
	if p.lastErrKind == lastErrAuth {
		p.lastErr = ""
		p.lastErrKind = lastErrNone
	}
	p.mu.Unlock()
}

func (p *Provider) logWarn(message string, err error) {
	if err == nil {
		return
	}
	logger := p.logger
	if logger == nil {
		logger = slog.Default()
	}
	safe := truncateSummaryBytes(strings.TrimSpace(sanitizeSummary(err.Error())), maxErrorSummaryByteCount)
	logger.Warn(message, "err", safe)
}

// Status 只读进程内内存态：不读盘、不发网络、不启动 Electron。
func (p *Provider) Status(ctx context.Context) core.Status {
	authFile, electronBin, lastErr := p.statusSnapshot()
	authFile, electronBin = p.observedPaths(authFile, electronBin)
	lastErr = truncateSummaryBytes(strings.TrimSpace(sanitizeSummary(lastErr)), maxErrorSummaryByteCount)
	details := []core.Detail{
		{Label: "凭据文件", Value: authFile},
		{Label: "Electron", Value: electronBin},
	}
	if p.auth == nil {
		return core.Status{State: core.StateNeedsLogin, Message: lastErr, Details: details}
	}
	p.auth.mu.Lock()
	a := p.auth.cache
	p.auth.mu.Unlock()
	if a == nil {
		return core.Status{State: core.StateNeedsLogin, Message: lastErr, Details: details}
	}
	details = append(details, core.Detail{Label: "格式", Value: formatOf(a.Encrypted)})
	expired := a.ExpiresAt > 0 && time.Now().UnixMilli() >= a.ExpiresAt
	if (a.AccessToken == "" && a.RefreshToken == "") || (expired && a.RefreshToken == "") {
		message := lastErr
		if message == "" {
			message = "WorkBuddy login credentials have expired; log in again"
		}
		return core.Status{State: core.StateNeedsLogin, Message: message, Details: details}
	}
	return core.Status{
		State:   core.StateReady,
		Account: maskUID(a.UID),
		Message: lastErr,
		Details: details,
	}
}

func maskUID(uid string) string {
	if uid == "" {
		return ""
	}
	runes := []rune(uid)
	switch {
	case len(runes) <= 4:
		return "****"
	case len(runes) <= 6:
		return string(runes[:1]) + "****" + string(runes[len(runes)-1:])
	default:
		return string(runes[:3]) + "****" + string(runes[len(runes)-3:])
	}
}

func formatOf(enc bool) string {
	if enc {
		return "encrypted"
	}
	return "plaintext"
}

// Warm 在后台读取并缓存 WorkBuddy 凭据，让只读的 Status 不必等到第一次模型请求才初始化。
func (p *Provider) Warm(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.auth == nil {
		err := errors.New("WorkBuddy credential store is not initialized")
		p.setAuthErr(err.Error())
		return err
	}
	if _, err := p.auth.Load(ctx); err != nil {
		p.setAuthErr(err.Error())
		return err
	}
	p.clearAuthErr()
	return nil
}

// Models 返回当前可用模型目录；凭据加载失败仍返回缓存或内置快照，并把错误记录到内存状态。
func (p *Provider) Models(ctx context.Context) (core.Catalog, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var a *Auth
	if p.auth == nil {
		p.setAuthErr("WorkBuddy credential store is not initialized")
	} else {
		loaded, err := p.auth.Load(ctx)
		if err != nil {
			p.setAuthErr(err.Error())
			a = nil
		} else {
			a = loaded
			p.clearLastErr()
		}
	}
	if p.catalog == nil {
		return fallbackCatalogAt(time.Now().UTC()), nil
	}
	appVersion, cliVersion := p.versionSnapshot()
	cat, err := p.catalog.Get(ctx, a, appVersion, cliVersion)
	if err != nil {
		p.setLastErr(err.Error())
	}
	return cat, err
}

func (p *Provider) refreshOnce(ctx context.Context) error {
	if p.auth == nil {
		return errors.New("WorkBuddy credential store is not initialized")
	}
	if _, err := p.auth.Load(ctx); err != nil {
		return err
	}
	next, err := p.auth.Refresh(ctx)
	if next == nil {
		if err == nil {
			err = errors.New("WorkBuddy token refresh returned no credentials")
		}
		return err
	}
	if err != nil {
		p.logWarn("WorkBuddy credential refresh persisted with an error; using refreshed credentials", err)
	}
	if p.catalog == nil {
		return errors.New("WorkBuddy catalog store is not initialized")
	}
	appVersion, cliVersion := p.versionSnapshot()
	_, err = p.catalog.refresh(ctx, next, appVersion, cliVersion)
	return err
}

func (p *Provider) runRefresh(flight *providerRefreshFlight, caller context.Context) {
	// 调用方断开（如前端取消）不终止已在进行的 token 轮换；Close 会取消本实例生命周期，
	// 使退休实例的后台刷新尽快结束、不再写缓存或更新状态。未初始化生命周期的测试/旧构造
	// 仍保留原来的 WithoutCancel 语义。
	base := context.WithoutCancel(caller)
	if p.lifecycleCtx != nil {
		base = p.lifecycleCtx
	}
	ctx, cancel := context.WithTimeout(base, 15*time.Second)
	defer cancel()
	err := p.refreshOnce(ctx)
	// 关闭后不再改写 lastErr：后台刷新属于已退休实例，其错误不应出现在新实例或界面状态里。
	if !p.isClosed() {
		if err != nil {
			p.setLastErr(err.Error())
		} else {
			p.clearLastErr()
		}
	}
	p.refreshMu.Lock()
	flight.err = err
	if p.refreshFlight == flight {
		p.refreshFlight = nil
	}
	close(flight.done)
	p.refreshMu.Unlock()
}

// Refresh 刷新凭据并强制重拉模型目录，供 UI 按钮调用；并发调用共享同一个进行中的刷新，超时 15s。
func (p *Provider) Refresh(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.isClosed() {
		return &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.refreshMu.Lock()
	if flight := p.refreshFlight; flight != nil {
		p.refreshMu.Unlock()
		select {
		case <-flight.done:
			return flight.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	flight := &providerRefreshFlight{done: make(chan struct{})}
	p.refreshFlight = flight
	p.refreshMu.Unlock()

	go p.runRefresh(flight, ctx)
	select {
	case <-flight.done:
		return flight.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Diagnose 只读展示内存中已缓存的诊断信息，不启动 Electron、不请求上游、不包含 token。
func (p *Provider) Diagnose(ctx context.Context) []core.Detail {
	authFile, electronBin, lastErr := p.statusSnapshot()
	authFile, electronBin = p.observedPaths(authFile, electronBin)
	out := []core.Detail{
		{Label: "凭据文件", Value: authFile},
		{Label: "Electron", Value: electronBin},
	}
	if p.auth != nil {
		p.auth.mu.Lock()
		a := p.auth.cache
		p.auth.mu.Unlock()
		if a != nil {
			out = append(out, core.Detail{Label: "格式", Value: formatOf(a.Encrypted)})
		}
	}
	if p.catalog != nil {
		if source := p.catalog.cachedSource(); source != "" {
			out = append(out, core.Detail{Label: "目录来源", Value: source})
		}
	}
	if lastErr != "" {
		out = append(out, core.Detail{
			Label: "最近错误",
			Value: truncateSummaryBytes(strings.TrimSpace(sanitizeSummary(lastErr)), maxErrorSummaryByteCount),
		})
	}
	return out
}

// ConfigFields 返回 UI 可编辑的 WorkBuddy 配置字段。
func (p *Provider) ConfigFields() []core.ConfigField {
	return []core.ConfigField{
		{Name: "authFile", Label: "凭据文件", Type: "string", Hint: "留空自动探测"},
		{Name: "electronBin", Label: "Electron 可执行文件", Type: "string", Hint: "留空自动探测"},
	}
}

// GetConfig 返回当前可编辑的 WorkBuddy 配置。
func (p *Provider) GetConfig() json.RawMessage {
	p.mu.RLock()
	authFile, electronBin := p.authFile, p.electronBin
	p.mu.RUnlock()
	b, _ := json.Marshal(map[string]string{"authFile": authFile, "electronBin": electronBin})
	return b
}

// SetConfig 原子更新 authFile/electronBin，并通过 AuthStore.setConfig 同步凭据状态。
func (p *Provider) SetConfig(ctx context.Context, raw json.RawMessage) error {
	cfg, err := parseProviderConfig(raw, p.logger)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.auth != nil {
		p.auth.setConfig(cfg.AuthFile, cfg.ElectronBin)
	}
	p.authFile, p.electronBin = cfg.AuthFile, cfg.ElectronBin
	p.mu.Unlock()
	return nil
}

// Close 幂等取消并等待 Provider 的在途 Electron 密钥查询与后台刷新，供运行时关闭和测试清理使用。
func (p *Provider) Close() error {
	p.mu.Lock()
	p.closed = true
	cancel := p.lifecycleCancel
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if p.auth != nil {
		// 关闭凭据 store：取消在途 token 刷新，并拒绝之后提交（避免退休实例写 auth-cache）。
		p.auth.Close()
	}
	if p.locator != nil {
		p.locator.Close()
	}
	return nil
}

var _ core.Provider = (*Provider)(nil)
var _ core.Refresher = (*Provider)(nil)
var _ core.Diagnoser = (*Provider)(nil)
var _ core.Configurable = (*Provider)(nil)
