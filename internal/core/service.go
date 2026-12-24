package core

import (
	"context"
	"encoding/json"
)

// Provider 是各上游适配器实现的协议边界。
type Provider interface {
	Meta() Meta
	Status(ctx context.Context) Status
	Models(ctx context.Context) (Catalog, error)
	Chat(ctx context.Context, req ChatRequest, emit EventSink) error
	Close() error
}

// Refresher 是支持主动刷新模型目录的 Provider 能力。
type Refresher interface {
	Refresh(ctx context.Context) error
}

// Diagnoser 是支持主动诊断的 Provider 能力。
type Diagnoser interface {
	Diagnose(ctx context.Context) []Detail
}

// ConfigField 描述 Provider 的一个可配置字段。
type ConfigField struct {
	Name     string
	Label    string
	Type     string // string | int | bool | select
	Options  []string
	Required bool
	Readonly bool
	Hint     string
}

// Configurable 是支持读写配置的 Provider 能力。
type Configurable interface {
	ConfigFields() []ConfigField
	GetConfig() json.RawMessage
	SetConfig(ctx context.Context, raw json.RawMessage) error
}

// Service 是数据面暴露给接入层的统一入口。
type Service interface {
	Chat(ctx context.Context, providerID string, req ChatRequest, emit EventSink) error
	Catalog(ctx context.Context, providerID string) (Catalog, error)
	Status(ctx context.Context, providerID string) (Status, error)
	CountTokens(ctx context.Context, providerID string, req ChatRequest) (int, error)
	CountOutput(events []StreamEvent) int
	CounterName() string
	RecordParseError(ctx context.Context, providerID, protocol, requestedModel string, err error)
}
