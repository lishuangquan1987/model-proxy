package tokens

import (
	"encoding/json"
	"strings"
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
				{Type: core.PartText, Text: "你好"},                                           // 2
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
		{Kind: core.EventReasoningDelta, Text: "abcd"},                                  // ceil(4/4)=1
		{Kind: core.EventTextDelta, Text: "abcd"},                                       // ceil(4/4)=1
		{Kind: core.EventToolCallStart, Index: &idx0, ToolName: "go", ToolCallID: "c1"}, // ceil(2/4)=1
		{Kind: core.EventToolCallDelta, Index: &idx0, ArgsDelta: `{"a":1}`},             // ceil(7/4)=2
	}
	if got := CountOutput(events); got != 5 {
		t.Fatalf("CountOutput: got %d, want 5", got)
	}
}

func TestCountTextCJKBoundaries(t *testing.T) {
	c := HeuristicV1{}
	for _, r := range []rune{
		0x3000, 0x303F, 0x3400, 0x4DBF, 0x4E00, 0x9FFF,
		0xF900, 0xFAFF, 0xFF00, 0xFFEF, 0x20000, 0x2FA1F,
	} {
		if got := c.CountText(strings.Repeat(string(r), 4)); got != 4 {
			t.Errorf("CJK U+%04X repeated 4 times: got %d, want 4", r, got)
		}
	}
	for _, r := range []rune{
		0x2FFF, 0x3040, 0x33FF, 0x4DC0, 0xA000, 0xFEFF,
		0xFB00, 0xFFF0, 0x1FFFF, 0x2FA20, 0x2FFFF,
	} {
		if got := c.CountText(strings.Repeat(string(r), 4)); got != 1 {
			t.Errorf("non-CJK U+%04X repeated 4 times: got %d, want 1", r, got)
		}
	}
	if got := c.CountText("a b\t\n!"); got != 2 {
		t.Errorf("non-CJK whitespace and punctuation: got %d, want 2", got)
	}
}

func TestCountInputOtherPartsAndRepeatedImages(t *testing.T) {
	req := core.ChatRequest{
		Messages: []core.Message{
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartThinking, Text: "思"},                                          // 1
				{Type: core.PartImage, Image: &core.Image{URL: "https://example.com/a.png"}},  // 256
				{Type: core.PartImage, Image: &core.Image{URL: "data:image/png;base64,AAAA"}}, // 256
			}}, // +4
			{Role: core.RoleUser, Parts: []core.Part{
				{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "c1", Content: "abcdef"}}, // ceil(6/4)=2
			}}, // +4
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "c1", Name: "工", Arguments: json.RawMessage(`{"x":1}`)}}, // 4+1+ceil(7/4)=7
			}}, // +4
		},
		Tools: []core.Tool{
			{Name: "tool", Description: "desc"},  // ceil(4/4)+ceil(4/4)=2
			{Schema: json.RawMessage(`{"a":1}`)}, // ceil(7/4)=2
		},
	}
	// 517 + 6 + 11 + 4 = 538
	if got := CountInput(req); got != 538 {
		t.Fatalf("CountInput: got %d, want 538", got)
	}
	if got := CountInput(core.ChatRequest{}); got != 0 {
		t.Fatalf("empty CountInput: got %d, want 0", got)
	}
}

func TestCountOutputAccumulatesAcrossDeltas(t *testing.T) {
	events := []core.StreamEvent{
		{Kind: core.EventStart},
		{Kind: core.EventReasoningDelta, Text: "a"},
		{Kind: core.EventReasoningDelta, Text: "b"},
		{Kind: core.EventSignatureDelta, Text: "zzzz"}, // 不计
		{Kind: core.EventTextDelta, Text: "c"},
		{Kind: core.EventTextDelta, Text: "d"},
		{Kind: core.EventTextDelta, Text: "e"},
		{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "a"},
		{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: "b"},
		{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: "c"},
		{Kind: core.EventFinish},
	}
	// ceil(2/4) + ceil(3/4) + ceil(1/4) + ceil(2/4) = 4
	if got := CountOutput(events); got != 4 {
		t.Fatalf("CountOutput: got %d, want 4", got)
	}
}

func TestCountOutputParallelToolCalls(t *testing.T) {
	idx0, idx1 := 0, 1
	tests := []struct {
		name   string
		events []core.StreamEvent
		want   int
	}{
		{
			name: "deltas keyed by index without call ID",
			events: []core.StreamEvent{
				{Kind: core.EventToolCallStart, Index: &idx0, ToolCallID: "c1", ToolName: "a"},
				{Kind: core.EventToolCallStart, Index: &idx1, ToolCallID: "c2", ToolName: "b"},
				{Kind: core.EventToolCallDelta, Index: &idx0, ArgsDelta: "a"},
				{Kind: core.EventToolCallDelta, Index: &idx1, ArgsDelta: "c"},
				{Kind: core.EventToolCallDelta, Index: &idx0, ArgsDelta: "b"},
				{Kind: core.EventToolCallDelta, Index: &idx1, ArgsDelta: "d"},
			},
			want: 4,
		},
		{
			name: "deltas keyed by call ID without index",
			events: []core.StreamEvent{
				{Kind: core.EventToolCallStart, Index: &idx0, ToolCallID: "c1", ToolName: "a"},
				{Kind: core.EventToolCallStart, Index: &idx1, ToolCallID: "c2", ToolName: "b"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: "a"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c2", ArgsDelta: "c"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: "b"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c2", ArgsDelta: "d"},
			},
			want: 4,
		},
		{
			name: "parallel calls without index",
			events: []core.StreamEvent{
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "a"},
				{Kind: core.EventToolCallStart, ToolCallID: "c2", ToolName: "b"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: "a"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c2", ArgsDelta: "c"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c1", ArgsDelta: "b"},
				{Kind: core.EventToolCallDelta, ToolCallID: "c2", ArgsDelta: "d"},
			},
			want: 4,
		},
		{
			name: "deltas without index or call ID continue latest call",
			events: []core.StreamEvent{
				{Kind: core.EventToolCallStart, ToolCallID: "c1", ToolName: "a"},
				{Kind: core.EventToolCallDelta, ArgsDelta: "ab"},
				{Kind: core.EventToolCallStart, ToolCallID: "c2", ToolName: "b"},
				{Kind: core.EventToolCallDelta, ArgsDelta: "cd"},
			},
			want: 4,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CountOutput(tt.events); got != tt.want {
				t.Fatalf("CountOutput: got %d, want %d", got, tt.want)
			}
		})
	}
}
