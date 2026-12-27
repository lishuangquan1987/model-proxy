package claudecode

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

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

type providerConfig struct {
	ConfigDir string `json:"configDir"`
}

var knownConfigFields = map[string]struct{}{
	"enabled": {}, "port": {}, "apiKey": {}, "candidate": {}, "configDir": {},
}

func decodeProviderConfig(raw json.RawMessage, logger *slog.Logger) (providerConfig, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return providerConfig{}, fmt.Errorf("parse Claude Code config: %w", err)
	}
	if logger != nil {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, ok := knownConfigFields[key]; !ok {
				logger.Warn("unknown Claude Code provider config field ignored", "field", key)
			}
		}
	}
	var cfg providerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return providerConfig{}, fmt.Errorf("parse Claude Code config: %w", err)
	}
	return cfg, nil
}

type source struct {
	mu        sync.RWMutex
	configDir string
	logger    *slog.Logger
}

func (s *source) ConfigFields() []core.ConfigField {
	return []core.ConfigField{{
		Name: "configDir", Label: "Claude Code 配置目录", Type: "string",
		Hint: "留空用 CLAUDE_CONFIG_DIR 或 ~/.claude",
	}}
}

func (s *source) GetConfig() json.RawMessage {
	s.mu.RLock()
	dir := s.configDir
	s.mu.RUnlock()
	b, _ := json.Marshal(providerConfig{ConfigDir: dir})
	return b
}

func (s *source) SetConfig(_ context.Context, raw json.RawMessage) error {
	cfg, err := decodeProviderConfig(raw, s.logger)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.configDir = cfg.ConfigDir
	s.mu.Unlock()
	return nil
}

func (s *source) settingsPath() (string, error) {
	s.mu.RLock()
	dir := s.configDir
	s.mu.RUnlock()
	if dir == "" {
		dir = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve Claude Code config: %w", err)
		}
		dir = filepath.Join(home, ".claude")
	}
	return filepath.Join(dir, "settings.json"), nil
}

type settingsFile struct {
	Env   map[string]string `json:"env"`
	Model string            `json:"model"`
}

var modelAliasEnv = map[string]string{
	"sonnet": "ANTHROPIC_DEFAULT_SONNET_MODEL",
	"opus":   "ANTHROPIC_DEFAULT_OPUS_MODEL",
	"haiku":  "ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"fable":  "ANTHROPIC_DEFAULT_FABLE_MODEL",
}

// Load 读取 Claude Code 用户级 settings.json 的显式 API 配置和模型 ID。
func (s *source) Load(ctx context.Context) (localagent.Snapshot, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return localagent.Snapshot{}, err
		}
	}
	path, err := s.settingsPath()
	if err != nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "%v", err)
	}
	details := []core.Detail{{Label: "Claude Code 配置", Value: path}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "未找到 Claude Code 的 settings.json", Details: details,
		}
	}
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "无法读取 Claude Code 配置", Details: details, Cause: err,
		}
	}
	var settings settingsFile
	if err := json.Unmarshal(data, &settings); err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "Claude Code 的 settings.json 无效", Details: details, Cause: err,
		}
	}
	env := settings.Env
	baseURL := strings.TrimSpace(env["ANTHROPIC_BASE_URL"])
	if baseURL == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "Claude Code 未配置 ANTHROPIC_BASE_URL", Details: details,
		}
	}
	host := endpointHost(baseURL)
	if host == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "Claude Code 的 ANTHROPIC_BASE_URL 无效", Details: details,
		}
	}
	models := configuredModels(settings)
	if len(models) == 0 {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "Claude Code 没有配置可用的模型 ID", Details: details,
		}
	}
	authToken := strings.TrimSpace(env["ANTHROPIC_AUTH_TOKEN"])
	apiKey := strings.TrimSpace(env["ANTHROPIC_API_KEY"])
	authMode := localagent.AuthBearer
	credential := authToken
	credentialLabel := "ANTHROPIC_AUTH_TOKEN"
	if credential == "" {
		authMode = localagent.AuthXAPIKey
		credential = apiKey
		credentialLabel = "ANTHROPIC_API_KEY"
	}
	if credential == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Details: details,
			Message: "Claude Code 未配置 ANTHROPIC_AUTH_TOKEN 或 ANTHROPIC_API_KEY",
		}
	}
	details = append(details,
		core.Detail{Label: "上游", Value: host},
		core.Detail{Label: "上游协议", Value: string(localagent.ProtocolAnthropic)},
		core.Detail{Label: "鉴权引用", Value: credentialLabel},
		core.Detail{Label: "模型数", Value: fmt.Sprint(len(models))},
	)
	return localagent.Snapshot{
		Models: models,
		Endpoint: localagent.Endpoint{
			Protocol: localagent.ProtocolAnthropic, BaseURL: baseURL, APIKey: credential, Auth: authMode,
		},
		Account: host,
		Details: details,
	}, nil
}

func endpointHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func configuredModels(settings settingsFile) []core.Model {
	ids := make([]string, 0, len(settings.Env))
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" {
			return
		}
		if envName, ok := modelAliasEnv[strings.ToLower(id)]; ok {
			id = strings.TrimSpace(settings.Env[envName])
			if id == "" || strings.EqualFold(id, raw) {
				return
			}
		}
		for _, existing := range ids {
			if existing == id {
				return
			}
		}
		ids = append(ids, id)
	}
	add(settings.Env["ANTHROPIC_MODEL"])
	add(settings.Model)
	defaultKeys := make([]string, 0)
	for name := range settings.Env {
		if strings.HasPrefix(name, "ANTHROPIC_DEFAULT_") && strings.HasSuffix(name, "_MODEL") {
			defaultKeys = append(defaultKeys, name)
		}
	}
	sort.Strings(defaultKeys)
	for _, name := range defaultKeys {
		add(settings.Env[name])
	}
	add(settings.Env["ANTHROPIC_REASONING_MODEL"])
	add(settings.Env["CLAUDE_CODE_SUBAGENT_MODEL"])
	models := make([]core.Model, 0, len(ids))
	for _, id := range ids {
		models = append(models, core.Model{
			ID: id, Name: id,
			Capabilities: core.ModelCapabilities{
				Tools: true, Reasoning: true,
			},
		})
	}
	return models
}
