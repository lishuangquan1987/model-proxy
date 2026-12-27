// Package deepseek exposes models configured in the DeepSeek TUI config.toml as a local model provider.
package deepseek

import (
	"encoding/json"
	"log/slog"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/discovery"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

// Kind 是 DeepSeek TUI 模型来源的发现标识。
var Kind = discovery.Kind{
	ID:          "deepseek",
	Name:        "DeepSeek TUI",
	Description: "DeepSeek TUI config.toml 中显式配置的模型与端点",
}

// New 根据 DeepSeek TUI provider 配置构造本地模型提供者。
func New(deps providers.Deps, raw json.RawMessage) (core.Provider, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg, err := decodeProviderConfig(raw, logger)
	if err != nil {
		return nil, err
	}
	src := &source{home: cfg.Home, configPath: cfg.ConfigPath, logger: logger}
	return localagent.New(core.Meta{ID: Kind.ID, Name: Kind.Name, Description: Kind.Description}, deps.HTTPClient, src), nil
}
