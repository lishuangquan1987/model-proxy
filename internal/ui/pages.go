//go:build !js

package ui

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func formatInt(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.Itoa(n)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// hostPort 把监听地址与端口拼成可展示/可复制的 host:port，IPv6 自动加方括号。
func hostPort(host string, port int) string {
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	if host == "" {
		return strconv.Itoa(port)
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// formatCount 把 token 等计数缩写成 K/M/B（保留 1 位小数）；小于 1000 时输出原值。
func formatCount(v float64) string {
	abs := v
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 1e9:
		return trimZero(strconv.FormatFloat(v/1e9, 'f', 1, 64)) + "B"
	case abs >= 1e6:
		m := strconv.FormatFloat(v/1e6, 'f', 1, 64)
		if m == "1000.0" || m == "-1000.0" {
			return trimZero(strconv.FormatFloat(v/1e9, 'f', 1, 64)) + "B"
		}
		return trimZero(m) + "M"
	case abs >= 1e3:
		// 四舍五入后到达下一档（如 999950 → 1000.0K）时提升到 M，避免出现 1000K/1000M。
		k := strconv.FormatFloat(v/1e3, 'f', 1, 64)
		if k == "1000.0" || k == "-1000.0" {
			return trimZero(strconv.FormatFloat(v/1e6, 'f', 1, 64)) + "M"
		}
		return trimZero(k) + "K"
	default:
		return strconv.FormatInt(int64(v), 10)
	}
}

func trimZero(s string) string {
	if strings.HasSuffix(s, ".0") {
		return strings.TrimSuffix(s, ".0")
	}
	return s
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

func pageHeading(title, subtitle string, t *mgo.Theme) {
	ant.Title(title, ant.H3)
	if subtitle != "" {
		hint(subtitle)
	}
}

func (a *App) overviewPage(t *mgo.Theme) {
	mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
		ant.Title("概览", ant.H3)
		mgo.Box().Style(style.Grow(1))
		ant.Button("添加 Provider", ant.OnClick(a.startCreateProvider))
		ant.Button("刷新状态", ant.ButtonIcon(ant.Reload), ant.OnClick(a.refreshState))
	})
	hint("网关、Provider 状态与今日本地 token 统计；状态每 2 秒自动刷新。")
	mgo.Dynamic(func() {
		_ = a.stateRev.Get()
		if !a.stateLoaded {
			if a.stateErr != "" {
				ant.Alert("无法连接控制面", ant.AlertType(ant.StatusError), ant.AlertDescription(a.stateErr+"。界面会继续自动重试。"))
				return
			}
			ant.Spinner(ant.SpinnerTip("正在读取网关状态…"))
			return
		}
		if a.stateErr != "" {
			ant.Alert("状态刷新失败，当前显示上次结果", ant.AlertType(ant.StatusWarning), ant.AlertDescription(a.stateErr))
		}
		gw := a.state.Gateway
		ant.Card("网关状态", func() {
			state := "已停止"
			if gw.Running && gw.State == "running" {
				state = "运行中"
			}
			ant.Descriptions([]ant.DescriptionItem{
				{Label: "状态", Value: state},
				{Label: "监听地址", Value: hostPort(gw.Host, gw.Port)},
				{Label: "控制面", Value: a.opts.BaseURL},
				{Label: "计数口径", Value: counterName(a.state.Today.Counter)},
			}, ant.DescriptionsColumns(2))
		})
		mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(3)), style.Wrap(true)).Children(func() {
			a.metricCard("今日输入 token", a.state.Today.InputTokens, t)
			a.metricCard("今日输出 token", a.state.Today.OutputTokens, t)
			a.metricCard("今日合计 token", a.state.Today.TotalTokens, t)
			a.metricCard("今日请求", a.state.Today.Requests, t)
			a.metricCard("今日错误", a.state.Today.Errors, t)
		})
		ant.Title("Provider", ant.H4)
		if len(a.state.Providers) == 0 {
			ant.Alert("未发现可用的本地模型来源", ant.AlertType(ant.StatusWarning),
				ant.AlertDescription("请确认本机已安装并登录对应应用，然后重新启动 model-proxy。"))
			return
		}
		mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(3)), style.Wrap(true)).Children(func() {
			for _, p := range a.state.Providers {
				p := p
				card := ant.Card(providerName(p.ID), func() {
					mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
						providerStatusTag(p)
						if p.Status.Account != "" {
							hint("账号 " + p.Status.Account)
						}
					})
					msg := p.Status.Message
					if msg == "" {
						if p.Enabled && p.Status.State == core.StateReady {
							msg = "状态正常"
						} else if p.Enabled {
							msg = "暂无状态说明"
						} else {
							msg = "已禁用"
						}
					}
					ant.Paragraph(msg)
					ant.Button("查看详情", ant.OnClick(func() { a.openProvider(p.ID) }))
				})
				card.Style(style.Width(t.Space(90)))
			}
		})
	})
}

