//go:build !js

package ui

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"

	"github.com/lishuangquan/model-proxy/internal/gateway"
)

// buildGatewayPatch 把网关表单转成 PUT /api/config 的 server 部分。
// 仅在输入新令牌时携带 apiKey，留空不写密钥字段（清除是独立动作）。
func buildGatewayPatch(host string, port float64, newKey string) (map[string]any, error) {
	host = strings.TrimSpace(host)
	if !gateway.ValidListenHost(host) {
		return nil, errors.New("监听地址必须是单个主机名或 IP，不能包含端口、协议或空白")
	}
	if port < 1 || port > 65535 || math.Trunc(port) != port {
		return nil, errors.New("端口必须是 1–65535 的整数")
	}
	server := map[string]any{"host": host, "port": int(port)}
	if newKey != "" {
		if newKey == "__clear__" || newKey == "****" {
			return nil, errors.New("访问令牌不能使用 __clear__ 或 ****（这是保留值；清除请用“清除访问令牌”按钮）")
		}
		if !gateway.ValidAPIKey(newKey) {
			return nil, errors.New("访问令牌不能包含空白或控制字符")
		}
		server["apiKey"] = newKey
	}
	return map[string]any{"server": server}, nil
}

// buildUsagePatch 把用量表单转成 PUT /api/config 的 usage 部分；保留期必须在合理范围内，
// 避免把 0 提交后被服务端归一化成 90 让用户误以为保存了 0 天。
func buildUsagePatch(enabled bool, retentionDays float64, debugDetails bool) (map[string]any, error) {
	if retentionDays < 1 || retentionDays > 3650 || math.Trunc(retentionDays) != retentionDays {
		return nil, errors.New("保留天数必须是 1–3650 的整数")
	}
	return map[string]any{"usage": map[string]any{
		"enabled":       enabled,
		"retentionDays": int(retentionDays),
		"debugDetails":  debugDetails,
	}}, nil
}

func tokenStatus(masked string) string {
	if masked != "" {
		return "当前已设置访问令牌（仅显示脱敏占位）。留空保存不会修改；输入新值保存会覆盖。"
	}
	return "当前未设置访问令牌；仅回环监听时免鉴权。"
}

func (a *App) settingsPage(t *mgo.Theme) {
	pageHeading("设置", "修改通过控制面 /api/config 保存；配置写入原子落盘并立即生效（界面另行标注的除外）。", t)
	a.gatewayCard(t)
	a.usageCard(t)
	a.appearanceCard(t)
	a.dataDirCard(t)
	UpdatesCard()
	a.aboutCard(t)
	ant.Confirm(a.clearOpen, "清除访问令牌",
		ant.ConfirmContent("清除后，带访问令牌的客户端需改用新令牌；非回环监听且无令牌的配置将被拒绝保存。确定清除？"),
		ant.ModalOkText("清除"), ant.ModalCancelText("取消"),
		ant.ModalOnOk(func() {
			a.clearOpen.Set(false)
			a.clearToken()
		}),
	)
}

func (a *App) gatewayCard(t *mgo.Theme) {
	ant.Card("网关", func() {
		mgo.Column().Style(style.Width(style.Fill), style.Gap(t.Space(2))).Children(func() {
			hint("监听地址默认 0.0.0.0（本机所有 IP）；保存后持久化，但运行中的监听不会重绑，需重启应用生效。")
			mgo.Dynamic(func() {
				_ = a.configRev.Get()
				hint("监听地址")
				ant.TextInput(a.hostEdit, ant.Placeholder("0.0.0.0"), ant.AriaLabel("监听地址"))
				hint("端口")
				ant.NumberInput(a.portEdit, ant.NumberRange(1, 65535), ant.AriaLabel("端口"))
				hint(tokenStatus(a.config.Server.APIKey))
				ant.PasswordInput(a.apiKeyEdit, ant.Placeholder("输入新访问令牌（留空表示不修改）"), ant.AriaLabel("新访问令牌"), ant.AllowClear())
				mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Wrap(true), style.Align(style.Center)).Children(func() {
					ant.Button("保存网关设置", ant.Primary(), ant.OnClick(a.saveGateway))
					if a.config.Server.APIKey != "" {
						ant.Button("复制访问令牌", ant.ButtonIcon(ant.Copy), ant.ButtonText(), ant.OnClick(func() { a.copyAccessToken() }))
						ant.Button("清除访问令牌", ant.Danger(), ant.ButtonText(), ant.OnClick(func() { a.clearOpen.Set(true) }))
					}
				})
				hint("全新配置首次以非回环地址启动时会自动生成访问令牌；已有配置或仅回环启动不会自动生成。非回环监听必须有访问令牌；输入新值保存会覆盖，留空不修改；访问令牌立即生效，本界面后续请求会自动改用新令牌。")
			})
		})
	})
}

func (a *App) usageCard(t *mgo.Theme) {
	ant.Card("用量统计", func() {
		mgo.Column().Style(style.Width(style.Fill), style.Gap(t.Space(2))).Children(func() {
			hint("勾选或调整后点击“保存用量设置”生效；保留期写入存储内存值，在下次 Reload 或跨日维护时生效。")
			mgo.Dynamic(func() {
				_ = a.configRev.Get()
				mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
					ant.Paragraph("记录用量", ant.TextStrong())
					ant.Switch(a.usageEnabled, ant.AriaLabel("记录用量"))
				})
				mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
					ant.Paragraph("调试明细", ant.TextStrong())
					ant.Switch(a.debugDetails, ant.AriaLabel("调试明细"))
				})
				hint("调试明细开关会写入 usage.debugDetails；当前版本的调试明细环形缓冲与 /api/logs/debug 尚未实现，开启后暂不产生摘要。")
				hint("保留天数（1–3650）")
				ant.NumberInput(a.retentionEdit, ant.NumberRange(1, 3650), ant.AriaLabel("保留天数"))
				ant.Button("保存用量设置", ant.Primary(), ant.OnClick(a.saveUsage))
			})
		})
	})
}

