// Package providers 定义 provider 插件的注册项与构造依赖。
package providers

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/discovery"
)

// Deps 是构造单个 provider 所需的进程级依赖。
type Deps struct {
	Logger     *slog.Logger
	HTTPClient *http.Client
	DataDir    string // <dataDir>/providers/<id>，本 provider 私有目录
}

// Plugin 是 provider 的注册项；New 为 nil 表示只发现、暂不可用。
type Plugin struct {
	Kind   discovery.Kind
	New    func(deps Deps, raw json.RawMessage) (core.Provider, error) // raw 为去掉 enabled 后的 config.providers[id]
	Detect discovery.Detector                                          // 可为 nil
}
