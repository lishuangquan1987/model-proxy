//go:build !js

package ui

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"

	"github.com/lishuangquan/model-proxy/internal/providers"
)

const (
	providerProtocolChat      = "OpenAI Chat Completions"
	providerProtocolResponses = "OpenAI Responses"
	providerProtocolAnthropic = "Anthropic Messages"
	providerAuthDefault       = "跟随协议默认"
	providerAuthBearer        = "Bearer"
	providerAuthXAPIKey       = "x-api-key"
)

var (
	providerProtocolLabels = []string{providerProtocolChat, providerProtocolResponses, providerProtocolAnthropic}
	providerAuthLabels     = []string{providerAuthDefault, providerAuthBearer, providerAuthXAPIKey}
)

type providerModelPayload struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxOutput     int      `json:"maxOutput,omitempty"`
	Images        bool     `json:"images,omitempty"`
	Tools         *bool    `json:"tools,omitempty"`
	Reasoning     bool     `json:"reasoning,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
}

type providerConfigPayload struct {
	BaseURL string                 `json:"baseURL"`
	APIKey  string                 `json:"apiKey,omitempty"`
	Auth    string                 `json:"auth,omitempty"`
	Models  []providerModelPayload `json:"models"`
}

type providerDefinitionPayload struct {
	ID        string                `json:"id,omitempty"`
	Type      string                `json:"type"`
	Enabled   bool                  `json:"enabled"`
	Config    providerConfigPayload `json:"config"`
	HasAPIKey bool                  `json:"hasApiKey,omitempty"`
}

type providerModelEdit struct {
	id        *mgo.Signal[string]
	name      *mgo.Signal[string]
	context   *mgo.Signal[float64]
	maxOutput *mgo.Signal[float64]
	images    *mgo.Signal[bool]
	tools     *mgo.Signal[bool]
	reasoning *mgo.Signal[bool]
	efforts   *mgo.Signal[string]
}

func newProviderModelEdit() *providerModelEdit {
	return &providerModelEdit{
		id:        mgo.NewSignal(""),
		name:      mgo.NewSignal(""),
		context:   mgo.NewSignal(0.0),
		maxOutput: mgo.NewSignal(0.0),
		images:    mgo.NewSignal(false),
		tools:     mgo.NewSignal(true),
		reasoning: mgo.NewSignal(false),
		efforts:   mgo.NewSignal(""),
	}
}

func (m *providerModelEdit) isEmpty() bool {
	return strings.TrimSpace(m.id.Peek()) == "" && strings.TrimSpace(m.name.Peek()) == "" &&
		m.context.Peek() == 0 && m.maxOutput.Peek() == 0 && !m.images.Peek() && m.tools.Peek() &&
		!m.reasoning.Peek() && strings.TrimSpace(m.efforts.Peek()) == ""
}

type providerEditForm struct {
	creating   bool
	originalID string
	loading    bool
	loadErr    string
	saving     bool
	hasAPIKey  bool
	// baseline 是表单载入/创建时的草稿指纹；当前指纹不同即表示有未保存修改。
	baseline string

	id       *mgo.Signal[string]
	protocol *mgo.Signal[string]
	auth     *mgo.Signal[string]
	enabled  *mgo.Signal[bool]
	baseURL  *mgo.Signal[string]
	apiKey   *mgo.Signal[string]
	clearKey *mgo.Signal[bool]

	models []*providerModelEdit
}

func newProviderEditForm(creating bool) *providerEditForm {
	f := &providerEditForm{
		creating: creating,
		id:       mgo.NewSignal(""),
		protocol: mgo.NewSignal(providerProtocolChat),
		auth:     mgo.NewSignal(providerAuthDefault),
		enabled:  mgo.NewSignal(true),
		baseURL:  mgo.NewSignal(""),
		apiKey:   mgo.NewSignal(""),
		clearKey: mgo.NewSignal(false),
	}
	if creating {
		f.models = []*providerModelEdit{newProviderModelEdit()}
	}
	f.baseline = f.draftKey()
	return f
}

// draftKey 把表单当前可见值拼成指纹，用于判断是否有未保存修改。
func (f *providerEditForm) draftKey() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%q|%q|%q|%t|%q|%q|%t|", f.id.Peek(), f.protocol.Peek(), f.auth.Peek(),
		f.enabled.Peek(), f.baseURL.Peek(), f.apiKey.Peek(), f.clearKey.Peek())
	for _, m := range f.models {
		fmt.Fprintf(&b, "%q|%q|%g|%g|%t|%t|%t|%q;", m.id.Peek(), m.name.Peek(), m.context.Peek(),
			m.maxOutput.Peek(), m.images.Peek(), m.tools.Peek(), m.reasoning.Peek(), m.efforts.Peek())
	}
	return b.String()
}

// hasDraft 报告表单是否在载入/创建后发生过未保存修改。
func (f *providerEditForm) hasDraft() bool {
	return f.draftKey() != f.baseline
}

func (f *providerEditForm) fill(def providerDefinitionPayload) {
	f.id.Set(def.ID)
	f.protocol.Set(protocolLabel(def.Type))
	f.auth.Set(authLabel(def.Config.Auth))
	f.enabled.Set(def.Enabled)
	f.baseURL.Set(def.Config.BaseURL)
	f.apiKey.Set("")
	f.clearKey.Set(false)
	f.hasAPIKey = def.HasAPIKey
	f.models = make([]*providerModelEdit, 0, len(def.Config.Models))
	for _, m := range def.Config.Models {
		row := newProviderModelEdit()
		row.id.Set(m.ID)
		row.name.Set(m.Name)
		row.context.Set(float64(m.ContextWindow))
		row.maxOutput.Set(float64(m.MaxOutput))
		row.images.Set(m.Images)
		tools := true
		if m.Tools != nil {
			tools = *m.Tools
		}
		row.tools.Set(tools)
		// compatible 上游把“有推理档位”也视为支持推理；表单须显示真实生效语义。
		row.reasoning.Set(m.Reasoning || len(m.Efforts) > 0)
		row.efforts.Set(strings.Join(m.Efforts, ", "))
		f.models = append(f.models, row)
	}
	if len(f.models) == 0 {
		f.models = append(f.models, newProviderModelEdit())
	}
	f.baseline = f.draftKey()
}

func protocolLabel(typ string) string {
	switch typ {
	case "openai-completions":
		return providerProtocolChat
	case "responses":
		return providerProtocolResponses
	case "anthropic-messages":
		return providerProtocolAnthropic
	default:
		return typ
	}
}

func authLabel(auth string) string {
	switch strings.ToLower(strings.TrimSpace(auth)) {
	case "":
		return providerAuthDefault
	case "bearer":
		return providerAuthBearer
	case "x-api-key":
		return providerAuthXAPIKey
	default:
		return auth
	}
}

func protocolType(label string) (string, error) {
	switch label {
	case providerProtocolChat:
		return "openai-completions", nil
	case providerProtocolResponses:
		return "responses", nil
	case providerProtocolAnthropic:
		return "anthropic-messages", nil
	default:
		return "", fmt.Errorf("不支持的上游协议：%s", label)
	}
}

func authValue(label string) (string, error) {
	switch label {
	case "", providerAuthDefault:
		return "", nil
	case providerAuthBearer:
		return "bearer", nil
	case providerAuthXAPIKey:
		return "x-api-key", nil
	default:
		return "", fmt.Errorf("不支持的鉴权方式：%s", label)
	}
}

func providerNonNegativeInt(v float64, label string) (int, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || math.Trunc(v) != v || v > 2147483647 {
		return 0, fmt.Errorf("%s 必须是 0–2147483647 的整数", label)
	}
	return int(v), nil
}

func splitEfforts(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" || seen[field] {
			continue
		}
		seen[field] = true
		out = append(out, field)
	}
	return out
}

// definition 把当前表单转成管理 API 的定义。校验放在 UI 边界，给出即时、可操作的中文错误；
// 服务端仍会独立校验并最终决定是否保存。
func (f *providerEditForm) definition() (providerDefinitionPayload, error) {
	var out providerDefinitionPayload
	id := strings.TrimSpace(f.id.Peek())
	if !f.creating {
		id = f.originalID
	}
	if id == "" {
		return out, fmt.Errorf("Provider ID 不能为空")
	}
	if !providers.ValidInstanceID(id) {
		return out, fmt.Errorf("Provider ID 只能包含字母、数字、点、下划线和连字符，且以字母或数字开头（最长 63 字符）")
	}
	typ, err := protocolType(f.protocol.Peek())
	if err != nil {
		return out, err
	}
	auth, err := authValue(f.auth.Peek())
	if err != nil {
		return out, err
	}
	baseURL := strings.TrimSpace(f.baseURL.Peek())
	if baseURL == "" {
		return out, fmt.Errorf("上游 URL 不能为空")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return out, fmt.Errorf("上游 URL 必须是 http(s) 绝对地址")
	}
	if parsed.User != nil {
		return out, fmt.Errorf("上游 URL 不能包含用户名/密码，请把 API Key 填到 API Key 输入框")
	}
	apiKey := strings.TrimSpace(f.apiKey.Peek())
	if !f.creating && f.clearKey.Peek() {
		if apiKey != "" {
			return out, fmt.Errorf("不能同时输入新的 API Key 并勾选清除已保存的 API Key")
		}
		apiKey = "__clear__"
	}
	models := make([]providerModelPayload, 0, len(f.models))
	seenIDs := make(map[string]bool)
	for i, row := range f.models {
		if row.isEmpty() {
			continue
		}
		modelID := strings.TrimSpace(row.id.Peek())
		if modelID == "" {
			return out, fmt.Errorf("第 %d 个模型的模型 ID 不能为空", i+1)
		}
		if seenIDs[modelID] {
			return out, fmt.Errorf("模型 ID 重复：%s", modelID)
		}
		seenIDs[modelID] = true
		contextWindow, err := providerNonNegativeInt(row.context.Peek(), fmt.Sprintf("模型 %q 的上下文窗口", modelID))
		if err != nil {
			return out, err
		}
		maxOutput, err := providerNonNegativeInt(row.maxOutput.Peek(), fmt.Sprintf("模型 %q 的最大输出", modelID))
		if err != nil {
			return out, err
		}
		tools := row.tools.Peek()
		efforts := splitEfforts(row.efforts.Peek())
		reasoning := row.reasoning.Peek()
		if len(efforts) > 0 && !reasoning {
			return out, fmt.Errorf("模型 %q 填写了推理档位，必须同时勾选“支持推理”（或清空推理档位）", modelID)
		}
		models = append(models, providerModelPayload{
			ID: modelID, Name: strings.TrimSpace(row.name.Peek()),
			ContextWindow: contextWindow, MaxOutput: maxOutput,
			Images: row.images.Peek(), Tools: &tools,
			Reasoning: reasoning, Efforts: efforts,
		})
	}
	if len(models) == 0 {
		return out, fmt.Errorf("至少需要填写一个模型 ID")
	}
	return providerDefinitionPayload{
		ID: id, Type: typ, Enabled: f.enabled.Peek(),
		Config: providerConfigPayload{BaseURL: baseURL, APIKey: apiKey, Auth: auth, Models: models},
	}, nil
}

func (a *App) bumpProviderEdit() {
	a.providerEditRev.Set(a.providerEditRev.Peek() + 1)
}

// blockProviderEditWhileSaving 阻止保存进行中切换/覆盖/取消表单，避免请求仍落盘但完成回调被丢弃。
func (a *App) blockProviderEditWhileSaving() bool {
	if a.providerEdit == nil || !a.providerEdit.saving {
		return false
	}
	ant.Message("正在保存 Provider，请稍候", ant.MessageType(ant.StatusWarning), ant.MessageDuration(2500*time.Millisecond))
	return true
}

// blockUnsavedProviderEdit 阻止在编辑表单有未保存修改时静默离开或覆盖草稿；
// 取消编辑会先 clearProviderEdit（providerEdit 置空）再离开，所以不受此拦截。
func (a *App) blockUnsavedProviderEdit() bool {
	f := a.providerEdit
	if f == nil || f.loading || f.loadErr != "" || !f.hasDraft() {
		return false
	}
	ant.Message("有未保存的修改：请先保存，或点击“取消”放弃修改", ant.MessageType(ant.StatusWarning), ant.MessageDuration(3000*time.Millisecond))
	return true
}

func (a *App) clearProviderEdit() {
	if a.providerEdit == nil {
		return
	}
	a.providerEditGen++
	a.providerEdit = nil
}

func (a *App) beginProviderEdit(f *providerEditForm) {
	a.clearProviderEdit()
	a.providerDeleteOpen.Set(false)
	a.providerEdit = f
	a.providerEditGen++
	a.bumpProviderEdit()
	a.page.Set(pageProviderEdit)
}

func (a *App) startCreateProvider() {
	if a.blockProviderEditWhileSaving() {
		return
	}
	if a.blockUnsavedProviderEdit() {
		return
	}
	if a.ctx == nil {
		ant.Message("控制面尚未就绪，请稍后重试", ant.MessageType(ant.StatusWarning))
		return
	}
	a.beginProviderEdit(newProviderEditForm(true))
}

func (a *App) startEditProvider(id string) {
	if a.blockProviderEditWhileSaving() {
		return
	}
	if a.blockUnsavedProviderEdit() {
		return
	}
	if a.ctx == nil {
		ant.Message("控制面尚未就绪，请稍后重试", ant.MessageType(ant.StatusWarning))
		return
	}
	f := newProviderEditForm(false)
	f.originalID = id
	f.id.Set(id)
	f.baseline = f.draftKey()
	f.loading = true
	a.beginProviderEdit(f)
	gen := a.providerEditGen
	go func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		var def providerDefinitionPayload
		err := a.client.doJSON(reqCtx, http.MethodGet, "/api/providers/"+url.PathEscape(id)+"/definition", nil, &def)
		a.postUI(func() {
			if gen != a.providerEditGen || a.providerEdit != f {
				return
			}
			f.loading = false
			if err != nil {
				f.loadErr = err.Error()
				a.bumpProviderEdit()
				return
			}
			f.fill(def)
			f.loadErr = ""
			a.bumpProviderEdit()
		})
	}()
}

func (a *App) addProviderModel() {
	f := a.providerEdit
	if f == nil || f.loading || f.saving {
		return
	}
	f.models = append(f.models, newProviderModelEdit())
	a.bumpProviderEdit()
}

func (a *App) removeProviderModel(index int) {
	f := a.providerEdit
	if f == nil || f.loading || f.saving || index < 0 || index >= len(f.models) {
		return
	}
	f.models = append(f.models[:index], f.models[index+1:]...)
	a.bumpProviderEdit()
}

func (a *App) cancelProviderEdit() {
	f := a.providerEdit
	if f == nil {
		return
	}
	if a.blockProviderEditWhileSaving() {
		return
	}
	// 显式取消先清除表单（含草稿基线），再离开编辑页/返回详情；否则会被未保存草稿守卫拦下。
	id := f.originalID
	creating := f.creating
	a.clearProviderEdit()
	if creating {
		a.navigate(pageOverview)
		return
	}
	a.openProvider(id)
}

func (a *App) saveProvider() {
	f := a.providerEdit
	if f == nil || f.loading || f.saving || f.loadErr != "" {
		return
	}
	if a.ctx == nil {
		ant.Message("控制面尚未就绪，请稍后重试", ant.MessageType(ant.StatusWarning))
		return
	}
	def, err := f.definition()
	if err != nil {
		ant.Message("保存失败："+err.Error(), ant.MessageType(ant.StatusError), ant.MessageDuration(3500*time.Millisecond))
		return
	}
	f.saving = true
	a.bumpProviderEdit()
	gen := a.providerEditGen
	editing := !f.creating
	go func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		var response struct {
			ID string `json:"id"`
		}
		method := http.MethodPost
		path := "/api/providers"
		if editing {
			method = http.MethodPut
			path = "/api/providers/" + url.PathEscape(f.originalID)
		}
		err := a.client.doJSON(reqCtx, method, path, def, &response)
		a.postUI(func() {
			if gen != a.providerEditGen || a.providerEdit != f {
				return
			}
			f.saving = false
			if err != nil {
				a.bumpProviderEdit()
				ant.Message("保存失败："+err.Error(), ant.MessageType(ant.StatusError), ant.MessageDuration(3500*time.Millisecond))
				return
			}
			id := response.ID
			if id == "" {
				id = f.originalID
				if !editing {
					id = def.ID
				}
			}
			ant.Message("Provider 已保存，立即生效", ant.MessageType(ant.StatusSuccess), ant.MessageDuration(2500*time.Millisecond))
			a.clearProviderEdit()
			if editing {
				a.openProvider(id)
			} else {
				a.navigate(pageOverview)
			}
			a.refreshState()
		})
	}()
}

func (a *App) deleteProvider() {
	f := a.providerEdit
	if f == nil || f.creating {
		return
	}
	if a.blockProviderEditWhileSaving() {
		return
	}
	if a.ctx == nil {
		ant.Message("控制面尚未就绪，请稍后重试", ant.MessageType(ant.StatusWarning))
		return
	}
	f.saving = true
	a.bumpProviderEdit()
	gen := a.providerEditGen
	id := f.originalID
	go func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		err := a.client.doJSON(reqCtx, http.MethodDelete, "/api/providers/"+url.PathEscape(id), nil, nil)
		a.postUI(func() {
			if gen != a.providerEditGen || a.providerEdit != f {
				return
			}
			f.saving = false
			if err != nil {
				a.bumpProviderEdit()
				ant.Message("删除失败："+err.Error(), ant.MessageType(ant.StatusError), ant.MessageDuration(3500*time.Millisecond))
				return
			}
			ant.Message("Provider 已删除", ant.MessageType(ant.StatusSuccess), ant.MessageDuration(2500*time.Millisecond))
			a.clearProviderEdit()
			a.navigate(pageOverview)
			a.refreshState()
		})
	}()
}

func (a *App) providerEditPage(t *mgo.Theme) {
	mgo.Dynamic(func() {
		f := a.providerEdit
		_ = a.providerEditRev.Get()
		if f == nil {
			ant.Alert("编辑表单不可用", ant.AlertType(ant.StatusWarning))
			ant.Button("返回概览", ant.ButtonText(), ant.OnClick(func() { a.navigate(pageOverview) }))
			return
		}
		title := "添加自定义 Provider"
		if !f.creating {
			title = "编辑自定义 Provider"
		}
		mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
			ant.Title(title, ant.H3)
			mgo.Box().Style(style.Grow(1))
			ant.Button("取消", ant.ButtonText(), ant.Disabled(f.saving), ant.OnClick(a.cancelProviderEdit))
		})
		hint("填写上游 URL、API Key、协议与模型。保存后立即生效并持久化，重启后仍会保留；无需手工编辑 config.json。")
		if f.loading {
			ant.Spinner(ant.SpinnerTip("正在读取 Provider 配置…"))
			return
		}
		if f.loadErr != "" {
			ant.Alert("读取 Provider 配置失败", ant.AlertType(ant.StatusError), ant.AlertDescription(f.loadErr))
			ant.Button("重试", ant.OnClick(func() { a.startEditProvider(f.originalID) }))
			return
		}
		ant.Card("基础配置", func() {
			mgo.Column().Style(style.Width(style.Fill), style.Gap(t.Space(2))).Children(func() {
				hint("Provider ID（接入地址中的路径段，例如 my-openai；创建后不可修改）")
				idOpts := []ant.ControlOption{ant.Placeholder("例如 my-openai"), ant.AriaLabel("Provider ID")}
				if !f.creating {
					idOpts = append(idOpts, ant.InputReadOnly())
				}
				ant.TextInput(f.id, idOpts...)
				hint("上游协议")
				ant.Select(f.protocol, providerProtocolLabels, ant.AriaLabel("上游协议"))
				mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
					ant.Paragraph("启用该 Provider", ant.TextStrong())
					ant.Switch(f.enabled, ant.AriaLabel("启用该 Provider"))
				})
				hint("上游 URL（Base URL）")
				ant.TextInput(f.baseURL, ant.Placeholder("https://api.example.com/v1"), ant.AriaLabel("上游 URL"))
				keyHint := "上游 API Key（可留空，例如本机无鉴权服务）"
				keyPlaceholder := "输入上游 API Key（可留空）"
				if !f.creating {
					if f.hasAPIKey {
						keyHint = "上游 API Key：当前已保存（不回显）；留空保存表示不修改"
						keyPlaceholder = "已保存，留空表示不修改"
					} else {
						keyHint = "上游 API Key：当前未设置"
						keyPlaceholder = "输入上游 API Key（可留空）"
					}
				}
				hint(keyHint)
				ant.PasswordInput(f.apiKey, ant.Placeholder(keyPlaceholder), ant.AriaLabel("上游 API Key"), ant.AllowClear())
				if !f.creating && f.hasAPIKey {
					ant.Checkbox(f.clearKey, "保存时清除已保存的 API Key", ant.AriaLabel("清除已保存的 API Key"))
				}
				hint("鉴权方式（跟随协议默认时：OpenAI 类型用 Bearer，Anthropic 用 x-api-key）")
				ant.Select(f.auth, providerAuthLabels, ant.AriaLabel("鉴权方式"))
			})
		})
		ant.Card("模型", func() {
			mgo.Column().Style(style.Width(style.Fill), style.Gap(t.Space(3))).Children(func() {
				hint("至少填写一个上游真实模型 ID；显示名称留空时使用模型 ID。上下文窗口/最大输出填 0 表示未知（不限）；工具默认开启。")
				if len(f.models) == 0 {
					hint("尚未添加模型，请点击“添加模型”。")
				}
				for i, row := range f.models {
					idx := i
					row := row
					ant.Card(fmt.Sprintf("模型 %d", idx+1), func() {
						mgo.Column().Style(style.Width(style.Fill), style.Gap(t.Space(2))).Children(func() {
							hint("模型 ID（必填）")
							ant.TextInput(row.id, ant.Placeholder("上游真实模型 ID"), ant.AriaLabel("模型 ID"))
							hint("显示名称（可选）")
							ant.TextInput(row.name, ant.Placeholder("默认使用模型 ID"), ant.AriaLabel("显示名称"))
							mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(3)), style.Wrap(true)).Children(func() {
								mgo.Column().Style(style.Grow(1), style.Gap(t.Space(1))).Children(func() {
									hint("上下文窗口（0 表示未知）")
									ant.NumberInput(row.context, ant.NumberRange(0, 2147483647), ant.AriaLabel("上下文窗口"))
								})
								mgo.Column().Style(style.Grow(1), style.Gap(t.Space(1))).Children(func() {
									hint("最大输出（0 表示未知）")
									ant.NumberInput(row.maxOutput, ant.NumberRange(0, 2147483647), ant.AriaLabel("最大输出"))
								})
							})
							mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(3)), style.Wrap(true), style.Align(style.Center)).Children(func() {
								ant.Checkbox(row.images, "支持图片")
								ant.Checkbox(row.tools, "支持工具")
								ant.Checkbox(row.reasoning, "支持推理")
							})
							hint("推理档位（可选，逗号分隔，例如 low, medium, high）")
							ant.TextInput(row.efforts, ant.Placeholder("low, medium, high"), ant.AriaLabel("推理档位"))
							ant.Button("删除模型", ant.ButtonText(), ant.Danger(), ant.Disabled(f.saving), ant.OnClick(func() { a.removeProviderModel(idx) }))
						})
					})
				}
				ant.Button("添加模型", ant.Disabled(f.saving), ant.OnClick(a.addProviderModel))
			})
		})
		mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ant.Button("保存 Provider", ant.Primary(), ant.Loading(f.saving), ant.Disabled(f.saving), ant.OnClick(a.saveProvider))
			ant.Button("取消", ant.ButtonText(), ant.Disabled(f.saving), ant.OnClick(a.cancelProviderEdit))
			if !f.creating {
				ant.Button("删除 Provider", ant.Danger(), ant.ButtonText(), ant.Disabled(f.saving), ant.OnClick(func() {
					a.providerDeleteOpen.Set(true)
				}))
			}
			if f.saving {
				hint("正在保存…")
			}
		})
		if !f.creating {
			ant.Confirm(a.providerDeleteOpen, "删除自定义 Provider",
				ant.ConfirmContent(fmt.Sprintf("删除 %s 后其接入 URL 会立即失效，模型策略也会一并移除。确定删除？", f.originalID)),
				ant.ModalOkText("删除"), ant.ModalCancelText("取消"), ant.ConfirmDanger(),
				ant.ModalOnOk(func() {
					a.providerDeleteOpen.Set(false)
					a.deleteProvider()
				}),
			)
		}
	})
}