func counterName(counter string) string {
	if counter == "" {
		return "heuristic-v1"
	}
	return counter
}

func (a *App) metricCard(title string, value int, t *mgo.Theme) {
	card := ant.Card(title, func() {
		ant.Statistic("", float64(value), ant.StatisticFormatter(formatCount))
		hint("精确值 " + formatInt(value))
	})
	card.Style(style.Width(t.Space(62)))
}

func (a *App) usagePage(t *mgo.Theme) {
	pageHeading("统计", "按日/Provider/模型查看本地 token 用量；数值由本地计数口径近似统计，不使用上游 usage。", t)
	ant.Segmented(a.usageRange, []string{"今日", "7 天", "30 天"},
		ant.Size(ant.Small),
		ant.OnChange(func() { a.requestUsage() }),
	)
	mgo.Dynamic(func() {
		_ = a.usageRev.Get()
		if a.usageLoading && !a.usageLoaded {
			ant.Spinner(ant.SpinnerTip("正在读取用量…"))
			return
		}
		if a.usageErr != "" && !a.usageLoaded {
			ant.Alert("无法加载用量统计", ant.AlertType(ant.StatusError), ant.AlertDescription(a.usageErr))
			return
		}
		if a.usageErr != "" {
			ant.Alert("用量刷新失败，当前显示上次结果", ant.AlertType(ant.StatusWarning), ant.AlertDescription(a.usageErr))
		}
		if !a.usageLoaded {
			ant.Spinner(ant.SpinnerTip("正在读取用量…"))
			return
		}
		total := a.usageData.Total
		ant.Card("合计", func() {
			ant.Descriptions([]ant.DescriptionItem{
				{Label: "请求数", Value: formatInt(total.Requests)},
				{Label: "错误", Value: formatInt(total.Errors)},
				{Label: "取消", Value: formatInt(total.Cancelled)},
				{Label: "输入 token", Value: formatInt(total.InputTokens)},
				{Label: "输出 token", Value: formatInt(total.OutputTokens)},
				{Label: "合计 token", Value: formatInt(total.TotalTokens)},
				{Label: "平均耗时", Value: fmt.Sprintf("%.1f ms", total.AvgDurationMs)},
				{Label: "平均首字", Value: fmt.Sprintf("%.1f ms", total.AvgFirstTokenMs)},
			}, ant.DescriptionsColumns(4))
		})
		ant.Title("按日", ant.H5)
		ant.Table(
			[]ant.TableColumn{
				{Title: "日期", Width: 130},
				{Title: "请求", Width: 90},
				{Title: "错误", Width: 80},
				{Title: "输入 token"},
				{Title: "输出 token"},
				{Title: "合计 token"},
			},
			bucketRows(a.usageData.ByDay, func(b usage.UsageBucket) string { return b.Date }),
			ant.TableSize(ant.Small), ant.TableEmpty("该时间范围内暂无用量记录"),
		)
		ant.Title("按 Provider", ant.H5)
		ant.Table(
			[]ant.TableColumn{
				{Title: "Provider", Width: 130},
				{Title: "请求", Width: 90},
				{Title: "错误", Width: 80},
				{Title: "输入 token"},
				{Title: "输出 token"},
				{Title: "合计 token"},
			},
			bucketRows(a.usageData.ByProvider, func(b usage.UsageBucket) string { return b.Provider }),
			ant.TableSize(ant.Small), ant.TableEmpty("暂无数据"),
		)
		ant.Title("按模型", ant.H5)
		ant.Table(
			[]ant.TableColumn{
				{Title: "模型", Width: 200},
				{Title: "请求", Width: 90},
				{Title: "错误", Width: 80},
				{Title: "输入 token"},
				{Title: "输出 token"},
				{Title: "合计 token"},
			},
			bucketRows(a.usageData.ByModel, func(b usage.UsageBucket) string { return b.Model }),
			ant.TableSize(ant.Small), ant.TableEmpty("暂无数据"),
		)
	})
}

