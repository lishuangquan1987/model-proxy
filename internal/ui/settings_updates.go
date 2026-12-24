//go:build !js

package ui

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	s "github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"
)

var (
	mygoApp                   = mygo.App
	updaterOnChange           = updater.OnChange
	updaterAutoChecks         = updater.AutomaticChecks
	updaterAvailableVersion   = updater.AvailableVersion
	updaterSetAutomaticChecks = updater.SetAutomaticChecks
)

// UpdatesCard 构建设置页「应用更新」卡片（在设置页视图构建函数内调用）。
// 卡片只展示 updater 插件状态并提供检查更新入口，不重复实现下载与验签。
func UpdatesCard() {
	t := mgo.Untrack(mgo.Current().Theme)
	auto := mgo.NewSignal(false)
	available := mgo.NewSignal("")
	// OnChange 返回取消订阅函数；卡片随窗口常驻，无需手动取消。
	_ = updaterOnChange(func() {
		auto.Set(updaterAutoChecks())
		available.Set(updaterAvailableVersion())
	})
	ant.Card("应用更新", func() {
		mgo.Column().Style(s.Width(s.Fill), s.Gap(t.Space(2))).Children(func() {
			ant.Paragraph("使用 MyGo 签名更新与国内 GitHub 加速镜像；开发构建不支持就地更新。", ant.TextSecondary())
			mgo.Dynamic(func() {
				ant.Descriptions([]ant.DescriptionItem{
					{Label: "当前版本", Value: mygoApp.Version()},
					{Label: "可用版本", Value: available.Get()},
				})
			})
			ant.Switch(auto, ant.OnChange(func() { updaterSetAutomaticChecks(auto.Peek()) }))
			mgo.Row().Style(s.Width(s.Fill), s.Gap(t.Space(2)), s.Wrap(true), s.Align(s.Center)).Children(func() {
				ant.Button("检查更新", ant.OnClick(func() { checkForUpdates() }))
			})
		})
	})
}
