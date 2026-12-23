# 核心接口

目标：接口**通用**（不绑死 OpenAI、不绑死 WorkBuddy）、**简洁**（主接口只有 5 个方法，其余能力用可选接口扩展）。

设计原则：

1. `core` 只放领域类型与接口，不依赖 Gin、MyGo、`http.ResponseWriter` 或任何 provider。
2. provider 只负责“模型来源”：登录态、模型目录、调用上游；不感知客户端用 OpenAI 还是 Anthropic。
3. protocol 适配器只负责“对外协议”：解析请求、编码响应/事件；不感知 provider 细节。
4. 统一请求与统一事件是唯一跨界数据；协议特有字段在边界处转换。
5. 新能力优先用**可选接口**扩展，不膨胀 `Provider` 主接口。

## 1. 统一请求

```go
package core

import (
	"context"
	"encoding/json"
	"time"
)

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type ChatRequest struct {
	Model       string
	Messages    []Message
	Tools       []Tool
	ToolChoice  *ToolChoice
	MaxTokens   int
	Temperature *float64
	TopP        *float64
	Stop        []string
	Reasoning   *Reasoning
}
```

- 不含 `Stream`：provider 永远产生事件流；是否流式返回由 protocol 层决定（非流式 = 聚合事件）。
- `Model` 是已解析后的上游模型 id（别名、白名单由 gateway 处理）。
- 指针字段表示“未传”，与传 0 / false 区分。

```go
type Message struct {
	Role  Role
	Parts []Part
}

type PartType string

const (
	PartText       PartType = "text"
	PartImage      PartType = "image"
	PartToolCall   PartType = "tool_call"
	PartToolResult PartType = "tool_result"
	PartThinking   PartType = "thinking"
)

type Part struct {
	Type       PartType
	Text       string      // text / thinking
	Image      *Image      // image
	ToolCall   *ToolCall   // tool_call（assistant）
	ToolResult *ToolResult // tool_result（tool）
}

type Image struct {
	URL       string // http(s) 或 data: URI
	MediaType string // 可选，例如 image/png
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage // 完整参数对象
}

type ToolResult struct {
	CallID  string
	Content string
	IsError bool
}

type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage // JSON Schema (object)
}

type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = "auto"
	ToolChoiceNone     ToolChoiceMode = "none"
	ToolChoiceRequired ToolChoiceMode = "required"
	ToolChoiceTool     ToolChoiceMode = "tool"
)

type ToolChoice struct {
	Mode ToolChoiceMode
	Name string // Mode == tool 时必填
}

type Reasoning struct {
	Effort       string // low | medium | high | xhigh | max；空表示未指定
	BudgetTokens int    // 预算写法（如 Anthropic thinking）；0 表示未指定
}
```

## 2. 统一流式事件

所有输出（推理、正文、工具调用、用量）都表达为一条事件流：

```go
type EventKind string

const (
	EventStart          EventKind = "start"
	EventReasoningDelta EventKind = "reasoning_delta"
	EventTextDelta      EventKind = "text_delta"
	EventToolCallStart  EventKind = "tool_call_start"
	EventToolCallDelta  EventKind = "tool_call_delta"
	EventFinish         EventKind = "finish"
)

type FinishReason string

const (
	FinishStop      FinishReason = "stop"
	FinishLength    FinishReason = "length"
	FinishToolCalls FinishReason = "tool_calls"
	FinishContent   FinishReason = "content_filter"
)

type Usage struct {
	InputTokens  int
	OutputTokens int
}

type StreamEvent struct {
	Kind       EventKind
	MessageID  string // start
	Model      string // start
	Text       string // reasoning_delta / text_delta
	ToolCallID string // tool_call_start / tool_call_delta
	ToolName   string // tool_call_start
	ArgsDelta  string // tool_call_delta

	FinishReason FinishReason // finish
	Usage        *Usage       // finish，可为 nil
}

// 返回非 nil 表示下游不可写（客户端断开或写失败），provider 应立即中止上游。
type EventSink func(StreamEvent) error
```

事件约定：

- 每次 `Chat` 必须以 `start` 开始、以 `finish` 结束；中途出错直接返回 error。
- 每个 delta 立即 emit，不要在 provider 内缓冲整段输出。
- 工具调用按 `tool_call_start` → 若干个 `tool_call_delta` 顺序发出；并行工具调用用 `ToolCallID` 区分。
- 客户端断开时 `ctx` 被取消，provider 必须停止读上游并返回。

## 3. Provider 主接口

```go
type Provider interface {
	Meta() Meta
	Status(ctx context.Context) Status
	Models(ctx context.Context) (Catalog, error)
	Chat(ctx context.Context, req ChatRequest, emit EventSink) error
	Close() error
}
```

只读且必须快速返回（UI 会周期刷新，不能阻塞在远端请求上）：

```go
type Meta struct {
	ID          string // 与 URL 第一段一致，如 workbuddy
	Name        string
	Description string
}

type State string

const (
	StateReady       State = "ready"
	StateNeedsLogin  State = "needs_login"
	StateDegraded    State = "degraded"
	StateUnavailable State = "unavailable"
)

type Detail struct {
	Label string
	Value string
}

type Status struct {
	State   State
	Account string   // 可选，脱敏账号标签，如 180****0331
	Message string   // 一句话状态或错误
	Details []Detail // 给 UI 的通用键值诊断信息
}
```