func bucketRows(buckets []usage.UsageBucket, key func(usage.UsageBucket) string) [][]string {
	rows := make([][]string, 0, len(buckets))
	for _, b := range buckets {
		rows = append(rows, []string{
			key(b),
			formatInt(b.Requests),
			formatInt(b.Errors),
			formatInt(b.InputTokens),
			formatInt(b.OutputTokens),
			formatInt(b.TotalTokens),
		})
	}
	return rows
}

func logStatusLabel(status string) string {
	switch status {
	case "ok":
		return "成功"
	case "error":
		return "错误"
	case "cancelled":
		return "已取消"
	default:
		return status
	}
}

func logModel(rec usage.UsageRecord) string {
	switch {
	case rec.RequestedModel == "" && rec.Model == "":
		return "—"
	case rec.RequestedModel == "":
		return rec.Model
	case rec.Model == "" || rec.RequestedModel == rec.Model:
		return rec.RequestedModel
	default:
		return rec.RequestedModel + " → " + rec.Model
	}
}

func (a *App) logsPage(t *mgo.Theme) {
	mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
		mgo.Column().Style(style.Grow(1), style.Gap(t.Space(1))).Children(func() {
			ant.Title("日志", ant.H3)
			hint("最近请求的元数据（不含 prompt 内容）；进入页面或点击刷新时读取最近 200 条。")
		})
		ant.Button("刷新", ant.ButtonIcon(ant.Reload), ant.OnClick(func() { a.requestLogs() }))
	})
	mgo.Dynamic(func() {
		_ = a.logsRev.Get()
		if a.logsLoading && !a.logsLoaded {
			ant.Spinner(ant.SpinnerTip("正在读取日志…"))
			return
		}
		if a.logsErr != "" && !a.logsLoaded {
			ant.Alert("无法加载日志", ant.AlertType(ant.StatusError), ant.AlertDescription(a.logsErr))
			return
		}
		if a.logsErr != "" {
			ant.Alert("日志刷新失败，当前显示上次结果", ant.AlertType(ant.StatusWarning), ant.AlertDescription(a.logsErr))
		}
		if !a.logsLoaded {
			ant.Spinner(ant.SpinnerTip("正在读取日志…"))
			return
		}
		if len(a.logsData.Items) == 0 {
			ant.Empty(ant.EmptyDescription("暂无请求记录"))
			return
		}
		hint(fmt.Sprintf("过滤后共 %s 条，本页显示最近 %d 条。", formatInt(a.logsData.Total), len(a.logsData.Items)))
		rows := make([][]string, 0, len(a.logsData.Items))
		for _, rec := range a.logsData.Items {
			rows = append(rows, []string{
				rec.Time.Local().Format("2006-01-02 15:04:05"),
				rec.Provider,
				logModel(rec),
				rec.Protocol,
				formatInt(rec.InputTokens),
				formatInt(rec.OutputTokens),
				strconv.Itoa(rec.DurationMs),
				logStatusLabel(rec.Status),
				truncateRunes(rec.ErrorSummary, 80),
			})
		}
		ant.Table(
			[]ant.TableColumn{
				{Title: "时间", Width: 170},
				{Title: "Provider", Width: 100},
				{Title: "模型", Width: 190},
				{Title: "协议", Width: 90},
				{Title: "输入", Width: 80},
				{Title: "输出", Width: 80},
				{Title: "耗时 ms", Width: 80},
				{Title: "状态", Width: 80},
				{Title: "错误摘要"},
			},
			rows,
			ant.TableSize(ant.Small), ant.TableEmpty("暂无请求记录"),
		)
	})
}

