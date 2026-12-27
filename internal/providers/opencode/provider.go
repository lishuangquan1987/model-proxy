// Package opencode exposes models configured in OpenCode's opencode.json(c) as a local model provider.
package opencode

import (
	"encoding/json"
	"log/slog"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/discovery"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

// Kind 是 OpenCode 模型来源的发现标识。
var Kind = discovery.Kind{
	ID:          "opencode",
	Name:        "OpenCode",
	Description: "OpenCode opencode.json(c) 中显式配置的模型提供商",
}

// New 根据 OpenCode provider 配置构造本地模型提供者。
func New(deps providers.Deps, raw json.RawMessage) (core.Provider, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg, err := decodeProviderConfig(raw, logger)
	if err != nil {
		return nil, err
	}
	src := &source{configPath: cfg.ConfigPath, configDir: cfg.ConfigDir, authFile: cfg.AuthFile, logger: logger}
	return localagent.New(core.Meta{ID: Kind.ID, Name: Kind.Name, Description: Kind.Description}, deps.HTTPClient, src), nil
}
