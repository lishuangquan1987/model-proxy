//go:build !js

package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"runtime"

	mygo "github.com/egoist/mygo"
	mgo "github.com/egoist/mygo/ui"

	"github.com/lishuangquan/model-proxy/internal/server"
	appui "github.com/lishuangquan/model-proxy/internal/ui"
)

// acquireSingleInstance 可在测试中替换：单测会在同一进程多次调用 run()，不能真的去拿
// 系统级单实例锁。生产路径使用 MyGo 的进程级单实例锁（headless 也持有，但不聚焦）。
var acquireSingleInstance = mygo.App.RequestSingleInstanceLock

// runDesktop 启动桌面窗口：单实例锁优先于端口绑定；窗口内容经 /api/* 与同进程
// Gin 通信；退出/更新重启时 App.Run 返回后再优雅关闭网关。
func runDesktop(opts cliOptions) error {
	rt, err := setupRuntime(opts)
	if err != nil {
		return err
	}
	version := mygo.App.Version()
	if version == "" {
		version = server.Version
	}
	app := appui.NewApp(appui.Options{
		BaseURL:         rt.baseURL,
		DataDir:         rt.dataDir,
		Version:         version,
		InitialConfig:   configForUI(rt.cfg.Get()),
		Token:           func() string { return rt.cfg.Get().Server.APIKey },
		ProviderAPIKeys: providerAPIKeyPresence(rt.cfg.Get()),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	quitting := false
	var tray *mygo.Tray
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { quitting = true })
	mygo.App.OnSecondInstance(func([]string, string) { app.ShowWindow() })
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		if !hasVisibleWindows {
			app.ShowWindow()
		}
	})
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "Model Proxy",
			Width:     1240,
			Height:    820,
			MinWidth:  1000,
			MinHeight: 680,
			StateKey:  "main",
			Content:   mgo.View(app.View),
		})
		app.AttachWindow(win)
		win.OnClose(func(e *mygo.CloseEvent) {
			if shouldHideToTray(tray != nil, quitting) {
				e.PreventDefault()
				win.Hide()
			}
		})
		tray = createTray(app)
		// 状态轮询在窗口就绪后启动；每秒 2s 一次，退出时由 ctx 取消。
		app.Start(ctx)
	})

	// updater 插件与镜像更新源必须在 App.Run 之前注册：插件会安排启动 10 秒后的
	// 后台检查，晚于 Run 注册会错过首次检查并退回默认源。headless 路径不会走到这里。
	setupUpdater()
	errCh := rt.start(false, mygo.App.Quit)
	runErr := mygo.App.Run()
	cancel()
	if tray != nil {
		tray.Destroy()
	}
	shutdownErr := rt.shutdown(errCh)
	if runErr != nil {
		return fmt.Errorf("desktop app: %w", runErr)
	}
	return shutdownErr
}

// shouldHideToTray 判断关窗应隐藏到托盘而不是退出：只有托盘可用且不是用户主动退出时。
func shouldHideToTray(trayReady, quitting bool) bool {
	return trayReady && !quitting
}

// createTray 创建托盘图标：左键恢复主窗口，右键菜单提供打开/退出；创建失败返回 nil，
// 此时关窗会正常退出，不留下没有入口的隐藏窗口。
func createTray(app *appui.App) *mygo.Tray {
	tr, err := mygo.NewTray(mygo.TrayOptions{
		ID:      "model-proxy-tray",
		Icon:    trayIconPNG(),
		ToolTip: "Model Proxy",
	})
	if err != nil {
		slog.Warn("tray unavailable; closing the window will exit the app", "err", err)
		return nil
	}
	tr.OnClick(func() { app.ShowWindow() })
	wireTrayMenu(tr, runtime.GOOS, func() *mygo.Menu { return buildTrayMenu(app) })
	return tr
}

// trayMenuTarget 是托盘接线用到的最小接口（*mygo.Tray 实现），便于单测。
type trayMenuTarget interface {
	OnRightClick(func()) func()
	SetMenu(*mygo.Menu)
	PopUpMenu()
}

// trayMenuPersistent 报告该平台是否必须常驻 SetMenu：Linux 的托盘菜单由面板直接
// 读取属性，PopUpMenu 是 no-op；Windows/macOS 在右键时一次性弹出。
func trayMenuPersistent(goos string) bool { return goos == "linux" }

func wireTrayMenu(tr trayMenuTarget, goos string, build func() *mygo.Menu) {
	if tr == nil || build == nil {
		return
	}
	if trayMenuPersistent(goos) {
		tr.SetMenu(build())
		return
	}
	tr.OnRightClick(func() {
		tr.SetMenu(build())
		defer tr.SetMenu(nil)
		tr.PopUpMenu()
	})
}

func buildTrayMenu(app *appui.App) *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{ID: "show", Label: "打开主窗口", Click: func(*mygo.MenuItem, *mygo.Window) { app.ShowWindow() }},
		mygo.Separator(),
		{ID: "quit", Label: "退出 Model Proxy", Role: mygo.RoleQuit},
	})
}

// trayIconPNG 生成 32×32 托盘图标：蓝色圆角方块 + 白色网关字形（不依赖资源文件）。
func trayIconPNG() []byte {
	const n = 32
	const r = 7
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	bg := color.RGBA{R: 22, G: 119, B: 255, A: 255}
	fg := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	inside := func(x, y int) bool {
		cx, cy := float64(x)+0.5, float64(y)+0.5
		rf := float64(r)
		switch {
		case cx < rf && cy < rf:
			dx, dy := rf-cx, rf-cy
			return dx*dx+dy*dy <= rf*rf
		case cx > float64(n-r) && cy < rf:
			dx, dy := cx-float64(n-r), rf-cy
			return dx*dx+dy*dy <= rf*rf
		case cx < rf && cy > float64(n-r):
			dx, dy := rf-cx, cy-float64(n-r)
			return dx*dx+dy*dy <= rf*rf
		case cx > float64(n-r) && cy > float64(n-r):
			dx, dy := cx-float64(n-r), cy-float64(n-r)
			return dx*dx+dy*dy <= rf*rf
		}
		return true
	}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if inside(x, y) {
				img.SetRGBA(x, y, bg)
			}
		}
	}
	fill := func(x0, y0, x1, y1 int) {
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				img.SetRGBA(x, y, fg)
			}
		}
	}
	// 白色 M 字形：左右竖线、顶部横线与中间两条斜线。
	fill(7, 9, 11, 24)
	fill(21, 9, 25, 24)
	fill(7, 9, 25, 13)
	for i := 0; i < 7; i++ {
		fill(11+i, 13+i, 14+i, 16+i)
		fill(18+i, 13+i, 21+i, 16+i)
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
