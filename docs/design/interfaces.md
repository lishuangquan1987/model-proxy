# 核心接口

目标：接口**通用**（不绑死 OpenAI、不绑死 WorkBuddy）、**简洁**（主接口只有 5 个方法，其余能力用可选接口扩展）。

设计原则：

1. `core` 只放领域类型与接口，不依赖 Gin、MyGo、`http.ResponseWriter` 或任何 provider。
2. provider 只负责“模型来源”：登录态、模型目录、调用上游；不感知客户端用 OpenAI 还是 Anthropic。
3. protocol 适配器只负责“对外协议”：解析请求、编码响应/事件；不感知 provider 细节。
4. 统一请求与统一事件是唯一跨界数据；协议特有字段在边界处转换。
5. 新能力优先用**可选接口**扩展，不膨胀 `Provider` 主接口。

> 本文已按 [澄清结论](../clarifications.md) 定稿：A6–A14、A25 等结论已体现在类型与接口中。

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
	RoleDeveloper Role = "developer" // OpenAI 入站保留；上游 OpenAI 方言编码时降级为 system
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type ChatRequest struct {
	Model               string
	Messages            []Message
	Tools               []Tool
	ToolChoice          *ToolChoice
	MaxTokens           *int // 指针区分「未传」与 0
	MaxCompletionTokens *int // OpenAI 新模型字段；与 MaxTokens 同时出现时优先，冲突报 400
	Temperature         *float64
	TopP                *float64
	TopK                *int     // Anthropic 专有；OpenAI 入站不产生
	Stop                []string // 归一为 []string，最多 4 条且不含空串
	Reasoning           *Reasoning
	N                   int // >1 在 v1 返回 unsupported
}
```

- 不含 `Stream`：provider 永远产生事件流；是否流式返回由 protocol 层决定（非流式 = 聚合事件）。
- `Model` 是已解析后的上游模型 id（别名、白名单由 gateway 处理）。
- 指针字段表示“未传”，与传 0 / false 区分。
- OpenAI 入站同时传 `max_tokens` 与 `max_completion_tokens` 且值不等时返回 400 `invalid_request`；两者均未传时不下发；Anthropic 出站 `max_tokens` 缺省 4096。已知边界：出站尚未按目标模型 `core.Model.MaxOutput` 截断，依赖上游拒绝超限值。`max_tokens`/`max_completion_tokens` 必须 > 0，`top_p` 在 `[0,1]`，`top_k` > 0，thinking 预算不能为负；OpenAI Chat 上游不接受 `top_k`，Responses 上游不接受 `stop`，均返回 400 `invalid_request`。空消息列表不会被编码成 JSON `null`（三协议均编码为空数组，交由上游按无效请求拒绝）。
- `MaxOutput <= 0` 视为未知，不设上限，Anthropic 出站缺省仍为 4096。
- Anthropic 入站 `thinking.budget_tokens > 0` 时强制 `Temperature = 1`，且 `BudgetTokens >= 有效 max_tokens` 返回 400 `invalid_request`；`Temperature` 越界（OpenAI `[0,2]`、Anthropic `[0,1]`）返回 400 `invalid_request`；`Reasoning.Effort` 不在模型 `Efforts` 内返回 400 `invalid_request`。
- 已知但 v1 不支持的字段（`n > 1`、`response_format`、`logprobs`）返回 400 `unsupported`；其余未知字段忽略并打 debug 日志。
- OpenAI `stop` 超 4 条或含空串返回 400 `invalid_request`；Anthropic 出站 `stop_sequences` 最多 4 条且不含空串。
- Anthropic 顶层 `system`（string 或 `[]ContentBlock`）归一为 `Messages` 前置 `RoleSystem` 消息（多段存为多个 `PartText`）；v1 忽略 `cache_control`。
- `role: "developer"` 在 core 保留 `RoleDeveloper`，`wire/openai` 上游编码统一降级为 `system`；Anthropic 出站归入顶层 `system`。

```go
type Message struct {
	Role  Role
	Parts []Part
}

type PartType string

