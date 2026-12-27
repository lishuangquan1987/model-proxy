package workbuddy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func wbChannelMessage(role core.Role, text string) core.Message {
	return core.Message{Role: role, Parts: []core.Part{{Type: core.PartText, Text: text}}}
}

func wbChannelMessageText(t *testing.T, m core.Message) string {
	t.Helper()
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == core.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func wbChannelRestoreMarked(text string) string {
	text = strings.ReplaceAll(text, workBuddyChannelSeparator, "")
	return strings.ReplaceAll(text, "\u200b", "")
}

func TestRelocateWorkBuddyInstructionsMovesSystemAndDeveloperVerbatim(t *testing.T) {
	systemText := "You are DeepSeek Harness. " + strings.Repeat("Follow workspace rules carefully. ", 8)
	developerText := "Developer instructions: " + strings.Repeat("prefer the read tool; avoid cat. ", 5)
	userText := "current question"
	assistantText := "earlier answer"
	toolArgs := json.RawMessage(`{"path":"notes.txt"}`)
	original := core.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []core.Message{
			wbChannelMessage(core.RoleSystem, systemText),
			wbChannelMessage(core.RoleDeveloper, developerText),
			wbChannelMessage(core.RoleUser, userText),
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartText, Text: assistantText},
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "call_1", Name: "read", Arguments: toolArgs}},
			}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_1", Content: "file body"}}}},
		},
	}

	moved, changed := relocateWorkBuddyInstructions(original)
	if !changed {
		t.Fatal("system/developer instructions were not relocated")
	}
	roles := make([]core.Role, len(moved.Messages))
	for i, m := range moved.Messages {
		roles[i] = m.Role
	}
	wantRoles := []core.Role{core.RoleSystem, core.RoleUser, core.RoleUser, core.RoleAssistant, core.RoleUser}
	if len(roles) != len(wantRoles) {
		t.Fatalf("roles = %v, want %v", roles, wantRoles)
	}
	for i := range wantRoles {
		if roles[i] != wantRoles[i] {
			t.Fatalf("roles = %v, want %v", roles, wantRoles)
		}
	}
	if got := wbChannelMessageText(t, moved.Messages[0]); got != workBuddySystemPlaceholder {
		t.Fatalf("system placeholder = %q", got)
	}
	wantCarried := workBuddyInstructionFrame + systemText + "\n\n" + developerText
	if got := wbChannelMessageText(t, moved.Messages[1]); got != wantCarried {
		t.Fatalf("relocated instructions changed bytes: got len %d want len %d", len(got), len(wantCarried))
	}
	if got := wbChannelMessageText(t, moved.Messages[2]); got != userText {
		t.Fatalf("original user message changed: %q", got)
	}
	assistant := moved.Messages[3]
	if got := wbChannelMessageText(t, assistant); got != assistantText {
		t.Fatalf("assistant text changed on first attempt: %q", got)
	}
	if len(assistant.Parts) != 2 || assistant.Parts[1].Type != core.PartToolCall || string(assistant.Parts[1].ToolCall.Arguments) != string(toolArgs) {
		t.Fatalf("assistant tool call changed: %#v", assistant.Parts)
	}
	toolResult := moved.Messages[4].Parts[0].ToolResult
	if toolResult == nil || toolResult.CallID != "call_1" || toolResult.Content != "file body" {
		t.Fatalf("tool result changed: %#v", moved.Messages[4].Parts)
	}
	// 首次搬移不插入不可见字符，也不改写原文。
	for _, m := range moved.Messages {
		if strings.Contains(wbChannelMessageText(t, m), "\u200b") || strings.Contains(wbChannelMessageText(t, m), workBuddyChannelSeparator) {
			t.Fatalf("first attempt inserted markers into message: %q", wbChannelMessageText(t, m))
		}
	}

	// 输入请求不能被就地改写。
	if len(original.Messages) != 5 || original.Messages[0].Role != core.RoleSystem ||
		wbChannelMessageText(t, original.Messages[0]) != systemText {
		t.Fatalf("relocate mutated the caller's request: %#v", original.Messages)
	}

	again, changedAgain := relocateWorkBuddyInstructions(moved)
	if changedAgain {
		t.Fatal("request already carrying the instruction frame was relocated again")
	}
	for i := range moved.Messages {
		if got, want := wbChannelMessageText(t, again.Messages[i]), wbChannelMessageText(t, moved.Messages[i]); got != want {
			t.Fatalf("second relocate changed message %d: %q -> %q", i, want, got)
		}
	}
}

func TestRelocateWorkBuddyInstructionsNoopWithoutInstructionText(t *testing.T) {
	req := core.ChatRequest{Messages: []core.Message{
		wbChannelMessage(core.RoleSystem, ""),
		wbChannelMessage(core.RoleUser, "hello"),
	}}
	out, changed := relocateWorkBuddyInstructions(req)
	if changed {
		t.Fatalf("empty system text unexpectedly relocated: %#v", out.Messages)
	}
	if len(out.Messages) != 2 || out.Messages[0].Role != core.RoleSystem || out.Messages[1].Role != core.RoleUser {
		t.Fatalf("noop result changed messages: %#v", out.Messages)
	}
}