func (a *App) findProvider() (providerState, bool) {
	id := a.providerID.Peek()
	for _, p := range a.state.Providers {
		if p.ID == id {
			return p, true
		}
	}
	return providerState{}, false
}

func (a *App) providerPage(t *mgo.Theme) {
	mgo.ScrollView().Style(style.Width(style.Fill), style.Grow(1)).Children(func() {
		mgo.Column().Style(style.Width(style.Fill), style.Padding(t.Space(6)), style.Gap(t.Space(4))).Children(func() {
			mgo.Dynamic(func() {
				_ = a.stateRev.Get()
				_ = a.providerID.Get()
				p, ok := a.findProvider()
				if !ok {
					if !a.stateLoaded && a.stateErr != "" {
						ant.Alert("无法连接控制面", ant.AlertType(ant.StatusError), ant.AlertDescription(a.stateErr))
						return
					}
					if !a.stateLoaded {
						ant.Spinner(ant.SpinnerTip("正在读取 Provider 状态…"))
						return
					}
					ant.Alert("Provider 未注册", ant.AlertType(ant.StatusWarning),
						ant.AlertDescription("状态接口没有返回该 Provider，可能已从配置/注册表中移除。"))
					ant.Button("返回概览", ant.ButtonText(), ant.OnClick(func() { a.navigate(pageOverview) }))
					return
				}
				mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
					ant.Button("返回概览", ant.ButtonText(), ant.OnClick(func() { a.navigate(pageOverview) }))
					ant.Title(providerName(p.ID), ant.H3)
					providerStatusTag(p)
					if p.Custom {
						ant.Button("编辑配置", ant.ButtonText(), ant.OnClick(func() { a.startEditProvider(p.ID) }))
					}
				})
				ant.Tabs(a.providerTab, []ant.TabItem{ant.Tab("概览"), ant.Tab("模型"), ant.Tab("接入")},
					ant.TabsSize(ant.Small), ant.TabsOnChange(func(tab int) {
						if tab == 1 {
							a.loadProviderModels(a.providerID.Peek())
						}
					}))
				mgo.DynamicOn(a.providerTab.Get, func(tab int) {
					if tab == 1 {
						a.providerModelsTab(p, t)
						return
					}
					if tab == 2 {
						a.providerAccess(p)
						return
					}
					a.providerOverview(p, t)
				})
			})
		})
	})
}

func (a *App) providerOverview(p providerState, t *mgo.Theme) {
	items := []ant.DescriptionItem{
		{Label: "启用状态", Value: map[bool]string{true: "已启用", false: "已禁用"}[p.Enabled]},
		{Label: "状态", Value: providerStatusLabel(p)},
		{Label: "账号", Value: fallback(p.Status.Account, "—")},
		{Label: "状态说明", Value: fallback(p.Status.Message, "—")},
	}
	for _, d := range p.Status.Details {
		items = append(items, ant.DescriptionItem{Label: d.Label, Value: d.Value})
	}
	ant.Card("状态", func() {
		ant.Descriptions(items, ant.DescriptionsColumns(2))
	})
	ant.Card("接入地址", func() {
		a.copyAddressRows("OpenAI base URL", a.openaiBaseURLs(p.ID), t)
		a.copyAddressRows("Anthropic base URL", a.anthropicBaseURLs(p.ID), t)
		hint("仅本机回环监听、未设置网关访问令牌且该 Provider 未配置专属 apiKey 时免鉴权；新配置默认监听 0.0.0.0 并生成访问令牌，请在“设置 → 网关”复制并在数据面请求中携带。")
	})
	if p.Custom {
		ant.Paragraph("这是自定义上游 Provider，可在页面右上角“编辑配置”中修改上游地址、协议、API Key 与模型，或删除该 Provider。", ant.TextSecondary())
	} else {
		ant.Paragraph("内置 Provider 为只读展示；自定义上游 Provider 可点击右上角“编辑配置”修改，或在概览页/侧栏点击“添加 Provider”新增。", ant.TextSecondary())
	}
}