const (
	PartText       PartType = "text"
	PartImage      PartType = "image"
	PartToolCall   PartType = "tool_call"   // assistant
	PartToolResult PartType = "tool_result" // user（Anthropic 单条 user 可含多个；OpenAI 入站 role:tool 归一为 RoleUser + PartToolResult）
	PartThinking   PartType = "thinking"
)

type Part struct {
	Type       PartType
	Text       string      // text / thinking 正文；PartThinking 时必填
	Image      *Image      // image
	ToolCall   *ToolCall   // tool_call
	ToolResult *ToolResult // tool_result（user）
	Thinking   *Thinking   // PartThinking 的扩展属性（Signature / Redacted）
}

type Thinking struct {
	Signature string // Anthropic thinking.signature，多轮回传必须原样保留
	Redacted  bool   // redacted_thinking
	Data      string // redacted_thinking.data 原文，多轮回传必须原样保留
}

type Image struct {
	URL       string // http(s) 或 data: URI
	MediaType string // 可选，例如 image/png
	Detail    string // 可选，OpenAI detail: auto | low | high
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
	BudgetTokens int    // Anthropic thinking 预算；>0 时优先并生成 thinking 块
	AllowedEfforts []string // gateway 从目标模型 Capabilities.Efforts 填入，仅用于预算→effort 映射
}
```

消息结构约定：

- 允许 `RoleUser` 消息含多个 `PartToolResult`，以保真 Anthropic 单条 user 消息中的多个 `tool_result` block 与文本混排顺序。
- Anthropic 入站 `thinking` block 编为 `Part{Type:PartThinking, Text:<thinking正文>, Thinking:{Signature,Redacted}}`；`redacted_thinking` 连同 opaque `data` 保存在 `Thinking.Data`，出站原样还原 `thinking` 块与其 `signature`、`redacted_thinking` 块与其 `data`。
- Anthropic 入站保持单条 user 消息多 Parts；OpenAI 出站按序拆为 `role: tool` 消息（文本段归相邻 user）；Anthropic 出站把连续 `role: tool` 消息合并进 `role: user` 的 content blocks 数组。
- 图片：入站 http(s) URL 不主动拉取；data URI 原样透传；模型不支持图片时 gateway 前置返回 `unsupported` 400。

## 2. 统一流式事件

所有输出（推理、正文、工具调用）都表达为一条事件流：

```go
type EventKind string

const (
	EventStart           EventKind = "start"
	EventReasoningDelta  EventKind = "reasoning_delta"
	EventSignatureDelta  EventKind = "signature_delta"
	EventRedactedThinking EventKind = "redacted_thinking"
	EventTextDelta       EventKind = "text_delta"
	EventToolCallStart   EventKind = "tool_call_start"
	EventToolCallDelta   EventKind = "tool_call_delta"
	EventFinish          EventKind = "finish"
)

type FinishReason string

const (
	FinishStop         FinishReason = "stop"
	FinishLength       FinishReason = "length"
	FinishToolCalls    FinishReason = "tool_calls"
	FinishContent      FinishReason = "content_filter"
)

type StreamEvent struct {
	Kind            EventKind
	Index           *int   // 并行工具调用序号；nil 表示缺省，由协议层按首次出现顺序从 0 分配
	MessageID       string // start
	Model           string // start（上游模型 id）
	Text            string // reasoning_delta / text_delta / signature_delta
	ThinkingData    string // redacted_thinking：opaque data 原文
	ToolCallID      string // tool_call_start / tool_call_delta
	ToolName        string // tool_call_start
	ArgsDelta       string // tool_call_delta：原始 JSON 片段字符串
	StopSequence    string // finish：命中的停止序列（如有）
	FinishReason    FinishReason // finish
}

