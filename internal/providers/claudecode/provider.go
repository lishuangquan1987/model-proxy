// Package claudecode exposes models configured for Claude Code as a local model provider.
package claudecode

import (
	"encoding/json"
	"log/slog"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/discovery"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

// Kind 是 Claude Code 模型来源的发现标识。
var Kind = discovery.Kind{
	ID:          "claude-code",
	Name:        "Claude Code",
	Description: "Claude Code settings 中显式配置的模型",
}

// New 根据 Claude Code provider 配置构造本地模型提供者。
func New(deps providers.Deps, raw json.RawMessage) (core.Provider, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg, err := decodeProviderConfig(raw, logger)
	if err != nil {
		return nil, err
	}
	src := &source{configDir: cfg.ConfigDir, logger: logger}
	return localagent.New(core.Meta{ID: Kind.ID, Name: Kind.Name, Description: Kind.Description}, deps.HTTPClient, src), nil
}
