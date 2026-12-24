# 界面与交互设计

桌面端布局参考 **JetBrains Toolbox App**：左侧窄边栏做导航和 Provider 列表，右侧主面板显示当前选中项的详情；留白充足，用卡片、状态点和开关表达状态，不堆叠弹窗。

> 本文已按 [澄清结论](../clarifications.md) 定稿：A3、A4、A5、A24、A25、A27、A30 等结论已体现在交互与状态机中。

## 1. 窗口结构

```
┌──────────────────────┬─────────────────────────────────────────────┐
│ model-proxy          │  WorkBuddy                 [● 已启用] [刷新] │
│ ● 网关运行中 :5678    │  WorkBuddy 国内版 · 已登录 180****0331       │
│                      │ ┌ 概览 ┬ 模型 ┬ 接入 ┬ 设置 ───────────────┐ │
│ ⌂ 概览                │ │                                           │ │
│ ◔ 统计                │ │  状态 / 账号 / 版本   ·   今日 token       │ │
│ ≡ 日志                │ │  OpenAI / Anthropic 入口（可复制）          │ │
│ ───────────────────  │ │  最近请求 / 快捷操作                        │ │
│ PROVIDERS        ＋   │ │                                           │ │
│ ● WorkBuddy      [开] │ └───────────────────────────────────────────┘ │
│ ○ coder          [关] │                                             │
│ ◌ codex          —   │                                             │
│                      │                                             │
│ ───────────────────  │                                             │
│ ⚙ 设置               │                                             │
└──────────────────────┴─────────────────────────────────────────────┘
```

- 左侧栏固定宽度约 240px，可折叠为图标栏。
- 左栏顶部：应用名 + 网关状态（运行中 / 端口占用 / 已停止）与监听地址。
- 主导航：概览、统计、日志、底部的设置。
- Provider 列表：每个已注册的 Kind 一行，显示图标、名称、状态点、当前候选标签与启用开关；v1 仅国内版（唯一候选 `cn`），多候选下拉切换待国际版启用后再实现。
- 右侧顶部栏：当前选中项标题、状态徽标、主操作按钮；下面是内容区。
- 首次启动且未发现任何 Provider 时，右侧显示空状态标题「未发现可用的本地模型来源」+ 主操作「重新扫描」+ 次操作「查看探测位置」，列出已注册 Kind 的探测点供排查。

## 2. Provider 列表与启用/禁用

左栏每个 Provider 一行，右侧一个开关；列表点击进入详情，开关独立操作，不互相触发。

| 状态 | 显示 | 开关 | 说明 |
| --- | --- | --- | --- |
| 未发现 / 未安装 | 灰显，`未安装` | 禁用 | 鼠标悬停提示“未在本机发现，可重新扫描” |
| 仅发现（暂未支持） | 灰显，`接入开发中` | 禁用 | `Plugin.New == nil` |
| 已安装、未启用 | 正常文字，`已禁用` | 可打开 | 对应配置 `enabled: false` |
| 已启用 | 状态点 + 账号/状态摘要 | 可关闭 | 状态来自 `Provider.Status`（就绪 / 未登录 / 降级） |
| `stopping` | 行内转圈 +「正在停止…」 | 临时禁用 | 禁用后 10s 宽限期内 |
| 切换中 | 行内转圈 | 临时禁用 | 启用或停止完成后更新 |

**启用**：

1. 校验 `New != nil` 且（Discovery 找到可用候选 或 用户手填 `authFile` / 设置了 `WORKBUDDY_AUTH_FILE`）；否则开关不可用并给出原因。
2. 写配置 `providers.<id>.enabled = true`，构造并启动 Provider。
3. 成功后该 Provider 的 `/{id}/v1/*` 路由可用；若未登录，状态显示 `needs_login`，请求返回 401，不阻止启用。

**禁用（10s draining 状态机，A27）**：

1. 写配置 `providers.<id>.enabled = false`，禁用瞬间切 `stopping`：立即停止接受该 Provider 的新请求（返回 404 `provider_disabled`），左栏行内 Spinner +「正在停止…」。
2. 进行中的请求从禁用时刻起最多等待 10 秒；10 秒后 cancel 上游并发送该协议的错误事件/错误 chunk，usage 记 `cancelled` / `code=provider_disabled`。后台刷新（目录、登录态）立即停止。
3. 停止完成后落 `disabled`；`stopping` 期间不允许再点启用（开关禁用）。
4. 保留缓存、模型启停配置、别名与历史统计；不删除凭据、不改本机客户端文件；重新启用时直接恢复。
5. 重启应用后，禁用状态保持，数据面路由 handler 仍注册但返回 `provider_disabled`，列表与详情仍可查看；禁用时仍构造 Provider 供 `Status`/`Diagnose` 查询，但不启后台刷新。
6. 启用过程中构造失败时，开关回到关闭状态，并在详情页展示错误。
7. 10s 宽限时长由 `server.shutdownGraceMs` 配置（默认 10000ms）。