// 返回非 nil 表示下游不可写（客户端断开或写失败），provider 应立即中止上游。
type EventSink func(StreamEvent) error
```

事件约定：

- 每次 `Chat` 必须以 `start` 开始；正常结束以 `finish` 结束，中途出错直接返回 error（可不发 `finish`）。
- 每个 delta 立即 emit，不要在 provider 内缓冲整段输出。
- 工具调用按 `tool_call_start` → 若干个 `tool_call_delta` 顺序发出；并行工具调用用 `Index` 与 `ToolCallID` 区分。`tool_call_start` 必须带 `ToolCallID`（上游缺省时由 provider 生成 `call_<uuid>`）与 `ToolName`；`Index` 缺省时协议层按首次出现顺序分配。
- `signature_delta` 承载 Anthropic `signature_delta`，core 中映射为 `PartThinking.Signature`，仅在 Anthropic 链路保留。
- `redacted_thinking` 承载 Anthropic 不透明思考块：出站发 `content_block_start(redacted_thinking)` + `content_block_stop`，非流式聚合为 `redacted_thinking` content block；不伪造文本或签名。
- 客户端断开时 `ctx` 被取消或 `EventSink` 返回非 nil，provider 必须停止读上游并返回（两者任一触发即中止）。
- 显式 `Reasoning.Effort` 优先；OpenAI Chat / Responses 上游没有 budget 字段，`Effort` 为空而 `BudgetTokens>0` 时映射为 `low`（≤2000）/`medium`（≤8000）/`high`（≤24000）/`xhigh`（≤64000）/`max`。gateway 把目标模型的 `Capabilities.Efforts` 填入 `Reasoning.AllowedEfforts`：模型声明了非空 Efforts 时，映射只在其可识别的标准五档中按层级距离选最近项，没有可识别档位则不下发（不发送模型未声明的值）；未声明 Efforts 的模型使用上述通用五档。自定义 wire 档位别名（如 DSH 的 `ultra`）不参与预算映射，属于已知限制。无推理能力的模型出站前清空 effort 与 budget；仅无 `Efforts` 但声明支持推理的模型保留 budget、清空 effort（Anthropic 预算通道仍可用）。WorkBuddy 按模型真实 `Efforts` 自己选最近档位并清空 budget，避免被通用映射覆盖。
- OpenAI Chat / Responses 下游编码器把 `delta.refusal` / `response.refusal.delta` 作为文本增量发给客户端（`refusal.done` 仅在未流过增量时输出完整文本），避免内容策略拒绝被吞成空回答。SSE 解码按空行聚合多行 `data:`，兼容 CRLF 与 `event:error`；解析嵌套 `error` 对象为 `core.Error`；已经发出 `finish` 后忽略迟到的 usage/`[DONE]`/错误帧。

### 2.1 协议映射状态机（OpenAI / Anthropic）

**SSE 事件序列**：

| core 事件 | OpenAI SSE | Anthropic SSE |
| --- | --- | --- |
| `start` | 首 chunk：`delta:{role:"assistant",content:""}` | `message_start`（含本地合成 `usage.input_tokens`） |
| `reasoning_delta` | `delta.reasoning_content` | `content_block_start(thinking)` 首次 + `content_block_delta(thinking_delta)` |
| `signature_delta` | 忽略（或映射 `reasoning_content` 不输出签名） | `content_block_delta(signature_delta)` |
| `text_delta` | `delta.content` | `content_block_start(text)` 首次 + `content_block_delta(text_delta)` |
| `tool_call_start` | `delta.tool_calls[{index,id,function:{name,arguments:""}}]` | `content_block_start(index,tool_use,id,name,input:{})` |
| `tool_call_delta` | `delta.tool_calls[{index,function:{arguments:ArgsDelta}}]` | `content_block_delta(input_json_delta,partial_json)` |
| 内容类型切换 | 无需额外事件 | 先 `content_block_stop`，再开下一个 `content_block_start` 并递增 index |
| `finish` | `finish_reason` chunk + `data:[DONE]` | `message_delta(stop_reason,usage)` + `message_stop` |

- `content_block` 的 `index` 由**协议层**分配，按内容类型首次出现时开启、切换时关闭。
- **对外合成 usage 的数据流**：协议层解析完入站请求后调用 `svc.CountTokens(ctx, providerID, req)` 得 `inputTokens`；`message_start` 填 `usage:{input_tokens:inputTokens, output_tokens:0}`。协议层边编码边在内存暂存本次已 emit 的 `[]StreamEvent`（仅用于合成，不写 UsageRecord、不落盘），`EventFinish` 时调用 `svc.CountOutput(events)` 得 `outputTokens`：`message_delta.usage.output_tokens` 填 `outputTokens`；OpenAI `stream_options.include_usage=true` 末尾发 `{"choices":[],"usage":{"prompt_tokens":I,"completion_tokens":O,"total_tokens":I+O}}`，随后 `data:[DONE]`；编码结束即清空暂存。非流式聚合直接用相同 `I`/`O`。
- `EventStart.MessageID` 为空时协议层生成 `msg_<uuid>`；`EventStart.Model` 保持上游模型 id，对外响应的 `model` 字段回显客户端请求的模型名（含别名）。
- 首个事件前出错 → 标准 HTTP 错误体；首个事件后出错 → OpenAI 发 `data:{"error":{...}}` + `data:[DONE]`；Anthropic 发 `event:error` + `event:message_stop`。
- 非流式由协议层聚合事件后返回完整 JSON：
  - OpenAI：`object:"chat.completion"`、`id`、`created=Unix秒`、`model` 回显请求模型、`choices[0].message.content` 无文本时为 `""`、`tool_calls` 非空才输出、`usage` 按 A6 本地合成。
  - Anthropic：`content[]` 按事件顺序输出 blocks、`stop_reason` 取 `finish` 映射、`stop_sequence` 命中时填具体串、`usage` 按 A6 本地合成。
- 401 刷新重试仅允许在首个事件发出前执行（最多一次）。
- `finish_reason` 双向映射：

| core.FinishReason | OpenAI `finish_reason` | Anthropic `stop_reason` |
| --- | --- | --- |
| `stop` | `stop` | `end_turn`（命中停止序列时 `stop_sequence`） |
| `length` | `length` | `max_tokens` |
| `tool_calls` | `tool_calls` | `end_turn` |
| `content_filter` | `content_filter` | `refusal` |

Anthropic `pause_turn` → `FinishStop`；OpenAI `function_call` → `FinishToolCalls`；上游流结束未给 `finish_reason` → 默认 `FinishStop`。

### 2.2 `/v1/models` 响应形状与 `count_tokens`

- OpenAI 形状（`anthropic-version` 头为空）：`{"object":"list","data":[{"id","object":"model","created":Catalog.FetchedAt.Unix(),"owned_by":"local"}]}`。
- Anthropic 形状（`anthropic-version` 头非空）：`{"object":"list","data":[{"id","type":"model","display_name":Model.Name,"created_at":Catalog.FetchedAt.Unix()}],"first_id":<首个 id>,"last_id":<末个 id>,"has_more":false}`；v1 接受但忽略 `before_id`/`after_id`/`limit` 分页参数。
- 两者均返回未禁用模型；配置了别名的以别名键替代对应上游 id。
- `POST /{provider}/v1/messages/count_tokens`：不强制 `anthropic-version` 头；走与 `Service.Chat` 相同的 provider enabled / 别名 / 白名单 / 能力预检；复用 `heuristic-v1` 对 `ChatRequest` 的输入计数（含 system/tools/tool_call/tool_result/图片占位），响应 `{"input_tokens": N}`；不写 UsageRecord、不计入请求日志。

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

只读且必须快速返回（UI 会周期刷新，不能阻塞在远端请求上；`Status` 只允许读进程内缓存态，预算 100ms，不读盘、不发网络）：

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

func (e *Error) Error() string // 指针接收实现 error；Service 用 errors.As 兜底非 core.Error 为 internal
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

`Models` 的实时拉取、缓存与内置兜底由 provider 内部负责；返回的 `Source` 告诉 UI 当前是哪一层。目录全部不可用且无内置快照时返回 error；有内置快照时返回快照并标 `Source=fallback`。

统一错误：

```go
type ErrorCode string

