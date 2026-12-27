package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/jsonc"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

type providerConfig struct {
	ConfigPath string `json:"configPath"`
	ConfigDir  string `json:"configDir"`
	AuthFile   string `json:"authFile"`
}

var knownConfigFields = map[string]struct{}{
	"enabled": {}, "port": {}, "apiKey": {}, "candidate": {}, "configPath": {}, "configDir": {}, "authFile": {},
}

func decodeProviderConfig(raw json.RawMessage, logger *slog.Logger) (providerConfig, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return providerConfig{}, fmt.Errorf("parse OpenCode config: %w", err)
	}
	if logger != nil {
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, known := knownConfigFields[key]; !known {
				logger.Warn("unknown OpenCode provider config field ignored", "field", key)
			}
		}
	}
	var cfg providerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return providerConfig{}, fmt.Errorf("parse OpenCode config: %w", err)
	}
	return cfg, nil
}

type source struct {
	mu         sync.RWMutex
	configPath string
	configDir  string
	authFile   string
	logger     *slog.Logger
}

func (s *source) ConfigFields() []core.ConfigField {
	return []core.ConfigField{
		{Name: "configPath", Label: "OpenCode 配置文件", Type: "string", Hint: "留空用 OPENCODE_CONFIG、<configDir>/opencode.jsonc 或 .json"},
		{Name: "configDir", Label: "OpenCode 配置目录", Type: "string", Hint: "留空用 ~/.config/opencode"},
		{Name: "authFile", Label: "OpenCode auth 文件", Type: "string", Hint: "留空用 XDG_DATA_HOME 或 ~/.local/share/opencode/auth.json"},
	}
}

func (s *source) GetConfig() json.RawMessage {
	s.mu.RLock()
	cfg := providerConfig{ConfigPath: s.configPath, ConfigDir: s.configDir, AuthFile: s.authFile}
	s.mu.RUnlock()
	b, _ := json.Marshal(cfg)
	return b
}

func (s *source) SetConfig(_ context.Context, raw json.RawMessage) error {
	cfg, err := decodeProviderConfig(raw, s.logger)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.configPath, s.configDir, s.authFile = cfg.ConfigPath, cfg.ConfigDir, cfg.AuthFile
	s.mu.Unlock()
	return nil
}

// configCandidates returns the config files to try, in priority order.
// An explicit configPath or OPENCODE_CONFIG selects exactly one file; otherwise
// opencode.jsonc is preferred over opencode.json in the configured/default directory.
func (s *source) configCandidates() ([]string, error) {
	s.mu.RLock()
	configPath, configDir := s.configPath, s.configDir
	s.mu.RUnlock()
	configPath = strings.TrimSpace(configPath)
	if configPath != "" {
		return []string{configPath}, nil
	}
	if env := strings.TrimSpace(os.Getenv("OPENCODE_CONFIG")); env != "" {
		return []string{env}, nil
	}
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve OpenCode config: %w", err)
		}
		dir = filepath.Join(home, ".config", "opencode")
	}
	return []string{filepath.Join(dir, "opencode.jsonc"), filepath.Join(dir, "opencode.json")}, nil
}

type providerEntry struct {
	NPM     string                `json:"npm"`
	Name    string                `json:"name"`
	Options providerOptions       `json:"options"`
	Models  map[string]modelEntry `json:"models"`
}

type providerOptions struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type modelEntry struct {
	Name  string      `json:"name"`
	Limit modelLimits `json:"limit"`
}

type modelLimits struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

type opencodeSettings struct {
	Provider map[string]providerEntry `json:"provider"`
}

type authEntry struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

var envRefPattern = regexp.MustCompile(`\{env:([A-Za-z_][A-Za-z0-9_]*)\}`)