**管理接口**（完整清单见 [架构设计](design.md) 与下方第 6 节）：

- `GET /api/providers`：返回每个 Provider 的 `id`、`name`、`description`、`enabled`、`supported`、`installed`、`candidates`、`status`、`stopping`。
- `PATCH /api/providers/{id}`：body `{ "enabled": true | false }`，成功返回最新状态；失败返回明确原因。

## 3. Provider 详情页

右侧顶部显示：图标、名称、状态徽标（已禁用 / 就绪 / 未登录 / 降级 / 正在停止…）、启用开关、刷新、诊断。下方为页签：

- **概览**：登录账号（脱敏）、候选版本、当前状态说明、OpenAI / Anthropic base URL 与「复制」、最近一次请求、快捷操作（刷新登录、测试连通）。
- **模型**：模型表（名称、id、上下文、最大输出、图片/工具/推理能力、来源 live/cache/fallback）、模型启停、别名映射、刷新目录、「发送测试消息」按钮。
- **接入**：该 Provider 的完整接入片段（base URL、`api_key` 占位符 `sk-local`、curl、Claude Code 环境变量、其他 Agent 配置）。
- **设置**：通过可选 `core.Configurable` 通用渲染 provider 配置字段（MVP workbuddy 仅暴露 `authFile`、`electronBin` 两个可编辑字段），当前候选展示（v1 固定 `cn`），诊断信息（凭据路径、格式、Electron 路径等，不含 token），以及该 Provider 的日志筛选入口。

禁用状态下的详情页仍可访问：顶部出现“该 Provider 已禁用，当前仅可查看配置与缓存”的提示条；模型、接入等操作置灰，主按钮变为“启用”。未安装或仅发现的 Provider 显示对应引导文案，不展示可用的启用操作。

**测试连通**（A30）：直调 `Service.Chat` 发送 `messages=[{role:user,content:"ping"}]`、`max_tokens=1`、`stream=false`，使用当前选中的第一个启用模型，超时 15s；**计入 usage，按钮旁明确提示会产生真实上游消耗**。结果展示 HTTP 状态、延迟、实际模型与错误摘要。

## 4. 全局页面

- **概览**：网关状态卡（运行中、地址、端口）、今日指标卡（输入/输出/合计 token、请求数、错误数）、Provider 卡片网格（每个卡片带启用开关与状态摘要）、快速入口。
- **统计**：见 [Token 消耗统计](usage.md)。趋势图用 `ant.ChartPlot` 自绘按日输入/输出双色堆叠柱状图；指标 ≥1000 缩写 K/M/B 保留 1 位小数，Tooltip 显示精确整数值。
- **日志**：实时请求表（时间、provider、模型、输入/输出 token、耗时、状态），首屏 `GET /api/logs?limit=200&...` + SSE `GET /api/logs/stream` 推送；筛选与详情抽屉（展示 `UsageRecord` 全字段 + Counter 口径提示）；点击「跳转到对应 Provider」切到该 Provider 详情页并预置其日志筛选条件。
- **设置**：监听地址与端口、访问令牌、数据目录、消耗记录保留期、调试明细开关、主题（`ui.theme`，默认 `system`）、发现重新扫描、软件更新（当前版本、检查更新、自动检查）、关于；托盘（MVP 已实现关窗隐藏托盘）、开机自启灰显「M4 支持」。
- **发现的应用**：从左栏 `＋` 或设置进入，按 Kind 列出候选与状态，提供「启用 / 重新扫描」；对应 [本地应用发现](discovery.md)。

## 5. 视觉与交互约定

