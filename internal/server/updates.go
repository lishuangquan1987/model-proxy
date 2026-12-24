//go:build !js

package server

import (
	"net/http"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/gin-gonic/gin"
)

var (
	updaterPluginRegistered atomic.Bool

	// 下列函数变量在生产直接指向 mygo/updater 的真实 API，测试可替换以覆盖启用分支。
	updaterEnabled          = mygo.Updater.Enabled
	updaterAvailableVersion = updater.AvailableVersion
	updaterAutomaticChecks  = updater.AutomaticChecks
	updaterCheckForUpdates  = updater.CheckForUpdates
)

// MarkUpdaterPluginRegistered 由桌面入口在 mygo.Use(updater...) 成功后调用。
// 打包构建里 mygo.Updater.Enabled() 为 true，但 updater 插件未注册时调用
// updater.* 会因 used() 为空而 panic；所以只有注册过插件才读取/触发更新状态，
// 否则端点只返回当前版本（视为更新不可用）。
func MarkUpdaterPluginRegistered() { updaterPluginRegistered.Store(true) }

// UpdaterPluginRegistered 报告 updater 插件是否已由 setupUpdater 成功注册；未注册时
// /api/updates* 只返回当前版本，不调用会在 used() 为空时 panic 的 updater.*。
func UpdaterPluginRegistered() bool { return updaterPluginRegistered.Load() }

func updatesEnabled() bool { return updaterPluginRegistered.Load() && updaterEnabled() }

// UpdatesView 是 GET /api/updates 与 POST /api/updates/check 的响应契约。
type UpdatesView struct {
	CurrentVersion   string `json:"currentVersion"`
	AvailableVersion string `json:"availableVersion,omitempty"`
	AutoCheck        bool   `json:"autoCheck"`
}

// registerUpdatesRoutes 在 NewRouter 中注册更新相关控制面端点。
// 仅 !js 构建提供：浏览器/Web 构建没有本地可替换的安装。
func registerUpdatesRoutes(r *gin.Engine) {
	r.GET("/api/updates", updatesHandler())
	r.POST("/api/updates/check", updatesCheckHandler())
}

// currentVersion 返回当前应用版本。`mygo build` 发行版从打包信息读取；
// go run/go test 等开发构建没有注入打包版本时退回服务版本，保证 API 始终非空。
func currentVersion() string {
	if v := mygo.App.Version(); v != "" {
		return v
	}
	return Version
}

func updatesHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		view := UpdatesView{CurrentVersion: currentVersion()}
		if updatesEnabled() {
			view.AvailableVersion = updaterAvailableVersion()
			view.AutoCheck = updaterAutomaticChecks()
		}
		c.JSON(http.StatusOK, view)
	}
}

func updatesCheckHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !updatesEnabled() {
			c.JSON(http.StatusOK, UpdatesView{CurrentVersion: currentVersion()})
			return
		}
		// CheckForUpdates 异步打开更新窗口并立即返回，不阻塞 HTTP 响应。
		updaterCheckForUpdates()
		c.JSON(http.StatusOK, UpdatesView{
			CurrentVersion:   currentVersion(),
			AvailableVersion: updaterAvailableVersion(),
			AutoCheck:        updaterAutomaticChecks(),
		})
	}
}
