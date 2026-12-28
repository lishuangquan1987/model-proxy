// Package provideradmin 管理配置声明型 Provider 的界面化新增、编辑和删除。
// 它同时把变更原子写入主配置，并即时替换 gateway.Service 中的运行时实例。
package provideradmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

const maskedAPIKey = "****"

// providerRetireGrace 是旧实例退出路由表后的在途请求宽限期；测试可缩短以便验证。
var providerRetireGrace = 10 * time.Second

// ModelSpec 是界面管理的一个上游模型声明；字段与 compatible 的 config.models 对齐。
type ModelSpec struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxOutput     int      `json:"maxOutput,omitempty"`
	Images        bool     `json:"images,omitempty"`
	Tools         *bool    `json:"tools,omitempty"`
	Reasoning     bool     `json:"reasoning,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
}

// Config 是配置声明型 Provider 的上游配置。APIKey 在读取响应中固定脱敏为 "****"。
type Config struct {
	BaseURL string      `json:"baseURL"`
	APIKey  string      `json:"apiKey,omitempty"`
	Auth    string      `json:"auth,omitempty"`
	Models  []ModelSpec `json:"models"`
}

// Definition 是界面/管理 API 使用的 Provider 定义。Type 为 compatible Driver 的类型，
// 例如 openai-completions、anthropic-messages、responses。
type Definition struct {
	ID        string `json:"id,omitempty"`
	Type      string `json:"type"`
	Enabled   bool   `json:"enabled"`
	Config    Config `json:"config"`
	HasAPIKey bool   `json:"hasApiKey"`
}

// Manager 持有内置 Provider 实例与动态实例的快照；每次变更后整体替换 Service 的实例表。
type Manager struct {
	mu         sync.Mutex
	cfg        *gateway.ConfigStore
	svc        *gateway.Service
	client     *http.Client
	dataDir    string
	builtinIDs map[string]struct{}
	drivers    map[string]providers.Driver
	providers  map[string]core.Provider
}

// NewManager 构造管理器。initial 是启动时已装配的 Provider（含内置与已有动态实例）。
func NewManager(cfg *gateway.ConfigStore, svc *gateway.Service, client *http.Client, dataDir string,
	builtinIDs map[string]struct{}, drivers map[string]providers.Driver,
	initial map[string]core.Provider) *Manager {
	base := make(map[string]struct{}, len(builtinIDs))
	for id := range builtinIDs {
		base[id] = struct{}{}
	}
	ds := make(map[string]providers.Driver, len(drivers))
	for typ, driver := range drivers {
		ds[typ] = driver
	}
	provs := make(map[string]core.Provider, len(initial))
	for id, p := range initial {
		provs[id] = p
	}
	return &Manager{
		cfg: cfg, svc: svc, client: client, dataDir: dataDir,
		builtinIDs: base, drivers: ds, providers: provs,
	}
}

// DynamicIDs 返回主配置中所有配置声明型实例 ID（按字典序）。
func (m *Manager) DynamicIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dynamicIDsLocked()
}

func (m *Manager) dynamicIDsLocked() []string {
	cfg := m.cfg.Get()
	out := make([]string, 0)
	for id, raw := range cfg.Providers {
		if _, builtin := m.builtinIDs[id]; builtin {
			continue
		}
		if _, ok, err := providers.DecodeDefinition(raw); err == nil && ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// IsCustom reports whether id is a currently configured dynamic provider.
func (m *Manager) IsCustom(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isCustomLocked(id)
}

func (m *Manager) isCustomLocked(id string) bool {
	if _, builtin := m.builtinIDs[id]; builtin {
		return false
	}
	raw, ok := m.cfg.Get().Providers[id]
	if !ok {
		return false
	}
	_, dynamic, err := providers.DecodeDefinition(raw)
	return err == nil && dynamic
}

// Snapshot 返回当前运行时 Provider 表副本，供退出时统一关闭（含启动后新增的实例）。
func (m *Manager) Snapshot() map[string]core.Provider {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]core.Provider, len(m.providers))
	for id, p := range m.providers {
		out[id] = p
	}
	return out
}

// Definition 返回脱敏的 Provider 定义，供编辑表单回填。
func (m *Manager) Definition(id string) (Definition, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.cfg.Get().Providers[id]
	if !ok {
		return Definition{}, &core.Error{Code: core.CodeNotFound, Message: "provider not found: " + id}
	}
	if _, builtin := m.builtinIDs[id]; builtin {
		return Definition{}, &core.Error{Code: core.CodeUnsupported, Message: "内置 Provider 不支持在此编辑: " + id}
	}
	def, ok, err := decodeStoredDefinition(id, raw)
	if err != nil {
		return Definition{}, err
	}
	if !ok {
		return Definition{}, &core.Error{Code: core.CodeNotFound, Message: "provider not found: " + id}
	}
	if def.Config.APIKey != "" {
		def.HasAPIKey = true
		def.Config.APIKey = maskedAPIKey
	}
	return def, nil
}

// Create 新增一个配置声明型实例；成功后即时进入数据面。
func (m *Manager) Create(ctx context.Context, def Definition) (string, error) {
	def = normalizeDefinition(def)
	if err := m.validateShape(def, true); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cfgNow := m.cfg.Get()
	if _, exists := cfgNow.Providers[def.ID]; exists {
		return "", &core.Error{Code: core.CodeInvalidRequest, Message: "Provider ID 已存在: " + def.ID}
	}
	def.Config.APIKey = createAPIKey(def.Config.APIKey)
	raw, err := encodeDefinition(def, nil)
	if err != nil {
		return "", err
	}
	p, err := m.buildAndValidate(ctx, def, raw)
	if err != nil {
		return "", err
	}
	if err := m.cfg.Update(func(c *gateway.Config) error {
		if _, exists := c.Providers[def.ID]; exists {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "Provider ID 已存在: " + def.ID}
		}
		c.Providers[def.ID] = raw
		return nil
	}); err != nil {
		_ = p.Close()
		return "", err
	}
	next := m.copyProvidersLocked()
	next[def.ID] = p
	m.providers = next
	m.svc.SetProviders(next)
	return def.ID, nil
}

// Update 原子保存并重建已有配置声明型实例；空白或 "****" 的 apiKey 保留原值，
// "__clear__" 表示清空。内置 Provider 不允许通过本接口编辑。
func (m *Manager) Update(ctx context.Context, id string, def Definition) error {
	id = strings.TrimSpace(id)
	def.ID = id
	def = normalizeDefinition(def)
	if err := m.validateShape(def, false); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rawExisting, ok := m.cfg.Get().Providers[id]
	if !ok {
		return &core.Error{Code: core.CodeNotFound, Message: "provider not found: " + id}
	}
	if _, builtin := m.builtinIDs[id]; builtin {
		return &core.Error{Code: core.CodeUnsupported, Message: "内置 Provider 不支持在此编辑: " + id}
	}
	existingDef, ok, err := decodeStoredDefinition(id, rawExisting)
	if err != nil {
		return err
	}
	if !ok {
		return &core.Error{Code: core.CodeNotFound, Message: "provider not found: " + id}
	}
	def.Config.APIKey = updateAPIKey(existingDef.Config.APIKey, def.Config.APIKey)
	raw, err := encodeDefinition(def, rawExisting)
	if err != nil {
		return err
	}
	p, err := m.buildAndValidate(ctx, def, raw)
	if err != nil {
		return err
	}
	if err := m.cfg.Update(func(c *gateway.Config) error {
		if _, exists := c.Providers[id]; !exists {
			return &core.Error{Code: core.CodeNotFound, Message: "provider not found: " + id}
		}
		c.Providers[id] = raw
		return nil
	}); err != nil {
		_ = p.Close()
		return err
	}
	next := m.copyProvidersLocked()
	old := next[id]
	next[id] = p
	m.providers = next
	m.svc.SetProviders(next)
	if old != nil && old != p {
		retireProvider(id, old)
	}
	return nil
}

// retireProvider 在宽限期后关闭旧实例：路由已切换到新实例，但已取得旧实例或其型号目录的
// 在途请求仍可完成，不必在替换瞬间撞到 provider closed。
func retireProvider(id string, old core.Provider) {
	time.AfterFunc(providerRetireGrace, func() {
		if err := old.Close(); err != nil {
			slog.Warn("close retired provider", "provider", id, "err", err)
		}
	})
}

// Delete 删除配置声明型实例及其模型策略；内置 Provider 返回 unsupported。
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.cfg.Get().Providers[id]; !exists {
		return &core.Error{Code: core.CodeNotFound, Message: "provider not found: " + id}
	}
	if _, builtin := m.builtinIDs[id]; builtin {
		return &core.Error{Code: core.CodeUnsupported, Message: "内置 Provider 不支持删除: " + id}
	}
	if !m.isCustomLocked(id) {
		return &core.Error{Code: core.CodeNotFound, Message: "provider not found: " + id}
	}
	if err := m.cfg.Update(func(c *gateway.Config) error {
		delete(c.Providers, id)
		delete(c.Models, id)
		return nil
	}); err != nil {
		return err
	}
	next := m.copyProvidersLocked()
	old := next[id]
	delete(next, id)
	m.providers = next
	m.svc.SetProviders(next)
	if old != nil {
		retireProvider(id, old)
	}
	return nil
}

func normalizeDefinition(def Definition) Definition {
	def.ID = strings.TrimSpace(def.ID)
	def.Type = strings.TrimSpace(def.Type)
	def.Config.BaseURL = strings.TrimSpace(def.Config.BaseURL)
	def.Config.APIKey = strings.TrimSpace(def.Config.APIKey)
	def.Config.Auth = strings.TrimSpace(def.Config.Auth)
	for i := range def.Config.Models {
		m := &def.Config.Models[i]
		m.ID = strings.TrimSpace(m.ID)
		m.Name = strings.TrimSpace(m.Name)
		efforts := make([]string, 0, len(m.Efforts))
		for _, e := range m.Efforts {
			if e = strings.TrimSpace(e); e != "" {
				efforts = append(efforts, e)
			}
		}
		m.Efforts = efforts
	}
	return def
}

func (m *Manager) validateShape(def Definition, creating bool) error {
	if creating {
		if !providers.ValidInstanceID(def.ID) {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "Provider ID 只能包含字母、数字、点、下划线和连字符，且以字母或数字开头（最长 63 字符）"}
		}
		if m.isBuiltinFold(def.ID) {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "Provider ID 与内置 Provider 冲突: " + def.ID}
		}
		if providers.ReservedInstanceID(def.ID) {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "Provider ID 是保留路径: " + def.ID}
		}
	} else {
		if providers.ReservedInstanceID(def.ID) {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "Provider ID 是保留路径: " + def.ID}
		}
	}
	if _, ok := m.drivers[def.Type]; !ok {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "不支持的上游协议类型: " + def.Type}
	}
	if def.Config.BaseURL == "" {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "上游 URL 不能为空"}
	}
	if !gateway.ValidAPIKey(def.Config.APIKey) {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "上游 API Key 不能包含空白或控制字符"}
	}
	if len(def.Config.Models) == 0 {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "至少需要添加一个模型"}
	}
	return nil
}

// isBuiltinFold 判断 id 是否与内置 Provider 仅大小写不同；Windows 文件系统与用户直觉下
// 这类近重复 ID 会造成路由混淆（如 WorkBuddy 与 workbuddy）。
func (m *Manager) isBuiltinFold(id string) bool {
	if _, ok := m.builtinIDs[id]; ok {
		return true
	}
	for builtin := range m.builtinIDs {
		if strings.EqualFold(builtin, id) {
			return true
		}
	}
	return false
}

func createAPIKey(key string) string {
	if key == maskedAPIKey || key == "__clear__" {
		return ""
	}
	return key
}

func updateAPIKey(existing, incoming string) string {
	switch incoming {
	case "", maskedAPIKey:
		return existing
	case "__clear__":
		return ""
	default:
		return incoming
	}
}

func decodeStoredDefinition(id string, raw json.RawMessage) (Definition, bool, error) {
	top, configRaw, ok, err := splitStoredDefinition(raw)
	if err != nil || !ok {
		return Definition{}, ok, err
	}
	typeRaw, okType, err := foldTopField(top, "type")
	if err != nil {
		return Definition{}, false, err
	}
	if !okType {
		return Definition{}, false, nil
	}
	var typ string
	if err := json.Unmarshal(typeRaw, &typ); err != nil {
		return Definition{}, false, nil
	}
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return Definition{}, false, nil
	}
	var cfg Config
	if err := json.Unmarshal(configRaw, &cfg); err != nil {
		return Definition{}, false, &core.Error{Code: core.CodeInvalidRequest, Message: "Provider config 无法解析: " + err.Error()}
	}
	return Definition{
		ID:      id,
		Type:    typ,
		Enabled: gateway.CommonOf(raw).Enabled,
		Config:  cfg,
	}, true, nil
}

func splitStoredDefinition(raw json.RawMessage) (map[string]json.RawMessage, json.RawMessage, bool, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return nil, nil, false, nil
	}
	typeRaw, okType, err := foldTopField(top, "type")
	if err != nil {
		return nil, nil, false, err
	}
	if !okType {
		return nil, nil, false, nil
	}
	configRaw, okCfg, err := foldTopField(top, "config")
	if err != nil {
		return nil, nil, false, err
	}
	if !okCfg {
		configRaw = json.RawMessage(`{}`)
	}
	if len(strings.TrimSpace(string(typeRaw))) == 0 || string(typeRaw) == "null" {
		return nil, nil, false, nil
	}
	var typ string
	if err := json.Unmarshal(typeRaw, &typ); err != nil || strings.TrimSpace(typ) == "" {
		return nil, nil, false, nil
	}
	if len(configRaw) == 0 || string(configRaw) == "null" {
		configRaw = json.RawMessage(`{}`)
	}
	return top, configRaw, true, nil
}

// foldTopField 按大小写不敏感取顶层字段；精确小写键优先，多个大小写变体同时存在时返回歧义错误。
func foldTopField(top map[string]json.RawMessage, name string) (json.RawMessage, bool, error) {
	if value, ok := top[name]; ok {
		return value, true, nil
	}
	var foundKey string
	var foundValue json.RawMessage
	for key, value := range top {
		if !strings.EqualFold(key, name) {
			continue
		}
		if foundKey != "" {
			return nil, false, fmt.Errorf("ambiguous case-variant keys %q and %q", foundKey, key)
		}
		foundKey = key
		foundValue = value
	}
	if foundKey == "" {
		return nil, false, nil
	}
	return foundValue, true, nil
}

func encodeDefinition(def Definition, existing json.RawMessage) (json.RawMessage, error) {
	top := make(map[string]json.RawMessage)
	cfgMap := make(map[string]json.RawMessage)
	var oldModelsRaw json.RawMessage
	if len(existing) > 0 {
		if oldTop, oldCfg, ok, _ := splitStoredDefinition(existing); ok {
			top = oldTop
			// JSON 字段匹配不区分大小写；写回已知字段前移除同名大小写变体，避免同一份
			// 配置里同时留下旧值与新值，重启后随机命中旧值。
			for key := range top {
				switch strings.ToLower(key) {
				case "type", "config", "enabled":
					delete(top, key)
				}
			}
			if err := json.Unmarshal(oldCfg, &cfgMap); err != nil {
				cfgMap = make(map[string]json.RawMessage)
			}
			// 已知字段写回前清理同名大小写变体；models 的旧值用于按模型 id 保留扩展字段，
			// 需要确定性选择：精确小写键优先，否则取排序后的第一个大小写变体。
			modelKeys := make([]string, 0, 2)
			for key := range cfgMap {
				switch strings.ToLower(key) {
				case "baseurl", "apikey", "auth":
					delete(cfgMap, key)
				case "models":
					modelKeys = append(modelKeys, key)
				}
			}
			if len(modelKeys) > 0 {
				sort.Strings(modelKeys)
				chosen := modelKeys[0]
				for _, key := range modelKeys {
					if key == "models" {
						chosen = key
						break
					}
				}
				oldModelsRaw = cfgMap[chosen]
				for _, key := range modelKeys {
					delete(cfgMap, key)
				}
			}
		}
	}
	configBytes, err := json.Marshal(def.Config)
	if err != nil {
		return nil, err
	}
	var configFields map[string]json.RawMessage
	if err := json.Unmarshal(configBytes, &configFields); err != nil {
		return nil, err
	}
	for k, v := range configFields {
		cfgMap[k] = v
	}
	if def.Config.APIKey == "" {
		delete(cfgMap, "apiKey")
	}
	if def.Config.Auth == "" {
		delete(cfgMap, "auth")
	}
	if len(oldModelsRaw) > 0 && cfgMap["models"] != nil {
		if merged, err := mergeModelExtras(cfgMap["models"], oldModelsRaw); err == nil {
			cfgMap["models"] = merged
		}
	}
	configRaw, err := json.Marshal(cfgMap)
	if err != nil {
		return nil, err
	}
	top["enabled"] = json.RawMessage(strconv.FormatBool(def.Enabled))
	typeRaw, err := json.Marshal(def.Type)
	if err != nil {
		return nil, err
	}
	top["type"] = typeRaw
	top["config"] = configRaw
	return json.Marshal(top)
}

// mergeModelExtras 保留旧 models[] 元素上未被 ModelSpec 建模的扩展字段（按模型 id 匹配）。
// 新值里的已知字段保持管理 API 写回的规范值；旧元素上的未知扩展字段按其原键名保留，
// 与任何新键仅大小写冲突的未知字段不保留，避免出现看似重复的字段。
func mergeModelExtras(newModels, oldModels json.RawMessage) (json.RawMessage, error) {
	var newList, oldList []map[string]json.RawMessage
	if err := json.Unmarshal(newModels, &newList); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(oldModels, &oldList); err != nil {
		return nil, err
	}
	oldByID := make(map[string]map[string]json.RawMessage, len(oldList))
	for _, m := range oldList {
		// 旧模型对象可能是手工写的（键名不区分大小写，如 {"ID":"m1"}），按大小写不敏感取
		// id，否则会找不到旧模型而丢失其扩展字段。精确 id 优先，其余变体按排序取第一个。
		rawID, ok := m["id"]
		if !ok {
			var idKeys []string
			for key := range m {
				if strings.EqualFold(key, "id") {
					idKeys = append(idKeys, key)
				}
			}
			if len(idKeys) == 0 {
				continue
			}
			sort.Strings(idKeys)
			rawID = m[idKeys[0]]
		}
		var id string
		if err := json.Unmarshal(rawID, &id); err != nil {
			continue
		}
		if id != "" {
			oldByID[id] = m
		}
	}
	known := map[string]struct{}{
		"id": {}, "name": {}, "contextwindow": {}, "maxoutput": {},
		"images": {}, "tools": {}, "reasoning": {}, "efforts": {},
	}
	for i := range newList {
		var id string
		if rawID, ok := newList[i]["id"]; ok {
			_ = json.Unmarshal(rawID, &id)
		}
		old, ok := oldByID[id]
		if !ok {
			continue
		}
		for key, value := range old {
			if _, isKnown := known[strings.ToLower(key)]; isKnown {
				continue
			}
			conflict := false
			for existing := range newList[i] {
				if strings.EqualFold(existing, key) {
					conflict = true
					break
				}
			}
			if conflict {
				continue
			}
			newList[i][key] = value
		}
	}
	return json.Marshal(newList)
}

func (m *Manager) buildAndValidate(ctx context.Context, def Definition, raw json.RawMessage) (core.Provider, error) {
	driver, ok := m.drivers[def.Type]
	if !ok {
		return nil, &core.Error{Code: core.CodeInvalidRequest, Message: "不支持的上游协议类型: " + def.Type}
	}
	_, configRaw, ok, _ := splitStoredDefinition(raw)
	if !ok {
		return nil, &core.Error{Code: core.CodeInvalidRequest, Message: "Provider 定义无效"}
	}
	staticRaw := append(json.RawMessage(nil), configRaw...)
	deps := providers.Deps{
		Logger:     slog.Default(),
		HTTPClient: m.client,
		DataDir:    filepath.Join(m.dataDir, "providers", def.ID),
		CurrentConfig: func() json.RawMessage {
			return append(json.RawMessage(nil), staticRaw...)
		},
	}
	p, err := driver.New(def.ID, deps, staticRaw)
	if err != nil {
		return nil, &core.Error{Code: core.CodeInvalidRequest, Message: "无法构造 Provider: " + err.Error()}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if _, err := p.Models(ctx); err != nil {
		_ = p.Close()
		message := err.Error()
		if ce := (*core.Error)(nil); errors.As(err, &ce) && ce != nil && ce.Message != "" {
			message = ce.Message
		}
		return nil, &core.Error{Code: core.CodeInvalidRequest, Message: "上游配置校验失败: " + message}
	}
	return p, nil
}

func (m *Manager) copyProvidersLocked() map[string]core.Provider {
	out := make(map[string]core.Provider, len(m.providers)+1)
	for id, p := range m.providers {
		out[id] = p
	}
	return out
}
