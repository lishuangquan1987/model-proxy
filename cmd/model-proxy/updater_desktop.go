//go:build !js

package main

import (
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"

	"github.com/lishuangquan/model-proxy/internal/server"
	"github.com/lishuangquan/model-proxy/internal/updates"
)

// updateRepo 与 mygo.json 的 updates.github 保持一致；更新源用镜像读取它的
// GitHub Releases 清单。
const updateRepo = "lishuangquan1987/model-proxy"

// setupUpdater 注册 MyGo 官方更新窗口与镜像更新源，必须在 mygo.App.Run() 之前
// 调用：插件 Setup 会安排启动 10 秒后的后台检查；App.Run() 阻塞主 goroutine，
// 放在它之后执行则永远轮不到注册，首次检查会退回默认源。
//
// 只有用 `mygo build` 且 mygo.json 配置了更新公钥的发行版才启用更新；
// `go run`/`go test` 等开发构建由 MyGo 自动判定为不可自我更新。
// 桌面默认入口 runDesktop() 在 mygo.App.Run() 之前调用本函数；--headless
// 路径不调用，不创建窗口也不注册 updater 插件。
func setupUpdater() {
	mygo.Updater.SetSource(updates.NewSource(updateRepo, updates.TargetForRuntime(), nil))
	// mygo.Use 在插件 Setup 失败时会 panic；正常返回即表示 updater 插件已激活。
	mygo.Use(updater.New(updater.Options{
		ErrorDetail: func(err error) string { return err.Error() },
	}))
	// 打包构建 Enabled()==true 且插件已注册后，/api/updates* 才能安全读取/触发更新。
	server.MarkUpdaterPluginRegistered()
}
