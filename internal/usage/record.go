// Package usage 提供本地 token 用量记录、JSONL 存储、聚合与 CSV 导出。
package usage

import "time"

// UsageRecord 是一次推理请求的本地统计记录，不保存消息或响应内容。
type UsageRecord struct {
	ID             string    `json:"id"`
	Time           time.Time `json:"time"` // UTC RFC3339
	Provider       string    `json:"provider"`
	Protocol       string    `json:"protocol"` // openai | anthropic
	RequestedModel string    `json:"requestedModel"`
	Model          string    `json:"model"`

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

// TotalTokens 返回输入与输出 token 的合计。
func (r UsageRecord) TotalTokens() int { return r.InputTokens + r.OutputTokens }
