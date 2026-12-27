package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

type providerConfig struct {
	Home       string `json:"home"`
	ConfigPath string `json:"configPath"`
}

var knownConfigFields = map[string]struct{}{
	"enabled": {}, "port": {}, "apiKey": {}, "candidate": {}, "home": {}, "configPath": {},
}

func decodeProviderConfig(raw json.RawMessage, logger *slog.Logger) (providerConfig, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return providerConfig{}, fmt.Errorf("parse DeepSeek config: %w", err)
	}
	if logger != nil {
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, known := knownConfigFields[key]; !known {
				logger.Warn("unknown DeepSeek provider config field ignored", "field", key)
			}
		}
	}
	var cfg providerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return providerConfig{}, fmt.Errorf("parse DeepSeek config: %w", err)
	}
	return cfg, nil
}

type source struct {
	mu         sync.RWMutex
	home       string
	configPath string
	logger     *slog.Logger
}

func (s *source) ConfigFields() []core.ConfigField {
	return []core.ConfigField{
		{Name: "home", Label: "DeepSeek TUI 数据目录", Type: "string", Hint: "留空用 ~/.deepseek"},
		{Name: "configPath", Label: "DeepSeek TUI 配置文件", Type: "string", Hint: "留空用 DEEPSEEK_CONFIG_PATH 或 <home>/config.toml"},
	}
}

func (s *source) GetConfig() json.RawMessage {
	s.mu.RLock()
	home, configPath := s.home, s.configPath
	s.mu.RUnlock()
	b, _ := json.Marshal(providerConfig{Home: home, ConfigPath: configPath})
	return b
}

func (s *source) SetConfig(_ context.Context, raw json.RawMessage) error {
	cfg, err := decodeProviderConfig(raw, s.logger)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.home, s.configPath = cfg.Home, cfg.ConfigPath
	s.mu.Unlock()
	return nil
}

func (s *source) resolveConfigPath() (string, error) {
	s.mu.RLock()
	home, configPath := s.home, s.configPath
	s.mu.RUnlock()
	if configPath != "" {
		return configPath, nil
	}
	if env := strings.TrimSpace(os.Getenv("DEEPSEEK_CONFIG_PATH")); env != "" {
		return env, nil
	}
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve DeepSeek config: %w", err)
		}
		home = filepath.Join(userHome, ".deepseek")
	}
	return filepath.Join(home, "config.toml"), nil
}

type providerTable struct {
	APIKey           string `toml:"api_key"`
	BaseURL          string `toml:"base_url"`
	Model            string `toml:"model"`
	DefaultTextModel string `toml:"default_text_model"`
}

type tomlConfig struct {
	APIKey           string                   `toml:"api_key"`
	BaseURL          string                   `toml:"base_url"`
	DefaultTextModel string                   `toml:"default_text_model"`
	Provider         string                   `toml:"provider"`
	ReasoningEffort  string                   `toml:"reasoning_effort"`
	Model            string                   `toml:"model"`
	Providers        map[string]providerTable `toml:"providers"`
}

// Load 读取用户级 DeepSeek TUI config.toml 的显式 API 配置与模型。
func (s *source) Load(ctx context.Context) (localagent.Snapshot, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return localagent.Snapshot{}, err
		}
	}
	path, err := s.resolveConfigPath()
	if err != nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "%v", err)
	}
	details := []core.Detail{{Label: "DeepSeek 配置", Value: path}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "未找到 DeepSeek TUI 的 config.toml", Details: details,
		}
	}
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "无法读取 DeepSeek TUI 配置", Details: details, Cause: err,
		}
	}
	var cfg tomlConfig
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "DeepSeek TUI 的 config.toml 无效", Details: details, Cause: err,
		}
	}
	providerName := strings.TrimSpace(cfg.Provider)
	if providerName == "" {
		providerName = "deepseek"
	}
	table, hasTable := cfg.Providers[providerName]
	apiKey := strings.TrimSpace(cfg.APIKey)
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if hasTable {
		if strings.TrimSpace(table.APIKey) != "" {
			apiKey = strings.TrimSpace(table.APIKey)
		}
		if strings.TrimSpace(table.BaseURL) != "" {
			baseURL = strings.TrimSpace(table.BaseURL)
		}
	}
	if baseURL == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "DeepSeek TUI 未配置 base_url", Details: details,
		}
	}
	host := endpointHost(baseURL)
	if host == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "DeepSeek TUI 的 base_url 无效", Details: details,
		}
	}
	var modelIDs []string
	addModel := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" {
			return
		}
		for _, existing := range modelIDs {
			if existing == id {
				return
			}
		}
		modelIDs = append(modelIDs, id)
	}
	if hasTable {
		addModel(table.Model)
		addModel(table.DefaultTextModel)
	}
	addModel(cfg.DefaultTextModel)
	addModel(cfg.Model)
	if len(modelIDs) == 0 {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "DeepSeek TUI 没有配置可用的模型 ID", Details: details,
		}
	}
	if apiKey == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "DeepSeek TUI 未配置 api_key", Details: details,
		}
	}
	models := make([]core.Model, 0, len(modelIDs))
	for _, id := range modelIDs {
		models = append(models, core.Model{ID: id, Name: id, Capabilities: core.ModelCapabilities{Tools: true}})
	}
	details = append(details,
		core.Detail{Label: "上游", Value: host},
		core.Detail{Label: "上游协议", Value: string(localagent.ProtocolOpenAIChat)},
		core.Detail{Label: "provider", Value: providerName},
		core.Detail{Label: "模型数", Value: fmt.Sprint(len(models))},
	)
	return localagent.Snapshot{
		Models: models,
		Endpoint: localagent.Endpoint{
			Protocol: localagent.ProtocolOpenAIChat, BaseURL: baseURL, APIKey: apiKey, Auth: localagent.AuthBearer,
		},
		Account: host,
		Details: details,
	}, nil
}

func endpointHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
