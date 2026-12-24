package workbuddy

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
)

//go:embed fallback.json
var fallbackJSON []byte

const (
	catalogCacheFileName     = "catalog.json"
	catalogMemoryTTL         = 10 * time.Minute
	catalogDiskTTL           = 24 * time.Hour
	catalogFetchTimeout      = 10 * time.Second
	catalogMaxResponseBytes  = 16 << 20
	workbuddyDefaultBaseURL  = "https://copilot.tencent.com"
	workbuddyDefaultAppVer   = "5.9.3"
	workbuddyDefaultCLIVer   = "2.165.0"
	maxErrorSummaryByteCount = 200
)

type rawModel struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	MaxInputTokens    int    `json:"maxInputTokens"`
	MaxOutputTokens   int    `json:"maxOutputTokens"`
	SupportsImages    bool   `json:"supportsImages"`
	Disabled          bool   `json:"disabled"`
	SupportsReasoning bool   `json:"supportsReasoning"`
	Reasoning         struct {
		SupportedEfforts []string `json:"supportedEfforts"`
	} `json:"reasoning"`
}

// CatalogStore 负责 WorkBuddy /v3/config 的实时拉取与内存/磁盘缓存。
type CatalogStore struct {
	mu         sync.Mutex // 仅保护短内存快照与最近来源；不在持锁时读盘或等待网络
	fetchOnce  sync.Once
	fetchGate  chan struct{} // 零值可用的单槽信号量；等待时可由 ctx.Done 取消
	client     *http.Client
	baseURL    string
	cacheDir   string
	mem        *core.Catalog
	memAt      time.Time
	lastSource core.Source
	now        func() time.Time // 测试可注入；nil 使用 time.Now
}

func (c *CatalogStore) currentTime() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

func (c *CatalogStore) httpClient() *http.Client {
	if c.client != nil {
		return c.client
	}
	return http.DefaultClient
}

func catalogModelUsable(m rawModel) bool {
	return !m.Disabled && m.ID != "" && m.MaxInputTokens > 0 && m.MaxOutputTokens > 0
}

func modelFromRaw(m rawModel) core.Model {
	return core.Model{
		ID:            m.ID,
		Name:          m.Name,
		ContextWindow: m.MaxInputTokens,
		MaxOutput:     m.MaxOutputTokens,
		Capabilities: core.ModelCapabilities{
			Images:    m.SupportsImages,
			Tools:     true,
			Reasoning: m.SupportsReasoning,
			Efforts:   append([]string(nil), m.Reasoning.SupportedEfforts...),
		},
	}
}

