package qwen

import (
	"bytes"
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
	"github.com/lishuangquan/model-proxy/internal/jsonc"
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
		return providerConfig{}, fmt.Errorf("parse Qwen Code config: %w", err)
	}
	if logger != nil {
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if _, known := knownConfigFields[key]; !known {
				logger.Warn("unknown Qwen Code provider config field ignored", "field", key)
			}
		}
	}
	var cfg providerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return providerConfig{}, fmt.Errorf("parse Qwen Code config: %w", err)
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
		Name: "configDir", Label: "Qwen Code 配置目录", Type: "string",
		Hint: "留空用 QWEN_HOME 或 ~/.qwen",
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

func (s *source) homeDir() (string, error) {
	s.mu.RLock()
	dir := s.configDir
	s.mu.RUnlock()
	if dir != "" {
		return dir, nil
	}
	if env := strings.TrimSpace(os.Getenv("QWEN_HOME")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve Qwen Code config: %w", err)
	}
	return filepath.Join(home, ".qwen"), nil
}

type modelEntry struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	EnvKey           string `json:"envKey"`
	BaseURL          string `json:"baseUrl"`
	WireAPI          string `json:"wireApi"`
	GenerationConfig struct {
		ContextWindowSize int             `json:"contextWindowSize"`
		Modalities        map[string]bool `json:"modalities"`
	} `json:"generationConfig"`
}

type settingsFile struct {
	Env              map[string]string       `json:"env"`
	ModelProviders   map[string][]modelEntry `json:"modelProviders"`
	ProviderProtocol map[string]string       `json:"providerProtocol"`
}

// Load 读取 Qwen Code 用户级 settings.json 的 modelProviders 显式配置。
func (s *source) Load(ctx context.Context) (localagent.Snapshot, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return localagent.Snapshot{}, err
		}
	}
	dir, err := s.homeDir()
	if err != nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "%v", err)
	}
	settingsPath := filepath.Join(dir, "settings.json")
	envPath := filepath.Join(dir, ".env")
	details := []core.Detail{
		{Label: "Qwen Code 配置", Value: settingsPath},
		{Label: "Qwen Code .env", Value: envPath},
	}
	data, err := os.ReadFile(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "未找到 Qwen Code 的 settings.json", Details: details,
		}
	}
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "无法读取 Qwen Code 配置", Details: details, Cause: err,
		}
	}
	var settings settingsFile
	stripped, err := jsonc.Strip(data)
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "Qwen Code 的 settings.json 无效", Details: details, Cause: err,
		}
	}
	if err := json.Unmarshal(stripped, &settings); err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "Qwen Code 的 settings.json 无效", Details: details, Cause: err,
		}
	}
	if len(settings.ModelProviders) == 0 {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateNeedsLogin, Message: "Qwen Code 未配置 modelProviders", Details: details,
		}
	}
	dotenv := readDotEnv(envPath)
	providerIDs := make([]string, 0, len(settings.ModelProviders))
	for id := range settings.ModelProviders {
		providerIDs = append(providerIDs, id)
	}
	sort.Strings(providerIDs)
	multipleGroups := len(providerIDs) > 1
	// Qwen 同一 provider 组内各模型可以有不同的 wireApi / baseUrl / envKey，因此始终按模型提供路由。
	routes := make(map[string]localagent.Route)
	var models []core.Model
	seenModels := make(map[string]string)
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

	for _, providerID := range providerIDs {
		entries := settings.ModelProviders[providerID]
		if len(entries) == 0 {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Details: details,
				Message: fmt.Sprintf("Qwen Code 的 provider %s 没有配置模型", providerID),
			}
		}
		protocolSpec := strings.TrimSpace(providerID)
		if mapped := strings.TrimSpace(settings.ProviderProtocol[providerID]); mapped != "" {
			protocolSpec = mapped
		}
		baseProtocol, fixed, err := resolveProtocolSpec(protocolSpec)
		if err != nil {
			return localagent.Snapshot{}, &localagent.LoadError{
				State: core.StateDegraded, Details: details,
				Message: fmt.Sprintf("Qwen Code 暂不支持 provider %s 的协议类型 %q", providerID, protocolSpec),
			}
		}
		for _, entry := range entries {
			id := strings.TrimSpace(entry.ID)
			if id == "" {
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateDegraded, Details: details,
					Message: fmt.Sprintf("Qwen Code 的 provider %s 有模型缺少 id", providerID),
				}
			}
			protocol := baseProtocol
			wireUI := strings.ToLower(strings.TrimSpace(entry.WireAPI))
			switch {
			case wireUI == "":
				// inherit the provider's base protocol (openai-responses defaults to Responses)
			case fixed:
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateDegraded, Details: details,
					Message: fmt.Sprintf("Qwen Code 的模型 %s 的 wireApi %q 与固定协议类型不一致", id, entry.WireAPI),
				}
			case wireUI == "chat-completions":
				protocol = localagent.ProtocolOpenAIChat
			case wireUI == "responses":
				protocol = localagent.ProtocolResponses
			default:
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateDegraded, Details: details,
					Message: fmt.Sprintf("Qwen Code 的模型 %s 使用了不支持的 wireApi %q", id, entry.WireAPI),
				}
			}
			baseURL := strings.TrimSpace(entry.BaseURL)
			if baseURL == "" {
				switch providerID {
				case "openai":
					baseURL = "https://api.openai.com/v1"
				case "anthropic":
					baseURL = "https://api.anthropic.com"
				default:
					return localagent.Snapshot{}, &localagent.LoadError{
						State: core.StateDegraded, Details: details,
						Message: fmt.Sprintf("Qwen Code 的 provider %s 的模型 %s 未配置 baseUrl", providerID, id),
					}
				}
			}
			host := endpointHost(baseURL)
			if host == "" {
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateDegraded, Details: details,
					Message: fmt.Sprintf("Qwen Code 的模型 %s 的 baseUrl 无效", id),
				}
			}
			envKey := strings.TrimSpace(entry.EnvKey)
			if envKey == "" {
				if protocol == localagent.ProtocolAnthropic {
					envKey = "ANTHROPIC_API_KEY"
				} else {
					envKey = "OPENAI_API_KEY"
				}
			}
			apiKey := resolveEnv(envKey, settings.Env, dotenv)
			if apiKey == "" {
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateNeedsLogin, Details: details,
					Message: fmt.Sprintf("Qwen Code 未找到环境变量 %s（provider %s，模型 %s）", envKey, providerID, id),
				}
			}
			if entry.GenerationConfig.ContextWindowSize < 0 {
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateDegraded, Details: details,
					Message: fmt.Sprintf("Qwen Code 的模型 %s 的 contextWindowSize 无效", id),
				}
			}
			displayName := strings.TrimSpace(entry.Name)
			if displayName == "" {
				displayName = id
			}
			exposedID := id
			if multipleGroups {
				exposedID = providerID + "-" + id
				displayName = providerID + "-" + displayName
			}
			if first, exists := seenModels[exposedID]; exists {
				return localagent.Snapshot{}, &localagent.LoadError{
					State: core.StateDegraded, Details: details,
					Message: fmt.Sprintf("Qwen Code 模型名冲突：provider %s 与 %s 都产生模型 %s", first, providerID, exposedID),
				}
			}
			seenModels[exposedID] = providerID
			auth := localagent.AuthBearer
			if protocol == localagent.ProtocolAnthropic {
				auth = localagent.AuthXAPIKey
			}
			endpoint := localagent.Endpoint{Protocol: protocol, BaseURL: baseURL, APIKey: apiKey, Auth: auth}
			routes[exposedID] = localagent.Route{Endpoint: endpoint, UpstreamModel: id}
			addUnique(&hosts, host)
			addUnique(&protocolsUsed, string(protocol))
			models = append(models, core.Model{
				ID: exposedID, Name: displayName,
				ContextWindow: entry.GenerationConfig.ContextWindowSize,
				Capabilities: core.ModelCapabilities{
					Images: entry.GenerationConfig.Modalities["image"],
					Tools:  true,
				},
			})
		}
	}
	details = append(details,
		core.Detail{Label: "上游", Value: strings.Join(hosts, ", ")},
		core.Detail{Label: "上游协议", Value: strings.Join(protocolsUsed, ", ")},
		core.Detail{Label: "Qwen 提供商", Value: strings.Join(providerIDs, ", ")},
		core.Detail{Label: "模型数", Value: fmt.Sprint(len(models))},
	)
	return localagent.Snapshot{
		Models: models, Routes: routes, Account: strings.Join(providerIDs, ", "), Details: details,
	}, nil
}

