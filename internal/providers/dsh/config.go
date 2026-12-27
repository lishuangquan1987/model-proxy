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

func (s *source) paths() (profilePatch, homePatch, credentialsPath string, err error) {
	s.mu.RLock()
	home, profile := s.home, s.profile
	s.mu.RUnlock()
	if home == "" {
		home = os.Getenv("DSH_HOME")
	}
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", "", "", fmt.Errorf("resolve DSH home: %w", err)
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
		return "", "", "", errors.New("DSH profile name contains a path separator")
	}
	return filepath.Join(home, "profiles", profile, "cordis.patch.yml"),
		filepath.Join(home, "cordis.patch.yml"),
		filepath.Join(home, ".credentials.yaml"), nil
}

type patchRow struct {
	Name   string     `yaml:"name"`
	Config yaml.Node  `yaml:"config"`
	Insert []patchRow `yaml:"insert"`
}

type piAIProviderSpec struct {
	DisplayName          string      `yaml:"displayName"`
	APIKeyEnv            string      `yaml:"apiKeyEnv"`
	API                  string      `yaml:"api"`
	BaseURL              string      `yaml:"baseURL"`
	Models               []modelSpec `yaml:"models"`
	DefaultContextWindow int         `yaml:"defaultContextWindow"`
	DefaultMaxTokens     int         `yaml:"defaultMaxTokens"`
}

type modelSpec struct {
	ID               string           `yaml:"id"`
	Name             string           `yaml:"name"`
	ContextWindow    int              `yaml:"contextWindow"`
	MaxTokens        int              `yaml:"maxTokens"`
	Input            []string         `yaml:"input"`
	ReasoningEfforts reasoningEfforts `yaml:"reasoningEfforts"`
}

type reasoningEfforts struct {
	Disabled bool
	Values   map[string]*string
}

// UnmarshalYAML 接受 DSH 的 false | map<string, string|null> 联合。
func (r *reasoningEfforts) UnmarshalYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.ScalarNode {
		var b bool
		if node.Tag == "!!null" {
			r.Values = nil
			return nil
		}
		if err := node.Decode(&b); err != nil {
			return errors.New("reasoningEfforts must be false or a mapping")
		}
		if b {
			return errors.New("reasoningEfforts must be false or a mapping")
		}
		r.Disabled = true
		r.Values = nil
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return errors.New("reasoningEfforts must be false or a mapping")
	}
	return node.Decode(&r.Values)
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
	profilePatch, homePatch, credentialsPath, err := s.paths()
	if err != nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "%v", err)
	}
	details := []core.Detail{
		{Label: "DSH 配置", Value: profilePatch},
		{Label: "DSH 用户配置", Value: homePatch},
		{Label: "DSH 凭据", Value: credentialsPath},
	}
	var layers [][]patchRow
	foundPatch := false
	for _, path := range []string{profilePatch, homePatch} {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Message: "无法读取 DSH 模型配置", Details: details, Cause: err,
			}
		}
		rows, err := parsePatchRows(data)
		if err != nil {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Message: "DSH 模型配置无效", Details: details, Cause: err,
			}
		}
		layers = append(layers, rows)
		foundPatch = true
	}
	if !foundPatch {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "未找到 DSH 的模型配置", Details: details,
		}
	}
	routes, err := mergeDSHRoutes(layers)
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "DSH 模型配置无效", Details: details, Cause: err,
		}
	}
	if len(routes) == 0 {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "DSH profile 中没有声明 llm-pi-ai 模型路由", Details: details,
		}
	}

	names := make([]string, 0, len(routes))
	for name := range routes {
		names = append(names, name)
	}
	sort.Strings(names)
	multipleSites := len(names) > 1
	var routesByModel map[string]localagent.Route
	if multipleSites {
		// 多站点前缀避免同名模型冲突；每条路由保留自己的端点、凭据和上游原始模型 ID。
		routesByModel = make(map[string]localagent.Route, len(names))
	}
	var models []core.Model
	seenModels := make(map[string]string)
	var singleEndpoint localagent.Endpoint
	routeNames := make([]string, 0, len(names))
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
		endpoint := localagent.Endpoint{Protocol: localagent.ProtocolOpenAIChat, BaseURL: spec.BaseURL, APIKey: apiKey}
		if !multipleSites {
			singleEndpoint = endpoint
		}
		routeNames = append(routeNames, name)
		for _, ms := range spec.Models {
			m := dshModel(ms, spec.DefaultContextWindow, spec.DefaultMaxTokens)
			if multipleSites {
				upstreamModel := m.ID
				m.ID = name + "-" + m.ID
				m.Name = name + "-" + m.Name
				if first, exists := seenModels[m.ID]; exists {
					return localagent.Snapshot{}, &localagent.LoadError{
						State: core.StateDegraded, Details: details,
						Message: fmt.Sprintf("DSH 模型名前缀冲突：站点 %s 与 %s 的模型都命名为 %s，请调整站点名或模型 id", first, name, m.ID),
					}
				}
				seenModels[m.ID] = name
				routesByModel[m.ID] = localagent.Route{Endpoint: endpoint, UpstreamModel: upstreamModel}
			}
			models = append(models, m)
		}
		labelPrefix := ""
		if multipleSites {
			labelPrefix = "站点 " + name + " "
		}
		details = append(details, core.Detail{Label: labelPrefix + "上游", Value: host})
		if spec.APIKeyEnv != "" {
			details = append(details, core.Detail{Label: labelPrefix + "凭据引用", Value: spec.APIKeyEnv})
		}
	}
	details = append(details,
		core.Detail{Label: "上游协议", Value: "openai-completions"},
		core.Detail{Label: "模型数", Value: fmt.Sprint(len(models))},
		core.Detail{Label: "DSH 路由", Value: strings.Join(routeNames, ", ")},
	)
	snapshot := localagent.Snapshot{
		Models:  models,
		Routes:  routesByModel,
		Account: strings.Join(routeNames, ", "),
		Details: details,
	}
	if !multipleSites {
		snapshot.Endpoint = singleEndpoint
	}
	return snapshot, nil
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

