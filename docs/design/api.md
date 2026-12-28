# 管理 API 契约

本文是 [架构设计](design.md) 第 3/4 节与 [界面与交互设计](ui.md) 的控制面契约定稿（A26）。MyGo 窗口启动时同时启动 Gin 监听 5678，桌面 UI 与外部调用共用 `/api/*` 作为唯一控制面（后台 goroutine 异步请求 + `win.Update` 回写，主线程绝不同步发 HTTP）；管理服务同进程直连 gateway/service。

## 1. 通用约定

- 前缀 `/api`，JSON 请求与响应，UTF-8。
- 统一错误体：`{"error":{"code":"...","message":"..."}}`，`code` 对齐 `core.ErrorCode`（见 [核心接口](interfaces.md) 第 5.1 节）；HTTP 状态码与 `core.Code` 映射一致。管理 API 的所有 500 `internal` 响应（非 `core.Error`、`CodeInternal` 或表外错误码）对外统一返回固定文案 `internal server error`，不把本机路径等底层细节回显给客户端。
- 鉴权：`server.apiKey` 非空时，`/api/*`、`/healthz`、`/{provider}/v1/*` 及逃生口 `/v1/*` 均校验 `Authorization: Bearer <key>` 或 `x-api-key`；`server.apiKey` 非空时不再校验 `Host` 头。`providers.<id>.apiKey` 仅覆盖该 provider 的数据面，不作用于 `/api/*` 与 `/healthz`。`server.apiKey` 为空且仅监听回环时免鉴权，但校验 `Host` 头仅允许 `localhost` / `127.0.0.1` / `[::1]` 防 DNS rebinding；无 `Origin` 或 `Origin` 与回环 `Host:port` 同源才通过，跨站 Origin 返回 403。非回环且 `server.apiKey` 为空时拒绝保存配置/启动。新配置默认 `server.host = 0.0.0.0`；全新 `config.json` 首次以非回环地址启动时会自动生成随机 `server.apiKey`（bind 成功后原子保存，随后每次启动复用）；已有显式配置不改写、已有非回环空令牌配置不自动补发。
- 鉴权先于请求体限制；尾斜杠不再做 301 自动重定向（避免受保护路径绕过鉴权中间件）。`server.shutdownGraceMs` 合法范围为 1–3600000ms。
- `apiKey` 响应固定脱敏为 `"****"`（未设置返回 `""`）；`providers.<id>` 内任意嵌套对象/数组中的 `apiKey`（包括配置声明型实例的 `config.apiKey`）同样脱敏，空字符串保持 `""`、缺省保持缺省，真实值不回显。脱敏按 JSON token 流处理，重复的 `apiKey` 键和大小写变体都会逐个遮盖。PUT 中字段缺省、`""` 或 `"****"` 均表示不改（整份配置回写安全），`"__clear__"` 表示清空。`server.host` 只接受单个主机名或 IP（不能带端口、协议、路径、空白），`server.apiKey` 非空值不能含空白或控制字符；桌面设置页使用同一约束，且不接受 `__clear__`/`****` 作为新令牌。
- 配置写入统一原子落盘：临时文件 + fsync + `os.Rename` + 进程内串行锁。

## 2. 端点清单

