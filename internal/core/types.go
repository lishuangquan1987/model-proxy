package core

import (
	"encoding/json"
	"time"
)

// Role 是消息角色。
type Role string

const (
	RoleSystem    Role = "system"
	RoleDeveloper Role = "developer" // OpenAI 入站保留；上游 OpenAI 方言编码时降级为 system
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ChatRequest 是与协议无关的对话请求。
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

// Message 是一条角色消息，内容按 Parts 顺序排列。
type Message struct {
	Role  Role
	Parts []Part
}

// PartType 是消息片段的类型。
type PartType string

const (
	PartText       PartType = "text"
	PartImage      PartType = "image"
	PartToolCall   PartType = "tool_call"   // assistant
	PartToolResult PartType = "tool_result" // user（Anthropic 单条 user 可含多个；OpenAI 入站 role:tool 归一为 RoleUser + PartToolResult）
	PartThinking   PartType = "thinking"
)

// Part 是消息中的一个片段，只有与 Type 对应的字段有效。
type Part struct {
	Type       PartType
	Text       string // text / thinking 正文；PartThinking 时必填
	Image      *Image // image
	ToolCall   *ToolCall
	ToolResult *ToolResult // tool_result（user）
	Thinking   *Thinking   // PartThinking 的扩展属性（Signature / Redacted）
}

// Thinking 保存 Anthropic thinking 的扩展属性。
type Thinking struct {
	Signature string // Anthropic thinking.signature，多轮回传必须原样保留
	Redacted  bool   // redacted_thinking（不透明思考块）
	Data      string // redacted_thinking.data 原文，多轮回传必须原样保留
}

// Image 描述一张待输入图片。
type Image struct {
	URL       string // http(s) 或 data: URI
	MediaType string // 可选，例如 image/png
	Detail    string // 可选，OpenAI detail: auto | low | high
}

// ToolCall 是 assistant 发起的工具调用。
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage // 完整参数对象
}

// ToolResult 是用户侧回传的工具结果。
type ToolResult struct {
	CallID  string
	Content string
	IsError bool
}

// Tool 是可调用工具的声明。
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage // JSON Schema (object)
}

// ToolChoiceMode 是工具选择模式。
type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = "auto"
	ToolChoiceNone     ToolChoiceMode = "none"
	ToolChoiceRequired ToolChoiceMode = "required"
	ToolChoiceTool     ToolChoiceMode = "tool"
)

// ToolChoice 指定模型如何选择工具。
type ToolChoice struct {
	Mode ToolChoiceMode
	Name string // Mode == tool 时必填
}

// Reasoning 是推理相关请求参数。
type Reasoning struct {
	Effort       string // low | medium | high | xhigh | max；空表示未指定
	BudgetTokens int    // Anthropic thinking 预算；>0 时优先并生成 thinking 块
	// AllowedEfforts 由 gateway 从目标模型 Capabilities.Efforts 填入，供 OpenAI Chat /
	// Responses 方言将只有预算的请求映射到模型支持的最近档位；Anthropic 方言直接用预算。
	AllowedEfforts []string
}

// Meta 是 Provider 的静态元数据。
type Meta struct {
	ID          string
	Name        string
	Description string
}

// State 是 Provider 的可用状态。
type State string

const (
	StateReady       State = "ready"
	StateNeedsLogin  State = "needs_login"
	StateDegraded    State = "degraded"
	StateUnavailable State = "unavailable"
)

// Detail 是一行可供界面展示的诊断或状态明细。
type Detail struct {
	Label string
	Value string
}

// Status 是 Provider 的当前状态。
type Status struct {
	State   State
	Account string
	Message string
	Details []Detail
}

// Source 说明模型目录数据的来源。
type Source string

const (
	SourceLive     Source = "live"
	SourceCache    Source = "cache"
	SourceFallback Source = "fallback"
)

// Catalog 是一次模型目录查询的结果。
type Catalog struct {
	Models    []Model
	Source    Source
	FetchedAt time.Time
}

// Model 是目录中的一个模型。
type Model struct {
	ID            string
	Name          string
	ContextWindow int
	MaxOutput     int
	Capabilities  ModelCapabilities
}

// ModelCapabilities 描述模型支持的能力。
type ModelCapabilities struct {
	Images    bool
	Tools     bool
	Reasoning bool
	Efforts   []string
}
