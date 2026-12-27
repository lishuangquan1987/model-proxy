package codex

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
	Home string `json:"home"`
}

var knownConfigFields = map[string]struct{}{
	"enabled": {}, "port": {}, "apiKey": {}, "candidate": {}, "home": {},
}

func decodeProviderConfig(raw json.RawMessage, logger *slog.Logger) (providerConfig, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return providerConfig{}, fmt.Errorf("parse Codex config: %w", err)
	}
	if logger != nil {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, ok := knownConfigFields[key]; !ok {
				logger.Warn("unknown Codex provider config field ignored", "field", key)
			}
		}
	}
	var cfg providerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return providerConfig{}, fmt.Errorf("parse Codex config: %w", err)
	}
	return cfg, nil
}

type source struct {
	mu     sync.RWMutex
	home   string
	logger *slog.Logger
}

func (s *source) ConfigFields() []core.ConfigField {
	return []core.ConfigField{{
		Name: "home", Label: "Codex 配置目录", Type: "string",
		Hint: "留空用 CODEX_HOME 或 ~/.codex",
	}}
}

func (s *source) GetConfig() json.RawMessage {
	s.mu.RLock()
	home := s.home
	s.mu.RUnlock()
	b, _ := json.Marshal(providerConfig{Home: home})
	return b
}

func (s *source) SetConfig(_ context.Context, raw json.RawMessage) error {
	cfg, err := decodeProviderConfig(raw, s.logger)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.home = cfg.Home
	s.mu.Unlock()
	return nil
}

func (s *source) homeDir() (string, error) {
	s.mu.RLock()
	home := s.home
	s.mu.RUnlock()
	if home != "" {
		return home, nil
	}
	if home = os.Getenv("CODEX_HOME"); home != "" {
		return home, nil
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(userHome, ".codex"), nil
}

type tomlConfig struct {
	Model                string                  `toml:"model"`
	ModelProvider        string                  `toml:"model_provider"`
	ModelCatalogJSON     string                  `toml:"model_catalog_json"`
	ModelReasoningEffort string                  `toml:"model_reasoning_effort"`
	ModelProviders       map[string]tomlProvider `toml:"model_providers"`
}

type tomlProvider struct {
	Name                    string `toml:"name"`
	BaseURL                 string `toml:"base_url"`
	WireAPI                 string `toml:"wire_api"`
	ExperimentalBearerToken string `toml:"experimental_bearer_token"`
	EnvKey                  string `toml:"env_key"`
}

type catalogFile struct {
	Models []catalogModel `json:"models"`
}

type catalogModel struct {
	Slug                     string                  `json:"slug"`
	DisplayName              string                  `json:"display_name"`
	ContextWindow            int                     `json:"context_window"`
	MaxOutputTokens          int                     `json:"max_output_tokens"`
	InputModalities          []string                `json:"input_modalities"`
	Visibility               string                  `json:"visibility"`
	SupportedInAPI           *bool                   `json:"supported_in_api"`
	SupportedReasoningLevels []catalogReasoningLevel `json:"supported_reasoning_levels"`
}

type catalogReasoningLevel struct {
	Effort string `json:"effort"`
}

// Load 读取 Codex 当前 model_provider 的显式 API 配置并解析模型目录。
func (s *source) Load(ctx context.Context) (localagent.Snapshot, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return localagent.Snapshot{}, err
		}
	}
	home, err := s.homeDir()
	if err != nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "无法定位 Codex 配置目录: %v", err)
	}
	configPath := filepath.Join(home, "config.toml")
	details := []core.Detail{{Label: "Codex 配置", Value: configPath}}
	data, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "未找到 Codex 的 config.toml", Details: details,
		}
	}
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "无法读取 Codex 配置", Details: details, Cause: err,
		}
	}
	var cfg tomlConfig
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "Codex 的 config.toml 无效", Details: details, Cause: err,
		}
	}
	providerName := strings.TrimSpace(cfg.ModelProvider)
	if providerName == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "Codex 未配置 model_provider", Details: details,
		}
	}
	provider, ok := cfg.ModelProviders[providerName]
	if !ok {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Details: details,
			Message: fmt.Sprintf("Codex 未定义 model_providers.%s", providerName),
		}
	}
	baseURL := strings.TrimSpace(provider.BaseURL)
	if baseURL == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Details: details,
			Message: fmt.Sprintf("Codex provider %s 未配置 base_url", providerName),
		}
	}
	if strings.ToLower(strings.TrimSpace(provider.WireAPI)) != "responses" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Details: details,
			Message: fmt.Sprintf("Codex provider %s 的 wire_api %q 不受支持；v1 仅支持 responses", providerName, provider.WireAPI),
		}
	}
	token := strings.TrimSpace(provider.ExperimentalBearerToken)
	credentialLabel := "experimental_bearer_token"
	if token == "" && provider.EnvKey != "" {
		token = strings.TrimSpace(os.Getenv(provider.EnvKey))
		credentialLabel = provider.EnvKey
	}
	if token == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Details: details,
			Message: fmt.Sprintf("Codex provider %s 未配置可用凭据", providerName),
		}
	}

	catalogPath := strings.TrimSpace(cfg.ModelCatalogJSON)
	if catalogPath == "" {
		catalogPath = filepath.Join(home, "models.json")
	} else {
		catalogPath = expandUserPath(catalogPath)
		if !filepath.IsAbs(catalogPath) {
			catalogPath = filepath.Join(home, catalogPath)
		}
	}
	models, foundCatalog, defaultExcluded, err := readCodexCatalog(catalogPath, cfg.Model)
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Details: details, Cause: err, Message: "Codex 模型目录无效",
		}
	}
	if len(models) == 0 {
		if cfg.Model == "" || defaultExcluded {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Details: details, Message: "Codex 没有可用的模型",
			}
		}
		models = []core.Model{fallbackCodexModel(cfg.Model)}
	}
	if !foundCatalog {
		details = append(details, core.Detail{Label: "模型目录", Value: "未找到；使用配置模型"})
	} else {
		details = append(details, core.Detail{Label: "模型目录", Value: catalogPath})
	}
	host := endpointHost(baseURL)
	details = append(details,
		core.Detail{Label: "Codex provider", Value: providerName},
		core.Detail{Label: "上游", Value: host},
		core.Detail{Label: "上游协议", Value: string(localagent.ProtocolResponses)},
		core.Detail{Label: "鉴权引用", Value: credentialLabel},
		core.Detail{Label: "模型数", Value: fmt.Sprint(len(models))},
	)
	return localagent.Snapshot{
		Models: models,
		Endpoint: localagent.Endpoint{
			Protocol: localagent.ProtocolResponses, BaseURL: baseURL, APIKey: token, Auth: localagent.AuthBearer,
		},
		Account: providerName,
		Details: details,
	}, nil
}

