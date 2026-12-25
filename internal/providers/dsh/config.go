package dsh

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

	"gopkg.in/yaml.v3"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

type providerConfig struct {
	Home    string `json:"home"`
	Profile string `json:"profile"`
}

var knownConfigFields = map[string]struct{}{
	"enabled": {}, "port": {}, "apiKey": {}, "candidate": {},
	"home": {}, "profile": {},
}

func decodeProviderConfig(raw json.RawMessage, logger *slog.Logger) (providerConfig, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return providerConfig{}, fmt.Errorf("parse DSH config: %w", err)
	}
	if logger != nil {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, ok := knownConfigFields[key]; !ok {
				logger.Warn("unknown DSH provider config field ignored", "field", key)
			}
		}
	}
	var cfg providerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return providerConfig{}, fmt.Errorf("parse DSH config: %w", err)
	}
	return cfg, nil
}

type source struct {
	mu      sync.RWMutex
	home    string
	profile string
	logger  *slog.Logger
}

func (s *source) ConfigFields() []core.ConfigField {
	return []core.ConfigField{
		{Name: "home", Label: "DSH 数据目录", Type: "string", Hint: "留空用 DSH_HOME 或 ~/.dsh"},
		{Name: "profile", Label: "DSH profile", Type: "string", Hint: "留空用 DSH_PROFILE 或 desktop"},
	}
}

func (s *source) GetConfig() json.RawMessage {
	s.mu.RLock()
	home, profile := s.home, s.profile
	s.mu.RUnlock()
	b, _ := json.Marshal(providerConfig{Home: home, Profile: profile})
	return b
}

func (s *source) SetConfig(_ context.Context, raw json.RawMessage) error {
	cfg, err := decodeProviderConfig(raw, s.logger)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.home, s.profile = cfg.Home, cfg.Profile
	s.mu.Unlock()
	return nil
}

