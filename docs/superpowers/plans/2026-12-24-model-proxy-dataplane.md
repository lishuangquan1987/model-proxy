# model-proxy 数据面（M1+M2）实现计划

> **面向 AI 代理的工作者：** 必需子技能：使用 superpowers:subagent-driven-development（推荐）或 superpowers:executing-plans 逐任务实现此计划。步骤使用复选框（`- [ ]`）语法来跟踪进度。

**目标：** 在纯 Go、无 cgo 的 headless 进程中实现 `model-proxy` 的数据面：中立 `core` 抽象、WorkBuddy 国内版凭据/AES-GCM 解密/模型目录/上游聊天、OpenAI 与 Anthropic 双协议网关、本地 `heuristic-v1` 消耗统计与 JSONL 存储、Gin HTTP 服务与最小管理 API，使任意 OpenAI/Anthropic SDK 能用占位 key 通过 `127.0.0.1:5678/workbuddy/v1/*` 调用本机已登录的 WorkBuddy 模型。

**架构：** `Gin 路由（薄）→ protocol 适配器（openai/anthropic）→ core.Service（gateway.Service 实现）→ core.Provider（workbuddy.Provider）`。`core` 不依赖 Gin/MyGo/HTTP/任何 provider；`wire/openai` 负责 OpenAI 形状 JSON 与 SSE 的双向编解码，供对外 OpenAI 协议与 WorkBuddy 上游复用；gateway 统一做 provider 查找、别名/黑名单、能力校验、错误映射与一次性 usage 入账。

**技术栈：** Go 1.27.3（本机 `go version` 已确认）、Gin、标准库 `crypto/aes` + `crypto/cipher` + `encoding/json` + `net/http` + `log/slog`、纯 Go 无 cgo、`CGO_ENABLED=0`。本计划不涉及 MyGo/mygo-antdesign（M3 计划）。

**规格依据：** `docs/design/design.md`、`docs/design/interfaces.md`、`docs/design/api.md`、`docs/design/usage.md`、`docs/design/discovery.md`、`docs/design/providers/workbuddy.md`、`docs/clarifications.md`（A1–A32 已定稿）。

**范围边界：** 本计划产出 M1+M2，验收以 `go test ./...` 与 `--headless` 端到端为准。模型别名/黑名单、统计导出与保留期、自定义端口在 M1+M2 提前落地（里程碑表列为 M4，本计划先行实现以形成可运行数据面）。以下属于其他独立计划，不在本计划内：M3 桌面 UI（MyGo/mygo-antdesign、托盘与单实例聚焦）与 `docs/design/api.md` 中面向 UI 的管理端点（`GET /api/providers`、`PATCH /api/providers/{id}`、`/api/providers/{id}/models|refresh|diagnose|test|config`、`/api/discovery/scan`、`/api/logs/stream|debug`、`/api/updates`）、10s `stopping` 状态机与 UI 徽标、逃生口端口动态绑定、配置热生效重绑监听、CN 19 条内置快照的完整实测数据补齐（本计划落盘 4 个核心模型的 `fallback.json` 可运行最小集）、M4 打包/更新、M5 `coder` provider。本计划覆盖最小管理端点：`/healthz`、`/api/state`、`/api/config`、`/api/logs`、`/api/usage`、`/api/usage/reload`、`/api/usage/export`。

---

## 文件结构

| 文件 | 职责 |
| --- | --- |
| `go.mod` | 模块定义，锁定 Go 1.27.3 与 Gin 版本 |
| `go.sum` | 依赖校验和（`go get` 生成） |
| `internal/core/types.go` | 中立领域请求/目录/状态类型 |
| `internal/core/events.go` | 统一 `StreamEvent`、`EventSink`、`FinishReason` |
| `internal/core/errors.go` | `ErrorCode`、`Error`（指针接收实现 `error`） |
| `internal/core/service.go` | `Provider`、`Service`、可选接口 `Refresher`/`Diagnoser`/`Configurable` |
| `internal/discovery/discovery.go` | `Kind`、`AuthState`、`Candidate`、`Detector` 类型（M3 调度器不在此计划） |
| `internal/tokens/counter.go` | `Counter` 接口与 `heuristic-v1` 精确公式、`CountInput`/`CountOutput` |
| `internal/tokens/counter_test.go` | `heuristic-v1` golden 测试 |
| `internal/usage/record.go` | `UsageRecord` 数据模型 |
| `internal/usage/store.go` | 按本地日期 JSONL 追加、内存加载、保留期清理、CSV 导出 |
| `internal/usage/aggregate.go` | `UsageAggregate`/`UsageSummaryView` 聚合 |
| `internal/usage/store_test.go` | 损坏行跳过、保留期、聚合、CSV 测试 |
| `internal/wire/openai/chat.go` | `core.ChatRequest ⇄ OpenAI JSON`、`OpenAI SSE ⇄ StreamEvent` |
| `internal/wire/openai/chat_test.go` | 编解码与 SSE 流测试 |
| `internal/providers/registry.go` | `Deps`、`Plugin`、启用开关与构造 |
| `internal/gateway/config.go` | 配置 schema、默认值、原子写入、热生效 |
| `internal/gateway/service.go` | `core.Service` 实现：预检、别名、能力校验、sink 包装、usage 入账、错误映射 |
| `internal/gateway/service_test.go` | 预检/别名/禁用/取消/usage 一次性入账测试 |
| `internal/protocol/openai/handler.go` | OpenAI `/v1/models`、`/v1/chat/completions` 适配器与合成 usage |
| `internal/protocol/openai/handler_test.go` | 流式/非流式/错误体/模拟上游端到端测试 |
| `internal/protocol/anthropic/handler.go` | Anthropic `/v1/messages`、`/v1/messages/count_tokens`、`/v1/models` 适配器与 SSE 状态机 |
| `internal/protocol/anthropic/handler_test.go` | SSE 状态机、thinking signature、工具调用、count_tokens 测试 |
| `internal/providers/workbuddy/crypto.go` | AtRest 信封解析、AAD 逐字节构造、AES-256-GCM 加解密 |
| `internal/providers/workbuddy/crypto_test.go` | 规格测试向量与往返测试 |
| `internal/providers/workbuddy/electron.go` | Electron 可执行文件定位、`loggerGet()` 取密钥、singleflight |
| `internal/providers/workbuddy/auth.go` | 凭据定位、嵌套/扁平解析、令牌刷新、自有缓存 |
| `internal/providers/workbuddy/catalog.go` | `/v3/config` 拉取、cli 白名单过滤、缓存与内置快照 |
| `internal/providers/workbuddy/upstream.go` | 请求头/体规整、上游 SSE 解码、错误映射、401 重试 |
| `internal/providers/workbuddy/provider.go` | `core.Provider`、`Refresher`、`Diagnoser`、`Configurable` 实现 |
| `internal/providers/workbuddy/detect.go` | `discovery.Detector` 只读探测 |
| `internal/providers/workbuddy/fallback.json` | CN 内置离线模型快照（`go:embed`） |
| `internal/providers/workbuddy/workbuddy_test.go` | `httptest.Server` 模拟上游：目录、聊天、刷新、401 重试、错误映射 |
| `internal/server/server.go` | Gin 路由、鉴权与 Host 中间件、管理 API、优雅关闭 |
| `internal/server/server_test.go` | 鉴权、路由、禁用错误码、管理 API 契约测试 |
| `cmd/model-proxy/main.go` | CLI 参数、配置加载、组装、headless 启动与信号收尾 |

---

## 任务 1：`core` 领域类型、接口与 `discovery` 类型

**文件：**
- 创建：`go.mod`
- 创建：`internal/core/types.go`
- 创建：`internal/core/events.go`
- 创建：`internal/core/errors.go`
- 创建：`internal/core/service.go`
- 创建：`internal/discovery/discovery.go`

- [ ] **步骤 1：创建 `go.mod`**

```bash
GOTOOLCHAIN=local go mod init github.com/lishuangquan/model-proxy
GOTOOLCHAIN=local go get github.com/gin-gonic/gin@v1.10.1 github.com/google/uuid@v1.6.0
```

生成的 `go.mod` 保留 `go get` 写入的 `require`（Go 版本按本机 1.27.3 固定，禁止 toolchain 自动下载）：

```go
module github.com/lishuangquan/model-proxy

go 1.27.3

require (
	github.com/gin-gonic/gin v1.10.1
	github.com/google/uuid v1.6.0
)
```

- [ ] **步骤 2：编写 `internal/core/types.go`**

```go
package core

import (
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
	MaxCompletionTokens *int // OpenAI 新模型字段；与 MaxTokens 同时出现优先，冲突报 400
	Temperature         *float64
	TopP                *float64
	TopK                *int     // Anthropic 专有；OpenAI 入站不产生
	Stop                []string // 归一为 []string，最多 4 条且不含空串
	Reasoning           *Reasoning
	N                   int // >1 在 v1 返回 unsupported
}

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
	Text       string // text / thinking 正文；PartThinking 时必填
	Image      *Image // image
	ToolCall   *ToolCall
	ToolResult *ToolResult // tool_result（user）
	Thinking   *Thinking   // PartThinking 的扩展属性（Signature / Redacted）
}

type Thinking struct {
	Signature string // Anthropic thinking.signature，多轮回传必须原样保留
	Redacted  bool   // redacted_thinking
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
}

type Meta struct {
	ID          string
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
	Account string
	Message string
	Details []Detail
}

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
	ContextWindow int
	MaxOutput     int
	Capabilities  ModelCapabilities
}

type ModelCapabilities struct {
	Images    bool
	Tools     bool
	Reasoning bool
	Efforts   []string
}
```

- [ ] **步骤 3：编写 `internal/core/events.go`**

```go
package core

type EventKind string

const (
	EventStart          EventKind = "start"
	EventReasoningDelta EventKind = "reasoning_delta"
	EventSignatureDelta EventKind = "signature_delta"
	EventTextDelta      EventKind = "text_delta"
	EventToolCallStart  EventKind = "tool_call_start"
	EventToolCallDelta  EventKind = "tool_call_delta"
	EventFinish         EventKind = "finish"
)

type FinishReason string

const (
	FinishStop         FinishReason = "stop"
	FinishLength       FinishReason = "length"
	FinishToolCalls    FinishReason = "tool_calls"
	FinishContent      FinishReason = "content_filter"
)

type StreamEvent struct {
	Kind         EventKind
	Index        *int // 并行工具调用序号；nil 表示缺省，由协议层从 0 分配
	MessageID    string // start
	Model        string // start（上游模型 id）
	Text         string // reasoning_delta / text_delta / signature_delta
	ToolCallID   string // tool_call_start / tool_call_delta
	ToolName     string // tool_call_start
	ArgsDelta    string // tool_call_delta：原始 JSON 片段字符串
	StopSequence string // finish：命中的停止序列
	FinishReason FinishReason // finish
}

// 返回非 nil 表示下游不可写（客户端断开或写失败），provider 应立即中止上游。
type EventSink func(StreamEvent) error
```

- [ ] **步骤 4：编写 `internal/core/errors.go`**

```go
package core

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

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }
func (e *Error) Unwrap() error { return e.Cause }

func NewError(code ErrorCode, message string) error {
	return &Error{Code: code, Message: message}
}
```

- [ ] **步骤 5：编写 `internal/core/service.go`**

```go
package core

import (
	"context"
	"encoding/json"
)

type Provider interface {
	Meta() Meta
	Status(ctx context.Context) Status
	Models(ctx context.Context) (Catalog, error)
	Chat(ctx context.Context, req ChatRequest, emit EventSink) error
	Close() error
}

type Refresher interface {
	Refresh(ctx context.Context) error
}

type Diagnoser interface {
	Diagnose(ctx context.Context) []Detail
}

type ConfigField struct {
	Name     string
	Label    string
	Type     string // string | int | bool | select
	Options  []string
	Required bool
	Readonly bool
	Hint     string
}

type Configurable interface {
	ConfigFields() []ConfigField
	GetConfig() json.RawMessage
	SetConfig(ctx context.Context, raw json.RawMessage) error
}

type Service interface {
	Chat(ctx context.Context, providerID string, req ChatRequest, emit EventSink) error
	Catalog(ctx context.Context, providerID string) (Catalog, error)
	Status(ctx context.Context, providerID string) (Status, error)
	CountTokens(ctx context.Context, providerID string, req ChatRequest) (int, error)
	CountOutput(events []StreamEvent) int
	CounterName() string
	RecordParseError(ctx context.Context, providerID, protocol, requestedModel string, err error)
}
```

- [ ] **步骤 6：编写 `internal/discovery/discovery.go`**

```go
package discovery

import "context"

type Kind struct {
	ID          string
	Name        string
	Description string
}

type AuthState string

const (
	AuthReady      AuthState = "ready"
	AuthNeedsLogin AuthState = "needs_login"
	AuthUnknown    AuthState = "unknown"
)

type Candidate struct {
	Kind    string
	ID      string
	Label   string
	Version string
	Auth    AuthState
	Hint    string
	Paths   []string
}

type Detector interface {
	Kind() Kind
	Detect(ctx context.Context) ([]Candidate, error)
}
```

- [ ] **步骤 7：编译验证**

运行：`GOTOOLCHAIN=local CGO_ENABLED=0 go build ./...`
预期：无编译错误。

- [ ] **步骤 8：Commit**

```bash
git add go.mod go.sum internal/core internal/discovery
git commit -m "feat(core): define neutral domain types, interfaces and discovery types"
```

---

## 任务 2：`heuristic-v1` 计数器

**文件：**
- 创建：`internal/tokens/counter.go`
- 创建：`internal/tokens/counter_test.go`

- [ ] **步骤 1：编写失败测试 `internal/tokens/counter_test.go`**

```go
package tokens

import (
	"encoding/json"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func TestCountTextCJKAndASCII(t *testing.T) {
	c := HeuristicV1{}
	if got := c.CountText("你好"); got != 2 {
		t.Fatalf("CJK: got %d, want 2", got)
	}
	if got := c.CountText("abcd"); got != 1 {
		t.Fatalf("ASCII: got %d, want 1", got)
	}
	if got := c.CountText("abcde"); got != 2 {
		t.Fatalf("ASCII ceil: got %d, want 2", got)
	}
	if got := c.CountText("你好abcd"); got != 3 { // 2 CJK + ceil(4/4)=1
		t.Fatalf("mixed: got %d, want 3", got)
	}
}

func TestCountInputExactFormula(t *testing.T) {
	req := core.ChatRequest{
		Messages: []core.Message{
			{Role: core.RoleUser, Parts: []core.Part{
				{Type: core.PartText, Text: "你好"},              // 2
				{Type: core.PartImage, Image: &core.Image{URL: "data:image/png;base64,AA"}}, // 256
			}}, // +4 结构开销
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{Name: "go", Arguments: json.RawMessage(`{"a":1}`)}}, // 4 + ceil(2/4)=1 + ceil(7/4)=2 = 7
			}}, // +4 结构开销
		},
		Tools: []core.Tool{{Name: "go", Description: "run", Schema: json.RawMessage(`{"type":"object"}`)}}, // 1+1+ceil(17/4)=5 => 7
	}
	// 4+2+256 + 4+7 + 7 = 280
	if got := CountInput(req); got != 280 {
		t.Fatalf("CountInput: got %d, want 280", got)
	}
}

func TestCountOutputSeparateRounding(t *testing.T) {
	idx0 := 0
	events := []core.StreamEvent{
		{Kind: core.EventReasoningDelta, Text: "abcd"}, // ceil(4/4)=1
		{Kind: core.EventTextDelta, Text: "abcd"},      // ceil(4/4)=1
		{Kind: core.EventToolCallStart, Index: &idx0, ToolName: "go", ToolCallID: "c1"}, // ceil(2/4)=1
		{Kind: core.EventToolCallDelta, Index: &idx0, ArgsDelta: `{"a":1}`},             // ceil(7/4)=2
	}
	if got := CountOutput(events); got != 5 {
		t.Fatalf("CountOutput: got %d, want 5", got)
	}
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/tokens -v`
预期：FAIL，报错 `undefined: HeuristicV1`。

- [ ] **步骤 3：编写 `internal/tokens/counter.go`**

```go
package tokens

import (
	"fmt"

	"github.com/lishuangquan/model-proxy/internal/core"
)

type Counter interface {
	Name() string
	CountText(text string) int
	CountImage(img core.Image) int
}

type HeuristicV1 struct{}

func (HeuristicV1) Name() string { return "heuristic-v1" }
func (HeuristicV1) CountImage(core.Image) int { return 256 }

func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x3000 && r <= 0x303F) ||
		(r >= 0xFF00 && r <= 0xFFEF) ||
		(r >= 0x20000 && r <= 0x2FA1F)
}

func (HeuristicV1) CountText(text string) int {
	cjk := 0
	other := 0
	for _, r := range text {
		if isCJK(r) {
			cjk++
		} else {
			other++
		}
	}
	return cjk + (other+3)/4
}

func CountInput(req core.ChatRequest) int {
	c := HeuristicV1{}
	total := 0
	for _, m := range req.Messages {
		total += 4 // 每条消息固定结构开销
		for _, p := range m.Parts {
			switch p.Type {
			case core.PartText, core.PartThinking:
				total += c.CountText(p.Text)
			case core.PartImage:
				if p.Image != nil {
					total += c.CountImage(*p.Image)
				}
			case core.PartToolCall:
				if p.ToolCall != nil {
					total += 4 + c.CountText(p.ToolCall.Name) + c.CountText(string(p.ToolCall.Arguments))
				}
			case core.PartToolResult:
				if p.ToolResult != nil {
					total += c.CountText(p.ToolResult.Content)
				}
			}
		}
	}
	for _, tool := range req.Tools {
		total += c.CountText(tool.Name) + c.CountText(tool.Description) + c.CountText(string(tool.Schema))
	}
	return total
}

func CountOutput(events []core.StreamEvent) int {
	c := HeuristicV1{}
	text, reasoning := "", ""
	type toolKey struct {
		index int
		id    string
	}
	type toolAcc struct {
		name, args string
	}
	acc := map[string]*toolAcc{}
	order := []string{}
	lastKey := ""
	keyOf := func(e core.StreamEvent) string {
		idx := -1
		if e.Index != nil { idx = *e.Index }
		return fmt.Sprintf("%d|%s", idx, e.ToolCallID)
	}
	for _, e := range events {
		switch e.Kind {
		case core.EventTextDelta:
			text += e.Text
		case core.EventReasoningDelta:
			reasoning += e.Text
		case core.EventToolCallStart:
			k := keyOf(e)
			if _, ok := acc[k]; !ok {
				acc[k] = &toolAcc{}
				order = append(order, k)
			}
			acc[k].name = e.ToolName
			lastKey = k
		case core.EventToolCallDelta:
			k := lastKey
			if e.ToolCallID != "" { k = keyOf(e) }
			if a, ok := acc[k]; ok { a.args += e.ArgsDelta }
		}
	}
	total := c.CountText(text) + c.CountText(reasoning)
	for _, k := range order {
		total += c.CountText(acc[k].name) + c.CountText(acc[k].args)
	}
	return total
}
```

