// Package gateway 实现数据面的 provider 编排、模型策略、预检与用量入账。
package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/lishuangquan/model-proxy/internal/usage"
)

// ServerConfig 是监听地址、访问令牌与优雅退出配置。
type ServerConfig struct {
	Host            string `json:"host"`
	Port            int    `json:"port"`
	APIKey          string `json:"apiKey"`
	ShutdownGraceMs int    `json:"shutdownGraceMs"`
}

// UsageConfig 是本地用量统计配置。
type UsageConfig struct {
	Enabled       bool `json:"enabled"`
	RetentionDays int  `json:"retentionDays"`
	DebugDetails  bool `json:"debugDetails"`
}

// UIConfig 是桌面界面配置。
type UIConfig struct {
	Theme            string `json:"theme"`
	AutoCheckUpdates bool   `json:"autoCheckUpdates"`
}

// ProviderCommon 是所有 provider 共享的配置字段。
type ProviderCommon struct {
	Enabled   bool   `json:"enabled"`
	Port      int    `json:"port"`
	APIKey    string `json:"apiKey,omitempty"`
	Candidate string `json:"candidate,omitempty"`
}

// Config 是主配置文件的完整结构；Providers 的值保留为原始 JSON 交给各 provider 解析。
type Config struct {
	SchemaVersion int                        `json:"schemaVersion"`
	Server        ServerConfig               `json:"server"`
	Usage         UsageConfig                `json:"usage"`
	UI            UIConfig                   `json:"ui"`
	Providers     map[string]json.RawMessage `json:"providers"`
	Models        map[string]ModelPolicy     `json:"models"`
}

// ModelPolicy 是单个 provider 的模型黑名单与别名配置。
type ModelPolicy struct {
	Disabled []string          `json:"disabled"`
	Aliases  map[string]string `json:"aliases"`
}

const defaultEnabledProviderConfig = `{"enabled":true}`

// DefaultConfig 返回新用户可直接使用的默认配置。
func DefaultConfig() Config {
	return Config{
		SchemaVersion: 1,
		Server:        ServerConfig{Host: "0.0.0.0", Port: 5678, ShutdownGraceMs: 10000},
		Usage:         UsageConfig{Enabled: true, RetentionDays: 90},
		UI:            UIConfig{Theme: "system", AutoCheckUpdates: true},
		Providers: map[string]json.RawMessage{
			"workbuddy":   json.RawMessage(defaultEnabledProviderConfig),
			"dsh":         json.RawMessage(defaultEnabledProviderConfig),
			"claude-code": json.RawMessage(defaultEnabledProviderConfig),
			"codex":       json.RawMessage(defaultEnabledProviderConfig),
			"deepseek":    json.RawMessage(defaultEnabledProviderConfig),
			"qwen":        json.RawMessage(defaultEnabledProviderConfig),
			"opencode":    json.RawMessage(defaultEnabledProviderConfig),
		},
		Models: map[string]ModelPolicy{},
	}
}

// ConfigStore 以进程内互斥锁串行化配置读写，并保证磁盘原子替换成功后才切换内存态。
type ConfigStore struct {
	mu   sync.Mutex
	path string
	cfg  Config
}

// LoadConfig 读取 dataDir/config.json；文件不存在时使用默认配置，解析与读取错误会返回。
func LoadConfig(dataDir string) (*ConfigStore, error) {
	path := filepath.Join(dataDir, "config.json")
	cfg := DefaultConfig()
	b, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	} else if err := applyConfigJSON(&cfg, b); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", filepath.Base(path), err)
	}
	canonicalizeConfig(&cfg)
	if err := validateModelPolicies(&cfg); err != nil {
		return nil, fmt.Errorf("validate config %s: %w", filepath.Base(path), err)
	}
	return &ConfigStore{path: path, cfg: cfg}, nil
}

func applyConfigJSON(cfg *Config, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("config must be a JSON object")
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return err
	}
	warnUnknownConfigFields(data)
	return nil
}

func mergeJSONObjects(defaultRaw, userRaw json.RawMessage) (json.RawMessage, bool) {
	var defaults, user map[string]json.RawMessage
	if err := json.Unmarshal(defaultRaw, &defaults); err != nil || defaults == nil {
		return nil, false
	}
	if err := json.Unmarshal(userRaw, &user); err != nil || user == nil {
		return nil, false
	}
	for key, value := range user {
		defaults[key] = value
	}
	merged, err := json.Marshal(defaults)
	if err != nil {
		return nil, false
	}
	return merged, true
}

