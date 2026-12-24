//go:build !js

package server

import (
	"net/http"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/gin-gonic/gin"
)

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
		if mygo.Updater.Enabled() {
			view.AvailableVersion = updater.AvailableVersion()
			view.AutoCheck = updater.AutomaticChecks()
		}
		c.JSON(http.StatusOK, view)
	}
}

func updatesCheckHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !mygo.Updater.Enabled() {
			c.JSON(http.StatusOK, UpdatesView{CurrentVersion: currentVersion()})
			return
		}
		// CheckForUpdates 异步打开更新窗口并立即返回，不阻塞 HTTP 响应。
		updater.CheckForUpdates()
		c.JSON(http.StatusOK, UpdatesView{
			CurrentVersion:   currentVersion(),
			AvailableVersion: updater.AvailableVersion(),
			AutoCheck:        updater.AutomaticChecks(),
		})
	}
}
