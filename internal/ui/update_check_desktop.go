//go:build !js

package ui

import "github.com/egoist/mygo/plugins/updater"

// checkUpdatesFn 可被测试替换，避免在没有注册 updater 插件的单测中调用全局状态。
var checkUpdatesFn = updater.CheckForUpdates

// checkForUpdates 打开 MyGo 更新窗口并立即检查更新。
func checkForUpdates() { checkUpdatesFn() }
