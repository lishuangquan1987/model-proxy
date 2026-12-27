package compatible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

type upstreamConfig struct {
	BaseURL string        `json:"baseURL"`
	APIKey  string        `json:"apiKey"`
	Auth    string        `json:"auth"`
	Models  []modelConfig `json:"models"`
}

type modelConfig struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ContextWindow int      `json:"contextWindow"`
	MaxOutput     int      `json:"maxOutput"`
	Images        bool     `json:"images"`
	Tools         *bool    `json:"tools"`
	Reasoning     bool     `json:"reasoning"`
	Efforts       []string `json:"efforts"`
}

type source struct {
	protocol localagent.Protocol
	raw      func() json.RawMessage
}

func (s *source) ConfigFields() []core.ConfigField {
	// 结构化的上游 config 由一个实例整体管理，界面表单走 /api/providers 而不是通用 config 字段接口。
	return nil
}

// GetConfig 返回脱敏后的上游 config 副本：非空 apiKey 替换为 "****"。
func (s *source) GetConfig() json.RawMessage {
	if s == nil || s.raw == nil {
		return json.RawMessage(`{}`)
	}
	trimmed := bytes.TrimSpace(s.raw())
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil || fields == nil {
		return json.RawMessage(`{}`)
	}
	for key, value := range fields {
		if !strings.EqualFold(key, "apiKey") {
			continue
		}
		var secret string
		if err := json.Unmarshal(value, &secret); err == nil && secret != "" {
			fields[key] = json.RawMessage(`"****"`)
		}
	}
	masked, err := json.Marshal(fields)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return masked
}

func (s *source) SetConfig(context.Context, json.RawMessage) error {
	return &core.Error{
		Code:    core.CodeUnsupported,
		Message: "请在桌面 Provider 详情/编辑表单或 /api/providers 管理端点修改该上游配置",
	}
}

// Load 每次读取该实例最新的 config 块，转换为单端点 localagent 快照。
func (s *source) Load(ctx context.Context) (localagent.Snapshot, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return localagent.Snapshot{}, err
		}
	}
	if s == nil || s.raw == nil {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateNeedsLogin, "尚未配置该上游的 baseURL、API Key 与模型")
	}
	trimmed := bytes.TrimSpace(s.raw())
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateNeedsLogin, "尚未配置该上游的 baseURL、API Key 与模型")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err == nil && len(fields) == 0 {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateNeedsLogin, "尚未配置该上游的 baseURL、API Key 与模型")
	}
	var cfg upstreamConfig
	if err := json.Unmarshal(trimmed, &cfg); err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "上游 config 配置无效", Cause: err,
		}
	}
	host, err := validateBaseURL(cfg.BaseURL)
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "上游 baseURL 无效", Cause: err,
		}
	}
	if len(cfg.Models) == 0 {
		return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "上游没有配置模型")
	}
	auth, err := parseAuth(cfg.Auth, s.protocol)
	if err != nil {
		return localagent.Snapshot{}, &localagent.LoadError{
			State: core.StateDegraded, Message: "上游 auth 无效（支持 bearer、x-api-key）", Cause: err,
		}
	}
	models := make([]core.Model, 0, len(cfg.Models))
	seen := make(map[string]bool, len(cfg.Models))
	for _, mc := range cfg.Models {
		model, err := upstreamModel(mc)
		if err != nil {
			return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "上游模型配置无效：%v", err)
		}
		if seen[model.ID] {
			return localagent.Snapshot{}, localagent.LoadErrorf(core.StateDegraded, "上游模型 id 重复：%s", model.ID)
		}
		seen[model.ID] = true
		models = append(models, model)
	}
	return localagent.Snapshot{
		Models: models,
		Endpoint: localagent.Endpoint{
			Protocol: s.protocol,
			BaseURL:  strings.TrimSpace(cfg.BaseURL),
			APIKey:   strings.TrimSpace(cfg.APIKey),
			Auth:     auth,
		},
		Account: host,
		Details: []core.Detail{
			{Label: "上游", Value: host},
			{Label: "上游协议", Value: string(s.protocol)},
			{Label: "模型数", Value: fmt.Sprint(len(models))},
		},
	}, nil
}

func parseAuth(raw string, protocol localagent.Protocol) (localagent.AuthMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		if protocol == localagent.ProtocolAnthropic {
			return localagent.AuthXAPIKey, nil
		}
		return localagent.AuthBearer, nil
	case "bearer":
		return localagent.AuthBearer, nil
	case "x-api-key":
		return localagent.AuthXAPIKey, nil
	default:
		return "", errors.New("unsupported auth mode")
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
		return "", errors.New("baseURL must not contain user info; use config.apiKey instead")
	}
	return u.Scheme + "://" + u.Host, nil
}

func upstreamModel(mc modelConfig) (core.Model, error) {
	id := strings.TrimSpace(mc.ID)
	if id == "" {
		return core.Model{}, errors.New("model id is empty")
	}
	if mc.ContextWindow < 0 || mc.MaxOutput < 0 {
		return core.Model{}, errors.New("contextWindow/maxOutput must not be negative")
	}
	name := strings.TrimSpace(mc.Name)
	if name == "" {
		name = id
	}
	tools := true
	if mc.Tools != nil {
		tools = *mc.Tools
	}
	efforts := make([]string, 0, len(mc.Efforts))
	seen := make(map[string]bool, len(mc.Efforts))
	for _, effort := range mc.Efforts {
		effort = strings.TrimSpace(effort)
		if effort == "" || seen[effort] {
			continue
		}
		seen[effort] = true
		efforts = append(efforts, effort)
	}
	sort.Strings(efforts)
	return core.Model{
		ID:            id,
		Name:          name,
		ContextWindow: mc.ContextWindow,
		MaxOutput:     mc.MaxOutput,
		Capabilities: core.ModelCapabilities{
			Images:    mc.Images,
			Tools:     tools,
			Reasoning: mc.Reasoning || len(efforts) > 0,
			Efforts:   efforts,
		},
	}, nil
}
