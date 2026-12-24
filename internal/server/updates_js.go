//go:build js

package server

import "github.com/gin-gonic/gin"

// registerUpdatesRoutes 在浏览器/Web 构建下不注册更新端点：没有可替换的本地安装，
// 更新由 Pages 随 Release 自动完成。
func registerUpdatesRoutes(*gin.Engine) {}