func (a *App) providerAccess(p providerState) {
	t := mgo.Untrack(mgo.Current().Theme)
	tokenUsed := a.config.Server.APIKey != ""
	authValue := "sk-local"
	providerKeyUsed := a.providerHasOwnAPIKey(p.ID)
	switch {
	case providerKeyUsed:
		authValue = "<该 Provider 的专属 apiKey>"
	case tokenUsed:
		authValue = "<网关访问令牌>"
	}
	ant.Card("接入片段", func() {
		a.copyAddressRows("OpenAI base URL", a.openaiBaseURLs(p.ID), t)
		a.copyAddressRows("Anthropic / Claude Code base URL", a.anthropicBaseURLs(p.ID), t)
		for _, baseURL := range a.anthropicBaseURLs(p.ID) {
			a.copyRow("Claude Code 环境变量", "ANTHROPIC_BASE_URL="+baseURL+"\nANTHROPIC_AUTH_TOKEN="+authValue, t)
		}
		if providerKeyUsed {
			ant.Paragraph("该 Provider 已配置专属 apiKey，它优先于网关访问令牌：OpenAI SDK 的 api_key 与 Claude Code 的 ANTHROPIC_AUTH_TOKEN 都填该专属 key。片段中的占位符需要手动替换，界面不回显真实密钥。")
			hint("请从对应 Provider 的配置文件复制其 apiKey 并替换占位符。即使同时设置了网关访问令牌，该 Provider 的数据面请求仍以专属 apiKey 为准。")
		} else if tokenUsed {
			ant.Paragraph("已设置访问令牌：OpenAI SDK 的 api_key 与 Claude Code 的 ANTHROPIC_AUTH_TOKEN 都使用网关访问令牌（在“设置 → 网关”点击“复制访问令牌”，替换片段中的 <网关访问令牌>）。不能用 sk-local 等任意占位符。")
			hint("界面只显示占位符，不回显真实令牌。接入地址按当前监听地址列出本机可用 IP；从其他主机访问时请使用对应局域网地址并在数据面请求中携带令牌。")
		} else {
			ant.Paragraph("未设置网关访问令牌：OpenAI SDK 的 api_key 与 Claude Code 的 ANTHROPIC_AUTH_TOKEN 可填任意非空占位符（如 sk-local）；从其他主机访问时仍需配置网关访问令牌或专属 apiKey。")
			hint("仅本机回环监听、未设置网关访问令牌且该 Provider 未配置专属 apiKey 时免鉴权；以上片段不含任何真实凭据。")
		}
	})
}

func fallback(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func (a *App) copyAddressRows(label string, values []string, t *mgo.Theme) {
	for _, value := range values {
		a.copyRow(label, value, t)
	}
}

func (a *App) copyRow(label, value string, t *mgo.Theme) {
	mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
		mgo.Column().Style(style.Grow(1), style.Gap(t.Space(1))).Children(func() {
			hint(label)
			ant.Paragraph(value, ant.TextStrong())
		})
		ant.Button("复制", ant.ButtonIcon(ant.Copy), ant.OnClick(func() { a.copyText(value) }))
	})
}