- [ ] **步骤 4：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/tokens -v`
预期：PASS（3 个测试全部通过）。

- [ ] **步骤 5：Commit**

```bash
git add internal/tokens
git commit -m "feat(tokens): implement heuristic-v1 exact counting formula"
```

---

## 任务 3：usage 记录、JSONL 存储、聚合与 CSV 导出

**文件：**
- 创建：`internal/usage/record.go`
- 创建：`internal/usage/store.go`
- 创建：`internal/usage/aggregate.go`
- 创建：`internal/usage/store_test.go`

- [ ] **步骤 1：编写 `internal/usage/record.go`**

```go
package usage

import "time"

type UsageRecord struct {
	ID           string    `json:"id"`
	Time         time.Time `json:"time"` // UTC RFC3339
	Provider     string    `json:"provider"`
	Protocol     string    `json:"protocol"` // openai | anthropic
	RequestedModel string  `json:"requestedModel"`
	Model        string    `json:"model"`

	InputTokens  int    `json:"inputTokens"`
	OutputTokens int    `json:"outputTokens"`
	Counter      string `json:"counter"`

	Stream       bool   `json:"stream"`
	Status       string `json:"status"` // ok | error | cancelled
	HTTPStatus   int    `json:"httpStatus"`
	ErrorCode    string `json:"errorCode,omitempty"`
	ErrorSummary string `json:"errorSummary,omitempty"`

	DurationMs   int `json:"durationMs"`
	FirstTokenMs int `json:"firstTokenMs"`
}

func (r UsageRecord) TotalTokens() int { return r.InputTokens + r.OutputTokens }
```

- [ ] **步骤 2：编写失败测试 `internal/usage/store_test.go`**

```go
package usage

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppendLoadAndSkipCorruptLine(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 90)
	if err != nil { t.Fatal(err) }
	rec := UsageRecord{
		ID: "r1", Time: time.Now().UTC(), Provider: "workbuddy", Protocol: "openai",
		RequestedModel: "claude-sonnet-4-5", Model: "hy3",
		InputTokens: 10, OutputTokens: 5, Counter: "heuristic-v1", Status: "ok",
	}
	if err := s.Append(rec); err != nil { t.Fatal(err) }
	// 追加一行损坏 JSON
	day := time.Now().In(time.Local).Format("2006-01-02")
	f := filepath.Join(dir, "usage", day+".jsonl")
	fp, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil { t.Fatal(err) }
	_, _ = fp.WriteString("{broken\n")
	_ = fp.Close()

	s2, err := Open(dir, 90)
	if err != nil { t.Fatal(err) }
	if len(s2.Records()) != 1 || s2.Records()[0].ID != "r1" {
		t.Fatalf("records: %+v", s2.Records())
	}
	if s2.Skipped() != 1 { t.Fatalf("skipped: %d", s2.Skipped()) }
}

func TestAggregateAndCSV(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 90)
	if err != nil { t.Fatal(err) }
	for _, r := range []UsageRecord{
		{ID: "1", Time: time.Now().UTC(), Provider: "workbuddy", Protocol: "openai", Model: "hy3", InputTokens: 10, OutputTokens: 5, Counter: "heuristic-v1", Status: "ok", DurationMs: 100, FirstTokenMs: 20},
		{ID: "2", Time: time.Now().UTC(), Provider: "workbuddy", Protocol: "anthropic", Model: "hy3", InputTokens: 20, OutputTokens: 10, Counter: "heuristic-v1", Status: "error", DurationMs: 200},
	} {
		if err := s.Append(r); err != nil { t.Fatal(err) }
	}
	sum := s.Aggregate(Filter{From: time.Now().In(time.Local).Format("2006-01-02"), To: time.Now().In(time.Local).Format("2006-01-02")})
	if sum.Total.Requests != 2 || sum.Total.InputTokens != 30 || sum.Total.OutputTokens != 15 || sum.Total.Errors != 1 {
		t.Fatalf("unexpected summary: %+v", sum.Total)
	}
	csvText, err := s.ExportCSV(Filter{})
	if err != nil { t.Fatal(err) }
	rows, err := csv.NewReader(strings.NewReader(csvText)).ReadAll()
	if err != nil { t.Fatal(err) }
	if len(rows) != 3 || rows[0][0] != "id" {
		t.Fatalf("csv rows: %d header=%v", len(rows), rows[0])
	}
	// JSONL 每行可解析
	b, _ := os.ReadFile(filepath.Join(dir, "usage", time.Now().In(time.Local).Format("2006-01-02")+".jsonl"))
	var doc UsageRecord
	if err := json.Unmarshal([]byte(strings.Split(strings.TrimSpace(string(b)), "\n")[0]), &doc); err != nil { t.Fatal(err) }
}
```

- [ ] **步骤 3：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/usage -v`
预期：FAIL，报错 `undefined: Open`。

- [ ] **步骤 4：编写 `internal/usage/store.go`**

```go
package usage

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Store struct {
	mu      sync.Mutex
	dir     string
	retDays int
	records []UsageRecord
	skipped int
}

func Open(dataDir string, retentionDays int) (*Store, error) {
	if retentionDays <= 0 { retentionDays = 90 }
	dir := filepath.Join(dataDir, "usage")
	if err := os.MkdirAll(dir, 0700); err != nil { return nil, err }
	s := &Store{dir: dir, retDays: retentionDays}
	if err := s.Reload(); err != nil { return nil, err }
	return s, nil
}

func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil { return err }
	var records []UsageRecord
	skipped := 0
	cutoff := time.Now().In(time.Local).AddDate(0, 0, -s.retDays)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") { continue }
		day, err := time.ParseInLocation("2006-01-02", strings.TrimSuffix(e.Name(), ".jsonl"), time.Local)
		if err != nil || day.Before(cutoff) {
			_ = os.Remove(filepath.Join(s.dir, e.Name())) // 清理过期
			continue
		}
		f, err := os.Open(filepath.Join(s.dir, e.Name()))
		if err != nil { return err }
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" { continue }
			var r UsageRecord
			if err := json.Unmarshal([]byte(line), &r); err != nil { skipped++; continue }
			records = append(records, r)
		}
		_ = f.Close()
	}
	s.records = records
	s.skipped = skipped
	return nil
}

func (s *Store) Append(r UsageRecord) error {
	if r.ID == "" { r.ID = uuid.NewString() }
	if r.Time.IsZero() { r.Time = time.Now().UTC() }
	if r.Counter == "" { r.Counter = "heuristic-v1" }
	b, err := json.Marshal(r)
	if err != nil { return err }
	s.mu.Lock()
	defer s.mu.Unlock()
	day := r.Time.In(time.Local).Format("2006-01-02")
	f, err := os.OpenFile(filepath.Join(s.dir, day+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil { return err }
	if _, err := f.Write(append(b, '\n')); err != nil { _ = f.Close(); return err }
	if err := f.Close(); err != nil { return err }
	s.records = append(s.records, r)
	return nil
}

func (s *Store) Records() []UsageRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]UsageRecord, len(s.records))
	copy(out, s.records)
	return out
}

func (s *Store) Skipped() int { s.mu.Lock(); defer s.mu.Unlock(); return s.skipped }

type Filter struct {
	From, To, Provider, Model, Protocol, Status string
	GroupBy                                     string // day | provider | model | protocol | counter
	Limit, Offset int
}

func (s *Store) Filtered(f Filter) []UsageRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []UsageRecord
	for _, r := range s.records {
		day := r.Time.In(time.Local).Format("2006-01-02")
		if f.From != "" && day < f.From { continue }
		if f.To != "" && day > f.To { continue }
		if f.Provider != "" && r.Provider != f.Provider { continue }
		if f.Model != "" && r.Model != f.Model { continue }
		if f.Protocol != "" && r.Protocol != f.Protocol { continue }
		if f.Status != "" && r.Status != f.Status { continue }
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if f.Offset > 0 {
		if f.Offset >= len(out) { return nil }
		out = out[f.Offset:]
	}
	if f.Limit > 0 && len(out) > f.Limit { out = out[:f.Limit] }
	return out
}

func (s *Store) ExportCSV(f Filter) (string, error) {
	var b strings.Builder
	w := csv.NewWriter(&b)
	if f.GroupBy != "" {
		_ = w.Write([]string{"date","provider","model","protocol","counter","requests","input_tokens","output_tokens","total_tokens","avg_duration_ms","avg_first_token_ms"})
		for _, b := range s.Aggregate(f).Items {
			_ = w.Write([]string{
				b.Date, b.Provider, b.Model, b.Protocol, b.Counter,
				fmt.Sprint(b.Requests), fmt.Sprint(b.InputTokens), fmt.Sprint(b.OutputTokens), fmt.Sprint(b.TotalTokens),
				fmt.Sprintf("%.2f", b.AvgDurationMs), fmt.Sprintf("%.2f", b.AvgFirstTokenMs),
			})
		}
	} else {
		_ = w.Write([]string{"id","time","provider","protocol","requestedModel","model","inputTokens","outputTokens","counter","stream","status","httpStatus","errorCode","errorSummary","durationMs","firstTokenMs"})
		for _, r := range s.Filtered(f) {
			_ = w.Write([]string{
				r.ID, r.Time.Format(time.RFC3339), r.Provider, r.Protocol, r.RequestedModel, r.Model,
				fmt.Sprint(r.InputTokens), fmt.Sprint(r.OutputTokens), r.Counter,
				fmt.Sprint(r.Stream), r.Status, fmt.Sprint(r.HTTPStatus), r.ErrorCode, r.ErrorSummary,
				fmt.Sprint(r.DurationMs), fmt.Sprint(r.FirstTokenMs),
			})
		}
	}
	w.Flush()
	return b.String(), w.Error()
}
```

- [ ] **步骤 5：编写 `internal/usage/aggregate.go`**

```go
package usage

import (
	"sort"
	"strings"
	"time"
)

type UsageAggregate struct {
	Requests        int     `json:"requests"`
	Errors          int     `json:"errors"`
	Cancelled       int     `json:"cancelled"`
	InputTokens     int     `json:"inputTokens"`
	OutputTokens    int     `json:"outputTokens"`
	TotalTokens     int     `json:"totalTokens"`
	AvgDurationMs   float64 `json:"avgDurationMs"`
	AvgFirstTokenMs float64 `json:"avgFirstTokenMs"`
}

type UsageBucket struct {
	Date     string `json:"date"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Protocol string `json:"protocol"`
	Counter  string `json:"counter"`
	UsageAggregate
}

type UsageSummaryView struct {
	Total      UsageAggregate `json:"total"`
	ByDay      []UsageBucket  `json:"byDay"`
	ByProvider []UsageBucket  `json:"byProvider"`
	ByModel    []UsageBucket  `json:"byModel"`
	ByProtocol []UsageBucket  `json:"byProtocol"`
	Items      []UsageBucket  `json:"items"`
}

func addTo(a *UsageAggregate, r UsageRecord) {
	a.Requests++
	if r.Status == "error" { a.Errors++ }
	if r.Status == "cancelled" { a.Cancelled++ }
	a.InputTokens += r.InputTokens
	a.OutputTokens += r.OutputTokens
	a.AvgDurationMs += float64(r.DurationMs)
	a.AvgFirstTokenMs += float64(r.FirstTokenMs)
}

func finalize(a *UsageAggregate) {
	a.TotalTokens = a.InputTokens + a.OutputTokens
	if a.Requests > 0 {
		a.AvgDurationMs /= float64(a.Requests)
		a.AvgFirstTokenMs /= float64(a.Requests)
	}
}

func (s *Store) Aggregate(f Filter) UsageSummaryView {
	recs := s.Filtered(f)
	var sum UsageSummaryView
	byDay, byProvider, byModel, byProtocol := map[string]*UsageBucket{}, map[string]*UsageBucket{}, map[string]*UsageBucket{}, map[string]*UsageBucket{}
	get := func(m map[string]*UsageBucket, key string, b *UsageBucket) *UsageBucket {
		if v, ok := m[key]; ok { return v }
		cp := *b
		m[key] = &cp
		return &cp
	}
	for _, r := range recs {
		addTo(&sum.Total, r)
		d := r.Time.In(time.Local).Format("2006-01-02")
		b := get(byDay, d, UsageBucket{Date: d, Provider: "*", Model: "*", Protocol: "*", Counter: "*"})
		addTo(&b.UsageAggregate, r)
		b = get(byProvider, r.Provider, UsageBucket{Date: "*", Provider: r.Provider, Model: "*", Protocol: "*", Counter: "*"})
		addTo(&b.UsageAggregate, r)
		b = get(byModel, r.Model, UsageBucket{Date: "*", Provider: "*", Model: r.Model, Protocol: "*", Counter: "*"})
		addTo(&b.UsageAggregate, r)
		b = get(byProtocol, r.Protocol, UsageBucket{Date: "*", Provider: "*", Model: "*", Protocol: r.Protocol, Counter: "*"})
		addTo(&b.UsageAggregate, r)
	}
	finalize(&sum.Total)
	sorted := func(m map[string]*UsageBucket) []UsageBucket {
		out := make([]UsageBucket, 0, len(m))
		for _, v := range m { finalize(&v.UsageAggregate); out = append(out, *v) }
		sort.Slice(out, func(i, j int) bool {
			ki := strings.Join([]string{out[i].Date, out[i].Provider, out[i].Model, out[i].Protocol, out[i].Counter}, "|")
			kj := strings.Join([]string{out[j].Date, out[j].Provider, out[j].Model, out[j].Protocol, out[j].Counter}, "|")
			return ki < kj
		})
		return out
	}
	sum.ByDay, sum.ByProvider, sum.ByModel, sum.ByProtocol = sorted(byDay), sorted(byProvider), sorted(byModel), sorted(byProtocol)
	switch f.GroupBy {
	case "", "day":
		sum.Items = sum.ByDay
	case "provider":
		sum.Items = sum.ByProvider
	case "model":
		sum.Items = sum.ByModel
	case "protocol":
		sum.Items = sum.ByProtocol
	default: // counter：按 Counter 分组
		byCounter := map[string]*UsageBucket{}
		for _, r := range recs {
			b := get(byCounter, r.Counter, UsageBucket{Date: "*", Provider: "*", Model: "*", Protocol: "*", Counter: r.Counter})
			addTo(&b.UsageAggregate, r)
		}
		sum.Items = sorted(byCounter)
	}
	return sum
}
```

- [ ] **步骤 6：添加 `github.com/google/uuid` 依赖并运行测试**

运行：
```bash
GOTOOLCHAIN=local go get github.com/google/uuid@v1.6.0
GOTOOLCHAIN=local go test ./internal/usage -v
```
预期：PASS（2 个测试通过）。

- [ ] **步骤 7：Commit**

```bash
git add go.mod go.sum internal/usage
git commit -m "feat(usage): JSONL store, heuristic-v1 records, aggregation and CSV export"
```

---

## 任务 4：`wire/openai` 双向编解码

**文件：**
- 创建：`internal/wire/openai/chat.go`
- 创建：`internal/wire/openai/chat_test.go`

- [ ] **步骤 1：编写失败测试 `internal/wire/openai/chat_test.go`**

```go
package openai

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func TestEncodeChatRequest(t *testing.T) {
	limit := 128
	req := core.ChatRequest{
		Model: "hy3",
		Messages: []core.Message{
			{Role: core.RoleDeveloper, Parts: []core.Part{{Type: core.PartText, Text: "sys"}}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "你好"}}},
		},
		Tools: []core.Tool{{Name: "calc", Description: "math", Schema: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceTool, Name: "calc"},
		MaxTokens: &limit,
		Stop: []string{"END"},
	}
	b, err := EncodeChatRequest(req)
	if err != nil { t.Fatal(err) }
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil { t.Fatal(err) }
	if m["stream"] != true || m["max_tokens"] != float64(128) {
		t.Fatalf("unexpected body: %s", b)
	}
	msgs := m["messages"].([]any)
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("developer not downgraded: %s", b)
	}
	if m["tool_choice"] != "required" {
		t.Fatalf("tool_choice: %v", m["tool_choice"])
	}
}