func (s *source) paths() (configPath, credentialsPath string, err error) {
	s.mu.RLock()
	home, profile := s.home, s.profile
	s.mu.RUnlock()
	if home == "" {
		home = os.Getenv("DSH_HOME")
	}
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", "", fmt.Errorf("resolve DSH home: %w", err)
		}
		home = filepath.Join(userHome, ".dsh")
	}
	if profile == "" {
		profile = os.Getenv("DSH_PROFILE")
	}
	if profile == "" {
		profile = "desktop"
	}
	if profile == "." || profile == ".." || strings.ContainsAny(profile, `/\`) {
		return "", "", errors.New("DSH profile name contains a path separator")
	}
	return filepath.Join(home, "profiles", profile, "cordis.patch.yml"),
		filepath.Join(home, ".credentials.yaml"), nil
}

type patchRow struct {
	Name   string     `yaml:"name"`
	Config yaml.Node  `yaml:"config"`
	Insert []patchRow `yaml:"insert"`
}

type piAIProviderSpec struct {
	DisplayName string      `yaml:"displayName"`
	APIKeyEnv   string      `yaml:"apiKeyEnv"`
	API         string      `yaml:"api"`
	BaseURL     string      `yaml:"baseURL"`
	Models      []modelSpec `yaml:"models"`
}

type modelSpec struct {
	ID               string            `yaml:"id"`
	Name             string            `yaml:"name"`
	ContextWindow    int               `yaml:"contextWindow"`
	MaxTokens        int               `yaml:"maxTokens"`
	Input            []string          `yaml:"input"`
	ReasoningEfforts map[string]string `yaml:"reasoningEfforts"`
}

type piAIConfig struct {
	Providers map[string]piAIProviderSpec `yaml:"providers"`
}

type piAIProviderRow struct {
	Provider         string `yaml:"provider"`
	piAIProviderSpec `yaml:",inline"`
}

type credentialFile struct {
	Refs map[string]string `yaml:"refs"`
}

// Load 读取当前 DSH profile 用户层声明的 llm-pi-ai 路由；没有有效配置时返回可展示的 LoadError。
func (s *source) Load(ctx context.Context) (localagent.Snapshot, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return localagent.Snapshot{}, err
		}
	}
	configPath, credentialsPath, err := s.paths()
	if err != nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "%v", err)
	}
	details := []core.Detail{
		{Label: "DSH 配置", Value: configPath},
		{Label: "DSH 凭据", Value: credentialsPath},
	}
	data, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "未找到 DSH 的模型配置: " + configPath, Details: details,
		}
	}
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "无法读取 DSH 模型配置", Details: details, Cause: err,
		}
	}
	routes, err := parseDSHRoutes(data)
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "DSH 模型配置无效: " + err.Error(), Details: details, Cause: err,
		}
	}
	if len(routes) == 0 {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "DSH profile 中没有声明 llm-pi-ai 模型路由", Details: details,
		}
	}

	type chosenRoute struct {
		name   string
		spec   piAIProviderSpec
		host   string
		apiKey string
	}
	var chosen *chosenRoute
	var models []core.Model
	routeNames := make([]string, 0, len(routes))
	names := make([]string, 0, len(routes))
	for name := range routes {
		names = append(names, name)
	}
	sort.Strings(names)
	var refs map[string]string
	refsLoaded := false
	for _, name := range names {
		spec := routes[name]
		if spec.API != "openai-completions" {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Details: details, Cause: fmt.Errorf("api %q", spec.API),
				Message: fmt.Sprintf("DSH 路由 %s 的 api %q 不受支持；v1 仅支持 openai-completions", name, spec.API),
			}
		}
		if len(spec.Models) == 0 {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Message: fmt.Sprintf("DSH 路由 %s 没有声明模型", name), Details: details,
			}
		}
		host, uerr := validateBaseURL(spec.BaseURL)
		if uerr != nil {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Details: details, Cause: uerr,
				Message: fmt.Sprintf("DSH 路由 %s 的 baseURL 无效", name),
			}
		}
		var apiKey string
		if spec.APIKeyEnv != "" {
			if !refsLoaded {
				refs, uerr = readCredentialRefs(credentialsPath)
				if uerr != nil {
					return localagent.Snapshot{}, &localagent.LoadError{
						State: core.StateDegraded, Details: details, Cause: uerr, Message: "DSH 凭据文件无效",
					}
				}
				refsLoaded = true
			}
			if v, ok := refs[spec.APIKeyEnv]; ok && strings.TrimSpace(v) != "" {
				apiKey = strings.TrimSpace(v)
			} else {
				apiKey = strings.TrimSpace(os.Getenv(spec.APIKeyEnv))
			}
			if apiKey == "" {
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateNeedsLogin, Details: details,
					Message: fmt.Sprintf("DSH 凭据引用 %s 未配置", spec.APIKeyEnv),
				}
			}
		}
		if chosen == nil {
			chosen = &chosenRoute{name: name, spec: spec, host: host, apiKey: apiKey}
		} else if chosen.spec.BaseURL != spec.BaseURL || chosen.apiKey != apiKey {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Details: details,
				Message: "DSH 存在多个不同端点的模型路由，v1 仅支持单个 openai-completions 路由",
			}
		}
		routeNames = append(routeNames, name)
		for _, ms := range spec.Models {
			models = append(models, dshModel(ms))
		}
		details = append(details, core.Detail{Label: "上游", Value: host})
		if spec.APIKeyEnv != "" {
			details = append(details, core.Detail{Label: "凭据引用", Value: spec.APIKeyEnv})
		}
	}
	details = append(details,
		core.Detail{Label: "上游协议", Value: "openai-completions"},
		core.Detail{Label: "模型数", Value: fmt.Sprint(len(models))},
		core.Detail{Label: "DSH 路由", Value: strings.Join(routeNames, ", ")},
	)
	account := strings.Join(routeNames, ", ")
	return localagent.Snapshot{
		Models: models,
		Endpoint: localagent.Endpoint{
			Protocol: localagent.ProtocolOpenAIChat,
			BaseURL:  chosen.spec.BaseURL,
			APIKey:   chosen.apiKey,
		},
		Account: account,
		Details: details,
	}, nil
}

func readCredentialRefs(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f credentialFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if f.Refs == nil {
		return nil, nil
	}
	return f.Refs, nil
}

func parseDSHRoutes(data []byte) (map[string]piAIProviderSpec, error) {
	var rows []patchRow
	if err := yaml.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	var flat []patchRow
	var flatten func([]patchRow)
	flatten = func(rows []patchRow) {
		for _, row := range rows {
			if row.Name != "" {
				flat = append(flat, row)
			}
			if len(row.Insert) > 0 {
				flatten(row.Insert)
			}
		}
	}
	flatten(rows)
	routes := map[string]piAIProviderSpec{}
	for _, row := range flat {
		switch row.Name {
		case "@deepseek-ai/dsh-llm-pi-ai":
			var cfg piAIConfig
			if err := row.Config.Decode(&cfg); err != nil {
				return nil, fmt.Errorf("llm-pi-ai providers: %w", err)
			}
			for name, spec := range cfg.Providers {
				routes[name] = spec
			}
		case "@deepseek-ai/dsh-llm-pi-ai/provider":
			var rowConfig piAIProviderRow
			if err := row.Config.Decode(&rowConfig); err != nil {
				return nil, fmt.Errorf("llm-pi-ai provider row: %w", err)
			}
			if rowConfig.Provider == "" {
				return nil, errors.New("llm-pi-ai provider row has no provider name")
			}
			routes[rowConfig.Provider] = rowConfig.piAIProviderSpec
		}
	}
	return routes, nil
}

func validateBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty baseURL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("baseURL must be an absolute http(s) URL")
	}
	return u.Scheme + "://" + u.Host, nil
}

func dshModel(ms modelSpec) core.Model {
	m := core.Model{
		ID:            ms.ID,
		Name:          ms.Name,
		ContextWindow: ms.ContextWindow,
		MaxOutput:     ms.MaxTokens,
		Capabilities:  core.ModelCapabilities{Tools: true},
	}
	if m.Name == "" {
		m.Name = ms.ID
	}
	for _, in := range ms.Input {
		if strings.EqualFold(strings.TrimSpace(in), "image") {
			m.Capabilities.Images = true
		}
	}
	if len(ms.ReasoningEfforts) > 0 {
		for effort := range ms.ReasoningEfforts {
			if effort == "" || effort == "off" {
				continue
			}
			m.Capabilities.Reasoning = true
			m.Capabilities.Efforts = append(m.Capabilities.Efforts, effort)
		}
	}
	sort.Strings(m.Capabilities.Efforts)
	return m
}