| 方法 | 路径 | 请求 | 响应说明 |
| --- | --- | --- | --- |
| GET | `/api/state` | — | `StateView`（UI 2s 轮询） |
| GET | `/api/config` | — | 主配置（`apiKey` 脱敏） |
| PUT | `/api/config` | 主配置 JSON（部分字段） | 按当前热生效矩阵应用并返回最新配置。当前实现应用 `server`、`usage` 与 `ui.theme`：`server.host/port` 只校验并原子持久化，运行中不重绑监听、保存时不尝试 bind，需重启生效；`/api/state` 的 `gateway.host/port` 始终报告当前实际绑定地址。`usage.retentionDays` 写入 Store 内存值，下一次 Reload/跨日维护生效；`ui.theme` 仅接受 `system|light|dark`，非法值 400 且不改配置。`ui.autoCheckUpdates` 是保留字段（PUT 忽略；实际自动检查偏好由 MyGo updater 插件的 `updater.json` 管理，见 [软件更新](updates.md) §9）；`providers`/`models` 由各自管理端点负责（已实现只读模型列表与配置声明型实例的 `/api/providers` 新增/编辑/删除/`definition`；内置 Provider 启停、模型刷新/别名写等其余端点仍未实现），本端点静默忽略并返回当前实际值，不会把脱敏的 `"****"` 写回真实 key |
| GET | `/api/providers` | — | `[]ProviderView` |
| POST | `/api/providers` | `{"id","type","enabled","config":{baseURL,apiKey,auth,models}}` | **2026-12-27 已实现**：新增配置声明型 Provider（`type` 为 `openai-completions`/`anthropic-messages`/`responses`）；完整校验后原子写配置并即时替换运行时实例，201 `{"id":"..."}`；非法定义 400 `invalid_request` |
| GET | `/api/providers/{id}/definition` | — | **2026-12-27 已实现**：仅配置声明型实例；返回 `{id,type,enabled,config,hasApiKey}`，`config.apiKey` 非空固定 `"****"`；内置/不存在分别 400 `unsupported`/404 |
| PUT | `/api/providers/{id}` | 同 POST（路径 ID 为准，不可改名） | **2026-12-27 已实现**：API Key 留空/`""`/`"****"` 保留原值，`"__clear__"` 清空；验证并立刻重建实例，200 `{"id":"..."}` |
| DELETE | `/api/providers/{id}` | — | **2026-12-27 已实现**：删除配置声明型实例与 `models.<id>` 策略，立即撤销路由，200 `{"id":"...","deleted":true}`；内置保护 400 `unsupported` |
| PATCH | `/api/providers/{id}` | `{"enabled":bool}` | 最新 `ProviderView`；禁用走 10s draining，先返回 `stopping:true` |
| GET | `/api/providers/{id}/models` | — | 已实现（只读）；调用 `Service.Catalog` 返回当前可见目录（已应用禁用/别名过滤）、禁用/别名策略、来源与读取时间；未知 provider 走既有 404；受鉴权中间件保护 |
| PATCH | `/api/providers/{id}/models` | `{"disabled":[...],"aliases":{...}}` | 校验别名循环/冲突后原子写入并即时生效，返回最新 `ProviderModelsView` |
| POST | `/api/providers/{id}/refresh` | — | 调 `core.Refresher`，超时 15s、防重入；返回最新 `ProviderView` |
| POST | `/api/providers/{id}/diagnose` | — | 调 `core.Diagnoser`，返回 `{"details":[core.Detail]}`（不含 token） |
| POST | `/api/providers/{id}/test` | — | 测试连通；返回 `TestResultView`；计入 usage |
| GET | `/api/providers/{id}/config` | — | `{"fields":[core.ConfigField],"values":{...}}` |
| PATCH | `/api/providers/{id}/config` | provider 配置字段 JSON（仅 `Readonly=false`） | 调 `core.Configurable.SetConfig()`，原子落盘并重建 provider（10s 宽限），返回最新配置视图 |
| POST | `/api/discovery/scan` | — | 重新并行扫描（每个 Detector 2s 超时），返回 `[]ProviderView` |
| GET | `/api/logs` | `limit=200&offset=0&provider=&status=&protocol=&model=`（缺省/非法 limit 回落 200，超过 1000 收敛为 1000；offset 缺省/非法/负数按 0） | `{"items":[UsageRecord],"total":int}`（total 为过滤后、分页前总数，与 items 同一快照） |
| GET | `/api/logs/stream` | 同上筛选参数 | SSE `event: log` + `data: <UsageRecord JSON>` 实时推送新日志行（HTTP，非 WebSocket） |
| GET | `/api/logs/debug` | — | `{"items":[...]}`，读取 `usage.debugDetails` 内存环形缓冲（最近 100 条脱敏摘要，不落盘） |
| GET | `/api/usage` | `range=today\|7d\|30d&from=&to=&groupBy=day\|provider\|model\|protocol\|counter` | `UsageSummaryView`（见 [Token 消耗统计](usage.md) 第 5 节） |
| POST | `/api/usage/reload` | — | 重新加载保留期内 JSONL 到内存聚合 |
| GET | `/api/usage/export` | `from=&to=&groupBy=` | 无 `groupBy` 导出明细 CSV，有则导出聚合 CSV |
| GET | `/api/updates` | — | `UpdatesView`（M4 启用） |
| POST | `/api/updates/check` | — | 触发一次更新检查，返回 `UpdatesView`（M4 启用） |
| GET | `/healthz` | — | `200 {"status":"ok","version":"<semver>","time":"<RFC3339>"}`，仅进程存活即 200，鉴权策略同上 |

2026-12-27 实现注记：`/api/state` 的 Provider 项对配置声明型实例多一个 `"custom":true` 标记（内置实例省略）；
配置了专属数据面 `providers.<id>.apiKey` 的实例另带 `"hasRouteAPIKey":true`（只回传布尔标记，不含密钥；
不含 `config.apiKey`，那是上游凭据）。两个字段随每次轮询反映当前配置，界面接入片段据此选择占位符。
数据面与管理模型路由改为 `/:provider/v1/*`、`/api/providers/:id/models` 动态参数路由，但会先按已注册
Provider 列表检查，未知 ID 仍返回与 `NoRoute` 相同的 404 `unknown route`（`providers` 列出当前可用 ID）。
`POST /api/providers` 与 `PUT /api/providers/{id}` 请求体上限 1 MiB，超限返回 413 `invalid_request`
（与 `/api/config` 一致）；管理 API 始终使用网关令牌，不能用新建 Provider 的上游 `config.apiKey` 代替。
保存或删除自定义实例后，旧运行时实例退出路由表并保留 10s 宽限期再关闭，以便在途请求完成。
`/api/config` 的 provider 写语义没有改变；配置声明型实例的界面化修改走上述 `/api/providers` 端点。
`GET /api/providers` 等表中其余未标“已实现”的端点仍未实现；当前 Provider 列表由 `/api/state` 提供。