func TestDecodeSSE(t *testing.T) {
	stream := "data: {\"id\":\"cmpl-1\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"calc\",\"arguments\":\"\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{\\\"a\\\":1}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":999,\"completion_tokens\":999}}\n\n" +
		"data: [DONE]\n\n"
	var events []core.StreamEvent
	err := DecodeSSE(bufio.NewReader(strings.NewReader(stream)), func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil { t.Fatal(err) }
	if len(events) != 6 || events[0].Kind != core.EventStart || events[0].MessageID != "cmpl-1" {
		t.Fatalf("events: %+v", events)
	}
	if events[1].Kind != core.EventReasoningDelta || events[1].Text != "think" { t.Fatalf("reasoning: %+v", events[1]) }
	if events[3].Kind != core.EventToolCallStart || events[3].ToolCallID != "c1" { t.Fatalf("tool start: %+v", events[3]) }
	if events[5].Kind != core.EventFinish || events[5].FinishReason != core.FinishToolCalls { t.Fatalf("finish: %+v", events[5]) }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/wire/openai -v`
预期：FAIL，`undefined: EncodeChatRequest`。

- [ ] **步骤 3：编写 `internal/wire/openai/chat.go`**

```go
package openai

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/lishuangquan/model-proxy/internal/core"
)

type Message struct {
	Role       string     `json:"role"`
	Content    any        `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type Tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	} `json:"function"`
}

type ChatBody struct {
	Model               string    `json:"model"`
	Messages            []Message `json:"messages"`
	Tools               []Tool    `json:"tools,omitempty"`
	ToolChoice          any       `json:"tool_choice,omitempty"`
	Stream              bool      `json:"stream"`
	MaxTokens           *int      `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int      `json:"max_completion_tokens,omitempty"`
	Temperature         *float64  `json:"temperature,omitempty"`
	TopP                *float64  `json:"top_p,omitempty"`
	Stop                []string  `json:"stop,omitempty"`
	ReasoningEffort     string    `json:"reasoning_effort,omitempty"`
}

func EncodeChatRequest(req core.ChatRequest) ([]byte, error) {
	effort := ""
	if req.Reasoning != nil { effort = req.Reasoning.Effort }
	body := ChatBody{
		Model:               req.Model,
		Stream:              true, // 上游强制流式
		MaxTokens:           req.MaxTokens,
		MaxCompletionTokens: req.MaxCompletionTokens,
		Temperature:         req.Temperature,
		TopP:                req.TopP,
		Stop:                req.Stop,
		ReasoningEffort:     effort,
	}
	for _, m := range req.Messages {
		role := string(m.Role)
		if role == "developer" { role = "system" } // WorkBuddy 上游拒绝 developer
		out := Message{Role: role}
		var parts []any
		hasImage := false
		toolResultContent := ""
		for _, p := range m.Parts {
			switch p.Type {
			case core.PartText:
				parts = append(parts, p.Text)
			case core.PartThinking:
				// 上游 OpenAI 方言不接收历史 thinking 块，忽略
			case core.PartImage:
				if p.Image != nil {
					img := map[string]any{"url": p.Image.URL}
					if p.Image.Detail != "" { img["detail"] = p.Image.Detail }
					parts = append(parts, map[string]any{"type": "image_url", "image_url": img})
					hasImage = true
				}
			case core.PartToolCall:
				if p.ToolCall != nil {
					tc := ToolCall{ID: p.ToolCall.ID, Type: "function"}
					tc.Function.Name = p.ToolCall.Name
					tc.Function.Arguments = string(p.ToolCall.Arguments)
					out.ToolCalls = append(out.ToolCalls, tc)
				}
			case core.PartToolResult:
				if p.ToolResult != nil {
					out.ToolCallID = p.ToolResult.CallID
					toolResultContent = p.ToolResult.Content
				}
			}
		}
		if out.ToolCallID != "" {
			out.Role = "tool"
			out.Content = toolResultContent
		} else if hasImage {
			out.Content = parts
		} else if len(parts) == 1 {
			out.Content = parts[0]
		} else if len(parts) > 1 {
			var sb strings.Builder
			for _, p := range parts { sb.WriteString(fmt.Sprint(p)) }
			out.Content = sb.String()
		}
		body.Messages = append(body.Messages, out)
	}
	for _, t := range req.Tools {
		var ft Tool
		ft.Type = "function"
		ft.Function.Name = t.Name
		ft.Function.Description = t.Description
		ft.Function.Parameters = t.Schema
		body.Tools = append(body.Tools, ft)
	}
	if req.ToolChoice != nil {
		switch req.ToolChoice.Mode {
		case core.ToolChoiceNone:
			body.Tools = nil
		case core.ToolChoiceRequired:
			body.ToolChoice = "required"
		case core.ToolChoiceTool:
			body.ToolChoice = "required" // WorkBuddy 上游只接受字符串形态，指定工具名降级为 required
		default:
			body.ToolChoice = "auto"
		}
	}
	return json.Marshal(body)
}

type sseChunk struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Role             string     `json:"role"`
			Content          string     `json:"content"`
			ReasoningContent string     `json:"reasoning_content"`
			ToolCalls        []ToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

func DecodeSSE(r *bufio.Reader, emit func(core.StreamEvent) error) error {
	started := false
	finished := false
	callIDByIndex := map[int]string{}
	lastIndex := 0
	for {
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) { return err }
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				if !finished { return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop}) }
				return nil
			}
			var ch sseChunk
			if err := json.Unmarshal([]byte(data), &ch); err != nil { return err }
			if !started {
				started = true
				if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: ch.ID, Model: ch.Model}); err != nil { return err }
			}
			for _, c := range ch.Choices {
				if c.Delta.ReasoningContent != "" {
					if err := emit(core.StreamEvent{Kind: core.EventReasoningDelta, Text: c.Delta.ReasoningContent}); err != nil { return err }
				}
				if c.Delta.Content != "" {
					if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: c.Delta.Content}); err != nil { return err }
				}
				for _, tc := range c.Delta.ToolCalls {
					idx := 0
					if tc.Index != nil { idx = *tc.Index; lastIndex = idx }
					if tc.ID != "" || tc.Function.Name != "" {
						if tc.ID != "" { callIDByIndex[idx] = tc.ID }
						e := core.StreamEvent{Kind: core.EventToolCallStart, Index: &idx, ToolCallID: tc.ID, ToolName: tc.Function.Name}
						if err := emit(e); err != nil { return err }
					}
					if tc.Function.Arguments != "" {
						e := core.StreamEvent{Kind: core.EventToolCallDelta, Index: &idx, ToolCallID: callIDByIndex[idx], ArgsDelta: tc.Function.Arguments}
						if err := emit(e); err != nil { return err }
					}
				}
				if c.FinishReason != "" {
					finished = true
					fr := core.FinishStop
					switch c.FinishReason {
					case "length": fr = core.FinishLength
					case "tool_calls", "function_call": fr = core.FinishToolCalls
					case "content_filter": fr = core.FinishContent
					}
					if err := emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: fr}); err != nil { return err }
				}
			}
		}
		if errors.Is(err, io.EOF) {
			if started && !finished { return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop}) }
			return nil
		}
	}
}
```

- [ ] **步骤 4：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/wire/openai -v`
预期：PASS（2 个测试通过）。

- [ ] **步骤 5：Commit**

```bash
git add internal/wire/openai
git commit -m "feat(wire/openai): encode ChatRequest and decode upstream SSE into StreamEvent"
```

---

## 任务 5：配置、Provider 注册表与 gateway.Service

**文件：**
- 创建：`internal/providers/registry.go`
- 创建：`internal/gateway/config.go`
- 创建：`internal/gateway/service.go`
- 创建：`internal/gateway/service_test.go`

- [ ] **步骤 1：编写 `internal/providers/registry.go`**

```go
package providers

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/discovery"
)

type Deps struct {
	Logger     *slog.Logger
	HTTPClient *http.Client
	DataDir    string // <dataDir>/providers/<id>
}

type Plugin struct {
	Kind   discovery.Kind
	New    func(deps Deps, raw json.RawMessage) (core.Provider, error)
	Detect discovery.Detector
}
```

- [ ] **步骤 2：编写 `internal/gateway/config.go`**

```go
package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type ServerConfig struct {
	Host            string `json:"host"`
	Port            int    `json:"port"`
	APIKey          string `json:"apiKey"`
	ShutdownGraceMs int    `json:"shutdownGraceMs"`
}

type UsageConfig struct {
	Enabled       bool `json:"enabled"`
	RetentionDays int  `json:"retentionDays"`
	DebugDetails  bool `json:"debugDetails"`
}

type UIConfig struct {
	Theme            string `json:"theme"`
	AutoCheckUpdates bool   `json:"autoCheckUpdates"`
}

type ProviderCommon struct {
	Enabled   bool   `json:"enabled"`
	Port      int    `json:"port"`
	APIKey    string `json:"apiKey,omitempty"`
	Candidate string `json:"candidate,omitempty"`
}

type Config struct {
	SchemaVersion int                        `json:"schemaVersion"`
	Server        ServerConfig               `json:"server"`
	Usage         UsageConfig                `json:"usage"`
	UI            UIConfig                   `json:"ui"`
	Providers     map[string]json.RawMessage `json:"providers"`
	Models        map[string]ModelPolicy     `json:"models"`
}

type ModelPolicy struct {
	Disabled []string          `json:"disabled"`
	Aliases  map[string]string `json:"aliases"`
}

func DefaultConfig() Config {
	return Config{
		SchemaVersion: 1,
		Server:        ServerConfig{Host: "127.0.0.1", Port: 5678, ShutdownGraceMs: 10000},
		Usage:         UsageConfig{Enabled: true, RetentionDays: 90},
		UI:            UIConfig{Theme: "system", AutoCheckUpdates: true},
		Providers:     map[string]json.RawMessage{},
		Models:        map[string]ModelPolicy{},
	}
}

type ConfigStore struct {
	mu   sync.Mutex
	path string
	cfg  Config
}

func LoadConfig(dataDir string) (*ConfigStore, error) {
	path := filepath.Join(dataDir, "config.json")
	cfg := DefaultConfig()
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil { return nil, err }
	}
	if cfg.Server.Host == "" { cfg.Server.Host = "127.0.0.1" }
	if cfg.Server.Port == 0 { cfg.Server.Port = 5678 }
	if cfg.Server.ShutdownGraceMs <= 0 { cfg.Server.ShutdownGraceMs = 10000 }
	if cfg.Usage.RetentionDays <= 0 { cfg.Usage.RetentionDays = 90 }
	if cfg.Providers == nil { cfg.Providers = map[string]json.RawMessage{} }
	if cfg.Models == nil { cfg.Models = map[string]ModelPolicy{} }
	return &ConfigStore{path: path, cfg: cfg}, nil
}

func (s *ConfigStore) Get() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *ConfigStore) Update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.Providers = map[string]json.RawMessage{}
	for k, v := range s.cfg.Providers { next.Providers[k] = append(json.RawMessage(nil), v...) }
	next.Models = map[string]ModelPolicy{}
	for k, v := range s.cfg.Models {
		cp := ModelPolicy{Disabled: append([]string(nil), v.Disabled...), Aliases: map[string]string{}}
		for a, t := range v.Aliases { cp.Aliases[a] = t }
		next.Models[k] = cp
	}
	if err := fn(&next); err != nil { return err }
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil { return err }
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".config-*.tmp")
	if err != nil { return err }
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil { _ = tmp.Close(); return err }
	if _, err := tmp.Write(b); err != nil { _ = tmp.Close(); return err }
	if err := tmp.Sync(); err != nil { _ = tmp.Close(); return err }
	if err := tmp.Close(); err != nil { return err }
	if err := os.Rename(tmp.Name(), s.path); err != nil { return err }
	s.cfg = next
	return nil
}

func CommonOf(raw json.RawMessage) ProviderCommon {
	var c ProviderCommon
	_ = json.Unmarshal(raw, &c)
	return c
}
```

- [ ] **步骤 3：编写失败测试 `internal/gateway/service_test.go`**

```go
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

type fakeProvider struct {
	meta core.Meta
	cat  core.Catalog
	chat func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error
}

func (f *fakeProvider) Meta() core.Meta                             { return f.meta }
func (f *fakeProvider) Status(context.Context) core.Status          { return core.Status{State: core.StateReady} }
func (f *fakeProvider) Models(context.Context) (core.Catalog, error) { return f.cat, nil }
func (f *fakeProvider) Chat(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
	return f.chat(ctx, req, emit)
}
func (f *fakeProvider) Close() error { return nil }

func TestServiceAliasDisabledAndUsageOnce(t *testing.T) {
	dir := t.TempDir()
	store, err := usage.Open(dir, 90)
	if err != nil { t.Fatal(err) }
	cfg, err := LoadConfig(dir)
	if err != nil { t.Fatal(err) }
	_ = cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		c.Models["p"] = ModelPolicy{Disabled: []string{"bad"}, Aliases: map[string]string{"claude": "hy3"}}
		return nil
	})
	var gotModel string
	p := &fakeProvider{
		meta: core.Meta{ID: "p", Name: "P"},
		cat:  core.Catalog{Models: []core.Model{{ID: "hy3", Name: "hy3", MaxOutput: 8192}}},
		chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
			gotModel = req.Model
			_ = emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1", Model: req.Model})
			_ = emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "hello"})
			return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop})
		},
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	var events []core.StreamEvent
	err = svc.Chat(context.Background(), "p", core.ChatRequest{
		Model: "claude", Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}},
	}, func(e core.StreamEvent) error { events = append(events, e); return nil })
	if err != nil { t.Fatal(err) }
	if gotModel != "hy3" { t.Fatalf("resolved model: %s", gotModel) }
	if len(events) != 3 { t.Fatalf("events: %d", len(events)) }
	recs := store.Records()
	if len(recs) != 1 || recs[0].RequestedModel != "claude" || recs[0].Model != "hy3" || recs[0].OutputTokens != 2 {
		t.Fatalf("records: %+v", recs)
	}
	err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "bad"}, func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeNotFound { t.Fatalf("want not_found, got %v", err) }
	_ = cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":false}`)
		return nil
	})
	err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "hy3"}, func(core.StreamEvent) error { return nil })
	if !errors.As(err, &ce) || ce.Code != core.CodeProviderDisabled { t.Fatalf("want provider_disabled, got %v", err) }
}

func TestServiceMaxTokensConflict(t *testing.T) {
	dir := t.TempDir()
	store, _ := usage.Open(dir, 90)
	cfg, _ := LoadConfig(dir)
	svc := NewService(cfg, store, nil)
	a, b := 10, 20
	err := svc.Chat(context.Background(), "missing", core.ChatRequest{MaxTokens: &a, MaxCompletionTokens: &b}, func(core.StreamEvent) error { return nil })
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeNotFound { t.Fatalf("want not_found, got %v", err) }
}
```

- [ ] **步骤 4：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/gateway -v`
预期：FAIL，`undefined: NewService`。

- [ ] **步骤 5：编写 `internal/gateway/service.go`**

