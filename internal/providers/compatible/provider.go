// Package compatible 提供配置声明型上游的协议实现（OpenAI Chat、Anthropic Messages、Responses）。
// 每个实现都满足 providers.Driver，由配置中的 providers.<id>.type 选择；实例 ID 来自配置键，
// 不是固定的 provider 名称。
package compatible

import (
	"encoding/json"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

type driver struct {
	typ      string
	protocol localagent.Protocol
}

// Drivers 返回可注册到 provider 实例解析的三个协议实现。
func Drivers() []providers.Driver {
	return []providers.Driver{
		&driver{typ: "openai-completions", protocol: localagent.ProtocolOpenAIChat},
		&driver{typ: "anthropic-messages", protocol: localagent.ProtocolAnthropic},
		&driver{typ: "responses", protocol: localagent.ProtocolResponses},
	}
}

func (d *driver) Type() string { return d.typ }

func (d *driver) New(id string, deps providers.Deps, config json.RawMessage) (core.Provider, error) {
	current := deps.CurrentConfig
	if current == nil {
		initial := append(json.RawMessage(nil), config...)
		current = func() json.RawMessage { return initial }
	}
	src := &source{protocol: d.protocol, raw: current}
	return localagent.New(core.Meta{
		ID:          id,
		Name:        id,
		Description: driverDescription(d.protocol),
	}, deps.HTTPClient, src), nil
}

func driverDescription(protocol localagent.Protocol) string {
	switch protocol {
	case localagent.ProtocolAnthropic:
		return "Anthropic Messages 兼容上游"
	case localagent.ProtocolResponses:
		return "OpenAI Responses 兼容上游"
	default:
		return "OpenAI Chat Completions 兼容上游"
	}
}