// Load 读取 OpenCode 用户级 opencode.json(c) 的显式 provider 配置与模型。
func (s *source) Load(ctx context.Context) (localagent.Snapshot, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return localagent.Snapshot{}, err
		}
	}
	candidates, err := s.configCandidates()
	if err != nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "%v", err)
	}
	detailsBase := func(path string) []core.Detail {
		return []core.Detail{{Label: "OpenCode 配置", Value: path}}
	}
	var path string
	var data []byte
	for _, candidate := range candidates {
		data, err = os.ReadFile(candidate)
		if err == nil {
			path = candidate
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Message: "无法读取 OpenCode 配置", Details: detailsBase(candidate), Cause: err,
			}
		}
	}
	if path == "" {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "未找到 OpenCode 的 opencode.json(c)", Details: detailsBase(candidates[0]),
		}
	}
	details := detailsBase(path)
	var cfg opencodeSettings
	stripped, err := jsonc.Strip(data)
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "OpenCode 的 opencode.json(c) 无效", Details: details, Cause: err,
		}
	}
	if err := json.Unmarshal(stripped, &cfg); err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "OpenCode 的 opencode.json(c) 无效", Details: details, Cause: err,
		}
	}

	// Only providers that declare models participate in naming and routing; an
	// entirely empty configuration is "not configured yet" (needs_login).
	providerIDs := make([]string, 0, len(cfg.Provider))
	for id, p := range cfg.Provider {
		if len(p.Models) == 0 {
			continue
		}
		providerIDs = append(providerIDs, id)
	}
	if len(providerIDs) == 0 {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "OpenCode 尚未配置包含模型的 provider", Details: details,
		}
	}
	sort.Strings(providerIDs)
	multiple := len(providerIDs) > 1

	authLoaded := false
	var authKeys *authKeySet
	var authErr *authLoadError

	routes := make(map[string]localagent.Route)
	var models []core.Model
	seen := make(map[string]string)
	hosts := make([]string, 0, len(providerIDs))
	protocolsUsed := make([]string, 0, 3)
	addUnique := func(dst *[]string, value string) {
		for _, existing := range *dst {
			if existing == value {
				return
			}
		}
		*dst = append(*dst, value)
	}
	usedAuthFile := ""

	for _, providerID := range providerIDs {
		p := cfg.Provider[providerID]
		protocol, err := protocolForNPM(strings.TrimSpace(p.NPM))
		if err != nil {
			return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded,
				"OpenCode 暂不支持 provider %s 的 npm 包 %q", providerID, p.NPM)
		}
		baseURL := strings.TrimSpace(p.Options.BaseURL)
		host, err := validateBaseURL(baseURL)
		if err != nil {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Details: details,
				Message: fmt.Sprintf("OpenCode 的 provider %s 的 baseURL 缺失或无效", providerID), Cause: err,
			}
		}
		key := resolveAPIKey(p.Options.APIKey)
		if key == "" {
			if !authLoaded {
				authLoaded = true
				authKeys, authErr = s.loadAuthKeys()
			}
			if authErr != nil {
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateDegraded, Message: "OpenCode 的 auth 文件无效",
					Details: append(details, authErr.details...), Cause: authErr.cause,
				}
			}
			if authKeys != nil {
				if entry, ok := authKeys.entries[providerID]; ok && strings.TrimSpace(entry.Type) == "api" {
					key = strings.TrimSpace(entry.Key)
					if key != "" {
						usedAuthFile = authKeys.path
					}
				}
			}
		}
		if key == "" {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateNeedsLogin, Details: details,
				Message: fmt.Sprintf("OpenCode 的 provider %s 未配置 API Key（options.apiKey 或 auth.json 的 api 条目）", providerID),
			}
		}
		auth := localagent.AuthBearer
		if protocol == localagent.ProtocolAnthropic {
			auth = localagent.AuthXAPIKey
		}

		modelIDs := make([]string, 0, len(p.Models))
		for id := range p.Models {
			modelIDs = append(modelIDs, id)
		}
		sort.Strings(modelIDs)
		for _, rawID := range modelIDs {
			id := strings.TrimSpace(rawID)
			if id == "" {
				return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded,
					"OpenCode 的 provider %s 有模型缺少 id", providerID)
			}
			entry := p.Models[rawID]
			if entry.Limit.Context < 0 || entry.Limit.Output < 0 {
				return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded,
					"OpenCode 的模型 %s 的 limit 无效", rawID)
			}
			displayName := strings.TrimSpace(entry.Name)
			if displayName == "" {
				displayName = id
			}
			exposedID := id
			if multiple {
				exposedID = providerID + "-" + id
				displayName = providerID + "-" + displayName
			}
			if first, exists := seen[exposedID]; exists {
				return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded,
					"OpenCode 模型名冲突：provider %s 与 %s 都产生模型 %s", first, providerID, exposedID)
			}
			seen[exposedID] = providerID
			routes[exposedID] = localagent.Route{
				Endpoint:      localagent.Endpoint{Protocol: protocol, BaseURL: baseURL, APIKey: key, Auth: auth},
				UpstreamModel: id,
			}
			addUnique(&hosts, host)
			addUnique(&protocolsUsed, string(protocol))
			models = append(models, core.Model{
				ID: exposedID, Name: displayName,
				ContextWindow: entry.Limit.Context,
				MaxOutput:     entry.Limit.Output,
				Capabilities:  core.ModelCapabilities{Tools: true},
			})
		}
	}
	details = append(details,
		core.Detail{Label: "上游", Value: strings.Join(hosts, ", ")},
		core.Detail{Label: "上游协议", Value: strings.Join(protocolsUsed, ", ")},
		core.Detail{Label: "模型数", Value: fmt.Sprint(len(models))},
	)
	if usedAuthFile != "" {
		details = append(details, core.Detail{Label: "OpenCode auth", Value: usedAuthFile})
	}
	return localagent.Snapshot{
		Models: models, Routes: routes, Account: strings.Join(providerIDs, ", "), Details: details,
	}, nil
}