func TestNeutralizeWorkBuddyInstructionsEverywhereKeepsUserAndToolData(t *testing.T) {
	systemText := "You are DeepSeek Harness. " + strings.Repeat("Follow workspace rules carefully. ", 10)
	assistantText := "Earlier answer with DeepSeek Harness and " + strings.Repeat("many words that must be split. ", 4)
	userText := "My own question with a very long run that must never be modified by the guard because it is user text: " + strings.Repeat("abc ", 20)
	toolArgs := json.RawMessage(`{"query":"DeepSeek Harness ` + strings.Repeat("x", 80) + `"}`)
	original := core.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []core.Message{
			wbChannelMessage(core.RoleSystem, systemText),
			wbChannelMessage(core.RoleAssistant, assistantText),
			wbChannelMessage(core.RoleUser, userText),
			{Role: core.RoleAssistant, Parts: []core.Part{
				{Type: core.PartToolCall, ToolCall: &core.ToolCall{ID: "call_2", Name: "lookup", Arguments: toolArgs}},
			}},
			{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartToolResult, ToolResult: &core.ToolResult{CallID: "call_2", Content: "tool output with DeepSeek Harness " + strings.Repeat("z", 90)}}}},
		},
		Tools: []core.Tool{{Name: "lookup", Description: strings.Repeat("tool description ", 8), Schema: json.RawMessage(`{"type":"object"}`)}},
	}

	marked, changed := neutralizeWorkBuddyInstructionsEverywhere(original)
	if !changed {
		t.Fatal("everywhere retry did not change the request")
	}
	roles := make([]core.Role, len(marked.Messages))
	for i, m := range marked.Messages {
		roles[i] = m.Role
	}
	for i, want := range []core.Role{core.RoleSystem, core.RoleUser, core.RoleAssistant, core.RoleUser, core.RoleAssistant, core.RoleUser} {
		if roles[i] != want {
			t.Fatalf("roles = %v", roles)
		}
	}
	if got := wbChannelMessageText(t, marked.Messages[0]); got != workBuddySystemPlaceholder {
		t.Fatalf("placeholder was altered: %q", got)
	}
	frame := wbChannelMessageText(t, marked.Messages[1])
	if !strings.HasPrefix(frame, workBuddyInstructionFrame) {
		t.Fatalf("frame prefix was altered: %q", frame[:min(len(frame), len(workBuddyInstructionFrame)+20)])
	}
	frameBody := strings.TrimPrefix(frame, workBuddyInstructionFrame)
	if !strings.Contains(frameBody, workBuddyChannelSeparator) {
		t.Fatalf("frame body was not visibly separated: %q", frameBody)
	}
	if strings.Contains(frameBody, "DeepSeek Harness") {
		t.Fatalf("known rejected phrase survived in frame: %q", frameBody[:80])
	}
	if got := wbChannelRestoreMarked(frameBody); got != systemText {
		t.Fatalf("frame text changed after removing visible/invisible markers: got %q want %q", got, systemText)
	}

	assistant := wbChannelMessageText(t, marked.Messages[2])
	if !strings.Contains(assistant, workBuddyChannelSeparator) {
		t.Fatalf("assistant text was not visibly separated on retry: %q", assistant)
	}
	if strings.Contains(assistant, "DeepSeek Harness") {
		t.Fatalf("assistant rejected phrase survived: %q", assistant)
	}
	if got := wbChannelRestoreMarked(assistant); got != assistantText {
		t.Fatalf("assistant text changed after removing markers: got %q want %q", got, assistantText)
	}

	if got := wbChannelMessageText(t, marked.Messages[3]); got != userText {
		t.Fatalf("ordinary user text was modified: %q", got)
	}
	call := marked.Messages[4].Parts[0].ToolCall
	if call == nil || string(call.Arguments) != string(toolArgs) {
		t.Fatalf("tool call arguments were modified: %#v", marked.Messages[4].Parts)
	}
	if got := marked.Messages[5].Parts[0].ToolResult.Content; got != "tool output with DeepSeek Harness "+strings.Repeat("z", 90) {
		t.Fatalf("tool result was modified: %q", got)
	}
	if len(marked.Tools) != 1 || marked.Tools[0].Description != original.Tools[0].Description || string(marked.Tools[0].Schema) != `{"type":"object"}` {
		t.Fatalf("tools declarations changed: %#v", marked.Tools)
	}
	if original.Messages[1].Parts[0].Text != assistantText || string(original.Messages[3].Parts[0].ToolCall.Arguments) != string(toolArgs) {
		t.Fatal("neutralizeEveryone mutated the caller's request")
	}
}

func TestWorkBuddyChannelRejectionDetection(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{400, `{"code":11128,"msg":"Illegal API invocation from an unapproved channel"}`, true},
		{400, `{"code":111280,"msg":"different error"}`, false},
		{400, `{"requestId":"11128","message":"context length exceeded"}`, false},
		{400, `{"extError":{"code":11128},"message":"rejected"}`, true},
		{400, `{"code":"11128","msg":"rejected"}`, true},
		{400, `{"message":"upstream 400: {\"code\":11128}"}`, true},
		{400, `{"displayMsg":{"zh":"请求被拦截，请重新发送"}}`, true},
		{400, `{"message":"context length exceeded"}`, false},
		{400, ``, false},
		{200, `{"code":11128}`, false},
		{502, `{"code":11128}`, false},
	}
	for _, tc := range cases {
		if got := isWorkBuddyChannelRejection(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("isWorkBuddyChannelRejection(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestRelocateWorkBuddyInstructionsKeepsTextPartBoundary(t *testing.T) {
	req := core.ChatRequest{Messages: []core.Message{
		{Role: core.RoleSystem, Parts: []core.Part{
			{Type: core.PartText, Text: "first paragraph"},
			{Type: core.PartText, Text: "second paragraph"},
		}},
		wbChannelMessage(core.RoleUser, "question"),
	}}
	moved, changed := relocateWorkBuddyInstructions(req)
	if !changed {
		t.Fatal("system instructions were not relocated")
	}
	want := workBuddyInstructionFrame + "first paragraph\n\nsecond paragraph"
	if got := workBuddyMessageText(moved.Messages[1]); got != want {
		t.Fatalf("relocated text = %q, want %q", got, want)
	}
}