```go
package gateway

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/tokens"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

type Service struct {
	cfg       *ConfigStore
	store     *usage.Store
	providers map[string]core.Provider
	mu        sync.RWMutex
	counter   tokens.Counter
}

func NewService(cfg *ConfigStore, store *usage.Store, providers map[string]core.Provider) *Service {
	return &Service{cfg: cfg, store: store, providers: providers, counter: tokens.HeuristicV1{}}
}

func (s *Service) SetProviders(providers map[string]core.Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers = providers
}

func (s *Service) getProvider(id string) (core.Provider, error) {
	cfg := s.cfg.Get()
	raw, ok := cfg.Providers[id]
	if !ok {
		return nil, &core.Error{Code: core.CodeNotFound, Message: "unknown provider: " + id}
	}
	s.mu.RLock()
	p, ok := s.providers[id]
	s.mu.RUnlock()
	if !ok {
		return nil, &core.Error{Code: core.CodeNotFound, Message: "unknown provider: " + id}
	}
	if !CommonOf(raw).Enabled {
		return nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider disabled: " + id}
	}
	return p, nil
}

type chatMeta struct{ protocol string; stream bool }
type chatContextKey struct{}

func WithChatMeta(ctx context.Context, protocol string, stream bool) context.Context {
	return context.WithValue(ctx, chatContextKey{}, chatMeta{protocol: protocol, stream: stream})
}

func ValidateRequest(req core.ChatRequest, protocol string, cat *core.Catalog) error {
	a, b := req.MaxTokens, req.MaxCompletionTokens
	if a != nil && b != nil && *a != *b {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "max_tokens and max_completion_tokens conflict"}
	}
	if req.N > 1 {
		return &core.Error{Code: core.CodeUnsupported, Message: "n>1 is not supported in v1"}
	}
	if len(req.Stop) > 4 {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "stop_sequences exceeds 4"}
	}
	for _, st := range req.Stop {
		if st == "" { return &core.Error{Code: core.CodeInvalidRequest, Message: "empty stop sequence"} }
	}
	maxTemp := 2.0
	if protocol == "anthropic" { maxTemp = 1.0 }
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > maxTemp) {
		return &core.Error{Code: core.CodeInvalidRequest, Message: "temperature out of range"}
	}
	if protocol == "anthropic" && req.Reasoning != nil && req.Reasoning.BudgetTokens > 0 {
		one := 1.0
		req.Temperature = &one // Anthropic thinking 强制 temperature=1
	}
	if req.Reasoning != nil && req.Reasoning.BudgetTokens > 0 {
		eff := 0
		if protocol == "anthropic" {
			eff = 4096 // Anthropic 出站 max_tokens 缺省 4096
			if req.MaxTokens != nil { eff = *req.MaxTokens }
		} else {
			if req.MaxTokens != nil { eff = *req.MaxTokens }
			if req.MaxCompletionTokens != nil { eff = *req.MaxCompletionTokens }
			if eff == 0 { eff = 4096 }
		}
		if req.Reasoning.BudgetTokens >= eff {
			return &core.Error{Code: core.CodeInvalidRequest, Message: "budget_tokens must be less than max_tokens"}
		}
	}
	if cat != nil && req.Reasoning != nil && req.Reasoning.Effort != "" {
		for _, m := range cat.Models {
			if m.ID == req.Model && len(m.Capabilities.Efforts) > 0 {
				ok := false
				for _, e := range m.Capabilities.Efforts { if e == req.Reasoning.Effort { ok = true } }
				if !ok { return &core.Error{Code: core.CodeInvalidRequest, Message: "unsupported reasoning effort"} }
			}
		}
	}
	return nil
}

func (s *Service) resolveModel(providerID, requested string, cat core.Catalog) (string, error) {
	policy := s.cfg.Get().Models[providerID]
	disabled := map[string]bool{}
	for _, id := range policy.Disabled { disabled[id] = true }
	available := map[string]bool{}
	for _, m := range cat.Models {
		if !disabled[m.ID] { available[m.ID] = true }
	}
	target := requested
	if alias, ok := policy.Aliases[requested]; ok { target = alias }
	if !available[target] {
		return "", &core.Error{Code: core.CodeNotFound, Message: "model not found or disabled: " + requested}
	}
	return target, nil
}

func (s *Service) Chat(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) (retErr error) {
	cfg := s.cfg.Get()
	meta, _ := ctx.Value(chatContextKey{}).(chatMeta)
	rec := usage.UsageRecord{
		ID: uuid.NewString(), Time: time.Now().UTC(), Provider: providerID,
		Protocol: meta.protocol, Stream: meta.stream,
		RequestedModel: req.Model, Counter: s.counter.Name(), Status: "ok",
	}
	started := time.Now()
	once := sync.Once{}
	finish := func() {
		once.Do(func() {
			rec.DurationMs = int(time.Since(started).Milliseconds())
			if cfg.Usage.Enabled && s.store != nil { _ = s.store.Append(rec) }
		})
	}
	defer finish()

	p, err := s.getProvider(providerID)
	if err != nil {
		rec.Status, rec.ErrorCode, rec.ErrorSummary = "error", string(asCore(err).Code), trimSummary(err.Error())
		return err
	}
	cat, err := p.Models(ctx)
	if err != nil {
		ce := asCore(err)
		rec.Status, rec.ErrorCode, rec.ErrorSummary = "error", string(ce.Code), trimSummary(ce.Error())
		return ce
	}
	if err := ValidateRequest(req, meta.protocol, &cat); err != nil {
		rec.Status, rec.ErrorCode, rec.ErrorSummary = "error", string(asCore(err).Code), trimSummary(err.Error())
		return err
	}
	resolved, err := s.resolveModel(providerID, req.Model, cat)
	if err != nil {
		rec.Status, rec.ErrorCode, rec.ErrorSummary = "error", string(asCore(err).Code), trimSummary(err.Error())
		return err
	}
	for _, m := range cat.Models {
		if m.ID == resolved {
			for _, msg := range req.Messages {
				for _, part := range msg.Parts {
					if part.Type == core.PartImage && !m.Capabilities.Images {
						ce := &core.Error{Code: core.CodeUnsupported, Message: "model does not support images: " + resolved}
						rec.Status, rec.ErrorCode, rec.ErrorSummary = "error", string(ce.Code), ce.Message
						return ce
					}
					if part.Type == core.PartToolCall && !m.Capabilities.Tools {
						ce := &core.Error{Code: core.CodeUnsupported, Message: "model does not support tools: " + resolved}
						rec.Status, rec.ErrorCode, rec.ErrorSummary = "error", string(ce.Code), ce.Message
						return ce
					}
				}
			}
		}
	}
	req.Model = resolved
	rec.Model = resolved
	rec.InputTokens = tokens.CountInput(req)
	var captured []core.StreamEvent
	wrapped := func(e core.StreamEvent) error {
		captured = append(captured, e)
		if rec.FirstTokenMs == 0 && (e.Kind == core.EventTextDelta || e.Kind == core.EventReasoningDelta || e.Kind == core.EventToolCallStart) {
			rec.FirstTokenMs = int(time.Since(started).Milliseconds())
		}
		return emit(e)
	}
	err = p.Chat(ctx, req, wrapped)
	rec.OutputTokens = tokens.CountOutput(captured)
	if err != nil {
		ce := asCore(err)
		rec.Status = "error"
		if errors.Is(ctx.Err(), context.Canceled) { rec.Status = "cancelled" }
		rec.ErrorCode, rec.ErrorSummary = string(ce.Code), trimSummary(ce.Error())
		rec.HTTPStatus = HTTPStatusFor(ce.Code)
		return ce
	}
	return nil
}

func (s *Service) Catalog(ctx context.Context, providerID string) (core.Catalog, error) {
	p, err := s.getProvider(providerID)
	if err != nil { return core.Catalog{}, err }
	cat, err := p.Models(ctx)
	if err != nil { return core.Catalog{}, asCore(err) }
	policy := s.cfg.Get().Models[providerID]
	disabled := map[string]bool{}
	for _, id := range policy.Disabled { disabled[id] = true }
	out := cat
	out.Models = nil
	aliases := []core.Model{}
	for _, m := range cat.Models {
		if disabled[m.ID] { continue }
		replaced := false
		for alias, target := range policy.Aliases {
			if target == m.ID {
				cp := m
				cp.ID = alias
				aliases = append(aliases, cp)
				replaced = true
			}
		}
		if !replaced { out.Models = append(out.Models, m) }
	}
	out.Models = append(out.Models, aliases...)
	return out, nil
}

func (s *Service) Status(ctx context.Context, providerID string) (core.Status, error) {
	s.mu.RLock()
	p, ok := s.providers[providerID]
	s.mu.RUnlock()
	if !ok { return core.Status{}, &core.Error{Code: core.CodeNotFound, Message: "unknown provider: " + providerID} }
	return p.Status(ctx), nil
}

func (s *Service) CountTokens(ctx context.Context, providerID string, req core.ChatRequest) (int, error) {
	if _, err := s.getProvider(providerID); err != nil { return 0, err }
	p, err := s.getProvider(providerID)
	if err != nil { return 0, err }
	cat, err := p.Models(ctx)
	if err != nil { return 0, asCore(err) }
	if err := ValidateRequest(req, "", &cat); err != nil { return 0, asCore(err) }
	resolved, err := s.resolveModel(providerID, req.Model, cat)
	if err != nil { return 0, err }
	req.Model = resolved
	return tokens.CountInput(req), nil
}

func (s *Service) CountOutput(events []core.StreamEvent) int { return tokens.CountOutput(events) }
func (s *Service) CounterName() string                      { return s.counter.Name() }

func (s *Service) RecordParseError(ctx context.Context, providerID, protocol, requestedModel string, err error) {
	if !s.cfg.Get().Usage.Enabled || s.store == nil { return }
	ce := asCore(err)
	_ = s.store.Append(usage.UsageRecord{
		ID: uuid.NewString(), Time: time.Now().UTC(), Provider: providerID, Protocol: protocol,
		RequestedModel: requestedModel, Counter: s.counter.Name(), Status: "error",
		ErrorCode: string(ce.Code), ErrorSummary: trimSummary(err.Error()), HTTPStatus: 400,
	})
}

func asCore(err error) *core.Error {
	var ce *core.Error
	if errors.As(err, &ce) { return ce }
	return &core.Error{Code: core.CodeInternal, Message: err.Error(), Cause: err}
}

func trimSummary(s string) string {
	s = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._\-]+`).ReplaceAllString(s, "Bearer ***")
	s = regexp.MustCompile(`[A-Za-z]:[\\/][^\s"']+|/(?:Users|home)/[^\s"']+`).ReplaceAllString(s, "<path>")
	if len(s) > 200 { return fmt.Sprintf("%s…", s[:197]) }
	return s
}

func HTTPStatusFor(code core.ErrorCode) int {
	switch code {
	case core.CodeInvalidRequest, core.CodeUnsupported: return 400
	case core.CodeNeedsLogin: return 401
	case core.CodePermission: return 403
	case core.CodeNotFound, core.CodeProviderDisabled: return 404
	case core.CodeRateLimited: return 429
	case core.CodeUpstreamUnavailable: return 502
	default: return 500
	}
}
```

- [ ] **步骤 6：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/gateway -v`
预期：PASS（2 个测试通过）。

- [ ] **步骤 7：Commit**

```bash
git add internal/providers/registry.go internal/gateway
git commit -m "feat(gateway): config store, service orchestration, usage accounting and error mapping"
```

---

## 任务 6：WorkBuddy 凭据解密与本地发现

**文件：**
- 创建：`internal/providers/workbuddy/crypto.go`
- 创建：`internal/providers/workbuddy/crypto_test.go`
- 创建：`internal/providers/workbuddy/electron.go`
- 创建：`internal/providers/workbuddy/auth.go`
- 创建：`internal/providers/workbuddy/detect.go`

- [ ] **步骤 1：编写失败测试 `internal/providers/workbuddy/crypto_test.go`**

```go
package workbuddy

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
)

func TestAtRestAADVector(t *testing.T) {
	secret := "synthetic-at-rest-secret-only-for-unit-test"
	key, err := deriveKey(secret)
	if err != nil { t.Fatal(err) }
	if got := hex.EncodeToString(key); got != "a1c5cd5b0a72f94421219b7c21cde41d54c9d52b01dcee1bc38f4fac4f8c4d10" {
		t.Fatalf("key: %s", got)
	}
	keyID := keyIDFor(key)
	if keyID != "eb716cf3205fbc1d" { t.Fatalf("keyID: %s", keyID) }
	envJSON := "eyJzdWl0ZSI6MSwia2V5SWQiOiJlYjcxNmNmMzIwNWZiYzFkIiwibm9uY2UiOiJBQkVpTTBSVlpuZUltYXE3IiwiYXV0aFRhZyI6IkhtR05UZ1Y0Uy9XbnhaejR2TDc3a0E9PSIsImNpcGhlcnRleHQiOiJpd1JUSGN4dG1zRytIbmZXaXlvaSJ9"
	raw, err := base64.StdEncoding.DecodeString(envJSON)
	if err != nil { t.Fatal(err) }
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil { t.Fatal(err) }
	if env.KeyID != keyID { t.Fatalf("envelope keyID mismatch: %s", env.KeyID) }
	plain, err := DecryptField(key, env)
	if err != nil { t.Fatal(err) }
	if string(plain) != "hello-workbuddy" { t.Fatalf("plain: %q", plain) }
	aad, err := fieldAAD(env.KeyID, env.Suite)
	if err != nil { t.Fatal(err) }
	if got := hex.EncodeToString(aad); got != "57422d41414400010000000557424556310000000673796d2d7631000000010000001065623731366366333230356662633164020000" {
		t.Fatalf("aad: %s", got)
	}
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/providers/workbuddy -v`
预期：FAIL，`undefined: deriveKey`。

- [ ] **步骤 3：编写 `internal/providers/workbuddy/crypto.go`**

```go
package workbuddy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
)

type EncryptedField struct {
	WBEncrypted int    `json:"$wbEncrypted"`
	Envelope    string `json:"envelope"`
}

type Envelope struct {
	Suite      int    `json:"suite"`
	KeyID      string `json:"keyId"`
	Nonce      string `json:"nonce"`
	AuthTag    string `json:"authTag"`
	Ciphertext string `json:"ciphertext"`
}

func deriveKey(secretUTF8 string) ([]byte, error) {
	sum := sha256.Sum256([]byte(secretUTF8))
	return sum[:], nil
}

func keyIDFor(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])[:16]
}

func lp(s string) []byte {
	b := []byte(s)
	out := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(out[:4], uint32(len(b)))
	copy(out[4:], b)
	return out
}

// fieldAAD 按规格逐字节构造："WB-AAD\0" + 0x01 + lp("WBEV1") + lp("sym-v1") + u32be(suite) + lp(keyId) + 0x02 0x00 0x00
func fieldAAD(keyID string, suite int) ([]byte, error) {
	if suite != 1 { return nil, errors.New("unsupported suite") }
	out := []byte("WB-AAD\x00")
	out = append(out, 0x01)
	out = append(out, lp("WBEV1")...)
	out = append(out, lp("sym-v1")...)
	suiteBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(suiteBytes, uint32(suite))
	out = append(out, suiteBytes...)
	out = append(out, lp(keyID)...)
	out = append(out, 0x02, 0x00, 0x00)
	return out, nil
}

func DecryptField(key []byte, env Envelope) ([]byte, error) {
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil { return nil, err }
	tag, err := base64.StdEncoding.DecodeString(env.AuthTag)
	if err != nil { return nil, err }
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil { return nil, err }
	aad, err := fieldAAD(env.KeyID, env.Suite)
	if err != nil { return nil, err }
	block, err := aes.NewCipher(key)
	if err != nil { return nil, err }
	gcm, err := cipher.NewGCMWithTagSize(block, len(tag))
	if err != nil { return nil, err }
	return gcm.Open(nil, nonce, append(ct, tag...), aad)
}

func DecryptJSONValue(key []byte, v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case map[string]any:
		if x["$wbEncrypted"] != float64(1) { return "", errors.New("unrecognized encrypted field") }
		envStr, _ := x["envelope"].(string)
		raw, err := base64.StdEncoding.DecodeString(envStr)
		if err != nil { return "", err }
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil { return "", err }
		if env.KeyID != keyIDFor(key) {
			return "", errors.New("keyId mismatch: set WORKBUDDY_ELECTRON_BIN to the desktop build that wrote the auth file")
		}
		plain, err := DecryptField(key, env)
		if err != nil { return "", err }
		return string(plain), nil
	default:
		return "", nil
	}
}
```

- [ ] **步骤 4：编写 `internal/providers/workbuddy/electron.go`**

```go
package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

const electronScript = `try{process.stdout.write(String(process._linkedBinding('electron_browser_workbuddy_storage').loggerGet()))}catch(e){process.exitCode=3;process.stderr.write(String((e&&e.message)||e))}`

type ElectronLocator struct {
	mu      sync.Mutex
	key     []byte
	keyOnce sync.Once
	keyErr  error
}

func candidateExePaths() []string {
	var out []string
	if v := os.Getenv("WORKBUDDY_ELECTRON_BIN"); v != "" { out = append(out, v) }
	home, _ := os.UserHomeDir()
	local := os.Getenv("LOCALAPPDATA")
	if local != "" {
		out = append(out, filepath.Join(local, "Programs", "WorkBuddy", "WorkBuddy.exe"))
		out = append(out, filepath.Join(local, "Programs", "WorkBuddy", "versions"))
	}
	if home != "" {
		out = append(out, "/Applications/WorkBuddy.app/Contents/MacOS/Electron")
	}
	return out
}

func findExe(ctx context.Context) (string, error) {
	for _, p := range candidateExePaths() {
		st, err := os.Stat(p)
		if err != nil { continue }
		if st.IsDir() {
			entries, err := os.ReadDir(p)
			if err != nil { continue }
			for _, e := range entries {
				if e.IsDir() {
					sub := filepath.Join(p, e.Name(), "WorkBuddy-app.exe")
					if _, err := os.Stat(sub); err == nil { return sub, nil }
				}
			}
			continue
		}
		return p, nil
	}
	return "", errors.New("WorkBuddy executable not found; set WORKBUDDY_ELECTRON_BIN")
}

func (l *ElectronLocator) AtRestKey(ctx context.Context) ([]byte, error) {
	l.keyOnce.Do(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		exe, err := findExe(ctx)
		if err != nil { l.keyErr = err; return }
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(c, exe, "-e", electronScript)
		cmd.Env = append(os.Environ(), "ELECTRON_RUN_AS_NODE=1")
		out, err := cmd.Output()
		if err != nil { l.keyErr = err; return }
		var payload struct{ AtRestSecretKey string `json:"atRestSecretKey"` }
		if err := json.Unmarshal(out, &payload); err != nil { l.keyErr = err; return }
		if payload.AtRestSecretKey == "" { l.keyErr = errors.New("payload carries no atRestSecretKey"); return }
		l.key, l.keyErr = deriveKey(payload.AtRestSecretKey)
	})
	return l.key, l.keyErr
}
```

- [ ] **步骤 5：编写 `internal/providers/workbuddy/auth.go`**