func (a *App) appearanceCard(t *mgo.Theme) {
	ant.Card("外观", func() {
		mgo.Column().Style(style.Width(style.Fill), style.Gap(t.Space(2))).Children(func() {
			hint("主题写入 config.ui.theme，切换后立即生效并持久化；“跟随系统”会在系统外观变化时自动重建界面。")
			ant.Segmented(a.themeSeg, []string{"跟随系统", "浅色", "深色"}, ant.Size(ant.Small), ant.AriaLabel("主题"),
				ant.OnChange(func() { a.selectTheme(a.themeSeg.Peek()) }))
		})
	})
}

func (a *App) dataDirCard(t *mgo.Theme) {
	ant.Card("数据目录", func() {
		ant.Paragraph(a.opts.DataDir, ant.TextStrong())
		hint("配置、凭据缓存与用量记录都保存在数据目录，不随应用更新替换。")
	})
}

func (a *App) aboutCard(t *mgo.Theme) {
	ant.Card("关于", func() {
		ant.Descriptions([]ant.DescriptionItem{
			{Label: "应用", Value: "Model Proxy"},
			{Label: "当前版本", Value: a.opts.Version},
			{Label: "计数口径", Value: "heuristic-v1（本地近似计数，不使用上游 usage）"},
			{Label: "项目地址", Value: "https://github.com/lishuangquan1987/model-proxy"},
		}, ant.DescriptionsColumns(2))
	})
}

func (a *App) putConfig(patch map[string]any, okMessage string, after func(gateway.Config)) {
	if a.ctx == nil {
		ant.Message("控制面尚未就绪，请稍后重试", ant.MessageType(ant.StatusWarning))
		return
	}
	a.enqueueConfigWrite(func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		var cfg gateway.Config
		err := a.client.doJSON(reqCtx, http.MethodPut, "/api/config", patch, &cfg)
		a.postUI(func() {
			if err != nil {
				ant.Message("保存失败："+err.Error(), ant.MessageType(ant.StatusError))
				return
			}
			a.applyConfig(cfg)
			if after != nil {
				after(cfg)
			}
			ant.Message(okMessage, ant.MessageType(ant.StatusSuccess), ant.MessageDuration(2500*time.Millisecond))
		})
	})
}

func (a *App) saveGateway() {
	patch, err := buildGatewayPatch(a.hostEdit.Peek(), a.portEdit.Peek(), a.apiKeyEdit.Peek())
	if err != nil {
		ant.Message(err.Error(), ant.MessageType(ant.StatusError))
		return
	}
	a.putConfig(patch, "网关设置已保存；监听地址/端口重启应用后生效", func(cfg gateway.Config) {
		a.hostEdit.Set(cfg.Server.Host)
		a.portEdit.Set(float64(cfg.Server.Port))
		a.apiKeyEdit.Set("")
	})
}

func (a *App) clearToken() {
	// 清除令牌只改 apiKey：不把同一卡片里尚未保存的 host/port 草稿一并提交。
	patch := map[string]any{"server": map[string]any{"apiKey": "__clear__"}}
	a.putConfig(patch, "访问令牌已清除", func(gateway.Config) {
		a.apiKeyEdit.Set("")
	})
}

func (a *App) saveUsage() {
	patch, err := buildUsagePatch(a.usageEnabled.Peek(), a.retentionEdit.Peek(), a.debugDetails.Peek())
	if err != nil {
		ant.Message(err.Error(), ant.MessageType(ant.StatusError))
		return
	}
	a.putConfig(patch, "用量设置已保存", func(cfg gateway.Config) {
		a.usageEnabled.Set(cfg.Usage.Enabled)
		a.retentionEdit.Set(float64(cfg.Usage.RetentionDays))
		a.debugDetails.Set(cfg.Usage.DebugDetails)
	})
}

// selectTheme 立即保存 ui.theme；成功后才应用并重建界面，仅最新选择失败时把分段控件
// 恢复为最后成功应用的主题。旧请求的结果一律忽略，不能回滚用户后来的选择。
func (a *App) selectTheme(idx int) {
	if idx < 0 || idx >= len(themeModes) {
		return
	}
	mode := themeModes[idx]
	if a.ctx == nil {
		a.themeSeg.Set(themeIndex(a.themeMode))
		ant.Message("控制面尚未就绪，请稍后重试", ant.MessageType(ant.StatusWarning))
		return
	}
	a.themeGen++
	gen := a.themeGen
	a.enqueueConfigWrite(func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		var cfg gateway.Config
		err := a.client.doJSON(reqCtx, http.MethodPut, "/api/config", map[string]any{
			"ui": map[string]any{"theme": mode},
		}, &cfg)
		a.postUI(func() {
			if gen != a.themeGen {
				return
			}
			if err != nil {
				a.themeSeg.Set(themeIndex(a.themeMode))
				ant.Message("主题切换失败："+err.Error(), ant.MessageType(ant.StatusError))
				return
			}
			a.applyConfig(cfg)
			a.themeMode = mode
			a.applyTheme()
			a.themeRev.Set(a.themeRev.Peek() + 1)
			ant.Message("主题已切换", ant.MessageType(ant.StatusSuccess), ant.MessageDuration(1500*time.Millisecond))
		})
	})
}
