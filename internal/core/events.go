package core

// EventKind 是流式事件类型。
type EventKind string

const (
	EventStart            EventKind = "start"
	EventReasoningDelta   EventKind = "reasoning_delta"
	EventSignatureDelta   EventKind = "signature_delta"
	EventRedactedThinking EventKind = "redacted_thinking"
	EventTextDelta        EventKind = "text_delta"
	EventToolCallStart    EventKind = "tool_call_start"
	EventToolCallDelta    EventKind = "tool_call_delta"
	EventFinish           EventKind = "finish"
)

// FinishReason 是流式响应结束的原因。
type FinishReason string

const (
	FinishStop      FinishReason = "stop"
	FinishLength    FinishReason = "length"
	FinishToolCalls FinishReason = "tool_calls"
	FinishContent   FinishReason = "content_filter"
)

// StreamEvent 是协议层与数据面之间的中性流式事件。
type StreamEvent struct {
	Kind         EventKind
	Index        *int         // 并行工具调用序号；nil 表示缺省，由协议层从 0 分配
	MessageID    string       // start
	Model        string       // start（上游模型 id）
	Text         string       // reasoning_delta / text_delta / signature_delta
	ThinkingData string       // redacted_thinking：opaque data 原文
	ToolCallID   string       // tool_call_start / tool_call_delta
	ToolName     string       // tool_call_start
	ArgsDelta    string       // tool_call_delta：原始 JSON 片段字符串
	StopSequence string       // finish：命中的停止序列
	FinishReason FinishReason // finish
}

// EventSink 接收单个流式事件。
// 返回非 nil 表示下游不可写（客户端断开或写失败），provider 应立即中止上游。
type EventSink func(StreamEvent) error