```go
package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Auth struct {
	AccessToken      string
	RefreshToken     string
	ExpiresAt        int64 // 毫秒时间戳
	RefreshExpiresAt int64
	Domain           string
	UID              string
	EnterpriseID     string
	SourcePath       string
	Encrypted        bool
}

type AuthStore struct {
	mu       sync.Mutex
	locator  *ElectronLocator
	client   *http.Client
	cache    *Auth
	authFile string
	cacheDir string
	baseURL  string // 测试可覆盖；默认 https://copilot.tencent.com
	appVersion string
	cliVersion string
}

func authCandidatePaths() []string {
	var out []string
	if v := os.Getenv("WORKBUDDY_AUTH_FILE"); v != "" { out = append(out, v) }
	home, _ := os.UserHomeDir()
	local := os.Getenv("LOCALAPPDATA")
	appdata := os.Getenv("APPDATA")
	if home != "" {
		out = append(out, filepath.Join(home, ".workbuddy", "auth", "workbuddy-desktop.info"))
		out = append(out, filepath.Join(home, "Library", "Application Support", "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info"))
	}
	if local != "" {
		out = append(out, filepath.Join(local, "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info"))
	}
	if appdata != "" {
		out = append(out, filepath.Join(appdata, "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info"))
	}
	return out
}

func pickAuthFile() (string, error) {
	return pickAuthFileWithOverride("")
}

func pickAuthFileWithOverride(override string) (string, error) {
	type cand struct{ path string; mod time.Time }
	var list []cand
	if override != "" {
		if st, err := os.Stat(override); err == nil && !st.IsDir() { return override, nil }
	}
	for _, p := range authCandidatePaths() {
		st, err := os.Stat(p)
		if err == nil && !st.IsDir() { list = append(list, cand{p, st.ModTime()}) }
	}
	if len(list) == 0 { return "", errors.New("workbuddy auth file not found; please log in to WorkBuddy desktop") }
	sort.Slice(list, func(i, j int) bool { return list[i].mod.After(list[j].mod) })
	return list[0].path, nil
}

func normMillis(v any) int64 {
	var n int64
	switch x := v.(type) {
	case float64: n = int64(x)
	case int64: n = x
	case json.Number: n, _ = x.Int64()
	}
	if n > 1e11 { return n }
	if n > 1e9 { return n * 1000 }
	return 0
}

func strOf(v any) string { s, _ := v.(string); return s }

func (s *AuthStore) Load(ctx context.Context) (*Auth, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache != nil && s.cache.AccessToken != "" && time.Now().UnixMilli() < s.cache.ExpiresAt-5*60*1000 {
		return s.cache, nil
	}
	// 优先读自有刷新缓存
	if s.cacheDir != "" {
		if b, err := os.ReadFile(filepath.Join(s.cacheDir, "auth-cache.json")); err == nil {
			var cached Auth
			if json.Unmarshal(b, &cached) == nil && cached.AccessToken != "" && time.Now().UnixMilli() < cached.ExpiresAt-5*60*1000 {
				s.cache = &cached
				return &cached, nil
			}
		}
	}
	path, err := pickAuthFileWithOverride(s.authFile)
	if err != nil { return nil, err }
	b, err := os.ReadFile(path)
	if err != nil { return nil, err }
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil { return nil, err }
	authObj, _ := doc["auth"].(map[string]any)
	acctObj, _ := doc["account"].(map[string]any)
	if authObj == nil { authObj, acctObj = doc, doc }
	var key []byte
	if _, isEnc := authObj["accessToken"].(map[string]any); isEnc {
		key, err = s.locator.AtRestKey(ctx) // 仅加密凭据启动时 Electron
		if err != nil { return nil, err }
	}
	dec := func(v any) (string, error) { return DecryptJSONValue(key, v) }
	access, err := dec(authObj["accessToken"])
	if err != nil { return nil, err }
	refresh, err := dec(authObj["refreshToken"])
	if err != nil { return nil, err }
	a := &Auth{
		AccessToken: access, RefreshToken: refresh,
		ExpiresAt: normMillis(authObj["expiresAt"]), RefreshExpiresAt: normMillis(authObj["refreshExpiresAt"]),
		Domain: strOf(authObj["domain"]), UID: strOf(acctObj["uid"]), EnterpriseID: strOf(acctObj["enterpriseId"]),
		SourcePath: path, Encrypted: key != nil,
	}
	if strings.Contains(a.Domain, "workbuddy.ai") {
		return nil, errors.New("current version only supports WorkBuddy CN; global edition is deferred")
	}
	s.cache = a
	return a, nil
}

func (s *AuthStore) Refresh(ctx context.Context) (*Auth, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.cache
	if a == nil || a.RefreshToken == "" { return nil, errors.New("no refresh token available") }
	base := s.baseURL
	if base == "" { base = "https://copilot.tencent.com" }
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v2/plugin/auth/token/refresh", nil)
	if err != nil { return nil, err }
	req.Header.Set("X-Refresh-Token", a.RefreshToken)
	req.Header.Set("X-Auth-Refresh-Source", "workbuddy")
	req.Header.Set("Authorization", "Bearer "+a.AccessToken)
	setCommonHeaders(req, a, s.appVersion, s.cliVersion, "")
	resp, err := s.client.Do(req)
	if err != nil { return nil, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, errors.New("refresh failed: " + resp.Status + " " + string(b))
	}
	var body struct{ Data struct{ AccessToken string `json:"accessToken"`; RefreshToken string `json:"refreshToken"`; ExpiresIn int64 `json:"expiresIn"` } `json:"data"` }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil { return nil, err }
	next := *a
	next.AccessToken = body.Data.AccessToken
	if body.Data.RefreshToken != "" { next.RefreshToken = body.Data.RefreshToken }
	next.ExpiresAt = time.Now().Add(time.Duration(body.Data.ExpiresIn) * time.Second).UnixMilli()
	s.cache = &next
	if s.cacheDir != "" {
		_ = os.MkdirAll(s.cacheDir, 0700)
		b, _ := json.Marshal(next)
		_ = os.WriteFile(filepath.Join(s.cacheDir, "auth-cache.json"), b, 0600)
	}
	return &next, nil
}
```

- [ ] **步骤 6：编写 `internal/providers/workbuddy/detect.go`**

```go
package workbuddy

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/lishuangquan/model-proxy/internal/discovery"
)

var Kind = discovery.Kind{ID: "workbuddy", Name: "WorkBuddy", Description: "WorkBuddy 国内版桌面端"}

type Detector struct{}

func (Detector) Kind() discovery.Kind { return Kind }

func (Detector) Detect(ctx context.Context) ([]discovery.Candidate, error) {
	p, err := pickAuthFileWithOverride(os.Getenv("WORKBUDDY_AUTH_FILE"))
	if err != nil { return nil, nil } // 未安装不是错误
	b, err := os.ReadFile(p)
	if err != nil { return nil, nil }
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil { return nil, nil }
	authObj, _ := doc["auth"].(map[string]any)
	if authObj == nil { authObj = doc }
	var state discovery.AuthState
	if _, encrypted := authObj["accessToken"].(map[string]any); encrypted {
		state = discovery.AuthUnknown
	} else if normMillis(authObj["expiresAt"]) > time.Now().UnixMilli() || authObj["refreshToken"] != nil {
		state = discovery.AuthReady
	} else {
		state = discovery.AuthNeedsLogin
	}
	return []discovery.Candidate{{
		Kind: Kind.ID, ID: "cn", Label: "WorkBuddy（国内版）",
		Auth: state, Paths: []string{p},
	}}, nil
}
```

- [ ] **步骤 7：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/providers/workbuddy -v`
预期：PASS（AAD 规格向量解密通过）。

- [ ] **步骤 8：Commit**

```bash
git add internal/providers/workbuddy
git commit -m "feat(workbuddy): AtRest AES-GCM decryption, auth store and detector"
```

---

## 任务 7：WorkBuddy 目录、上游聊天与 Provider 实现

**文件：**
- 创建：`internal/providers/workbuddy/fallback.json`
- 创建：`internal/providers/workbuddy/catalog.go`
- 创建：`internal/providers/workbuddy/upstream.go`
- 创建：`internal/providers/workbuddy/provider.go`
- 创建：`internal/providers/workbuddy/workbuddy_test.go`

- [ ] **步骤 1：编写 `internal/providers/workbuddy/fallback.json`**

```json
{
  "models": [
    {"id":"hy3","name":"hy3","maxInputTokens":1000000,"maxOutputTokens":128000,"supportsImages":false,"supportsReasoning":true,"reasoning":{"supportedEfforts":["low","medium","high","xhigh","max"]}},
    {"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","maxInputTokens":1000000,"maxOutputTokens":128000,"supportsImages":true,"supportsReasoning":true,"reasoning":{"supportedEfforts":["low","medium","high","xhigh","max"]}},
    {"id":"deepseek-v4-pro","name":"DeepSeek-V4-Pro","maxInputTokens":1000000,"maxOutputTokens":50000,"supportsImages":false,"supportsReasoning":true,"reasoning":{"supportedEfforts":["low","medium","high","xhigh","max"]}},
    {"id":"glm-5.3","name":"GLM-5.3","maxInputTokens":1000000,"maxOutputTokens":48000,"supportsImages":false,"supportsReasoning":true,"reasoning":{"supportedEfforts":["low","medium","high","xhigh","max"]}}
  ]
}
```

> 4 个核心模型最小快照（完整 19 条实测清单见顶部范围边界）；能力字段缺失时保守设 `false`/`0`。

- [ ] **步骤 2：编写 `internal/providers/workbuddy/catalog.go`**

```go
package workbuddy

import (
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
)

//go:embed fallback.json
var fallbackJSON []byte

type rawModel struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	MaxInputTokens    int    `json:"maxInputTokens"`
	MaxOutputTokens   int    `json:"maxOutputTokens"`
	SupportsImages    bool   `json:"supportsImages"`
	Disabled          bool   `json:"disabled"`
	SupportsReasoning bool   `json:"supportsReasoning"`
	Reasoning         struct {
		SupportedEfforts []string `json:"supportedEfforts"`
	} `json:"reasoning"`
}

type CatalogStore struct {
	mu       sync.Mutex
	client   *http.Client
	baseURL  string
	cacheDir string
	mem      *core.Catalog
	memAt    time.Time
}

func parseCatalog(b []byte) ([]core.Model, error) {
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil { return nil, err }
	data := doc
	if d, ok := doc["data"].(map[string]any); ok { data = d }
	rows, _ := data["models"].([]any)
	allow := map[string]bool{}
	if agents, ok := data["agents"].([]any); ok {
		for _, a := range agents {
			am, _ := a.(map[string]any)
			if am["name"] != "cli" { continue }
			if ids, ok := am["models"].([]any); ok {
				for _, id := range ids { if s, ok := id.(string); ok { allow[s] = true } }
			}
		}
	}
	var out []core.Model
	for _, row := range rows {
		rb, _ := json.Marshal(row)
		var m rawModel
		if err := json.Unmarshal(rb, &m); err != nil { continue }
		if m.Disabled || m.ID == "" || m.MaxInputTokens <= 0 || m.MaxOutputTokens <= 0 { continue }
		if len(allow) > 0 && !allow[m.ID] { continue }
		out = append(out, core.Model{
			ID: m.ID, Name: m.Name, ContextWindow: m.MaxInputTokens, MaxOutput: m.MaxOutputTokens,
			Capabilities: core.ModelCapabilities{
				Images: m.SupportsImages, Tools: true,
				Reasoning: m.SupportsReasoning, Efforts: m.Reasoning.SupportedEfforts,
			},
		})
	}
	return out, nil
}

func fallbackCatalog() core.Catalog {
	var doc struct{ Models []rawModel `json:"models"` }
	_ = json.Unmarshal(fallbackJSON, &doc)
	cat := core.Catalog{Source: core.SourceFallback, FetchedAt: time.Now().UTC()}
	for _, m := range doc.Models {
		cat.Models = append(cat.Models, core.Model{
			ID: m.ID, Name: m.Name, ContextWindow: m.MaxInputTokens, MaxOutput: m.MaxOutputTokens,
			Capabilities: core.ModelCapabilities{
				Images: m.SupportsImages, Tools: true,
				Reasoning: m.SupportsReasoning, Efforts: m.Reasoning.SupportedEfforts,
			},
		})
	}
	return cat
}

func (c *CatalogStore) Get(ctx context.Context, a *Auth, appVersion, cliVersion string) (core.Catalog, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mem != nil && time.Since(c.memAt) < 10*time.Minute { return *c.mem, nil }
	if c.cacheDir != "" {
		path := filepath.Join(c.cacheDir, "catalog.json")
		if b, err := os.ReadFile(path); err == nil {
			if models, err := parseCatalog(b); err == nil && len(models) > 0 {
				st, _ := os.Stat(path)
				if st != nil && time.Since(st.ModTime()) < 24*time.Hour {
					cat := core.Catalog{Models: models, Source: core.SourceCache, FetchedAt: st.ModTime().UTC()}
					c.mem, c.memAt = &cat, time.Now()
					return cat, nil
				}
			}
		}
	}
	if a == nil || a.AccessToken == "" { return fallbackCatalog(), nil }
	base := c.baseURL
	if base == "" { base = "https://copilot.tencent.com" }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v3/config", nil)
	if err != nil { return core.Catalog{}, err }
	setCommonHeaders(req, a, appVersion, cliVersion, "CLI/2.165.0 CodeBuddy/2.165.0")
	resp, err := c.client.Do(req)
	if err != nil { return fallbackCatalog(), nil }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { return fallbackCatalog(), nil }
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil { return fallbackCatalog(), nil }
	models, err := parseCatalog(b)
	if err != nil || len(models) == 0 { return fallbackCatalog(), nil }
	cat := core.Catalog{Models: models, Source: core.SourceLive, FetchedAt: time.Now().UTC()}
	c.mem, c.memAt = &cat, time.Now()
	if c.cacheDir != "" {
		_ = os.MkdirAll(c.cacheDir, 0700)
		_ = os.WriteFile(pathOf(c.cacheDir), b, 0600)
	}
	return cat, nil
}

func pathOf(dir string) string { return filepath.Join(dir, "catalog.json") }
```

- [ ] **步骤 3：编写 `internal/providers/workbuddy/upstream.go`**

```go
package workbuddy

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lishuangquan/model-proxy/internal/core"
	wire "github.com/lishuangquan/model-proxy/internal/wire/openai"
)