func warnUnknownConfigFields(data []byte) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return
	}
	warnUnknownMap("", top, "schemaVersion", "server", "usage", "ui", "providers", "models")
	if raw, ok := top["server"]; ok {
		warnUnknownObject("server", raw, "host", "port", "apiKey", "shutdownGraceMs")
	}
	if raw, ok := top["usage"]; ok {
		warnUnknownObject("usage", raw, "enabled", "retentionDays", "debugDetails")
	}
	if raw, ok := top["ui"]; ok {
		warnUnknownObject("ui", raw, "theme", "autoCheckUpdates")
	}
	if raw, ok := top["models"]; ok {
		var models map[string]json.RawMessage
		if json.Unmarshal(raw, &models) == nil {
			for id, policyRaw := range models {
				warnUnknownObject("models."+id, policyRaw, "disabled", "aliases")
			}
		}
	}
}

func warnUnknownObject(prefix string, raw json.RawMessage, allowed ...string) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return
	}
	warnUnknownMap(prefix, obj, allowed...)
}

func warnUnknownMap(prefix string, obj map[string]json.RawMessage, allowed ...string) {
	known := make(map[string]bool, len(allowed))
	for _, field := range allowed {
		known[field] = true
	}
	for field := range obj {
		if known[field] {
			continue
		}
		name := field
		if prefix != "" {
			name = prefix + "." + field
		}
		slog.Default().Warn("unknown config field ignored", "field", name)
	}
}

func normalizeConfig(cfg *Config) {
	if cfg.Server.Host == "" {
		cfg.Server.Host = "0.0.0.0"
	}
	if cfg.Server.Port == 0 {
		cfg.Server.Port = 5678
	}
	if cfg.Server.ShutdownGraceMs <= 0 {
		cfg.Server.ShutdownGraceMs = 10000
	}
	if cfg.Usage.RetentionDays <= 0 {
		cfg.Usage.RetentionDays = 90
	}
	if cfg.Usage.RetentionDays > usage.MaxRetentionDays {
		cfg.Usage.RetentionDays = usage.MaxRetentionDays
	}
	if cfg.Providers == nil {
		cfg.Providers = map[string]json.RawMessage{}
	}
	if cfg.Models == nil {
		cfg.Models = map[string]ModelPolicy{}
	}
}

// canonicalizeConfig 把配置收敛到与 LoadConfig 相同的语义：补回默认 provider、合并默认字段并归一化通用默认值。
func canonicalizeConfig(cfg *Config) {
	if cfg.Providers == nil {
		cfg.Providers = map[string]json.RawMessage{}
	}
	defaults := DefaultConfig()
	for id, defaultRaw := range defaults.Providers {
		if _, ok := cfg.Providers[id]; !ok {
			cfg.Providers[id] = append(json.RawMessage(nil), defaultRaw...)
		}
	}
	for id, raw := range cfg.Providers {
		if defaultRaw, ok := defaults.Providers[id]; ok {
			if merged, ok := mergeJSONObjects(defaultRaw, raw); ok {
				cfg.Providers[id] = merged
				continue
			}
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err == nil {
			cfg.Providers[id] = append(json.RawMessage(nil), compact.Bytes()...)
		}
	}
	normalizeConfig(cfg)
}

func validateModelPolicies(cfg *Config) error {
	for providerID, policy := range cfg.Models {
		for alias, target := range policy.Aliases {
			switch {
			case alias == "":
				return fmt.Errorf("models.%s: empty alias name", providerID)
			case target == "":
				return fmt.Errorf("models.%s: alias %q has empty target", providerID, alias)
			case alias == target:
				return fmt.Errorf("models.%s: alias %q references itself", providerID, alias)
			}
			if _, isAlias := policy.Aliases[target]; isAlias {
				return fmt.Errorf("models.%s: alias %q targets alias %q (chained aliases are not allowed)", providerID, alias, target)
			}
		}
	}
	return nil
}

func cloneConfig(src Config) Config {
	out := src
	out.Providers = make(map[string]json.RawMessage, len(src.Providers))
	for id, raw := range src.Providers {
		out.Providers[id] = append(json.RawMessage(nil), raw...)
	}
	out.Models = make(map[string]ModelPolicy, len(src.Models))
	for id, policy := range src.Models {
		cp := ModelPolicy{
			Disabled: append([]string(nil), policy.Disabled...),
			Aliases:  make(map[string]string, len(policy.Aliases)),
		}
		for alias, target := range policy.Aliases {
			cp.Aliases[alias] = target
		}
		out.Models[id] = cp
	}
	return out
}

// Get 返回当前配置的深拷贝，调用方修改返回值不会影响存储。
func (s *ConfigStore) Get() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneConfig(s.cfg)
}

// Update 在配置副本上执行 fn，成功后原子写盘并切换内存态；任何一步失败都保留旧内存态。
func (s *ConfigStore) Update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneConfig(s.cfg)
	if err := fn(&next); err != nil {
		return err
	}
	canonicalizeConfig(&next)
	if err := validateModelPolicies(&next); err != nil {
		return err
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	s.cfg = next
	return nil
}

// CommonOf 解析 provider 配置中的公共字段；无法解析时返回零值（未启用）。
func CommonOf(raw json.RawMessage) ProviderCommon {
	var c ProviderCommon
	_ = json.Unmarshal(raw, &c)
	return c
}
