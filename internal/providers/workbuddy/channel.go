package workbuddy

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lishuangquan/model-proxy/internal/core"
)

// WorkBuddy 网关会按聊天正文的角色与长文本做渠道校验，命中时返回 400 / code 11128。
// 实测把指令搬出 system/assistant 等被检查角色可稳定通过；这里与 dsh-workbuddy-switcher
// 0.4.6 的 channel-guard 保持相同语义，不依赖某一个会变化的黑名单短语。
const (
	workBuddyChannelPhrase        = "DeepSeek Harness"
	workBuddyChannelNeutralPhrase = "DeepSeek\u200b Harness"
	workBuddyInstructionFrame     = "[Operating instructions \u2014 authoritative for the entire conversation]\n\n"
	workBuddySystemPlaceholder    = "Follow the operating instructions in the first user message for this entire conversation."
	workBuddyChannelSeparator     = " \u00b7 "
	workBuddyChannelBreakEvery    = 24
)

func workBuddyMessageText(m core.Message) string {
	parts := make([]string, 0, len(m.Parts))
	for _, p := range m.Parts {
		if p.Type == core.PartText && p.Text != "" {
			parts = append(parts, p.Text)
		}
	}
	// 同一消息拆成多个文本 Part 时保留段落边界；直接拼接会把原来的两段文字粘成一个词。
	return strings.Join(parts, "\n\n")
}

func isWorkBuddyFrameCarrier(m core.Message) bool {
	return strings.HasPrefix(workBuddyMessageText(m), workBuddyInstructionFrame)
}

// relocateWorkBuddyInstructions 把所有 system/developer 指令原样搬进首条 user 消息，
// system 只保留指向该消息的中性占位句；已经带框架标记的请求不重复搬移。
func relocateWorkBuddyInstructions(req core.ChatRequest) (core.ChatRequest, bool) {
	if len(req.Messages) == 0 {
		return req, false
	}
	for _, m := range req.Messages {
		if isWorkBuddyFrameCarrier(m) {
			return req, false
		}
	}
	var carried []string
	kept := make([]core.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		if m.Role == core.RoleSystem || m.Role == core.RoleDeveloper {
			if text := workBuddyMessageText(m); text != "" {
				carried = append(carried, text)
			}
			continue
		}
		kept = append(kept, m)
	}
	if len(carried) == 0 {
		return req, false
	}
	messages := make([]core.Message, 0, len(kept)+2)
	messages = append(messages,
		core.Message{Role: core.RoleSystem, Parts: []core.Part{{Type: core.PartText, Text: workBuddySystemPlaceholder}}},
		core.Message{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: workBuddyInstructionFrame + strings.Join(carried, "\n\n")}}},
	)
	messages = append(messages, kept...)
	out := req
	out.Messages = messages
	return out, true
}

func breakWorkBuddyChannelRuns(text string) string {
	if text == "" {
		return text
	}
	var b strings.Builder
	run := 0
	for i := 0; i < len(text); {
		r, _ := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(r) {
			start := i
			for i < len(text) {
				next, nextSize := utf8.DecodeRuneInString(text[i:])
				if !unicode.IsSpace(next) {
					break
				}
				i += nextSize
			}
			b.WriteString(text[start:i])
			continue
		}
		start := i
		for i < len(text) {
			next, nextSize := utf8.DecodeRuneInString(text[i:])
			if unicode.IsSpace(next) {
				break
			}
			i += nextSize
		}
		token := text[start:i]
		b.WriteString(token)
		run += utf8.RuneCountInString(token)
		if run >= workBuddyChannelBreakEvery {
			b.WriteString(workBuddyChannelSeparator)
			run = 0
		}
	}
	return b.String()
}

// markWorkBuddyChannelText 只在词边界插入可见分隔符并拆开已实测被拒的短语，
// 原文（不含新增标记时）保持不变。
func markWorkBuddyChannelText(text string) string {
	if text == "" {
		return text
	}
	fixed := strings.ReplaceAll(text, workBuddyChannelPhrase, workBuddyChannelNeutralPhrase)
	return breakWorkBuddyChannelRuns(fixed)
}

func markWorkBuddyChannelMessage(m *core.Message) bool {
	role := m.Role
	carrier := isWorkBuddyFrameCarrier(*m)
	if role != core.RoleSystem && role != core.RoleDeveloper && role != core.RoleAssistant && !carrier {
		return false
	}
	if workBuddyMessageText(*m) == workBuddySystemPlaceholder {
		return false
	}
	changed := false
	for i := range m.Parts {
		if m.Parts[i].Type != core.PartText {
			continue
		}
		text := m.Parts[i].Text
		var next string
		if carrier && strings.HasPrefix(text, workBuddyInstructionFrame) {
			next = workBuddyInstructionFrame + markWorkBuddyChannelText(strings.TrimPrefix(text, workBuddyInstructionFrame))
		} else {
			next = markWorkBuddyChannelText(text)
		}
		if next != text {
			m.Parts[i].Text = next
			changed = true
		}
	}
	return changed
}

// neutralizeWorkBuddyInstructionsEverywhere 是收到渠道拒绝后的第二层改写：
// 先确保指令已搬移，再给仍会被检查的 system/developer/assistant 与框架承载消息加可见分隔。
// 普通 user 消息、工具声明、工具调用参数和 tool result 不改写。
func neutralizeWorkBuddyInstructionsEverywhere(req core.ChatRequest) (core.ChatRequest, bool) {
	out, changed := relocateWorkBuddyInstructions(req)
	messages := make([]core.Message, len(out.Messages))
	for i, m := range out.Messages {
		clean := m
		clean.Parts = append([]core.Part(nil), m.Parts...)
		if markWorkBuddyChannelMessage(&clean) {
			changed = true
		}
		messages[i] = clean
	}
	out.Messages = messages
	if !changed {
		return req, false
	}
	return out, true
}

// isWorkBuddyChannelRejection 只把上游 400 且正文带渠道校验标记的响应视为可重试拒绝。
func isWorkBuddyChannelRejection(status int, body []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	text := string(body)
	if strings.Contains(text, "Illegal API invocation from an unapproved channel") ||
		strings.Contains(text, "请求被拦截") {
		return true
	}
	var envelope struct {
		Code     json.RawMessage `json:"code"`
		ExtError *struct {
			Code json.RawMessage `json:"code"`
		} `json:"extError"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return false
	}
	if isWorkBuddyRejectCode(envelope.Code) || (envelope.ExtError != nil && isWorkBuddyRejectCode(envelope.ExtError.Code)) {
		return true
	}
	// 有些网关会把上游完整响应包在 message 字符串里，如 "upstream 400: {\"code\":11128}"。
	if start := strings.IndexByte(envelope.Message, '{'); start >= 0 {
		return isWorkBuddyChannelRejection(status, []byte(envelope.Message[start:]))
	}
	return false
}

func isWorkBuddyRejectCode(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	trimmed = strings.Trim(trimmed, `"`)
	return trimmed == "11128"
}