func setCommonHeaders(req *http.Request, a *Auth, appVersion, cliVersion, ua string) {
	if appVersion == "" { appVersion = "5.9.3" }
	if ua == "" {
		ua = "WorkBuddy/" + appVersion + " WorkBuddy/" + appVersion
		if cliVersion != "" { ua += " CLI/" + cliVersion }
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Authorization", "Bearer "+a.AccessToken)
	req.Header.Set("X-IDE-Type", "WorkBuddy")
	req.Header.Set("X-IDE-Name", "WorkBuddy")
	req.Header.Set("X-IDE-Version", appVersion)
	req.Header.Set("X-Product", "SaaS")
	if a.UID != "" { req.Header.Set("X-User-Id", a.UID) } else { req.Header.Set("X-No-User-Id", "1") }
	if a.EnterpriseID != "" { req.Header.Set("X-Enterprise-Id", a.EnterpriseID) } else { req.Header.Set("X-No-Enterprise-Id", "1") }
	if a.Domain != "" { req.Header.Set("X-Domain", a.Domain) } else { req.Header.Set("X-No-Department-Info", "1") }
	req.Header.Set("X-Conversation-ID", uuid.NewString())
	req.Header.Set("X-Conversation-Request-ID", uuid.NewString())
	req.Header.Set("X-Conversation-Message-ID", uuid.NewString())
}

func mapHTTPError(status int, body []byte, retryAfter string) *core.Error {
	summary := sanitizeSummary(string(body))
	if len(summary) > 200 { summary = summary[:197] + "…" }
	if retryAfter != "" { summary += " (retry-after: " + retryAfter + ")" }
	switch {
	case status == 401:
		return &core.Error{Code: core.CodeNeedsLogin, Message: "upstream 401: " + summary}
	case status == 403:
		return &core.Error{Code: core.CodePermission, Message: "upstream 403: " + summary}
	case status == 402 || status == 429:
		return &core.Error{Code: core.CodeRateLimited, Message: "upstream quota/rate limit: " + summary}
	case status == 400:
		return &core.Error{Code: core.CodeInvalidRequest, Message: "upstream 400: " + summary}
	default:
		return &core.Error{Code: core.CodeUpstreamUnavailable, Message: fmt.Sprintf("upstream %d: %s", status, summary)}
	}
}

func sanitizeSummary(s string) string {
	s = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._\-]+`).ReplaceAllString(s, "Bearer ***")
	s = regexp.MustCompile(`[A-Za-z]:[\\/][^\s"']+|/(?:Users|home)/[^\s"']+`).ReplaceAllString(s, "<path>")
	return s
}

func effortForBudget(model string, budget int, supported []string) string {
	if budget <= 0 || len(supported) == 0 { return "" }
	wanted := "low"
	switch {
	case budget <= 2000: wanted = "low"
	case budget <= 8000: wanted = "medium"
	case budget <= 24000: wanted = "high"
	case budget <= 64000: wanted = "xhigh"
	default: wanted = "max"
	}
	ladder := []string{"low", "medium", "high", "xhigh", "max"}
	target, best, bestDist := -1, "", 999
	for i, e := range ladder { if e == wanted { target = i } }
	for _, e := range supported {
		for i, l := range ladder {
			if e == l && target >= 0 && abs(i-target) < bestDist { bestDist, best = abs(i-target), e }
		}
	}
	return best
}

func abs(a int) int { if a < 0 { return -a }; return a }

func (p *Provider) Chat(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
	a, err := p.auth.Load(ctx)
	if err != nil {
		code := core.CodeNeedsLogin
		if strings.Contains(err.Error(), "keyId mismatch") || strings.Contains(err.Error(), "WORKBUDDY_ELECTRON_BIN") || strings.Contains(err.Error(), "global edition") {
			code = core.CodePermission
		}
		return &core.Error{Code: code, Message: err.Error()}
	}
	if a.AccessToken == "" { return &core.Error{Code: core.CodeNeedsLogin, Message: "no access token"} }
	if a.ExpiresAt > 0 && time.Now().UnixMilli() > a.ExpiresAt-5*60*1000 && a.RefreshToken != "" {
		if na, rerr := p.auth.Refresh(ctx); rerr == nil { a = na }
	}
	if req.MaxCompletionTokens == nil && req.MaxTokens != nil {
		req.MaxCompletionTokens = req.MaxTokens
		req.MaxTokens = nil
	} else {
		req.MaxTokens = nil
	}
	// Anthropic budget_tokens 近似映射为上游 reasoning_effort
	if req.Reasoning != nil && req.Reasoning.BudgetTokens > 0 {
		cat, _ := p.catalog.Get(ctx, a, p.appVersion, p.cliVersion)
		var supported []string
		for _, m := range cat.Models { if m.ID == req.Model { supported = m.Capabilities.Efforts } }
		req.Reasoning.Effort = effortForBudget(req.Model, req.Reasoning.BudgetTokens, supported)
	}
	body, err := wire.EncodeChatRequest(req)
	if err != nil { return &core.Error{Code: core.CodeInternal, Message: err.Error()} }
	do := func(auth *Auth) (*http.Response, error) {
		base := p.baseURL
		if base == "" { base = "https://copilot.tencent.com" }
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v2/chat/completions", bytes.NewReader(body))
		if err != nil { return nil, err }
		r.Header.Set("Content-Type", "application/json")
		setCommonHeaders(r, auth, p.appVersion, p.cliVersion, "")
		return p.client.Do(r)
	}
	resp, err := do(a)
	if err != nil { return &core.Error{Code: core.CodeUpstreamUnavailable, Message: err.Error()} }
	if resp.StatusCode == 401 && a.RefreshToken != "" {
		_ = resp.Body.Close()
		if na, rerr := p.auth.Refresh(ctx); rerr == nil {
			resp, err = do(na)
			if err != nil { return &core.Error{Code: core.CodeUpstreamUnavailable, Message: err.Error()} }
		} else {
			return &core.Error{Code: core.CodeNeedsLogin, Message: rerr.Error()}
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b := make([]byte, 4096)
		n, _ := resp.Body.Read(b)
		return mapHTTPError(resp.StatusCode, b[:n], resp.Header.Get("retry-after"))
	}
	return wire.DecodeSSE(bufio.NewReader(resp.Body), emit)
}
```

- [ ] **步骤 4：编写 `internal/providers/workbuddy/provider.go`**

```go
package workbuddy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/discovery"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

type Provider struct {
	meta        core.Meta
	client      *http.Client
	auth        *AuthStore
	catalog     *CatalogStore
	locator     *ElectronLocator
	baseURL     string
	appVersion  string
	cliVersion  string
	authFile    string
	electronBin string
	lastErr     string
}

func New(deps providers.Deps, raw json.RawMessage) (core.Provider, error) {
	var cfg struct {
		AuthFile    string `json:"authFile"`
		ElectronBin string `json:"electronBin"`
		AppVersion  string `json:"appVersion"`
		CLIVersion  string `json:"cliVersion"`
	}
	_ = json.Unmarshal(raw, &cfg)
	if cfg.ElectronBin != "" && os.Getenv("WORKBUDDY_ELECTRON_BIN") == "" {
		_ = os.Setenv("WORKBUDDY_ELECTRON_BIN", cfg.ElectronBin)
	}
	loc := &ElectronLocator{}
	auth := &AuthStore{
		locator: loc, client: deps.HTTPClient, cacheDir: deps.DataDir,
		authFile: cfg.AuthFile, appVersion: cfg.AppVersion, cliVersion: cfg.CLIVersion,
	}
	cat := &CatalogStore{client: deps.HTTPClient, cacheDir: deps.DataDir}
	return &Provider{
		meta: core.Meta{ID: "workbuddy", Name: "WorkBuddy", Description: "WorkBuddy 国内版桌面端"},
		client: deps.HTTPClient, auth: auth, catalog: cat, locator: loc,
		appVersion: cfg.AppVersion, cliVersion: cfg.CLIVersion,
		authFile: cfg.AuthFile, electronBin: cfg.ElectronBin,
	}, nil
}

func (p *Provider) Meta() core.Meta { return p.meta }

func (p *Provider) Status(ctx context.Context) core.Status {
	// 只读进程内缓存态：不读盘、不发网络、不启动 Electron（100ms 预算）
	p.auth.mu.Lock()
	a := p.auth.cache
	p.auth.mu.Unlock()
	details := []core.Detail{{Label: "凭据文件", Value: p.authFile}, {Label: "Electron", Value: p.electronBin}}
	if a == nil {
		return core.Status{State: core.StateNeedsLogin, Message: p.lastErr, Details: details}
	}
	details = append(details, core.Detail{Label: "格式", Value: formatOf(a.Encrypted)})
	return core.Status{State: core.StateReady, Account: maskUID(a.UID), Details: details}
}

func maskUID(uid string) string {
	if len(uid) <= 6 { return uid }
	return uid[:3] + "****" + uid[len(uid)-3:]
}

func formatOf(enc bool) string {
	if enc { return "encrypted" }
	return "plaintext"
}

func (p *Provider) Models(ctx context.Context) (core.Catalog, error) {
	a, err := p.auth.Load(ctx)
	if err != nil { p.lastErr = err.Error(); a = nil } else { p.lastErr = "" }
	return p.catalog.Get(ctx, a, p.appVersion, p.cliVersion)
}

func (p *Provider) Refresh(ctx context.Context) error {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := p.auth.Load(c); err != nil { return err }
	if _, err := p.auth.Refresh(c); err != nil { return err }
	p.catalog.mu.Lock()
	p.catalog.mem = nil
	p.catalog.mu.Unlock()
	_ = os.Remove(filepath.Join(p.catalog.cacheDir, "catalog.json"))
	_, err := p.catalog.Get(c, p.auth.cache, p.appVersion, p.cliVersion)
	return err
}

func (p *Provider) Diagnose(ctx context.Context) []core.Detail {
	p.auth.mu.Lock()
	a := p.auth.cache
	p.auth.mu.Unlock()
	out := []core.Detail{{Label: "凭据文件", Value: p.authFile}, {Label: "Electron", Value: p.electronBin}}
	if a != nil { out = append(out, core.Detail{Label: "格式", Value: formatOf(a.Encrypted)}) }
	return out
}

func (p *Provider) ConfigFields() []core.ConfigField {
	return []core.ConfigField{
		{Name: "authFile", Label: "凭据文件", Type: "string", Hint: "留空自动探测"},
		{Name: "electronBin", Label: "Electron 可执行文件", Type: "string", Hint: "留空自动探测"},
	}
}

func (p *Provider) GetConfig() json.RawMessage {
	b, _ := json.Marshal(map[string]string{"authFile": p.authFile, "electronBin": p.electronBin})
	return b
}

func (p *Provider) SetConfig(ctx context.Context, raw json.RawMessage) error {
	var cfg struct{ AuthFile, ElectronBin string }
	if err := json.Unmarshal(raw, &cfg); err != nil { return err }
	p.authFile, p.electronBin = cfg.AuthFile, cfg.ElectronBin
	p.auth.mu.Lock()
	p.auth.authFile = cfg.AuthFile
	p.auth.cache = nil
	p.auth.mu.Unlock()
	return nil
}

func (p *Provider) Close() error { return nil }

var _ core.Provider = (*Provider)(nil)
var _ core.Refresher = (*Provider)(nil)
var _ core.Diagnoser = (*Provider)(nil)
var _ core.Configurable = (*Provider)(nil)
var _ = discovery.Kind{}
```

- [ ] **步骤 4a：编写失败测试 `internal/providers/workbuddy/workbuddy_test.go`**

```go
package workbuddy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func TestParseCatalogAndCLIWhitelist(t *testing.T) {
	body := []byte(`{"data":{"models":[
		{"id":"hy3","name":"hy3","maxInputTokens":1000,"maxOutputTokens":100},
		{"id":"bad","name":"bad","maxInputTokens":1000,"maxOutputTokens":100,"disabled":true},
		{"id":"noio","name":"noio"}
	],"agents":[{"name":"cli","models":["hy3"]}]}}`)
	models, err := parseCatalog(body)
	if err != nil { t.Fatal(err) }
	if len(models) != 1 || models[0].ID != "hy3" { t.Fatalf("models: %+v", models) }
}

func TestUpstreamChatAnd401Retry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			_, _ = w.Write([]byte(`{"data":{"accessToken":"new-token","expiresIn":3600}}`))
			return
		}
		if r.Header.Get("Authorization") == "Bearer old-token" && calls == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"expired"}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"model\":\"hy3\",\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()
	p := &Provider{
		client: srv.Client(), baseURL: srv.URL,
		auth: &AuthStore{client: srv.Client(), cache: &Auth{
			AccessToken: "old-token", RefreshToken: "rt", ExpiresAt: 1<<60,
		}, baseURL: srv.URL},
	}
	var events []core.StreamEvent
	err := p.Chat(context.Background(), core.ChatRequest{Model: "hy3", Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: "hi"}}}}}, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil { t.Fatal(err) }
	if len(events) != 3 || events[1].Text != "你好" || calls != 3 {
		t.Fatalf("events=%+v calls=%d", events, calls)
	}
}
```

- [ ] **步骤 4b：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/providers/workbuddy -v`
预期：FAIL，`undefined: parseCatalog`。

- [ ] **步骤 4c：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/providers/workbuddy -v`
预期：PASS（AAD 向量、目录解析、401 重试均通过）。

- [ ] **步骤 4d：Commit**

```bash
git add internal/providers/workbuddy
git commit -m "feat(workbuddy): catalog, upstream SSE chat, 401 retry and provider implementation"
```

- [ ] **步骤 5：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/providers/workbuddy -v`
预期：PASS（AAD 向量、目录解析、401 重试均通过）。

---

## 任务 8：OpenAI 协议适配器

**文件：**
- 创建：`internal/protocol/openai/handler.go`
- 创建：`internal/protocol/openai/handler_test.go`

- [ ] **步骤 1：编写失败测试 `internal/protocol/openai/handler_test.go`**

```go
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/tokens"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

type stubService struct {
	store *usage.Store
	chat  func(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) error
}

func (s *stubService) Chat(ctx context.Context, p string, req core.ChatRequest, emit core.EventSink) error {
	return s.chat(ctx, p, req, emit)
}
func (s *stubService) Catalog(context.Context, string) (core.Catalog, error) {
	return core.Catalog{Models: []core.Model{{ID: "hy3", Name: "hy3"}}}, nil
}
func (s *stubService) Status(context.Context, string) (core.Status, error) { return core.Status{}, nil }
func (s *stubService) CountTokens(_ context.Context, _ string, req core.ChatRequest) (int, error) {
	return tokens.CountInput(req), nil
}
func (s *stubService) CountOutput(events []core.StreamEvent) int { return tokens.CountOutput(events) }
func (s *stubService) CounterName() string                      { return "heuristic-v1" }
func (s *stubService) RecordParseError(context.Context, string, string, string, error) {
	_ = s.store.Append(usage.UsageRecord{Status: "error", ErrorCode: "invalid_request"})
}

func TestChatCompletionsNonStreamAndSyntheticUsage(t *testing.T) {
	st, _ := usage.Open(t.TempDir(), 90)
	svc := &stubService{store: st, chat: func(ctx context.Context, _ string, req core.ChatRequest, emit core.EventSink) error {
		_ = emit(core.StreamEvent{Kind: core.EventStart, MessageID: "cmpl-1", Model: req.Model})
		_ = emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "hello"})
		return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop})
	}}
	h := NewChatCompletionsHandler(svc, "p")
	body, _ := json.Marshal(map[string]any{"model": "hy3", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": false})
	req := httptest.NewRequest(http.MethodPost, "/p/v1/chat/completions", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK { t.Fatalf("status=%d body=%s", w.Code, w.Body.String()) }
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil { t.Fatal(err) }
	if m["object"] != "chat.completion" { t.Fatalf("object=%v", m["object"]) }
	ch := m["choices"].([]any)[0].(map[string]any)
	if ch["message"].(map[string]any)["content"] != "hello" { t.Fatalf("choices=%v", ch) }
	u := m["usage"].(map[string]any)
	if u["prompt_tokens"] == nil || u["completion_tokens"] == nil || u["total_tokens"] == nil {
		t.Fatalf("usage=%v", u)
	}
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/protocol/openai -v`
预期：FAIL，`undefined: NewChatCompletionsHandler`。

- [ ] **步骤 3：编写 `internal/protocol/openai/handler.go`**

```go
package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
)

type Handler struct {
	svc      core.Service
	provider string
}

func NewChatCompletionsHandler(svc core.Service, providerID string) http.Handler {
	return &Handler{svc: svc, provider: providerID}
}

func writeError(w http.ResponseWriter, err error) {
	var ce *core.Error
	if !errors.As(err, &ce) { ce = &core.Error{Code: core.CodeInternal, Message: err.Error()} }
	status := map[string]int{
		"invalid_request": 400, "unsupported": 400, "not_found": 404, "provider_disabled": 404,
		"needs_login": 401, "permission": 403, "rate_limited": 429, "upstream_unavailable": 502,
	}[string(ce.Code)]
	if status == 0 { status = 500 }
	typ := openAIType(ce.Code)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{
		"message": ce.Message, "type": typ, "code": string(ce.Code),
	}})
}

func parseRequest(r *http.Request) (core.ChatRequest, bool, string, bool, error) {
	var body struct {
		Model               string          `json:"model"`
		Messages            json.RawMessage `json:"messages"`
		Tools               []struct {
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
		ToolChoice          any             `json:"tool_choice"`
		Stream              bool            `json:"stream"`
		MaxTokens           *int            `json:"max_tokens"`
		MaxCompletionTokens *int            `json:"max_completion_tokens"`
		Temperature         *float64        `json:"temperature"`
		TopP                *float64        `json:"top_p"`
		Stop                json.RawMessage `json:"stop"`
		ReasoningEffort     string          `json:"reasoning_effort"`
		N                   int             `json:"n"`
		ResponseFormat      json.RawMessage `json:"response_format"`
		Logprobs            json.RawMessage `json:"logprobs"`
		StreamOptions       struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return core.ChatRequest{}, false, "", false, &core.Error{Code: core.CodeInvalidRequest, Message: err.Error()}
	}
	if body.N > 1 || len(body.ResponseFormat) > 0 || len(body.Logprobs) > 0 {
		return core.ChatRequest{}, false, body.Model, false, &core.Error{Code: core.CodeUnsupported, Message: "unsupported OpenAI field: n>1 / response_format / logprobs"}
	}
	req := core.ChatRequest{
		Model: body.Model, MaxTokens: body.MaxTokens, MaxCompletionTokens: body.MaxCompletionTokens,
		Temperature: body.Temperature, TopP: body.TopP, N: body.N,
	}
	if body.ReasoningEffort != "" && body.ReasoningEffort != "off" {
		req.Reasoning = &core.Reasoning{Effort: body.ReasoningEffort}
	}
	if len(body.Stop) > 0 {
		var one string
		if err := json.Unmarshal(body.Stop, &one); err == nil {
			req.Stop = []string{one}
		} else {
			_ = json.Unmarshal(body.Stop, &req.Stop)
		}
	}
	msgs, err := parseMessages(body.Messages)
	if err != nil { return core.ChatRequest{}, false, body.Model, false, &core.Error{Code: core.CodeInvalidRequest, Message: err.Error()} }
	req.Messages = msgs
	for _, t := range body.Tools {
		req.Tools = append(req.Tools, core.Tool{
			Name: t.Function.Name, Description: t.Function.Description, Schema: t.Function.Parameters,
		})
	}
	if s, ok := body.ToolChoice.(string); ok {
		switch s {
		case "none": req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceNone}
		case "required": req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceRequired}
		default: req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceAuto}
		}
	} else if m, ok := body.ToolChoice.(map[string]any); ok {
		if fn, ok := m["function"].(map[string]any); ok {
			req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceTool, Name: fmt.Sprint(fn["name"])}
		}
	}
	return req, body.Stream, body.Model, body.StreamOptions.IncludeUsage, nil
}

func parseMessages(raw json.RawMessage) ([]core.Message, error) {
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil { return nil, err }
	var out []core.Message
	for _, row := range rows {
		role := core.Role(fmt.Sprint(row["role"]))
		m := core.Message{Role: role}
		switch c := row["content"].(type) {
		case string:
			m.Parts = append(m.Parts, core.Part{Type: core.PartText, Text: c})
		case []any:
			for _, item := range c {
				im, _ := item.(map[string]any)
				switch im["type"] {
				case "text":
					m.Parts = append(m.Parts, core.Part{Type: core.PartText, Text: fmt.Sprint(im["text"])})
				case "image_url":
					iu, _ := im["image_url"].(map[string]any)
					m.Parts = append(m.Parts, core.Part{Type: core.PartImage, Image: &core.Image{URL: fmt.Sprint(iu["url"]), Detail: fmt.Sprint(iu["detail"])}})
				}
			}
		}
		if calls, ok := row["tool_calls"].([]any); ok {
			for _, c := range calls {
				cm, _ := c.(map[string]any)
				fn, _ := cm["function"].(map[string]any)
				m.Parts = append(m.Parts, core.Part{Type: core.PartToolCall, ToolCall: &core.ToolCall{
					ID: fmt.Sprint(cm["id"]), Name: fmt.Sprint(fn["name"]), Arguments: json.RawMessage(fmt.Sprint(fn["arguments"])),
				}})
			}
		}
		if id, ok := row["tool_call_id"].(string); ok && id != "" {
			m.Role = core.RoleUser
			m.Parts = append(m.Parts, core.Part{Type: core.PartToolResult, ToolResult: &core.ToolResult{
				CallID: id, Content: fmt.Sprint(row["content"]),
			}})
		}
		out = append(out, m)
	}
	return out, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, stream, requestedModel, includeUsage, err := parseRequest(r)
	if err != nil {
		h.svc.RecordParseError(r.Context(), h.provider, "openai", requestedModel, err)
		writeError(w, err)
		return
	}
	callCtx := gateway.WithChatMeta(r.Context(), "openai", stream)
	inputTokens, err := h.svc.CountTokens(callCtx, h.provider, req)
	if err != nil { writeError(w, err); return }

	if !stream {
		var events []core.StreamEvent
		err = h.svc.Chat(callCtx, h.provider, req, func(e core.StreamEvent) error {
			events = append(events, e)
			return nil
		})
		if err != nil { writeError(w, err); return }
		outputTokens := h.svc.CountOutput(events)
		content, reasoning, finish, id := "", "", "stop", fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
		toolCalls := map[int]map[string]any{}
		toolOrder := []int{}
		nextIdx := 0
		for _, e := range events {
			switch e.Kind {
			case core.EventStart:
				if e.MessageID != "" { id = e.MessageID }
			case core.EventTextDelta:
				content += e.Text
			case core.EventReasoningDelta:
				reasoning += e.Text
			case core.EventToolCallStart:
				idx := nextIdx
				if e.Index != nil { idx = *e.Index }
				if idx >= nextIdx { nextIdx = idx + 1 }
				if _, ok := toolCalls[idx]; !ok { toolOrder = append(toolOrder, idx) }
				toolCalls[idx] = map[string]any{"index": idx, "id": e.ToolCallID, "type": "function", "function": map[string]string{"name": e.ToolName, "arguments": ""}}
			case core.EventToolCallDelta:
				idx := findToolIndex(e, toolCalls, toolOrder, nextIdx)
				if tc, ok := toolCalls[idx]; ok {
					fn := tc["function"].(map[string]string)
					fn["arguments"] += e.ArgsDelta
				}
			case core.EventFinish:
				switch e.FinishReason {
				case core.FinishLength: finish = "length"
				case core.FinishToolCalls: finish = "tool_calls"
				case core.FinishContent: finish = "content_filter"
				}
			}
		}
		msg := map[string]any{"role": "assistant", "content": content}
		if reasoning != "" { msg["reasoning_content"] = reasoning }
		if len(toolCalls) > 0 {
			arr := []any{}
			for _, idx := range toolOrder { arr = append(arr, toolCalls[idx]) }
			msg["tool_calls"] = arr
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": id, "object": "chat.completion", "created": time.Now().Unix(), "model": requestedModel,
			"choices": []any{{"index": 0, "message": msg, "finish_reason": finish}},
			"usage": map[string]int{"prompt_tokens": inputTokens, "completion_tokens": outputTokens, "total_tokens": inputTokens + outputTokens},
		})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	writeChunk := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil { flusher.Flush() }
	}
	started := false
	chunkID := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	var events []core.StreamEvent
	err = h.svc.Chat(callCtx, h.provider, req, func(e core.StreamEvent) error {
		events = append(events, e)
		if e.Kind == core.EventStart {
			if e.MessageID != "" { chunkID = e.MessageID }
			started = true
			writeChunk(map[string]any{
				"id": chunkID, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": requestedModel,
				"choices": []any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": ""}}},
			})
			return nil
		}
		chunk := map[string]any{"object": "chat.completion.chunk", "created": time.Now().Unix(), "model": requestedModel, "choices": []any{}}
		toolIdx := 0
		if e.Index != nil { toolIdx = *e.Index }
		switch e.Kind {
		case core.EventTextDelta:
			chunk["choices"] = []any{{"index": 0, "delta": map[string]any{"content": e.Text}}}
		case core.EventReasoningDelta:
			chunk["choices"] = []any{{"index": 0, "delta": map[string]any{"reasoning_content": e.Text}}}
		case core.EventToolCallStart:
			chunk["choices"] = []any{{"index": 0, "delta": map[string]any{"tool_calls": []any{{"index": toolIdx, "id": e.ToolCallID, "type": "function", "function": map[string]string{"name": e.ToolName, "arguments": ""}}}}}}
		case core.EventToolCallDelta:
			chunk["choices"] = []any{{"index": 0, "delta": map[string]any{"tool_calls": []any{{"index": toolIdx, "function": map[string]string{"arguments": e.ArgsDelta}}}}}}
		case core.EventFinish:
			finish := "stop"
			switch e.FinishReason {
			case core.FinishLength: finish = "length"
			case core.FinishToolCalls: finish = "tool_calls"
			case core.FinishContent: finish = "content_filter"
			}
			chunk["choices"] = []any{{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}
		}
		writeChunk(chunk)
		return nil
	})
	if err != nil {
		var ce *core.Error
		if !errors.As(err, &ce) { ce = &core.Error{Code: core.CodeInternal, Message: err.Error()} }
		if !started { writeError(w, err); return }
		writeChunk(map[string]any{"error": map[string]string{"message": ce.Message, "type": openAIType(ce.Code), "code": string(ce.Code)}})
	}
	outputTokens := h.svc.CountOutput(events)
	if includeUsage {
		writeChunk(map[string]any{
			"id": chunkID, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": requestedModel,
			"choices": []any{}, "usage": map[string]int{"prompt_tokens": inputTokens, "completion_tokens": outputTokens, "total_tokens": inputTokens + outputTokens},
		})
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil { flusher.Flush() }
}

func openAIType(code core.ErrorCode) string {
	switch code {
	case core.CodeInvalidRequest, core.CodeUnsupported: return "invalid_request_error"
	case core.CodeNotFound, core.CodeProviderDisabled: return "not_found_error"
	case core.CodeNeedsLogin: return "authentication_error"
	case core.CodePermission: return "permission_error"
	case core.CodeRateLimited: return "rate_limit_error"
	default: return "api_error"
	}
}

func findToolIndex(e core.StreamEvent, calls map[int]map[string]any, order []int, nextIdx int) int {
	if e.Index != nil {
		if _, ok := calls[*e.Index]; ok { return *e.Index }
	}
	for i := nextIdx - 1; i >= 0; i-- { if _, ok := calls[i]; ok { return i } }
	return 0
}
```