## 3. 主要数据结构

```go
type StateView struct {
	Gateway struct {
		Running bool   `json:"running"`
		Host    string `json:"host"`
		Port    int    `json:"port"`
		State   string `json:"state"` // running | port_conflict | stopped
	} `json:"gateway"`
	Providers []ProviderView `json:"providers"`
	Today     TodayMetrics   `json:"today"`
}

type TodayMetrics struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
	TotalTokens  int `json:"totalTokens"`
	Requests     int `json:"requests"`
	Errors       int `json:"errors"`
	Counter      string `json:"counter"` // heuristic-v1
}

type ProviderView struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Enabled     bool                  `json:"enabled"`
	Supported   bool                  `json:"supported"`   // Plugin.New != nil
	Installed   bool                  `json:"installed"`   // 有 Discovery 候选或手填 authFile / WORKBUDDY_AUTH_FILE
	Candidate   string                `json:"candidate"`   // v1 恒为 cn
	Candidates  []discovery.Candidate `json:"candidates"`  // 含 Paths，不含 token
	Status      core.Status           `json:"status"`
	Stopping    bool                  `json:"stopping"`
	Custom      bool                  `json:"custom,omitempty"`       // 配置声明型 Provider（可从界面编辑/删除）
	HasRouteAPIKey bool               `json:"hasRouteAPIKey,omitempty"` // 非敏感标记：已配置专属数据面 apiKey
}

type ProviderModelsView struct {
	Models    []ProviderModel   `json:"models"`
	Disabled  []string          `json:"disabled"`
	Aliases   map[string]string `json:"aliases"`
	Source    core.Source       `json:"source"` // live | cache | fallback
	FetchedAt time.Time         `json:"fetchedAt"`
}

type ProviderModel struct {
	ID            string                      `json:"id"`
	Name          string                      `json:"name"`
	ContextWindow int                         `json:"contextWindow"`
	MaxOutput     int                         `json:"maxOutput"`
	Capabilities  ProviderModelCapabilities   `json:"capabilities"`
}

type ProviderModelCapabilities struct {
	Images    bool     `json:"images"`
	Tools     bool     `json:"tools"`
	Reasoning bool     `json:"reasoning"`
	Efforts   []string `json:"efforts"`
}

type TestResultView struct {
	HTTPStatus   int    `json:"httpStatus"`
	DurationMs   int    `json:"durationMs"`
	Model        string `json:"model"`
	ErrorSummary string `json:"errorSummary,omitempty"`
}

type UsageAggregate struct {
	Requests     int     `json:"requests"`
	Errors       int     `json:"errors"`
	Cancelled    int     `json:"cancelled"`
	InputTokens  int     `json:"inputTokens"`
	OutputTokens int     `json:"outputTokens"`
	TotalTokens  int     `json:"totalTokens"`
	AvgDurationMs   float64 `json:"avgDurationMs"`
	AvgFirstTokenMs float64 `json:"avgFirstTokenMs"`
}

type UsageSummaryView struct {
	Total      UsageAggregate   `json:"total"`
	ByDay      []UsageBucket    `json:"byDay"`
	ByProvider []UsageBucket    `json:"byProvider"`
	ByModel    []UsageBucket    `json:"byModel"`
	ByProtocol []UsageBucket    `json:"byProtocol"`
	Items      []UsageBucket    `json:"items"` // groupBy 决定分组维度，未出现的维度列输出 "*"
}

type UsageBucket struct {
	Date     string `json:"date"`     // 本地日期 YYYY-MM-DD，未按 day 分组时为 "*"
	Provider string `json:"provider"` // 未按 provider 分组时为 "*"
	Model    string `json:"model"`
	Protocol string `json:"protocol"`
	Counter  string `json:"counter"`
	UsageAggregate
}

type UpdatesView struct {
	CurrentVersion  string `json:"currentVersion"`
	AvailableVersion string `json:"availableVersion,omitempty"`
	AutoCheck       bool   `json:"autoCheck"`
}
```

- `Status` 原样返回 `core.Status`；UI 状态映射：已启用项以 `Provider.Status` 为准，未启用项以 Discovery `AuthState` 为准，`AuthUnknown` → `degraded`。
- `GET /api/state` 的 `gateway.host/port` 是进程实际绑定的监听地址；`PUT /api/config` 新保存的 host/port 到重启后才出现在这里（设置页同时提示需重启生效）。
- 状态刷新频率：UI 每 2s 轮询 `GET /api/state`；Provider `Status` 只读进程内缓存（100ms 预算），401 事件立即更新内存状态；模型目录缓存 TTL 见 [WorkBuddy Provider](providers/workbuddy.md)。
- Provider 模型列表只在打开详情“模型”页签或点击“刷新模型”时调用 `GET /api/providers/{id}/models`，不参与 2s `/api/state` 轮询；空目录是 200 且 `models`/`disabled` 为 `[]`、`aliases` 为 `{}`。
