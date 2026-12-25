//go:build !js

package ui

import (
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	s "github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"

	"github.com/lishuangquan/model-proxy/internal/server"
)

var (
	mygoApp                   = mygo.App
	updaterOnChange           = updater.OnChange
	updaterAutoChecks         = updater.AutomaticChecks
	updaterAvailableVersion   = updater.AvailableVersion
	updaterSetAutomaticChecks = updater.SetAutomaticChecks
	updaterEnabled            = func() bool { return mygo.Updater.Enabled() }

	// 订阅与信号放在包级，主题切换/设置页重建时复用：OnChange 订阅只注册一次，
	// 不会累积旧闭包；新视图读取同一组信号即可拿到最新状态。
	updatesStateOnce = new(sync.Once)
	updatesAuto      *mgo.Signal[bool]
	updatesAvailable *mgo.Signal[string]
)

// updatesState 首次调用时订阅 updater.OnChange 并读取一次当前值。OnChange 只在
// 变更后回调，页面可能晚于首次后台检查打开，所以订阅后必须先主动同步初值。
func updatesState() (*mgo.Signal[bool], *mgo.Signal[string]) {
	updatesStateOnce.Do(func() {
		updatesAuto = mgo.NewSignal(false)
		updatesAvailable = mgo.NewSignal("")
		_ = updaterOnChange(func() {
			updatesAuto.Set(updaterAutoChecks())
			updatesAvailable.Set(updaterAvailableVersion())
		})
		updatesAuto.Set(updaterAutoChecks())
		updatesAvailable.Set(updaterAvailableVersion())
	})
	return updatesAuto, updatesAvailable
}

// currentAppVersion 与 /api/updates 的 currentVersion 保持一致：打包构建读 mygo 注入的
// 版本，开发构建没有注入时退回服务版本，避免设置页显示空白。
func currentAppVersion() string {
	if v := mygoApp.Version(); v != "" {
		return v
	}
	return server.Version
}

// UpdatesCard 构建设置页「应用更新」卡片（在设置页视图构建函数内调用）。
// 卡片只展示 updater 插件状态并提供检查更新入口，不重复实现下载与验签。
// 构建前必须已成功调用 setupUpdater()（updater 插件 API 在未注册时会 panic）；
// 主题切换导致的重建可安全重复调用。
func UpdatesCard() {
	t := mgo.Untrack(mgo.Current().Theme)
	auto, available := updatesState()
	enabled := updaterEnabled()
	ant.Card("应用更新", func() {
		mgo.Column().Style(s.Width(s.Fill), s.Gap(t.Space(2))).Children(func() {
			ant.Paragraph("使用 MyGo 签名更新与国内 GitHub 加速镜像；开发构建不支持就地更新。", ant.TextSecondary())
			if !enabled {
				ant.Paragraph("当前构建不支持自动更新（开发构建，或当前安装目录不可写）。", ant.TextSecondary())
			}
			mgo.Dynamic(func() {
				ant.Descriptions([]ant.DescriptionItem{
					{Label: "当前版本", Value: currentAppVersion()},
					{Label: "可用版本", Value: available.Get()},
				})
			})
			ant.SwitchWithLabel(auto, "自动检查更新", ant.Disabled(!enabled), ant.OnChange(func() { updaterSetAutomaticChecks(auto.Peek()) }))
			mgo.Row().Style(s.Width(s.Fill), s.Gap(t.Space(2)), s.Wrap(true), s.Align(s.Center)).Children(func() {
				ant.Button("检查更新", ant.Disabled(!enabled), ant.OnClick(func() { checkForUpdates() }))
			})
		})
	})
}