const (
	CodeInvalidRequest      ErrorCode = "invalid_request"
	CodeUnsupported         ErrorCode = "unsupported"
	CodeNotFound            ErrorCode = "not_found"
	CodeProviderDisabled    ErrorCode = "provider_disabled"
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

func (e *Error) Error() string {
	return string(e.Code) + ": " + e.Message
}
```

## 4. 可选接口

慢操作和附加能力不塞进主接口，按需实现即可：

```go
// UI 的「刷新登录 / 刷新模型」按钮：刷新凭据 + 强制重拉目录，超时 15s、防重入。
type Refresher interface {
	Refresh(ctx context.Context) error
}

// UI 的「诊断」面板，只读展示已缓存的键值信息（不含 token、不主动启动 Electron、不请求上游）。
type Diagnoser interface {
	Diagnose(ctx context.Context) []Detail
}

// UI 的「设置」页通用配置表单，兑现「新增 provider 不需要写 UI」。
type ConfigField struct {
	Name     string // 配置 JSON 字段名
	Label    string
	Type     string // string | int | bool | select
	Options  []string // Type == select 时可选
	Required bool
	Readonly bool
	Hint     string
}

type Configurable interface {
	ConfigFields() []ConfigField
	GetConfig() json.RawMessage
	SetConfig(ctx context.Context, raw json.RawMessage) error // 原子写入并重建 provider
}
```

- 判断方式：`if r, ok := p.(core.Refresher); ok { ... }`。
- 禁用时的 Provider 实例：仍构造（供 `Status`/`Diagnose` 查询），但 Gin 数据面路由常驻注册、handler 内按 `enabled` 判定立即返回 `404 provider_disabled`，且不启后台刷新、不发上游请求（A13/A25 统一口径）。
- 将来的 embeddings、rerank、responses 等按独立可选接口扩展，不修改 `Provider`。

## 5. 协议层与 gateway 的边界

protocol 适配器只依赖下面这个窄接口，不接触 provider：

```go
// 由 gateway 实现。
type Service interface {
	Chat(ctx context.Context, providerID string, req ChatRequest, emit EventSink) error
	Catalog(ctx context.Context, providerID string) (Catalog, error)
	Status(ctx context.Context, providerID string) (Status, error)
	CountTokens(ctx context.Context, providerID string, req ChatRequest) (int, error) // 与输入统计同公式，含预检
	CountOutput(events []StreamEvent) int                                            // heuristic-v1 输出计数
	CounterName() string                                                            // 如 heuristic-v1
	RecordParseError(ctx context.Context, providerID, protocol, requestedModel string, err error) // 协议层 JSON 解析失败时记 0 token 的一条 UsageRecord
}
```

`Service.Chat` 内部完成：provider 查找（含 enabled 判定）→ 别名与白名单 → 能力校验 → 包装 sink（日志、用量、耗时）→ 调用 `provider.Chat` → 错误收口。协议层通过 `CountTokens`/`CountOutput` 本地合成对外 `usage`（见 [Token 消耗统计](usage.md)）。

```go
// 协议适配器的形态（以 http.Handler 为例，不限定路由框架）。
func NewMessagesHandler(svc core.Service, providerID string) http.Handler
func NewCountTokensHandler(svc core.Service, providerID string) http.Handler
func NewChatCompletionsHandler(svc core.Service, providerID string) http.Handler
```

协议适配器负责：解析本协议请求为 `ChatRequest`、把 `StreamEvent` 编码为本协议 SSE/JSON、把 `core.Error` 映射为本协议错误体。它不解析模型别名，也不读任何凭据。

### 5.1 错误码映射表

| `core.Code` | HTTP | OpenAI `error.type` / `code` | Anthropic `error.type` |
| --- | --- | --- | --- |
| `invalid_request` | 400 | `invalid_request_error` / `invalid_request` | `invalid_request_error` |
| `unsupported` | 400 | `invalid_request_error` / `unsupported` | `invalid_request_error` |
| `not_found` | 404 | `not_found_error` / `not_found` | `not_found_error` |
| `provider_disabled` | 404 | `not_found_error` / `provider_disabled` | `not_found_error` |
| `needs_login` | 401 | `authentication_error` / `needs_login` | `authentication_error` |
| `permission` | 403 | `permission_error` / `permission` | `permission_error` |
| `rate_limited` | 429 | `rate_limit_error` / `rate_limited` | `rate_limit_error` |
| `upstream_unavailable` | 502 | `api_error` / `upstream_unavailable` | `api_error` |
| `internal` | 500 | `api_error` / `internal` | `api_error` |

- 上游 `401` → `needs_login`，`403` → `permission`（不再统一归为 `needs_login`）。
- 透传上游 `retry-after`；上游错误摘要 ≤200 字节，剔除 token 与本机路径。

## 6. 注册、发现与依赖注入

```go
// internal/providers
type Deps struct {
	Logger     *slog.Logger
	HTTPClient *http.Client
	DataDir    string // <dataDir>/providers/<id>，本 provider 私有目录
}

// 一个 provider 插件。New 为 nil 表示“只发现、暂不可用”。
type Plugin struct {
	Kind   discovery.Kind
	New    func(deps Deps, raw json.RawMessage) (core.Provider, error) // raw = config.providers[id] 去掉 enabled
	Detect discovery.Detector // 可为 nil
}
```

```go
// cmd/model-proxy/main.go 的当前插件表（精简表示）
plugins := []providers.Plugin{
	{Kind: workbuddy.Kind, New: workbuddy.New}, // v1 仅国内版
	{Kind: dsh.Kind, New: dsh.New},
	{Kind: claudecode.Kind, New: claudecode.New},
	{Kind: codex.Kind, New: codex.New},
}
```

**新增一个本地 Agent 只需要四步**：

1. 新建 `internal/providers/<id>/`，实现 `core.Provider`，可选实现 `discovery.Detector`、`core.Configurable`；
2. 定义并解析自己的配置结构（凭据位置、上游地址等）；
3. 在 `Plugins()` 里加一行（`New`、`Detect` 都可留空）；
4. 用 `httptest.Server` 模拟上游写单测，不需要真实登录。

不需要改：Gin 路由（`/{id}/v1/...` 自动可用）、OpenAI/Anthropic 转换、日志与鉴权中间件、模型启停/别名、UI 页面（由 `Meta`/`Status`/`Models`/`Detail`/`Configurable` 通用渲染）。本地发现的规则见 [本地应用发现](discovery.md)。

`dsh`、`claude-code`、`codex`、`deepseek`、`qwen`、`opencode` 不提供独立的 `discovery.Detector`：它们是直接读取各自当前显式配置的本地模型来源 provider，默认配置即启用。它们共用 `internal/providers/localagent` 的状态/快照/刷新/脱敏/上游调度运行时，具体配置与范围见 [本地智能体 provider](providers/local-agents.md)。对应的两个新增上游协议层也遵循同一 `wire` 边界：`internal/wire/anthropic`（Anthropic Messages 请求与 SSE）和 `internal/wire/responses`（OpenAI Responses 请求与 SSE），只供 provider 调用，不新增对外入站协议。

## 7. 消耗统计的边界

统计不增加任何 `Provider` 方法，也不使用上游 `usage`：gateway 在 `Service.Chat` 里根据 `ChatRequest` 和转发出去的 `StreamEvent` 增量，用本地 `tokens.Counter` 自行计数并写一条记录。`StreamEvent` 不携带 usage 字段；新 provider 只要正常 emit 内容事件即可。规则见 [Token 消耗统计](usage.md)。

## 8. 真实 Claude Code E2E 记录（2026-12-25）

- **环境**：Claude Code `2.1.358` 临时安装在 `%TEMP%\claude-code`（未入 PATH/全局，`CLAUDE_CONFIG_DIR` 指向临时目录）；网关为 headless（`127.0.0.1:5731`，临时 data-dir），前面挂本地抓包代理 `127.0.0.1:5732` 只记录脱敏元数据（不含 prompt、凭据、signature 原文）。WorkBuddy 在本轮可用；当时发现**仅轮询 `/api/state` 会一直是 `needs_login`，先请求 `/workbuddy/v1/models` 才变 ready**。该 lazy-init 已修复：服务启动时后台预热已启用 Provider 的凭据，失败会退避重试；成功后每 30s 重读本地凭据（不请求模型目录/上游），所以只读状态在登录、换号或凭据内容更新后也能更新，不再要求先打 `/models`。证据在 `%TEMP%\m3-claude-e2e\`（`tools1.out.jsonl`、`thinktools3.out.jsonl`、`capture-*/{requests,responses}.jsonl`、`direct-*.response.json`、`data/usage/2026-12-25.jsonl`、`gateway.err.log` 等，均未入库）。
- **多轮工具调用：通过**。`--model deepseek-v4.1-flash` 让 Claude Code 用 `Read` 与 `Bash` 两个工具读取/执行一个小任务：客户端输出 `stream-json` 中依次出现 assistant `tool_use:Read`、`tool_use:Bash` 与对应 user `tool_result`（两个工具的 ID/顺序匹配），最后得到文本 `E2E_NOTE_5731: ALPHA-7Q` / `E2E_BASH_5731_OK`；Claude Code `result` 记录 `subtype=success`、`num_turns=3`、`stop_reason=end_turn`，exit 0。网关 `/api/logs`/usage 记录对应三条成功流式请求；`tool_calls` 的流结束映射为 Anthropic `end_turn` 与客户端行为一致。
- **默认 adaptive thinking：未打通（后续缺口）**。Claude Code 2.1.358 默认发送 `thinking: {"type":"adaptive", ...}`（`display` 可为 `omitted`/`updates` 等）并可能带 `output_config: {"effort":"high"}`（见 `capture-thinking/requests.jsonl`）。当前 `parseThinking` 只接受 `type:"enabled"` + `budget_tokens`，因此默认路径不会开启 reasoning，响应也不含 thinking block；`MAX_THINKING_TOKENS=2048` 也不改变这一点。若要支持需先更新设计/映射与测试，再独立审查，不能声称已兼容 Claude Code 默认 thinking。
- **legacy thinking 探针：部分验证**。用旧模型别名 `claude-sonnet-4-5-20250929 → deepseek-v4.1-flash`、`thinking.type="enabled"`（大 budget）和较短 `--system-prompt`/`--max-tokens` 时，`thinktools3.out.jsonl` 出现 assistant `thinking` + `tool_use:Read` + 匹配 `tool_result`，后续请求确实把 thinking 块原样回传并完成最终文本；但 capture 显示响应 `signatures:{}`、`finalSignatureSha256:{}`，回传请求中的 thinking 块为 `hasSignature:false, signatureLength:0`。**非空 thinking signature 的真实往返未验证**：WorkBuddy 上游是 OpenAI 方言，只产生 `reasoning_content`，当前 provider 不产生 `EventSignatureDelta`；直接 legacy thinking 请求也只是空 `signature`。不能把这次探针宣称为“签名已验证”。
- **兼容性噪声（后续项）**：Claude Code 初始会发 `messages[1].role="system"` 的探测请求，网关按 Anthropic 契约返回 400 `invalid_request: messages[1]: role must be user or assistant`；客户端随后合并为 user 消息重试成功，不是协议功能失败。`/api/logs`/usage 把这类失败记为 `stream=false`、`model=""`（实际入站带 stream/model），属错误统计噪声；该统计口径后续再处理。
- **WorkBuddy 渠道校验 11128（2026-12-26 已修复）**：历史 E2E 中用旧 Claude 别名 + Claude Code 默认长 system + thinking enabled 时，上游返回 `400`、`code:11128 "Illegal API invocation from an unapproved channel"`，换短 `--system-prompt` 后成功。根因是 CN 上游对 `system`/`assistant` 等角色的正文做内容校验，不是 URL、模型名或请求头；修复由 `providers/workbuddy` 在发送前搬移 `system`/`developer` 指令并在 400/11128 时重试一次可见分隔完成（详见 [WorkBuddy Provider](providers/workbuddy.md) §1）。修复后同一 24,878 字符真实 DSH system payload 经隔离网关返回 200；历史 Claude Code 长 system + thinking 路径本轮未重跑（Claude 兼容问题按要求仍为后续项）。