func readCodexCatalog(path, defaultModel string) ([]core.Model, bool, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	var catalog catalogFile
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, true, false, err
	}
	var models []core.Model
	seen := map[string]bool{}
	defaultExcluded := false
	for _, m := range catalog.Models {
		id := strings.TrimSpace(m.Slug)
		if id == "" {
			continue
		}
		excluded := m.Visibility != "list" || (m.SupportedInAPI != nil && !*m.SupportedInAPI)
		if id == defaultModel && excluded {
			defaultExcluded = true
		}
		if excluded {
			continue
		}
		if id == "" || seen[id] {
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = id
		}
		capabilities := core.ModelCapabilities{Tools: true}
		for _, modality := range m.InputModalities {
			if strings.Contains(strings.ToLower(modality), "image") {
				capabilities.Images = true
			}
		}
		for _, level := range m.SupportedReasoningLevels {
			effort := strings.TrimSpace(level.Effort)
			if effort == "" {
				continue
			}
			capabilities.Reasoning = true
			capabilities.Efforts = append(capabilities.Efforts, effort)
		}
		seen[id] = true
		models = append(models, core.Model{
			ID: id, Name: name, ContextWindow: m.ContextWindow, MaxOutput: m.MaxOutputTokens,
			Capabilities: capabilities,
		})
	}
	if defaultModel != "" && !seen[defaultModel] && !defaultExcluded {
		models = append([]core.Model{fallbackCodexModel(defaultModel)}, models...)
	}
	return models, true, defaultExcluded, nil
}

func fallbackCodexModel(id string) core.Model {
	return core.Model{ID: id, Name: id, Capabilities: core.ModelCapabilities{Tools: true}}
}

func expandUserPath(path string) string {
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return path
	}
	if !strings.HasPrefix(path, "~/") && !strings.HasPrefix(path, `~\`) {
		return path
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(path[2:], "/")))
	}
	return path
}

func endpointHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
