# M3 桌面主窗口 / 设置页 / 应用内更新接线（简短实施计划）

> 依据：`docs/design/ui.md`、`docs/design/design.md` §2/§9/§11、`docs/design/api.md`、`docs/design/updates.md` §9–§10、`HANDOFF.md` §10.1。M3 此前没有单独计划；本文件只覆盖本轮“桌面主窗口 + 设置页 + 更新接线”增量，不把 `ui.md` 的后续 M3 管理能力假装成已完成。

## 目标

1. 桌面默认启动 MyGo 原生窗口与主界面（左侧导航 + 主面板），`--headless` 保持纯 Gin 行为，不创建窗口、不注册 updater。
2. 设置页落地：网关监听地址/端口、访问令牌、数据目录（只读）、用量保留期/开关/调试明细、主题（system/light/dark）、应用更新卡片（当前版本/可用版本/自动检查/检查更新）、关于。
3. 更新接线：桌面路径在 `mygo.App.Run()` 前调用 `setupUpdater()`；设置页构建处调用 `UpdatesCard()`；打包构建 `/api/updates` 返回真实 `availableVersion`/`autoCheck`，开发构建仍降级。
4. 主题切换与设置页重建不累积 updater 订阅（沿用并测试 `updatesState` 的 once + 包级信号）。
5. 关闭主窗口隐藏到托盘、托盘可恢复/退出、重复启动聚焦已有实例；退出后 `App.Run` 返回再走 Gin 优雅关闭。

## 本轮范围边界

- 纳入：主窗口壳（品牌/网关状态/导航/Provider 列表）、概览、统计（数字表，不画趋势图）、日志（最近 200 条刷新）、设置、Provider 只读概览/接入信息、主题切换、托盘与单实例。
- 不纳入（需单独实现，文档与最终报告如实标注）：`GET/PATCH /api/providers*` 全量管理端点、启用/禁用 10s draining 状态机、发现重新扫描、模型表/别名编辑/发送测试消息、Provider 配置表单、`/api/logs/stream`、`/api/logs/debug`、用量 CSV 按钮与趋势图。主窗口只消费现有 `/api/state`、`/api/config`、`/api/usage`、`/api/logs` 控制面。
- 不新增任何资源文件/字体/JS 前端；UI 全部用 mygo-antdesign v2.0.0-rc.2（锁不变）。

## 文件与职责

| 文件 | 职责 |
| --- | --- |
| `cmd/model-proxy/main.go` | 参数解析 + 公共运行时装配（config/listener/provider/usage/router/http server）+ headless 主循环；`run()` 在 `--headless` 与桌面之间分派 |
| `cmd/model-proxy/desktop.go`（新，`!js`） | 窗口、托盘、关闭隐藏/退出、在 `App.Run()` 前 `setupUpdater()`、Run 返回后的优雅关闭；单实例锁由 `run()` 统一获取（覆盖 headless 与桌面；headless 持锁不聚焦） |
| `cmd/model-proxy/desktop_test.go`（新） | 桌面辅助纯函数（如 API 基址、关闭/隐藏决策）与 updater 注册标记测试（不启动真实事件循环） |
| `internal/server/server.go` + `server_test.go` | `PUT /api/config` 增加 `ui.theme` 校验；`ui.autoCheckUpdates` 保留但不经 PUT 应用；`/api/state` 报告实际绑定地址（`NewRouterWithAddress`） |
| `internal/ui/app.go`（新） | `App` 状态、HTTP 轮询（2s `/api/state`）、页面导航、根视图、主题应用与系统主题监听（只订阅一次）、`AttachWindow/ShowWindow` |
| `internal/ui/client.go`（新） | 控制面 HTTP 客户端：base URL + 运行时读 `server.apiKey` 的 Bearer；JSON 请求/错误体解析 |
| `internal/ui/shell.go`（新） | 侧栏 + 内容区布局；网关状态、导航（概览/统计/日志/设置）、Provider 列表（只读） |
| `internal/ui/pages.go`（新） | 概览、统计、日志、Provider 只读详情（概览 + 接入片段与复制） |
| `internal/ui/settings.go`（新） | 设置页各卡片与保存动作；在构建处调用 `UpdatesCard()` |
| `internal/ui/*_test.go`（新） | 纯函数/状态测试：API 基址、错误体、订阅 once、设置 patch 构造、格式化等；不做真实事件循环 |
| `docs/design/design.md` / `ui.md` / `api.md` / `updates.md` | 同步 M3 本轮落地与未纳入边界、`ui.theme` 通过 PUT `/api/config` 生效、host/port 只持久化重启生效、autoCheckUpdates 为保留字段 |
| `docs/superpowers/plans/2026-12-25-model-proxy-m3-desktop.md` | 本计划 |

## 任务 1：`PUT /api/config` 的 `ui` 字段

- `uiPatch{Theme *string}` 只应用主题；`theme` 仅允许 `system|light|dark`，非法返回 400 `invalid_request` 且不改内存/磁盘。
- `ui.autoCheckUpdates` 是保留字段：PUT 静默忽略（不改写/不生效）；实际自动检查偏好由 updater 插件 `updater.json` 管理，设置页开关/更新窗口读写插件状态，`/api/updates.autoCheck` 取插件值。开发构建 `UpdatesCard` 禁用自动检查/检查按钮。
- 测试：合法部分更新、非法 theme 拒绝且回滚、未提供字段保持原值。