模型目录：

```go
type Source string

const (
	SourceLive     Source = "live"
	SourceCache    Source = "cache"
	SourceFallback Source = "fallback"
)

type Catalog struct {
	Models    []Model
	Source    Source
	FetchedAt time.Time
}

type Model struct {
	ID            string
	Name          string
	ContextWindow int // token 数
	MaxOutput     int // token 数
	Capabilities  ModelCapabilities
}

type ModelCapabilities struct {
	Images    bool
	Tools     bool
	Reasoning bool
	Efforts   []string // 支持的推理档位；空表示未声明
}
```

`Models` 的实时拉取、缓存与内置兜底由 provider 内部负责；返回的 `Source` 告诉 UI 当前是哪一层。全部不可用时返回 error。

统一错误：

```go
type ErrorCode string

const (
	CodeInvalidRequest      ErrorCode = "invalid_request"
	CodeUnsupported         ErrorCode = "unsupported"
	CodeNotFound            ErrorCode = "not_found"
	CodeNeedsLogin          ErrorCode = "needs_login"
	CodePermission          ErrorCode = "permission"
	CodeRateLimited         ErrorCode = "rate_limited"
	CodeUpstreamUnavailable ErrorCode = "upstream_unavailable"
	CodeInternal            ErrorCode = "internal"
)

type Error struct {
	Code    ErrorCode
	Message string
	Cause   error
}
```

## 4. 可选接口

慢操作和附加能力不塞进主接口，按需实现即可：

```go
// UI 的“刷新登录 / 刷新模型”按钮。
type Refresher interface {
	Refresh(ctx context.Context) error
}

// UI 的“诊断”面板，返回可展示的键值信息（不含 token）。
type Diagnoser interface {
	Diagnose(ctx context.Context) []Detail
}
```

- 判断方式：`if r, ok := p.(core.Refresher); ok { ... }`。
- 将来的 embeddings、rerank、responses 等按独立可选接口扩展，不修改 `Provider`。

## 5. 协议层与 gateway 的边界

protocol 适配器只依赖下面这个窄接口，不接触 provider：

```go
// 由 gateway 实现。
type Service interface {
	Chat(ctx context.Context, providerID string, req ChatRequest, emit EventSink) error
	Catalog(ctx context.Context, providerID string) (Catalog, error)
	Status(ctx context.Context, providerID string) (Status, error)
}
```

`Service.Chat` 内部完成：provider 查找 → 别名与白名单 → 包装 sink（日志、用量、耗时）→ 调用 `provider.Chat` → 错误收口。

```go
// 协议适配器的形态（以 http.Handler 为例，不限定路由框架）。
func NewMessagesHandler(svc core.Service) http.Handler
func NewChatCompletionsHandler(svc core.Service) http.Handler
```

协议适配器负责：解析本协议请求为 `ChatRequest`、把 `StreamEvent` 编码为本协议 SSE/JSON、把 `core.Error` 映射为本协议错误体。它不解析模型别名，也不读任何凭据。

## 6. 注册、发现与依赖注入

```go
// internal/providers
type Deps struct {
	Logger     *slog.Logger
	HTTPClient *http.Client
	DataDir    string // 本 provider 可用的私有数据目录
}

// 一个 provider 插件。New 为 nil 表示“只发现、暂不可用”。
type Plugin struct {
	Kind   discovery.Kind
	New    func(deps Deps, raw json.RawMessage) (core.Provider, error)
	Detect discovery.Detector // 可为 nil
}
```

```go
// internal/providers/all
func Plugins() []providers.Plugin {
	return []providers.Plugin{
		{Kind: workbuddy.Kind, New: workbuddy.New, Detect: workbuddy.Detector()},
		{Kind: coder.Kind, New: coder.New, Detect: coder.Detector()},
		{Kind: codex.Kind, Detect: codex.Detector()}, // 先只发现
	}
}
```

**新增一个本地 Agent 只需要四步**：

1. 新建 `internal/providers/<id>/`，实现 `core.Provider`，可选实现 `discovery.Detector`；
2. 定义并解析自己的配置结构（凭据位置、上游地址等）；
3. 在 `Plugins()` 里加一行（`New`、`Detect` 都可留空）；
4. 用 `httptest.Server` 模拟上游写单测，不需要真实登录。

不需要改：Gin 路由（`/{id}/v1/...` 自动可用）、OpenAI/Anthropic 转换、日志与鉴权中间件、模型启停/别名、UI 页面（由 `Meta`/`Status`/`Models`/`Detail` 通用渲染）。本地发现的规则见 [本地应用发现](discovery.md)。

## 7. 消耗统计的边界

统计不增加任何 `Provider` 方法：`StreamEvent.Usage`（随 `finish` 事件）是唯一数据源。gateway 包装 sink 时采集事件，并在 `Service.Chat` 收尾写一条记录；上游缺失 `Usage` 时由 gateway 估算并标记。规则见 [Token 消耗统计](usage.md)。