func parseCatalog(b []byte) ([]core.Model, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(b, &root); err != nil {
		return nil, fmt.Errorf("parse WorkBuddy catalog: %w", err)
	}
	if root == nil {
		return nil, fmt.Errorf("parse WorkBuddy catalog: expected a JSON object")
	}
	data := root
	if raw, ok := root["data"]; ok {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(raw, &nested); err == nil && nested != nil {
			data = nested
		}
	}

	modelsRaw, ok := data["models"]
	if !ok {
		modelsRaw = json.RawMessage("[]")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(modelsRaw, &rows); err != nil {
		return nil, fmt.Errorf("parse WorkBuddy catalog models: %w", err)
	}

	hasWhitelist := false
	var whitelist []string
	if raw, ok := data["agents"]; ok {
		var agents []json.RawMessage
		if err := json.Unmarshal(raw, &agents); err != nil {
			return nil, fmt.Errorf("parse WorkBuddy catalog agents: %w", err)
		}
		for _, agentRaw := range agents {
			var agent struct {
				Name   string          `json:"name"`
				Models json.RawMessage `json:"models"`
			}
			if err := json.Unmarshal(agentRaw, &agent); err != nil || agent.Name != "cli" {
				continue
			}
			hasWhitelist = true
			if len(agent.Models) == 0 {
				continue
			}
			var ids []json.RawMessage
			if err := json.Unmarshal(agent.Models, &ids); err != nil {
				continue
			}
			for _, rawID := range ids {
				var id string
				if err := json.Unmarshal(rawID, &id); err == nil {
					whitelist = append(whitelist, id)
				}
			}
		}
	}

	byID := make(map[string]core.Model, len(rows))
	ordered := make([]core.Model, 0, len(rows))
	for _, row := range rows {
		var m rawModel
		if err := json.Unmarshal(row, &m); err != nil || !catalogModelUsable(m) {
			continue
		}
		if _, exists := byID[m.ID]; exists {
			continue
		}
		cm := modelFromRaw(m)
		byID[m.ID] = cm
		ordered = append(ordered, cm)
	}
	if !hasWhitelist {
		return ordered, nil
	}
	out := make([]core.Model, 0, len(whitelist))
	seen := make(map[string]bool, len(whitelist))
	for _, id := range whitelist {
		if seen[id] {
			continue
		}
		if m, ok := byID[id]; ok {
			out = append(out, m)
			seen[id] = true
		}
	}
	return out, nil
}

func fallbackCatalog() core.Catalog {
	return fallbackCatalogAt(time.Now().UTC())
}

func fallbackCatalogAt(now time.Time) core.Catalog {
	var doc struct {
		Models []rawModel `json:"models"`
	}
	_ = json.Unmarshal(fallbackJSON, &doc)
	cat := core.Catalog{Source: core.SourceFallback, FetchedAt: now.UTC()}
	for _, m := range doc.Models {
		if !catalogModelUsable(m) {
			continue
		}
		cat.Models = append(cat.Models, modelFromRaw(m))
	}
	return cat
}

func cloneCatalog(c core.Catalog) core.Catalog {
	out := c
	if c.Models == nil {
		return out
	}
	out.Models = make([]core.Model, len(c.Models))
	copy(out.Models, c.Models)
	for i := range out.Models {
		if out.Models[i].Capabilities.Efforts != nil {
			out.Models[i].Capabilities.Efforts = append([]string(nil), out.Models[i].Capabilities.Efforts...)
		}
	}
	return out
}

func (c *CatalogStore) cachedSource() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastSource != "" {
		return string(c.lastSource)
	}
	if c.mem == nil {
		return ""
	}
	return string(c.mem.Source)
}

func (c *CatalogStore) freshMemory(now time.Time) (core.Catalog, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mem != nil && len(c.mem.Models) > 0 && now.Sub(c.memAt) < catalogMemoryTTL {
		c.lastSource = c.mem.Source
		return cloneCatalog(*c.mem), true
	}
	return core.Catalog{}, false
}

func (c *CatalogStore) publishMemory(cat core.Catalog, now time.Time) {
	c.mu.Lock()
	c.mem = &cat
	c.memAt = now
	c.lastSource = cat.Source
	c.mu.Unlock()
}

func (c *CatalogStore) acquireFetch(ctx context.Context) error {
	c.fetchOnce.Do(func() { c.fetchGate = make(chan struct{}, 1) })
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case c.fetchGate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *CatalogStore) releaseFetch() {
	<-c.fetchGate
}

func (c *CatalogStore) returnStaleOrFallback(stale *core.Catalog, now time.Time) core.Catalog {
	c.mu.Lock()
	defer c.mu.Unlock()
	if stale != nil && len(stale.Models) > 0 {
		cached := cloneCatalog(*stale)
		cached.Source = core.SourceCache
		c.mem = &cached
		c.memAt = now
		c.lastSource = core.SourceCache
		return cloneCatalog(cached)
	}
	c.lastSource = core.SourceFallback
	return fallbackCatalogAt(now)
}

func newerStaleCatalog(disk, mem *core.Catalog) *core.Catalog {
	var best *core.Catalog
	if mem != nil && len(mem.Models) > 0 {
		cached := cloneCatalog(*mem)
		cached.Source = core.SourceCache
		best = &cached
	}
	if disk != nil && len(disk.Models) > 0 && (best == nil || disk.FetchedAt.After(best.FetchedAt)) {
		cached := cloneCatalog(*disk)
		cached.Source = core.SourceCache
		best = &cached
	}
	return best
}