func parsePatchRows(data []byte) ([]patchRow, error) {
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
	return flat, nil
}

func parseDSHRoutes(data []byte) (map[string]piAIProviderSpec, error) {
	rows, err := parsePatchRows(data)
	if err != nil {
		return nil, err
	}
	return mergeDSHRoutes([][]patchRow{rows})
}

func mergeDSHRoutes(layers [][]patchRow) (map[string]piAIProviderSpec, error) {
	dictionary := map[string]piAIProviderSpec{}
	rows := map[string]piAIProviderSpec{}
	for _, layer := range layers {
		for _, row := range layer {
			switch row.Name {
			case "@deepseek-ai/dsh-llm-pi-ai":
				var cfg piAIConfig
				if row.Config.Kind != 0 {
					if err := row.Config.Decode(&cfg); err != nil {
						return nil, fmt.Errorf("llm-pi-ai providers: %w", err)
					}
				}
				// A providers dictionary declaration replaces the complete dictionary from earlier layers.
				dictionary = make(map[string]piAIProviderSpec, len(cfg.Providers))
				for name, spec := range cfg.Providers {
					dictionary[name] = spec
				}
			case "@deepseek-ai/dsh-llm-pi-ai/provider":
				var rowConfig piAIProviderRow
				if err := row.Config.Decode(&rowConfig); err != nil {
					return nil, fmt.Errorf("llm-pi-ai provider row: %w", err)
				}
				if rowConfig.Provider == "" {
					return nil, errors.New("llm-pi-ai provider row has no provider name")
				}
				rows[rowConfig.Provider] = rowConfig.piAIProviderSpec
			}
		}
	}
	routes := map[string]piAIProviderSpec{}
	for name, spec := range dictionary {
		routes[name] = spec
	}
	// Provider rows are inserted entries and outrank a same-route dictionary entry after composition.
	for name, spec := range rows {
		routes[name] = spec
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
	if u.User != nil {
		return "", errors.New("baseURL must not contain user info; use an API key field instead")
	}
	return u.Scheme + "://" + u.Host, nil
}

func dshModel(ms modelSpec, defaultContextWindow, defaultMaxTokens int) core.Model {
	if defaultContextWindow <= 0 {
		defaultContextWindow = 1_000_000
	}
	if defaultMaxTokens <= 0 {
		defaultMaxTokens = 128_000
	}
	contextWindow := ms.ContextWindow
	if contextWindow <= 0 {
		contextWindow = defaultContextWindow
	}
	maxTokens := ms.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}
	m := core.Model{
		ID:            ms.ID,
		Name:          ms.Name,
		ContextWindow: contextWindow,
		MaxOutput:     maxTokens,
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
	if !ms.ReasoningEfforts.Disabled {
		for level, wire := range ms.ReasoningEfforts.Values {
			if level == "" || level == "off" || wire == nil {
				continue
			}
			effort := strings.TrimSpace(*wire)
			if effort == "" {
				continue
			}
			m.Capabilities.Reasoning = true
			m.Capabilities.Efforts = append(m.Capabilities.Efforts, effort)
		}
	}
	sort.Strings(m.Capabilities.Efforts)
	return m
}
