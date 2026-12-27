//go:build !js

package ui

import (
	"fmt"

	"github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func hint(text string) mgo.Element {
	return ant.Paragraph(text, ant.TextSecondary())
}

func providerName(id string) string {
	switch id {
	case "workbuddy":
		return "WorkBuddy"
	case "dsh":
		return "DeepSeek Harness"
	case "claude-code":
		return "Claude Code"
	case "coder":
		return "Coder"
	case "codex":
		return "Codex"
	case "deepseek":
		return "DeepSeek TUI"
	case "qwen":
		return "Qwen Code"
	case "opencode":
		return "OpenCode"
	default:
		return id
	}
}

func providerStatusLabel(p providerState) string {
	if !p.Enabled {
		return "已禁用"
	}
	switch p.Status.State {
	case core.StateReady:
		return "就绪"
	case core.StateNeedsLogin:
		return "未登录"
	case core.StateDegraded:
		return "降级"
	case core.StateUnavailable:
		return "不可用"
	default:
		return "未知"
	}
}

func providerStatusKind(p providerState) ant.BadgeStatusKind {
	if !p.Enabled {
		return ant.BadgeStatusDefault
	}
	switch p.Status.State {
	case core.StateReady:
		return ant.BadgeStatusSuccess
	case core.StateNeedsLogin, core.StateDegraded:
		return ant.BadgeStatusWarning
	case core.StateUnavailable:
		return ant.BadgeStatusError
	default:
		return ant.BadgeStatusDefault
	}
}

func providerStatusTag(p providerState) mgo.Element {
	label := providerStatusLabel(p)
	switch providerStatusKind(p) {
	case ant.BadgeStatusSuccess:
		return ant.Tag(label, ant.TagSuccess())
	case ant.BadgeStatusWarning:
		return ant.Tag(label, ant.TagWarning())
	case ant.BadgeStatusError:
		return ant.Tag(label, ant.TagError())
	default:
		return ant.Tag(label)
	}
}

// shell 构建主窗口外壳：左侧固定导航/Provider 列表，右侧当前页面。
func (a *App) shell() {
	t := mgo.Untrack(mgo.Current().Theme)
	mgo.Row().Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Background(a.pageBackground()),
	).Children(func() {
		a.sidebar(t)
		mgo.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Grow(1)).Children(func() {
			mgo.DynamicOn(a.page.Get, func(page string) {
				a.pageView(page, t)
			})
		})
	})
}

func (a *App) sidebar(t *mgo.Theme) {
	mgo.Column().Style(
		style.Width(t.Space(60)),
		style.Height(style.Fill),
		style.Background(style.Palette.Surface),
		style.Padding(t.Space(4), t.Space(3)),
		style.Gap(t.Space(2)),
		style.BorderWidth(1),
		style.BorderWidth(0, 1, 0, 0),
		style.BorderColor(style.Palette.Border),
	).Children(func() {
		ant.Title("Model Proxy", ant.H4)
		mgo.Dynamic(func() {
			_ = a.stateRev.Get()
			switch {
			case a.stateErr != "":
				// 轮询失败时不能继续显示旧的绿色“运行中”：侧栏必须优先暴露连接问题，
				// 有上次结果时明确标注是旧数据。
				ant.BadgeStatus(ant.BadgeStatusError, "控制面连接失败")
				if a.stateLoaded {
					hint("显示的是上次状态；界面会自动重试。")
				} else {
					hint("请确认网关已启动；界面会自动重试。")
				}
			case a.stateLoaded:
				gw := a.state.Gateway
				kind := ant.BadgeStatusError
				label := "网关未运行"
				if gw.Running && gw.State == "running" {
					kind = ant.BadgeStatusSuccess
					label = fmt.Sprintf("网关运行中 · %s", hostPort(gw.Host, gw.Port))
				}
				ant.BadgeStatus(kind, label)
			default:
				ant.BadgeStatus(ant.BadgeStatusProcessing, "正在连接网关…")
			}
		})
		mgo.Divider()
		a.navButton(pageOverview, "概览", ant.Home, t)
		a.navButton(pageUsage, "统计", "", t)
		a.navButton(pageLogs, "日志", "", t)
		mgo.Divider()
		ant.Paragraph("PROVIDERS", ant.TextSecondary())
		mgo.Dynamic(func() {
			_ = a.stateRev.Get()
			if len(a.state.Providers) == 0 {
				if a.stateErr != "" {
					hint("无法读取 Provider 列表")
				} else if !a.stateLoaded {
					hint("正在读取 Provider 列表…")
				} else {
					hint("尚未注册 Provider")
				}
				return
			}
			for _, p := range a.state.Providers {
				a.providerRow(p, t)
			}
		})
		ant.Button("添加 Provider", ant.ButtonText(), ant.Block(), ant.OnClick(a.startCreateProvider))
		mgo.Box().Style(style.Grow(1))
		mgo.Divider()
		a.navButton(pageSettings, "设置", ant.Setting, t)
	})
}

func (a *App) navButton(page, label, icon string, t *mgo.Theme) {
	mgo.Dynamic(func() {
		selected := a.page.Get() == page
		opts := []ant.ControlOption{
			ant.Block(),
			ant.OnClick(func() { a.navigate(page) }),
		}
		if icon != "" {
			opts = append(opts, ant.ButtonIcon(icon))
		}
		if selected {
			opts = append(opts, ant.Primary())
		} else {
			opts = append(opts, ant.ButtonText())
		}
		btn := ant.Button(label, opts...)
		btn.Style(style.Justify(style.Start), style.Padding(0, t.Space(3)))
	})
}

func (a *App) providerRow(p providerState, t *mgo.Theme) {
	mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(1)), style.Align(style.Center)).Children(func() {
		mgo.Dynamic(func() {
			selected := a.page.Get() == pageProvider && a.providerID.Get() == p.ID
			opts := []ant.ControlOption{
				ant.ButtonText(),
				ant.OnClick(func() { a.openProvider(p.ID) }),
			}
			if selected {
				opts = append(opts, ant.Primary())
			}
			btn := ant.Button(providerName(p.ID), opts...)
			btn.Style(style.Grow(1), style.Justify(style.Start), style.Padding(0, t.Space(2)))
		})
		providerStatusTag(p)
	})
}

func (a *App) pageView(page string, t *mgo.Theme) {
	if page == pageProvider {
		a.providerPage(t)
		return
	}
	mgo.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		mgo.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
			content := mgo.Column().Style(
				style.Width(style.Fill),
				style.Padding(t.Space(6)),
				style.Gap(t.Space(4)),
			)
			content.Children(func() {
				switch page {
				case pageUsage:
					a.usagePage(t)
				case pageLogs:
					a.logsPage(t)
				case pageSettings:
					a.settingsPage(t)
				case pageProviderEdit:
					a.providerEditPage(t)
				default:
					a.overviewPage(t)
				}
			})
		})
	})
}