## 任务 2：桌面入口与更新注册

- 公共装配保持现有顺序：load config → CLI 校验/覆盖 → bind → usage → providers → service → router → http.Server；端口/非回环校验失败时仍不写 config（保留现有测试）。
- 单实例：在 `run()` 参数/版本处理后、分派前统一 `RequestSingleInstanceLock()`（失败直接返回，已有实例接管；headless 也持锁但不聚焦）；`OnSecondInstance`/托盘点击/`OnActivate` 恢复并聚焦主窗口（仅桌面）。测试用可替换钩子避免同进程多测试互相拒绝。
- 窗口：`Width 1240, Height 820, MinWidth 1000, MinHeight 680`，`Content: mgo.View(app.View)`，`StateKey: "main"`。
- 托盘：`mygo.NewTray`（程序内生成小 PNG 图标），左键显示窗口；右键菜单“打开主窗口/退出”；Linux 持久菜单，其余平台 PopUpMenu；托盘失败时关闭窗口直接退出（不把窗口藏成无入口）。
- 关窗：`OnClose` 在托盘可用且 `!quitting` 时 `PreventDefault` + `Hide`；`OnBeforeQuit` 置 `quitting`。
- 启动顺序：窗口与 Gin 就绪后 `setupUpdater()` → `mygo.App.Run()`；仅在桌面路径调用，headless 不调用。
- 退出：`App.Run` 返回后执行现有优雅关闭（当前 graceful 值、`srv.Shutdown`、等 Serve goroutine、`closeProviders`）；Serve 意外失败时 `mygo.App.Quit()` 让 Run 返回并把错误上抛。
- 单测覆盖辅助函数；真实窗口冒烟用安装版/构建版手工+CUA 验证。

## 任务 3：UI 主窗口与设置页

- `App` 持有页/Provider 选择信号、状态/用量/日志/配置信号与展示错误；后台 fetch 完成后经窗口 `Update` 回写（主线程以外不改视图状态）。
- 主题：初始取传入的 `gateway.Config.UI.Theme`；`system` 用 `mygo.Theme.IsDark()`，用 `mygo.Theme.OnUpdated` 监听系统外观，`themeRev` 触发根重建；用户切换调用 PUT `/api/config`，成功后立即 `ant.Apply` + 重建并持久化到 `ui.theme`。系统主题监听只在 App 生命周期注册一次。
- 设置页：
  - 网关卡：host、port、token（PasswordInput，空=不改；已有脱敏只显示“已设置”；“保存”发 `server` patch；“清除令牌”走确认后发 `__clear__`；提示 host/port 重启生效，token 立即生效且客户端自动改用新凭据）。
  - 用量卡：enabled / retentionDays / debugDetails 逐字段保存；说明 retention 下次 Reload/跨日生效。
  - 外观卡：Segmented 系统/浅色/深色。
  - 数据目录卡：只读展示 CLI/env 解析后的目录。
  - 应用更新卡：直接调用 `UpdatesCard()`（不复制其实现）。
  - 关于卡：版本（`mygo.App.Version()` 优先，空则 `server.Version`）、项目链接、数据口径说明。
- 概览：网关状态、今日指标（请求/错误/token/计数口径）、Provider 卡片（启用与状态徽标）。
- 统计：今日/7 天/30 天切换，合计与按日/按 Provider/按模型表格（`/api/usage`）。
- 日志：最近 200 条表格（时间/provider/模型/协议/token/耗时/状态/错误摘要），手动刷新；不落 prompt。
- Provider 只读页：状态/账号/消息/Details、OpenAI 与 Anthropic base URL、Claude Code 环境变量片段、复制按钮；无启停/模型编辑按钮（避免假操作）。
- 空/错误状态用 `ant.Alert`、`ant.Empty`；反馈用 `ant.Message`；所有控件来自 antdesign，不手写样式替代组件。

## 验证

- `gofmt -l .`（Windows Go 1.27.3 gofmt）无输出；`go vet ./...`；`go test ./... -count=1 -timeout 10m` 全通过（workbuddy 慢属正常）。
- `go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.13 vet .`、`mygo build` 成功（Windows 安装包）；安装版启动窗口，CUA 截图核对布局/导航/设置/主题切换；关闭到托盘、托盘打开、托盘退出释放端口。
- 开发构建（`go run`）`/api/updates`（等价逻辑或实际 headless）仍降级；打包构建 `/api/updates` 返回 `availableVersion`/`autoCheck`。
- 独立审查：全新无上下文子智能体审 diff + 设计；逐项核实修复后复测。
- 提交并推送 `feat/m3-desktop`；全量测试通过后 fast-forward 合入 `main`。

## 后续（不属于本轮）

M4 发布/安装版更新 E2E 需先有含本 M3 接线的安装包；Claude Code 真实多轮工具调用 E2E；M3 剩余管理端点/启停状态机等按 `ui.md` 另立小计划。