- [ ] **步骤 4：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/protocol/openai -v`
预期：PASS。

- [ ] **步骤 5：Commit**

```bash
git add internal/protocol/openai
git commit -m "feat(protocol/openai): chat completions adapter with synthetic usage"
```

---

## 任务 9：Anthropic 协议适配器与 SSE 状态机

**文件：**
- 创建：`internal/protocol/anthropic/handler.go`
- 创建：`internal/protocol/anthropic/handler_test.go`

- [ ] **步骤 1：编写失败测试 `internal/protocol/anthropic/handler_test.go`**

```go
package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/tokens"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

type stubService struct {
	store *usage.Store
	chat  func(ctx context.Context, providerID string, req core.ChatRequest, emit core.EventSink) error
}

func (s *stubService) Chat(ctx context.Context, p string, req core.ChatRequest, emit core.EventSink) error {
	return s.chat(ctx, p, req, emit)
}
func (s *stubService) Catalog(context.Context, string) (core.Catalog, error) {
	return core.Catalog{Models: []core.Model{{ID: "hy3", Name: "hy3"}}}, nil
}
func (s *stubService) Status(context.Context, string) (core.Status, error) { return core.Status{}, nil }
func (s *stubService) CountTokens(_ context.Context, _ string, req core.ChatRequest) (int, error) {
	return tokens.CountInput(req), nil
}
func (s *stubService) CountOutput(events []core.StreamEvent) int { return tokens.CountOutput(events) }
func (s *stubService) CounterName() string                      { return "heuristic-v1" }
func (s *stubService) RecordParseError(context.Context, string, string, string, error) {
	_ = s.store.Append(usage.UsageRecord{Status: "error", ErrorCode: "invalid_request"})
}

func TestMessagesSSEStateMachine(t *testing.T) {
	st, _ := usage.Open(t.TempDir(), 90)
	svc := &stubService{store: st, chat: func(ctx context.Context, _ string, req core.ChatRequest, emit core.EventSink) error {
		if len(req.Messages) == 0 || req.Messages[0].Role != core.RoleSystem {
			t.Fatalf("system not normalized: %+v", req.Messages)
		}
		_ = emit(core.StreamEvent{Kind: core.EventStart, MessageID: "msg_1", Model: req.Model})
		_ = emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "hello"})
		_ = emit(core.StreamEvent{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "calc"})
		_ = emit(core.StreamEvent{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: `{"a":1}`})
		return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishToolCalls})
	}}
	body, _ := json.Marshal(map[string]any{
		"model": "hy3", "max_tokens": 100, "system": "be helpful",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream": true,
	})
	req := httptest.NewRequest(http.MethodPost, "/workbuddy/v1/messages", bytes.NewReader(body))
	req.Header.Set("anthropic-version", "2023-06-01")
	w := httptest.NewRecorder()
	NewMessagesHandler(svc, "workbuddy").ServeHTTP(w, req)
	if w.Code != http.StatusOK { t.Fatalf("status=%d body=%s", w.Code, w.Body.String()) }
	out := w.Body.String()
	for _, want := range []string{"event: message_start", "event: content_block_start", "event: content_block_delta", "event: content_block_stop", "event: message_delta", "event: message_stop"} {
		if !strings.Contains(out, want) { t.Fatalf("missing %s in:\n%s", want, out) }
	}
}

func TestCountTokens(t *testing.T) {
	st, _ := usage.Open(t.TempDir(), 90)
	svc := &stubService{store: st}
	body, _ := json.Marshal(map[string]any{"model": "hy3", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	req := httptest.NewRequest(http.MethodPost, "/workbuddy/v1/messages/count_tokens", bytes.NewReader(body))
	w := httptest.NewRecorder()
	NewCountTokensHandler(svc, "workbuddy").ServeHTTP(w, req)
	if w.Code != http.StatusOK { t.Fatalf("status=%d", w.Code) }
	var m map[string]int
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	if m["input_tokens"] <= 0 { t.Fatalf("input_tokens=%v", m) }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/protocol/anthropic -v`
预期：FAIL，`undefined: NewMessagesHandler`。

- [ ] **步骤 3：编写 `internal/protocol/anthropic/handler.go`**

```go
package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
)

type Handler struct {
	svc      core.Service
	provider string
}

func NewMessagesHandler(svc core.Service, providerID string) http.Handler {
	return &Handler{svc: svc, provider: providerID}
}

func NewCountTokensHandler(svc core.Service, providerID string) http.Handler {
	return &Handler{svc: svc, provider: providerID}
}

type apiMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type apiBlock map[string]any

func parseRequest(r *http.Request) (core.ChatRequest, bool, string, error) {
	var body struct {
		Model      string          `json:"model"`
		System     json.RawMessage `json:"system"`
		Messages   []apiMessage    `json:"messages"`
		Tools      []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"tools"`
		ToolChoice    json.RawMessage `json:"tool_choice"`
		MaxTokens   int             `json:"max_tokens"`
		Temperature *float64        `json:"temperature"`
		TopP        *float64        `json:"top_p"`
		TopK        *int            `json:"top_k"`
		StopSequences []string      `json:"stop_sequences"`
		Thinking    *struct {
			Type         string `json:"type"`
			BudgetTokens int    `json:"budget_tokens"`
		} `json:"thinking"`
		Stream bool `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return core.ChatRequest{}, false, "", &core.Error{Code: core.CodeInvalidRequest, Message: err.Error()}
	}
	req := core.ChatRequest{
		Model: body.Model, Temperature: body.Temperature, TopP: body.TopP, TopK: body.TopK,
		Stop: body.StopSequences,
	}
	if body.MaxTokens > 0 { v := body.MaxTokens; req.MaxTokens = &v }
	if body.Thinking != nil && body.Thinking.BudgetTokens > 0 {
		req.Reasoning = &core.Reasoning{BudgetTokens: body.Thinking.BudgetTokens}
	}
	if len(body.System) > 0 {
		var sysParts []core.Part
		var s string
		if err := json.Unmarshal(body.System, &s); err == nil {
			sysParts = append(sysParts, core.Part{Type: core.PartText, Text: s})
		} else {
			var blocks []apiBlock
			if err := json.Unmarshal(body.System, &blocks); err != nil {
				return core.ChatRequest{}, false, body.Model, &core.Error{Code: core.CodeInvalidRequest, Message: "invalid system"}
			}
			for _, b := range blocks { sysParts = append(sysParts, core.Part{Type: core.PartText, Text: fmt.Sprint(b["text"])}) }
		}
		req.Messages = append(req.Messages, core.Message{Role: core.RoleSystem, Parts: sysParts})
	}
	for _, m := range body.Messages {
		cm := core.Message{Role: core.Role(m.Role)}
		switch c := m.Content.(type) {
		case string:
			cm.Parts = append(cm.Parts, core.Part{Type: core.PartText, Text: c})
		case []any:
			for _, item := range c {
				b, _ := item.(map[string]any)
				switch b["type"] {
				case "text":
					cm.Parts = append(cm.Parts, core.Part{Type: core.PartText, Text: fmt.Sprint(b["text"])})
				case "thinking":
					cm.Parts = append(cm.Parts, core.Part{Type: core.PartThinking, Text: fmt.Sprint(b["thinking"]), Thinking: &core.Thinking{Signature: fmt.Sprint(b["signature"])}})
				case "redacted_thinking":
					cm.Parts = append(cm.Parts, core.Part{Type: core.PartThinking, Thinking: &core.Thinking{Redacted: true}})
				case "image":
					src, _ := b["source"].(map[string]any)
					mt, _ := src["media_type"].(string)
					url := fmt.Sprint(src["data"])
					if mt != "" { url = "data:" + mt + ";base64," + url }
					cm.Parts = append(cm.Parts, core.Part{Type: core.PartImage, Image: &core.Image{URL: url, MediaType: mt}})
				case "tool_use":
					args, _ := json.Marshal(b["input"])
					cm.Parts = append(cm.Parts, core.Part{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: fmt.Sprint(b["id"]), Name: fmt.Sprint(b["name"]), Arguments: args}})
				case "tool_result":
					cm.Role = core.RoleUser
					cm.Parts = append(cm.Parts, core.Part{Type: core.PartToolResult, ToolResult: &core.ToolResult{
						CallID: fmt.Sprint(b["tool_use_id"]), Content: fmt.Sprint(b["content"]),
					}})
				}
			}
		}
		req.Messages = append(req.Messages, cm)
	}
	for _, t := range body.Tools {
		req.Tools = append(req.Tools, core.Tool{Name: t.Name, Description: t.Description, Schema: t.InputSchema})
	}
	if len(body.ToolChoice) > 0 {
		var s string
		if err := json.Unmarshal(body.ToolChoice, &s); err == nil {
			switch s {
			case "auto": req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceAuto}
			case "any": req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceRequired}
			case "none": req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceNone}
			}
		} else {
			var m map[string]any
			if err := json.Unmarshal(body.ToolChoice, &m); err == nil && m["type"] == "tool" {
				req.ToolChoice = &core.ToolChoice{Mode: core.ToolChoiceTool, Name: fmt.Sprint(m["name"])}
			}
		}
	}
	return req, body.Stream, body.Model, nil
}

func writeError(w http.ResponseWriter, err error) {
	var ce *core.Error
	if !errors.As(err, &ce) { ce = &core.Error{Code: core.CodeInternal, Message: err.Error()} }
	status := map[string]int{
		"invalid_request": 400, "unsupported": 400, "not_found": 404, "provider_disabled": 404,
		"needs_login": 401, "permission": 403, "rate_limited": 429, "upstream_unavailable": 502,
	}[string(ce.Code)]
	if status == 0 { status = 500 }
	typ := map[string]string{
		"invalid_request": "invalid_request_error", "unsupported": "invalid_request_error",
		"not_found": "not_found_error", "provider_disabled": "not_found_error",
		"needs_login": "authentication_error", "permission": "permission_error",
		"rate_limited": "rate_limit_error",
	}[string(ce.Code)]
	if typ == "" { typ = "api_error" }
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": ce.Message}})
}

func writeSSE(w http.ResponseWriter, event string, data any) {
	b, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	if f, ok := w.(http.Flusher); ok { f.Flush() }
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/v1/messages/count_tokens") {
		req, _, _, err := parseRequest(r)
		if err != nil { h.svc.RecordParseError(r.Context(), h.provider, "anthropic", "", err); writeError(w, err); return }
		n, err := h.svc.CountTokens(gateway.WithChatMeta(r.Context(), "anthropic", false), h.provider, req)
		if err != nil { writeError(w, err); return }
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]int{"input_tokens": n})
		return
	}

	req, stream, requestedModel, err := parseRequest(r)
	if err != nil { h.svc.RecordParseError(r.Context(), h.provider, "anthropic", requestedModel, err); writeError(w, err); return }
	callCtx := gateway.WithChatMeta(r.Context(), "anthropic", stream)
	inputTokens, err := h.svc.CountTokens(callCtx, h.provider, req)
	if err != nil { writeError(w, err); return }
	msgID := "msg_" + fmt.Sprint(time.Now().UnixNano())
	var events []core.StreamEvent
	if !stream {
		err = h.svc.Chat(callCtx, h.provider, req, func(e core.StreamEvent) error {
			events = append(events, e)
			return nil
		})
		if err != nil { writeError(w, err); return }
		outputTokens := h.svc.CountOutput(events)
		content := []any{}
		stopReason, stopSeq := "end_turn", ""
		openKind := ""
		toolArgs := map[string]string{}
		toolOrder := []string{}
		for _, e := range events {
			switch e.Kind {
			case core.EventStart:
				if e.MessageID != "" { msgID = e.MessageID }
			case core.EventTextDelta:
				if openKind != "text" { content = append(content, apiBlock{"type": "text", "text": ""}); openKind = "text" }
				b := content[len(content)-1].(apiBlock); b["text"] = fmt.Sprint(b["text"]) + e.Text
			case core.EventReasoningDelta:
				if openKind != "thinking" { content = append(content, apiBlock{"type": "thinking", "thinking": "", "signature": ""}); openKind = "thinking" }
				b := content[len(content)-1].(apiBlock); b["thinking"] = fmt.Sprint(b["thinking"]) + e.Text
			case core.EventSignatureDelta:
				if len(content) > 0 && openKind == "thinking" {
					b := content[len(content)-1].(apiBlock); b["signature"] = fmt.Sprint(b["signature"]) + e.Text
				}
			case core.EventToolCallStart:
				content = append(content, apiBlock{"type": "tool_use", "id": e.ToolCallID, "name": e.ToolName, "input": map[string]any{}})
				openKind = "tool_use"
				toolArgs[e.ToolCallID] = ""
				toolOrder = append(toolOrder, e.ToolCallID)
			case core.EventToolCallDelta:
				toolArgs[e.ToolCallID] += e.ArgsDelta
			case core.EventFinish:
				switch e.FinishReason {
				case core.FinishLength: stopReason = "max_tokens"
				case core.FinishStop: stopReason = "end_turn"
				case core.FinishContent: stopReason = "refusal"
				}
				if e.StopSequence != "" { stopReason = "stop_sequence"; stopSeq = e.StopSequence }
			}
		}
		for _, id := range toolOrder {
			for _, b := range content {
				if blk, ok := b.(apiBlock); ok && blk["type"] == "tool_use" && blk["id"] == id {
					var input any = map[string]any{}
					_ = json.Unmarshal([]byte(toolArgs[id]), &input)
					blk["input"] = input
				}
			}
		}
		resp := map[string]any{
			"id": msgID, "type": "message", "role": "assistant", "model": requestedModel,
			"content": content, "stop_reason": stopReason, "stop_sequence": stopSeq,
			"usage": map[string]int{"input_tokens": inputTokens, "output_tokens": outputTokens},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// 流式：首个事件到达时即时写 SSE；已写首事件后出错则发 event:error + message_stop
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	started, finished := false, false
	idx, opened, openKind := -1, false, ""
	writeStart := func(id string) {
		started = true
		writeSSE(w, "message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": id, "type": "message", "role": "assistant", "model": requestedModel,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]int{"input_tokens": inputTokens, "output_tokens": 0},
		}})
	}
	close := func() {
		if opened { writeSSE(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}); opened = false }
	}
	openBlock := func(b map[string]any) {
		close()
		idx++
		writeSSE(w, "content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": b})
		opened = true
	}
	writeFinish := func(stopReason, stopSeq string) {
		if finished { return }
		finished = true
		close()
		writeSSE(w, "message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": stopSeq}, "usage": map[string]int{"output_tokens": h.svc.CountOutput(events)}})
		writeSSE(w, "message_stop", map[string]any{"type": "message_stop"})
	}
	err = h.svc.Chat(callCtx, h.provider, req, func(e core.StreamEvent) error {
		events = append(events, e)
		switch e.Kind {
		case core.EventStart:
			if e.MessageID != "" { msgID = e.MessageID }
			if !started { writeStart(msgID) }
		case core.EventTextDelta:
			if !started { writeStart(msgID) }
			if !opened || openKind != "text" { openBlock(map[string]any{"type": "text", "text": ""}); openKind = "text" }
			writeSSE(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]string{"type": "text_delta", "text": e.Text}})
		case core.EventReasoningDelta:
			if !started { writeStart(msgID) }
			if !opened || openKind != "thinking" { openBlock(map[string]any{"type": "thinking", "thinking": "", "signature": ""}); openKind = "thinking" }
			writeSSE(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]string{"type": "thinking_delta", "thinking": e.Text}})
		case core.EventSignatureDelta:
			writeSSE(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]string{"type": "signature_delta", "signature": e.Text}})
		case core.EventToolCallStart:
			if !started { writeStart(msgID) }
			openBlock(map[string]any{"type": "tool_use", "id": e.ToolCallID, "name": e.ToolName, "input": map[string]any{}})
			openKind = "tool_use"
			if e.ArgsDelta != "" { writeSSE(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]string{"type": "input_json_delta", "partial_json": e.ArgsDelta}}) }
		case core.EventToolCallDelta:
			writeSSE(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]string{"type": "input_json_delta", "partial_json": e.ArgsDelta}})
		case core.EventFinish:
			stopReason := "end_turn"
			switch e.FinishReason {
			case core.FinishLength: stopReason = "max_tokens"
			case core.FinishToolCalls: stopReason = "end_turn"
			case core.FinishContent: stopReason = "refusal"
			}
			if e.StopSequence != "" { stopReason = "stop_sequence" }
			writeFinish(stopReason, e.StopSequence)
		}
		return nil
	})
	if err != nil {
		var ce *core.Error
		if !errors.As(err, &ce) { ce = &core.Error{Code: core.CodeInternal, Message: err.Error()} }
		if !started { writeError(w, err); return }
		writeSSE(w, "error", map[string]any{"type": "error", "error": map[string]string{"type": anthropicType(ce.Code), "message": ce.Message}})
		writeFinish("end_turn", "")
		return
	}
	if !started { writeStart(msgID) }
	writeFinish("end_turn", "")
}