- 组件全部来自 `mygo-antdesign`：Layout、List、Switch、Tag/Badge、Tabs、Table、Descriptions、Statistic、Empty、Tooltip、Drawer、`ant.Message`、Confirm、Spinner 等，不手写另一套控件样式；趋势图用 `ant.ChartPlot` 自绘，反馈提示统一用 `ant.Message`（不再写 Toast 控件）。
- 间距、圆角、字号、配色使用主题 token；主题切换写主配置 `ui.theme`（`light|dark|system`），调用 `ant.Apply` + `win.Update` 重建根视图并立即生效、持久化。
- 状态语义色：绿=就绪，黄=未登录/降级，灰=已禁用/未安装，红=错误。
- 开关采用“提交后更新”：点击后进入切换中，接口成功再更新状态；失败则恢复并弹 `ant.Message`。
- 只有影响面较大的操作才确认（如禁用时有进行中的流、修改监听端口需重启绑定）；普通启停直接生效。
- 空状态保持简洁：说明原因 + 一个主操作（启用 / 重新扫描 / 去登录）。

## 6. 状态同步与反馈

- 配置是唯一事实来源：UI 通过 HTTP 调用 `127.0.0.1:5678/api/*`（后台 goroutine 异步请求 + `win.Update` 回写，主线程绝不同步发 HTTP）；`/api/*` 是桌面 UI 与外部调用共用的唯一控制面。UI 2s 轮询 `/api/state` 刷新运行态状态，日志走 SSE。
- 同一状态在左栏、概览卡片、详情页头部保持同步；禁用后统计与日志仍保留历史数据。
- 修改监听端口需要重新绑定监听并短暂切换地址：界面提示并让用户确认；先 bind 新地址，失败时保留旧端口并展示原因。
- 单实例：重复启动时通过 MyGo `RequestSingleInstanceLock` / `OnSecondInstance` 聚焦已有窗口；5678 被非本应用占用时提示端口占用并退出，不自动改端口。
- 关窗：隐藏到托盘、Gin 继续服务，托盘展示网关状态；托盘菜单提供「打开窗口」与「退出」，退出走统一优雅关闭（停接新请求 → 等最多 10s → cancel 在途流 → 刷盘 usage → 关 HTTP 并释放端口与锁）。

## 7. 验收要点

- 左栏每个可用的 Provider 都能启用/禁用；禁用后 `/{id}/v1/*` 立即返回 404 `provider_disabled`，重新启用后恢复。
- 退出并重启应用后，`enabled` 状态保持。
- 未安装或暂未支持的 Provider 开关不可用，并显示原因。
- 禁用时进行中的请求最多等待 10 秒，期间界面显示「正在停止…」。
- 关窗隐藏托盘、Gin 继续响应 `/healthz`；托盘「退出」释放 5678 端口。
- 新增 Provider 不需要改 UI：`/api/providers` 多一条记录，左栏和详情自动出现。

## 8. 当前落地状态（2026-12-25）

本轮已实现主窗口与设置页的核心增量：

- 左侧固定导航（概览 / 统计 / 日志 / 设置）、网关状态（来自 2s 轮询 `/api/state`）与 Provider 状态列表；
- 概览（网关、今日指标、Provider 卡片）、统计（今日/7 天/30 天，按日/Provider/模型数字表）、日志（最近 200 条与手动刷新）；
- 设置页：网关（监听地址、端口、访问令牌保存/确认清除）、用量（记录开关、调试明细、保留期）、外观（`ui.theme` 的 system/light/dark，写入 `PUT /api/config` 并立即重建界面）、数据目录（只读）、应用更新卡片（`UpdatesCard()`）与关于；
- Provider 只读页：状态/账号/Details、OpenAI 与 Anthropic base URL、Claude Code 环境变量片段与复制；不提供假操作按钮；
- 主题切换、设置页重建时复用 updater 的单次 `OnChange` 订阅；系统外观变化时 `system` 模式重建根视图；
- 关闭主窗口在有托盘时隐藏；托盘左键恢复，菜单提供打开/退出；退出由 `App.Run` 返回后走 Gin 优雅关闭。

尚未实现、后续 M3 增量：Provider 启用/禁用开关与 10s draining 状态机、`/api/providers*` 管理端点（模型表、刷新目录、诊断、测试连通、配置表单）、发现重新扫描、日志 SSE 与调试明细页、趋势图（`ant.ChartPlot` 自绘）、用量 CSV 导出按钮、模型别名/启停编辑。当前 Provider 列表与详情只读，不能把这些目标验收项当作已交付。

验证边界：`internal/ui` 用 `go test` 的 `ui.NewTester` 渲染主窗口/设置页并做导航/主题重建断言；原生窗口的托盘像素与真实鼠标键盘交互未通过桌面控制验证（CUA 对本应用授权超时），见 [软件更新](updates.md) §11 记录。