// resolveProtocolSpec maps Qwen's auth/protocol type to the localagent base protocol.
// fixed=true means model wireApi must stay empty: Anthropic does not accept a wireApi override,
// while OpenAI protocol types (openai / openai-responses and custom mappings) allow one.
func resolveProtocolSpec(spec string) (protocol localagent.Protocol, fixed bool, err error) {
	switch strings.ToLower(spec) {
	case "openai":
		return localagent.ProtocolOpenAIChat, false, nil
	case "openai-responses":
		return localagent.ProtocolResponses, false, nil
	case "anthropic":
		return localagent.ProtocolAnthropic, true, nil
	default:
		return "", false, errors.New("unsupported Qwen protocol type")
	}
}

func endpointHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func resolveEnv(name string, settingsEnv, dotenv map[string]string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	if value := strings.TrimSpace(dotenv[name]); value != "" {
		return value
	}
	return strings.TrimSpace(settingsEnv[name])
}

// readDotEnv parses KEY=VALUE lines from <QWEN_HOME>/.env with dotenv-style inline comments,
// quoted values, optional "export" prefixes and a UTF-8 BOM. Missing/unreadable files are ignored.
func readDotEnv(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	out := map[string]string{}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(line[len("export"):])
		}
		key, rawValue, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if value, ok := parseDotEnvValue(rawValue); ok && value != "" {
			out[key] = value
		}
	}
	return out
}

func parseDotEnvValue(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", true
	}
	switch raw[0] {
	case '"':
		return parseQuotedDotEnvValue(raw, '"')
	case '\'':
		return parseQuotedDotEnvValue(raw, '\'')
	default:
		// Node dotenv (used by Qwen Code) ends unquoted values at '#'; a literal '#'
		// must be written inside quotes.
		if idx := strings.IndexByte(raw, '#'); idx >= 0 {
			raw = raw[:idx]
		}
		return strings.TrimSpace(raw), true
	}
}

// parseQuotedDotEnvValue parses a quoted dotenv value and ignores whitespace and a trailing # comment.
// Double-quoted values support the common dotenv escapes (\n, \r, \t, \", \\); single-quoted values are literal.
func parseQuotedDotEnvValue(raw string, quote byte) (string, bool) {
	if len(raw) < 2 || raw[0] != quote {
		return "", false
	}
	var b strings.Builder
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		if c == quote {
			rest := strings.TrimSpace(raw[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return "", false
			}
			return b.String(), true
		}
		if quote == '"' && c == '\\' {
			if i+1 >= len(raw) {
				return "", false
			}
			i++
			switch raw[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '"', '\\':
				b.WriteByte(raw[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(raw[i])
			}
			continue
		}
		b.WriteByte(c)
	}
	return "", false
}