func protocolForNPM(npm string) (localagent.Protocol, error) {
	switch npm {
	case "@ai-sdk/openai-compatible":
		return localagent.ProtocolOpenAIChat, nil
	case "@ai-sdk/openai":
		return localagent.ProtocolResponses, nil
	case "@ai-sdk/anthropic":
		return localagent.ProtocolAnthropic, nil
	default:
		return "", fmt.Errorf("unsupported npm package %q", npm)
	}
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
		return "", errors.New("baseURL must not contain user info; use options.apiKey instead")
	}
	return u.Scheme + "://" + u.Host, nil
}

// resolveAPIKey expands {env:NAME} references; literal values are used as-is.
// An unresolved or empty result means "unset" so the auth file fallback can apply.
func resolveAPIKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "{env:") {
		trimmed = envRefPattern.ReplaceAllStringFunc(trimmed, func(match string) string {
			groups := envRefPattern.FindStringSubmatch(match)
			if len(groups) != 2 {
				return ""
			}
			return os.Getenv(groups[1])
		})
	}
	return strings.TrimSpace(trimmed)
}

type authLoadError struct {
	cause   error
	details []core.Detail
}

type authKeySet struct {
	entries map[string]authEntry
	path    string
}

// authPathCandidates returns the auth.json files to try, in priority order.
// An explicit authFile is authoritative and is not merged with fallback paths.
func (s *source) authPathCandidates() (candidates []string, explicit bool) {
	s.mu.RLock()
	explicitPath := strings.TrimSpace(s.authFile)
	s.mu.RUnlock()
	if explicitPath != "" {
		return []string{explicitPath}, true
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		candidates = append(candidates, filepath.Join(xdg, "opencode", "auth.json"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".local", "share", "opencode", "auth.json"))
	}
	if runtime.GOOS == "windows" {
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			candidates = append(candidates, filepath.Join(local, "opencode", "auth.json"))
		}
	}
	return candidates, false
}

// loadAuthKeys reads the first existing auth file. Missing files are not an
// error; malformed or unreadable files are surfaced as degraded.
func (s *source) loadAuthKeys() (*authKeySet, *authLoadError) {
	candidates, explicit := s.authPathCandidates()
	for _, candidate := range candidates {
		data, err := os.ReadFile(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if explicit {
					// explicit authFile missing: treat as no credentials
					return nil, nil
				}
				continue
			}
			return nil, &authLoadError{
				cause: err, details: []core.Detail{{Label: "OpenCode auth", Value: candidate}},
			}
		}
		var entries map[string]authEntry
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil, &authLoadError{
				cause:   err,
				details: []core.Detail{{Label: "OpenCode auth", Value: candidate}},
			}
		}
		return &authKeySet{entries: entries, path: candidate}, nil
	}
	return nil, nil
}
