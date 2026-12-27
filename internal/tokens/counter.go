package tokens

import (
	"strings"

	"github.com/lishuangquan/model-proxy/internal/core"
)

// Counter 是本地 token 计数口径。
type Counter interface {
	Name() string
	CountText(text string) int
	CountImage(img core.Image) int
}

// HeuristicV1 实现 heuristic-v1 本地计数规则。
type HeuristicV1 struct{}

// Name 返回记录中标注的计数口径名称。
func (HeuristicV1) Name() string { return "heuristic-v1" }

// CountImage 按每张图片固定占用计数。
func (HeuristicV1) CountImage(core.Image) int { return 256 }

func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x3000 && r <= 0x303F) ||
		(r >= 0xFF00 && r <= 0xFFEF) ||
		(r >= 0x20000 && r <= 0x2FA1F)
}

// CountText 按 CJK 字符逐个计数，其余字符合并后每四个向上取整。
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

// CountInput 统计交给 provider 的完整请求。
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

// CountOutput 累计本次请求实际发出的事件并统计输出。
func CountOutput(events []core.StreamEvent) int {
	c := HeuristicV1{}
	var text, reasoning, redacted strings.Builder
	type toolAcc struct {
		name string
		args strings.Builder
	}
	calls := []*toolAcc{}
	byID := map[string]*toolAcc{}
	byIndex := map[int]*toolAcc{}
	var current *toolAcc
	for _, e := range events {
		switch e.Kind {
		case core.EventTextDelta:
			text.WriteString(e.Text)
		case core.EventReasoningDelta:
			reasoning.WriteString(e.Text)
		case core.EventRedactedThinking:
			// opaque data（通常 base64）没有更细结构，按文本口径计入输出；
			// 这是 heuristic-v1 的估算，不是上游计费 token 的精确回放。
			redacted.WriteString(e.ThinkingData)
		case core.EventToolCallStart:
			call := &toolAcc{name: e.ToolName}
			calls = append(calls, call)
			if e.ToolCallID != "" {
				byID[e.ToolCallID] = call
			}
			if e.Index != nil {
				byIndex[*e.Index] = call
			}
			current = call
		case core.EventToolCallDelta:
			var call *toolAcc
			// 并行调用优先按 ID 关联，其次按序号；两者都缺省时视为当前调用的续片。
			if e.ToolCallID != "" {
				call = byID[e.ToolCallID]
			}
			if call == nil && e.Index != nil {
				call = byIndex[*e.Index]
			}
			if call == nil && e.ToolCallID == "" && e.Index == nil {
				call = current
			}
			if call != nil {
				call.args.WriteString(e.ArgsDelta)
			}
		}
	}
	total := c.CountText(text.String()) + c.CountText(reasoning.String()) + c.CountText(redacted.String())
	for _, call := range calls {
		total += c.CountText(call.name) + c.CountText(call.args.String())
	}
	return total
}