// Get 返回 WorkBuddy 模型目录；优先 10 分钟内存缓存和 24 小时磁盘缓存，拉取失败时回退到
// 最近一份合法缓存，仍不可用则返回内置离线快照。
func (c *CatalogStore) Get(ctx context.Context, a *Auth, appVersion, cliVersion string) (core.Catalog, error) {
	return c.get(ctx, a, appVersion, cliVersion, false)
}

func (c *CatalogStore) refresh(ctx context.Context, a *Auth, appVersion, cliVersion string) (core.Catalog, error) {
	return c.get(ctx, a, appVersion, cliVersion, true)
}

func (c *CatalogStore) get(ctx context.Context, a *Auth, appVersion, cliVersion string, force bool) (core.Catalog, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := c.currentTime()
	if !force {
		if cat, ok := c.freshMemory(now); ok {
			return cat, nil
		}
	}
	if err := c.acquireFetch(ctx); err != nil {
		return core.Catalog{}, err
	}
	defer c.releaseFetch()
	if err := ctx.Err(); err != nil {
		return core.Catalog{}, err
	}
	now = c.currentTime()
	if !force {
		// 等锁期间可能已有另一个调用发布了新缓存，避免重复拉取。
		if cat, ok := c.freshMemory(now); ok {
			return cat, nil
		}
	}

	var diskCatalog *core.Catalog
	if c.cacheDir != "" {
		path := pathOf(c.cacheDir)
		if b, err := os.ReadFile(path); err == nil {
			if models, parseErr := parseCatalog(b); parseErr == nil && len(models) > 0 {
				if st, statErr := os.Stat(path); statErr == nil {
					cat := core.Catalog{Models: models, Source: core.SourceCache, FetchedAt: st.ModTime().UTC()}
					diskCatalog = &cat
					if !force && now.Sub(cat.FetchedAt) < catalogDiskTTL {
						c.publishMemory(cat, now)
						return cloneCatalog(cat), nil
					}
				}
			}
		}
	}

	var memSnapshot *core.Catalog
	c.mu.Lock()
	if c.mem != nil && len(c.mem.Models) > 0 {
		snapshot := cloneCatalog(*c.mem)
		memSnapshot = &snapshot
	}
	c.mu.Unlock()
	stale := newerStaleCatalog(diskCatalog, memSnapshot)
	fallback := func() core.Catalog {
		return c.returnStaleOrFallback(stale, now)
	}
	if a == nil || a.AccessToken == "" {
		return fallback(), nil
	}

	base := c.baseURL
	if base == "" {
		base = workbuddyDefaultBaseURL
	}
	fetchCtx, cancel := context.WithTimeout(ctx, catalogFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, strings.TrimRight(base, "/")+"/v3/config", nil)
	if err != nil {
		return fallback(), nil
	}
	setCommonHeaders(req, a, appVersion, cliVersion, catalogUserAgent(cliVersion))
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fallback(), nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fallback(), nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, catalogMaxResponseBytes))
	if err != nil {
		return fallback(), nil
	}
	models, err := parseCatalog(b)
	if err != nil || len(models) == 0 {
		return fallback(), nil
	}

	cat := core.Catalog{Models: models, Source: core.SourceLive, FetchedAt: now}
	c.publishMemory(cat, now)
	if c.cacheDir != "" {
		// 目录是缓存不是凭据；写盘失败不能影响本次成功返回，也不能阻止内存缓存生效。
		_ = writeCatalogCache(c.cacheDir, b)
	}
	return cloneCatalog(cat), nil
}

func pathOf(dir string) string {
	return filepath.Join(dir, catalogCacheFileName)
}

func writeCatalogCache(dir string, b []byte) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	if err := secureCacheDirectory(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "catalog-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := secureCacheFile(tmpName); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, pathOf(dir)); err != nil {
		return err
	}
	cleanup = false
	return nil
}