func anthropicType(code core.ErrorCode) string {
	switch code {
	case core.CodeInvalidRequest, core.CodeUnsupported: return "invalid_request_error"
	case core.CodeNotFound, core.CodeProviderDisabled: return "not_found_error"
	case core.CodeNeedsLogin: return "authentication_error"
	case core.CodePermission: return "permission_error"
	case core.CodeRateLimited: return "rate_limit_error"
	default: return "api_error"
	}
}
```

- [ ] **步骤 4：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/protocol/anthropic -v`
预期：PASS。

- [ ] **步骤 5：Commit**

```bash
git add internal/protocol/anthropic
git commit -m "feat(protocol/anthropic): messages SSE state machine and count_tokens"
```

---

## 任务 10：Gin 服务、鉴权、管理 API 与 CLI 入口

**文件：**
- 创建：`internal/server/server.go`
- 创建：`internal/server/server_test.go`
- 创建：`cmd/model-proxy/main.go`

- [ ] **步骤 1：编写失败测试 `internal/server/server_test.go`**

```go
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

type stubService struct {
	cfg *gateway.ConfigStore
}
func (s *stubService) Chat(context.Context, string, core.ChatRequest, core.EventSink) error { return &core.Error{Code: core.CodeProviderDisabled} }
func (s *stubService) Catalog(context.Context, string) (core.Catalog, error) { return core.Catalog{}, nil }
func (s *stubService) Status(context.Context, string) (core.Status, error) { return core.Status{}, nil }
func (s *stubService) CountTokens(context.Context, string, core.ChatRequest) (int, error) { return 0, nil }
func (s *stubService) CountOutput([]core.StreamEvent) int { return 0 }
func (s *stubService) CounterName() string { return "heuristic-v1" }
func (s *stubService) RecordParseError(context.Context, string, string, string, error) {}

func TestAuthAndProviderDisabled(t *testing.T) {
	dir := t.TempDir()
	cfg, _ := gateway.LoadConfig(dir)
	_ = cfg.Update(func(c *gateway.Config) error { c.Server.APIKey = "secret"; return nil })
	st, _ := usage.Open(dir, 90)
	router := NewRouter(cfg, st, &stubService{cfg: cfg}, []string{"workbuddy"})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized { t.Fatalf("healthz without key: %d", w.Code) }
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK { t.Fatalf("healthz with key: %d", w.Code) }
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["status"] != "ok" { t.Fatalf("healthz body=%v", body) }
	req = httptest.NewRequest(http.MethodPost, "/workbuddy/v1/chat/completions", bytes.NewReader([]byte(`{"model":"hy3","messages":[]}`)))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound { t.Fatalf("disabled status=%d body=%s", w.Code, w.Body.String()) }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/server -v`
预期：FAIL，`undefined: NewRouter`。

- [ ] **步骤 3：编写 `internal/server/server.go`**

```go
package server

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	openai "github.com/lishuangquan/model-proxy/internal/protocol/openai"
	anthropic "github.com/lishuangquan/model-proxy/internal/protocol/anthropic"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

const version = "0.1.0"

func NewRouter(cfg *gateway.ConfigStore, store *usage.Store, svc core.Service, providerIDs []string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), authMiddleware(cfg))
	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "version": version, "time": time.Now().UTC().Format(time.RFC3339)})
	})
	r.GET("/api/state", func(c *gin.Context) {
		cfgNow := cfg.Get()
		today := time.Now().In(time.Local).Format("2006-01-02")
		sum := store.Aggregate(usage.Filter{From: today, To: today})
		views := make([]gin.H, 0, len(providerIDs))
		for _, id := range providerIDs {
			st, _ := svc.Status(c.Request.Context(), id)
			views = append(views, gin.H{"id": id, "enabled": gateway.CommonOf(cfgNow.Providers[id]).Enabled, "status": st})
		}
		c.JSON(http.StatusOK, gin.H{
			"gateway": gin.H{"running": true, "host": cfgNow.Server.Host, "port": cfgNow.Server.Port, "state": "running"},
			"providers": views, "today": gin.H{
				"inputTokens": sum.Total.InputTokens, "outputTokens": sum.Total.OutputTokens,
				"totalTokens": sum.Total.TotalTokens, "requests": sum.Total.Requests,
				"errors": sum.Total.Errors, "counter": svc.CounterName(),
			},
		})
	})
	r.GET("/api/config", func(c *gin.Context) {
		cfgNow := cfg.Get()
		if cfgNow.Server.APIKey != "" { cfgNow.Server.APIKey = "****" }
		c.JSON(http.StatusOK, cfgNow)
	})
	r.PUT("/api/config", func(c *gin.Context) {
		var patch struct {
			Server *gateway.ServerConfig `json:"server"`
			Usage  *gateway.UsageConfig  `json:"usage"`
		}
		if err := c.ShouldBindJSON(&patch); err != nil { c.JSON(400, gin.H{"error": gin.H{"code": "invalid_request", "message": err.Error()}}); return }
		if err := cfg.Update(func(cfgNow *gateway.Config) error {
			if patch.Server != nil {
				host := cfgNow.Server.Host
				if patch.Server.Host != "" { host = patch.Server.Host }
				if !isLoopback(host) && cfgNow.Server.APIKey == "" && patch.Server.APIKey == "" {
					return &core.Error{Code: core.CodeInvalidRequest, Message: "non-loopback host requires server.apiKey"}
				}
				if patch.Server.Host != "" { cfgNow.Server.Host = patch.Server.Host }
				if patch.Server.Port != 0 { cfgNow.Server.Port = patch.Server.Port }
				if patch.Server.ShutdownGraceMs > 0 { cfgNow.Server.ShutdownGraceMs = patch.Server.ShutdownGraceMs }
				switch patch.Server.APIKey {
				case "", "****":
				case "__clear__": cfgNow.Server.APIKey = ""
				default: cfgNow.Server.APIKey = patch.Server.APIKey
				}
			}
			if patch.Usage != nil { cfgNow.Usage = *patch.Usage }
			return nil
		}); err != nil { c.JSON(400, gin.H{"error": gin.H{"code": "invalid_request", "message": err.Error()}}); return }
		out := cfg.Get()
		if out.Server.APIKey != "" { out.Server.APIKey = "****" }
		c.JSON(http.StatusOK, out)
	})
	r.GET("/api/logs", func(c *gin.Context) {
		f := usage.Filter{
			Provider: c.Query("provider"), Model: c.Query("model"),
			Protocol: c.Query("protocol"), Status: c.Query("status"),
		}
		_, _ = fmt.Sscanf(c.DefaultQuery("limit", "200"), "%d", &f.Limit)
		_, _ = fmt.Sscanf(c.Query("offset"), "%d", &f.Offset)
		items := store.Filtered(f)
		c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items)})
	})
	r.GET("/api/usage", func(c *gin.Context) {
		f := usage.Filter{From: c.Query("from"), To: c.Query("to"), GroupBy: c.DefaultQuery("groupBy", "day")}
		if f.From == "" && f.To == "" {
			today := time.Now().In(time.Local).Format("2006-01-02")
			switch c.Query("range") {
			case "7d": f.From = time.Now().In(time.Local).AddDate(0, 0, -6).Format("2006-01-02"); f.To = today
			case "30d": f.From = time.Now().In(time.Local).AddDate(0, 0, -29).Format("2006-01-02"); f.To = today
			default: f.From, f.To = today, today
			}
		}
		c.JSON(http.StatusOK, store.Aggregate(f))
	})
	r.POST("/api/usage/reload", func(c *gin.Context) {
		if err := store.Reload(); err != nil { c.JSON(500, gin.H{"error": gin.H{"code": "internal", "message": err.Error()}}); return }
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	r.GET("/api/usage/export", func(c *gin.Context) {
		out, err := store.ExportCSV(usage.Filter{From: c.Query("from"), To: c.Query("to"), GroupBy: c.Query("groupBy")})
		if err != nil { c.JSON(500, gin.H{"error": gin.H{"code": "internal", "message": err.Error()}}); return }
		c.Data(http.StatusOK, "text/csv; charset=utf-8", []byte(out))
	})
	for _, id := range providerIDs {
		base := "/" + id + "/v1"
		r.GET(base+"/models", modelsHandler(svc, id))
		r.POST(base+"/chat/completions", openai.NewChatCompletionsHandler(svc, id))
		r.POST(base+"/messages", anthropic.NewMessagesHandler(svc, id))
		r.POST(base+"/messages/count_tokens", anthropic.NewCountTokensHandler(svc, id))
	}
	r.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"code": "not_found", "message": "unknown route", "providers": providerIDs}})
	})
	return r
}

func modelsHandler(svc core.Service, id string) gin.HandlerFunc {
	return func(c *gin.Context) {
		cat, err := svc.Catalog(c.Request.Context(), id)
		if err != nil {
			var ce *core.Error
			if !errors.As(err, &ce) { ce = &core.Error{Code: core.CodeInternal, Message: err.Error()} }
			c.JSON(gateway.HTTPStatusFor(ce.Code), gin.H{"error": gin.H{"code": string(ce.Code), "message": ce.Message}})
			return
		}
		if c.GetHeader("anthropic-version") != "" {
			data := make([]gin.H, 0, len(cat.Models))
			for _, m := range cat.Models {
				data = append(data, gin.H{"id": m.ID, "type": "model", "display_name": m.Name, "created_at": cat.FetchedAt.Unix()})
			}
			first, last := "", ""
			if len(cat.Models) > 0 { first, last = cat.Models[0].ID, cat.Models[len(cat.Models)-1].ID }
			c.JSON(http.StatusOK, gin.H{"object": "list", "data": data, "first_id": first, "last_id": last, "has_more": false})
			return
		}
		data := make([]gin.H, 0, len(cat.Models))
		for _, m := range cat.Models {
			data = append(data, gin.H{"id": m.ID, "object": "model", "created": cat.FetchedAt.Unix(), "owned_by": "local"})
		}
		c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
	}
}

func authMiddleware(cfg *gateway.ConfigStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := cfg.Get().Server.APIKey
		if key != "" {
			authOK := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ") == key || c.GetHeader("x-api-key") == key
			if !authOK {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": gin.H{"code": "needs_login", "message": "invalid access token"}})
				return
			}
		} else {
			host := c.Request.Host
			if h, _, err := net.SplitHostPort(host); err == nil { host = h }
			if host != "localhost" && host != "127.0.0.1" && host != "::1" {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": gin.H{"code": "permission", "message": "invalid Host header"}})
				return
			}
		}
		c.Next()
	}
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
```

- [ ] **步骤 4：编写 `cmd/model-proxy/main.go`**

```go
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/workbuddy"
	"github.com/lishuangquan/model-proxy/internal/server"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func main() {
	dataDir := flag.String("data-dir", "", "data directory")
	host := flag.String("host", "", "listen host override")
	port := flag.Int("port", 0, "listen port override")
	headless := flag.Bool("headless", false, "run HTTP gateway without desktop window")
	showVersion := flag.Bool("version", false, "print version")
	flag.Parse()
	if *showVersion { fmt.Println("model-proxy 0.1.0"); return }
	if *dataDir == "" { *dataDir = os.Getenv("MODEL_PROXY_DATA_DIR") }
	if *dataDir == "" {
		home, _ := os.UserHomeDir()
		*dataDir = filepath.Join(home, ".local-model-proxy")
	}
	if err := os.MkdirAll(*dataDir, 0700); err != nil { slog.Error("mkdir data dir", "err", err); os.Exit(1) }
	cfg, err := gateway.LoadConfig(*dataDir)
	if err != nil { slog.Error("load config", "err", err); os.Exit(1) }
	isLoopback := func(h string) bool { return h == "localhost" || h == "127.0.0.1" || h == "::1" }
	if *host != "" || *port != 0 {
		_ = cfg.Update(func(c *gateway.Config) error {
			if *host != "" { c.Server.Host = *host }
			if *port != 0 { c.Server.Port = *port }
			if !isLoopback(c.Server.Host) && c.Server.APIKey == "" {
				return &core.Error{Code: core.CodeInvalidRequest, Message: "non-loopback host requires server.apiKey"}
			}
			return nil
		})
	}
	if !isLoopback(cfg.Get().Server.Host) && cfg.Get().Server.APIKey == "" {
		slog.Error("non-loopback host requires server.apiKey")
		os.Exit(1)
	}
	store, err := usage.Open(*dataDir, cfg.Get().Usage.RetentionDays)
	if err != nil { slog.Error("open usage store", "err", err); os.Exit(1) }
	client := &http.Client{Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		ResponseHeaderTimeout: 60 * time.Second,
	}}
	plugin := providers.Plugin{Kind: workbuddy.Kind, New: workbuddy.New, Detect: workbuddy.Detector{}}
	prov := map[string]core.Provider{}
	if p, err := plugin.New(providers.Deps{
		Logger: slog.Default(), HTTPClient: client,
		DataDir: filepath.Join(*dataDir, "providers", "workbuddy"),
	}, cfg.Get().Providers["workbuddy"]); err == nil {
		prov["workbuddy"] = p
	} else {
		slog.Warn("workbuddy provider unavailable", "err", err)
	}
	svc := gateway.NewService(cfg, store, prov)
	router := server.NewRouter(cfg, store, svc, []string{"workbuddy"})
	addr := fmt.Sprintf("%s:%d", cfg.Get().Server.Host, cfg.Get().Server.Port)
	srv := &http.Server{Addr: addr, Handler: router}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		slog.Info("gateway listening", "addr", addr, "headless", *headless)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed { slog.Error("http server", "err", err) }
	}()
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	for _, p := range prov { _ = p.Close() }
}
```

- [ ] **步骤 5：运行全部测试验证通过**

运行：`GOTOOLCHAIN=local CGO_ENABLED=0 go test ./...`
预期：PASS（全部包通过）。

- [ ] **步骤 6：Commit**

```bash
git add internal/server cmd/model-proxy
git commit -m "feat(server): Gin routes, auth, minimal management API and headless CLI"
```

---

## 自检与验收清单

- [ ] **规格覆盖度**：对照 `docs/design/` 全部章节，确认 M1+M2 数据面均有对应任务：core 类型/接口（任务 1）、`heuristic-v1` 与合成 usage（任务 2、8、9）、JSONL/聚合/CSV（任务 3）、wire/openai（任务 4）、配置/别名/黑名单/能力校验/错误映射（任务 5）、AAD 实测向量与 WorkBuddy CN 凭据/目录/上游（任务 6、7）、OpenAI/Anthropic 双协议与 SSE 状态机与 count_tokens（任务 8、9）、Gin 路由/鉴权/management API/CLI（任务 10）。
- [ ] **占位符扫描**：无「待定」「TODO」「后续实现」「添加适当的错误处理」「类似任务 N」；每个代码步骤均有完整代码与精确命令。
- [ ] **类型一致性**：`core.ChatRequest`/`core.StreamEvent`/`core.Service`/`usage.UsageRecord`/`tokens.CountInput`/`tokens.CountOutput` 在全部任务中命名与签名一致。
- [ ] **端到端验收**：`GOTOOLCHAIN=local CGO_ENABLED=0 go test ./...` 通过；`go run ./cmd/model-proxy --headless --port 5678` 启动后，`curl http://127.0.0.1:5678/healthz` 返回 `{"status":"ok",...}`；`curl http://127.0.0.1:5678/workbuddy/v1/models` 返回 OpenAI `list` 形状；加 `anthropic-version` 头返回 Anthropic 形状；`curl -X POST http://127.0.0.1:5678/workbuddy/v1/chat/completions` 使用占位 key 可经 WorkBuddy 上游返回流式/非流式响应。
