# 架构设计

## 1. 定位

`model-proxy` 是一个运行在用户本机的**反向代理 + 协议转换网关**：

- 客户端（Agent、SDK、Claude Code 等）以为自己在访问一个标准的 OpenAI 或 Anthropic 服务；
- 实际由本机桌面进程接收请求，转换为对应本地应用的上游协议，并使用本机登录态调用上游；
- 桌面窗口提供状态、模型、接入方式与日志的可视化管理。

它不是 HTTP 正向代理：不处理 `HTTP_PROXY` / `CONNECT` 隧道，也不转发任意目标。目标上游由 URL 第一段的 provider 名决定。

### 目标

- 只写一次协议层，所有 provider 共享 OpenAI / Anthropic 两种对外协议；
- 新增本地 Agent 时，只增加一个 provider 实现（以及注册一行），不改路由、协议转换和 UI；
- 对 Agent 免 API Key，登录凭据不出本机；
- 自动发现本机已安装的模型来源（WorkBuddy、coder、codex 等），发现与启用分离；
- 记录每次推理的 token 消耗，支持统计与导出；数值由本地按请求/响应内容统计，不使用上游 usage；
- 单二进制、纯 Go、无 cgo，用户无需额外安装运行时。

### 非目标（v1）

- HTTPS / 证书管理（只做 HTTP）；
- 默认对外网或局域网开放；
- 多账号轮换、额度冷却、每日签到（参考项目的这些能力后置）；
- 云同步、计费、用户体系；
- `/v1/responses`、embeddings、rerank（通过后续协议/可选接口扩展）；
- 代替用户登录本地客户端（用户需先在本机登录一次）。

## 2. 形态与技术栈

单个 Go 二进制同时包含：

```
┌──────────────────── 桌面进程（单二进制）────────────────────┐
│  MyGo 窗口 + mygo-antdesign 控件（主线程，原生 UI）           │
│                     │                                        │
│              共享 service 层（状态 / 配置 / 日志 / 注册表）    │
│                     │                                        │
│  Gin HTTP 服务 :5678 ├─ /api/*              控制面           │
│                     ├─ /workbuddy/v1/*      数据面           │
│                     └─ /coder/v1/*          以后扩展          │
│  Provider 注册表：workbuddy、coder …                         │
└──────────────────────────────────────────────────────────────┘
```

- 技术栈：Go、[Gin](https://github.com/gin-gonic/gin)、[MyGo](https://github.com/egoist/mygo) + [mygo-antdesign](https://github.com/lishuangquan1987/mygo-antdesign)。
- `mygo-antdesign` 当前主线为 v2 预发布（对齐 antd 6.7.2，依赖 MyGo `v1.0.0-beta.14` 与 Go 1.27.3+），**锁定具体版本**，接受其 API 在正式版前的小幅调整。
- 纯 Go、无 cgo 是硬约束：选型、打包和 CI 都围绕“一个可执行文件”来做。
- Gin 跑在 goroutine，MyGo 窗口占主线程；关窗时优雅关闭 HTTP 服务并取消进行中的流式请求。
- 单实例锁 + 端口占用提示；开机自启、托盘不是 MVP 的硬要求，可在后续按平台补。

## 3. 端口与路由

**默认方案：单端口 + 路径前缀。**

```
http://127.0.0.1:5678/                        控制台
http://127.0.0.1:5678/api/*                   管理接口
http://127.0.0.1:5678/healthz                 健康检查
http://127.0.0.1:5678/{provider}/v1/*         标准协议入口
```

- 单端口是默认：新增 provider 只注册路由，不用分配端口、不增加防火墙规则；桌面端只需要展示一个网关地址。
- 少数客户端只接受 `host:port`、不支持带路径的 `base_url` 时，可在 provider 配置里写 `port`，由同一个 handler 在该端口的根路径挂载（`http://127.0.0.1:5679/v1/...`）。这是可选的兼容逃生口，不做默认。
- provider id 规则：`^[a-z][a-z0-9-]*$`；保留前缀 `api`、`healthz`、`assets`、`static`，避免命名冲突。
- 未注册的 provider 返回明确的 404 + 可用 provider 列表，不回落到默认 provider。

### 协议入口

| 协议 | 方法 | 路径（带 provider 前缀） | 说明 |
| --- | --- | --- | --- |
| OpenAI | `GET` | `/{provider}/v1/models` | OpenAI `list` 形状 |
| OpenAI | `POST` | `/{provider}/v1/chat/completions` | 支持 `stream: true/false` |
| Anthropic | `POST` | `/{provider}/v1/messages` | 支持 `stream: true/false` |
| Anthropic | `POST` | `/{provider}/v1/messages/count_tokens` | 估算值 |
| Anthropic | `GET` | `/{provider}/v1/models` | 带 `anthropic-version` 头返回 Anthropic 形状，否则返回 OpenAI 形状 |

客户端配置：

- OpenAI SDK：`base_url = http://127.0.0.1:5678/workbuddy/v1`
- Anthropic SDK / Claude Code：`ANTHROPIC_BASE_URL = http://127.0.0.1:5678/workbuddy`
- `api_key` / `ANTHROPIC_AUTH_TOKEN` 填任意非空占位符，如 `sk-local`。

v1 暂不支持 OpenAI `/v1/responses`；以后作为新的 protocol 适配器加入，已有 provider 无需改动。

## 4. 访问控制与“免 Key”

- 默认只监听 `127.0.0.1`，此时**不校验客户端 key**，实现“免 key”。很多 SDK 强制要求 `api_key` 非空，传入任何非空字符串都会被接受。
- 上游 WorkBuddy 使用的是**本机登录态（token）**，不是 API key；由代理读取和刷新，只在进程内使用，不返回给客户端，也不写进日志。
- 若监听地址改为非回环，应开启访问令牌（`server.apiKey` 或按 provider 配置），或交给防火墙/内网访问控制；不推荐默认暴露。
- “免 key”不等于“免登录”：用户仍需在本机客户端登录一次；代理不会代替完成登录。
- 若需要 HTTPS，由外部反向代理（Nginx / Caddy 等）终止 TLS；本项目只提供 HTTP。

## 5. 分层与依赖

```
客户端
  ↓ HTTP
Gin 路由（薄）
  ├─ 控制面 /api/*            → 管理服务
  └─ 数据面 /{provider}/v1/*  → protocol 适配器（openai / anthropic / ...）
                                   ↓ 只依赖 core.Service
                                 gateway service
                                 （provider 查找、模型别名/白名单、鉴权、日志、错误映射）
                                   ↓ 只依赖 core.Provider
                                 provider 实现（workbuddy、coder …）
```

核心约束：

- `core` 不 import Gin、MyGo、`http.ResponseWriter` 或任何 provider 细节。
- protocol 适配器不直接调用 provider，只调用 `core.Service`。
- provider 不接触 HTTP 请求/响应对象，不负责对外协议格式。
- 共享的 `wire/openai` 负责 `ChatRequest ⇄ OpenAI JSON`、`OpenAI SSE ⇄ StreamEvent`。`protocol/openai` 和 OpenAI 方言的上游 provider（如 WorkBuddy）都复用它，不重复实现 SSE 解析。

| 层 | 职责 | 不负责 |
| --- | --- | --- |
| protocol | 解析某客户端协议；把 StreamEvent 编码成该协议 SSE / JSON；错误体 | provider 登录、模型目录、上游调用 |
| wire | 某上游方言的编解码（如 OpenAI 形状 JSON / SSE） | 路由、业务策略 |
| gateway/service | provider 查找、模型别名与白名单、鉴权、日志指标、错误映射 | 登录态细节、上游协议细节 |
| provider | 凭据读取与刷新、模型目录、调用上游、上游错误映射 | 对外协议格式、模型别名 |
| discovery | 并行只读探测本机已安装应用，产出候选 | 启动 Electron、解密、联网、是否启用 |
| usage | 本地 token 计数、消耗记录、JSONL 持久化、聚合与导出 | 协议细节、Provider 实现 |
| providers 注册表 | 按配置构造 provider、登记 Detector、生命周期与依赖注入 | 协议与业务策略 |

## 6. 请求生命周期

```
POST /workbuddy/v1/messages
 └─ Gin 路由
    └─ anthropic 适配器
       1. 读 body → core.ChatRequest
       2. service.Chat(ctx, "workbuddy", req, sink)
          a. 查找 provider，不存在则返回 not_found
          b. 解析模型别名，检查模型是否启用
          c. 包装 sink：记录耗时、首字时间，写日志，并按请求/输出内容本地统计 token
          d. 调用 provider.Chat(ctx, req, wrappedSink)
             · provider 读取/刷新登录态，转换到上游方言
             · 上游 SSE → StreamEvent → wrappedSink
          e. provider 返回 core.Error，由 service 统一收口
       3. 适配器把事件编码成 Anthropic SSE 事件流
       4. 响应头延迟到第一个事件到达时才写：
          首个事件前出错 → 标准 HTTP 错误体；之后出错 → 协议错误事件并关闭流
       5. 客户端断开 → ctx 取消 → provider 取消上游请求
```

非流式请求（`stream: false`）由协议层在网关上聚合 SSE 事件后返回完整 JSON。provider 永远以流式事件工作，不关心客户端是否流式。

## 7. 模型策略与配置

配置使用 JSON 文件，位于数据目录；默认 `~/.local-model-proxy/`（Windows 为 `%USERPROFILE%\.local-model-proxy\`），可用 `--data-dir` 或环境变量覆盖。凭据本身不写进主配置。

```json
{
  "server": {
    "host": "127.0.0.1",
    "port": 5678,
    "apiKey": ""
  },
  "usage": {
    "enabled": true,
    "retentionDays": 90
  },
  "providers": {
    "workbuddy": {
      "enabled": true,
      "authFile": "",
      "electronBin": ""
    }
  },
  "models": {
    "workbuddy": {
      "disabled": [],
      "aliases": {
        "claude-sonnet-4-5": "hy3"
      }
    }
  }
}
```

- `disabled` 控制对外暴露的模型子集；UI 里能开关。
- `aliases` 解决 Agent 硬编码 Claude 模型名的问题；按 provider 生效，在 service 层解析，日志同时记录请求模型与解析结果。
- `usage.retentionDays` 控制消耗记录与请求日志的保留天数，默认 90；`usage.enabled` 可关闭记录。
- `providers.<id>` 是各 provider 自己的配置块（由 provider 解析），公共层不解释字段。
- 凭据（token、refresh token）只存于数据目录的私有缓存文件（权限 0600）或来自本机客户端；不写入主配置，不出现在管理 API 响应中。
- 配置变更通过管理 API 原子写入并热生效；一般只需重建对应 provider。

## 8. 错误模型

统一使用 `core.Error`：`Code` + `Message` + 可选 `Cause`。协议适配器映射为本协议的 HTTP 状态与响应体：

| core.Code | 对客户端 HTTP | 含义 |
| --- | --- | --- |
| `invalid_request` | 400 | 请求格式/参数错误、模型能力不支持 |
| `unsupported` | 400 / 501 | 该 provider 不支持的特性（如图片、工具调用） |
| `not_found` | 404 | provider 或模型不存在/未暴露 |
| `needs_login` | 401 | 本机客户端未登录或登录失效 |
| `permission` | 403 | 访问被拒绝/需要令牌 |
| `rate_limited` | 429 | 上游额度或限流 |
| `upstream_unavailable` | 502 / 503 / 529 | 上游网络/服务错误、超时 |
| `internal` | 500 | 代理内部错误 |

- 错误体遵循各协议：OpenAI `{"error":{"message","type","code"}}`；Anthropic `{"type":"error","error":{"type","message"}}`。
- 若上游在流中途失败，首个事件已发出后不能再改 HTTP 状态：发送该协议的错误事件/错误 chunk，然后结束流。
- 上游原始错误文本摘要后再映射；不把 token 或完整响应体写进日志。

## 9. 桌面客户端信息架构（UI）

布局参考 JetBrains Toolbox App：左侧是全局导航 + Provider 列表（每项带启用开关），右侧显示当前选中项的详情。UI 只依赖 gateway 的管理服务，按通用数据渲染 provider；**新增 provider 不需要写 UI 代码**。完整布局、交互与验收见 [界面与交互设计](ui.md)。

- **Provider 启停**：左栏与详情页各有一个开关；禁用后路由立即返回 404 `provider_disabled`，进行中的请求最多等待 10 秒后取消；启用状态持久化，重启后保持；不禁用发现，不删除凭据、缓存和历史统计。

- **概览**：运行状态、监听地址/端口、各 provider 状态（就绪 / 未登录 / 降级）、模型数、今日请求与错误、今日 token 消耗、当前生效的模型映射。
- **模型**：按 provider 分组的模型表（名称、id、上下文、最大输出、图片/工具/推理能力、来源 live/cache/fallback）、启停开关、别名映射、刷新目录、发送测试消息验证连通。
- **接入**：一键复制 OpenAI/Anthropic base URL、`api_key` 占位符、curl 示例、Claude Code 环境变量、常见 Agent 配置片段；区分“本机回环”与“已开启局域网访问”的提示。
- **统计**：时间范围（今日 / 7 天 / 30 天 / 自定义）、按日趋势图、按 provider 与模型的排行表、本地计数口径（`Counter`）说明、导出 CSV；不计算金额。
- **日志**：实时请求流水（时间、provider、协议、请求模型/实际模型、输入输出 token、首字耗时、总耗时、状态、错误摘要）。默认只记录元数据，不记录 prompt 内容；可按需开启调试明细。
- **设置**：端口、监听地址、访问令牌、数据目录、模型别名与启停、开机自启/托盘（MVP 后按平台补）。
- **本地发现**：按 Kind 列出本机已安装的候选（WorkBuddy 国内版/国际版、coder、codex 等），显示版本、状态与探测路径；`ready` 可一键启用，`needs_login` 提示先登录，仅发现未支持的显示“接入开发中”。发现本身不改变运行状态。
- **Provider 详情页**：页签为概览 / 模型 / 接入 / 设置；展示 `Meta`、`Status`、`Details`；按钮根据可选接口 `Refresher`、`Diagnoser` 动态出现。诊断信息包含凭据文件路径、格式（明文/加密）、Electron 路径等，不包含 token。

## 10. 目录结构（拟定）

```
cmd/model-proxy/              入口：配置、组装、启动 UI 与 Gin
internal/core/                领域类型与接口（不依赖其他内部包）
internal/gateway/             Service 实现：编排、别名/白名单、日志、错误映射
internal/usage/               消耗记录、JSONL 存取、聚合与 CSV 导出
internal/protocol/openai/     OpenAI 协议适配器
internal/protocol/anthropic/  Anthropic 协议适配器
internal/wire/openai/         共享的 OpenAI 形状编解码
internal/providers/           注册表、Plugin、Deps
internal/discovery/           本地应用发现（Detector、候选、调度）
internal/providers/workbuddy/ WorkBuddy 实现
internal/providers/coder/     以后新增
internal/server/              Gin 路由、中间件、管理 API
internal/ui/                  MyGo + mygo-antdesign 界面
internal/store/               配置、日志、本地状态存取
docs/                         本目录
```

## 11. 里程碑

- **M0 文档**：本文件、接口文档、WorkBuddy 设计（当前）
- **M1 核心与 WorkBuddy**：`core` 类型与接口、WorkBuddy 凭据读取/解密、模型目录、聊天流、基础消耗记录；OpenAI 协议 + HTTP 服务可 headless 运行
- **M2 Anthropic 协议**：`/v1/messages` 流式/非流式、工具调用、思考/推理映射、`count_tokens`
- **M3 桌面客户端**：MyGo 窗口、本地发现、概览/模型/统计/接入/日志、Gin 管理接口、单实例与退出清理
- **M4 体验**：模型别名与启停、本地发现重新扫描/诊断、统计导出与保留期、自定义端口、打包安装、应用内更新
- **M5 扩展验证**：新增 `coder` provider，验证“只加实现”

后续再加：多账号轮换与额度冷却、签到、Responses API、embeddings、外部网络访问控制。

## 12. 风险与边界

- WorkBuddy 上游是非公开接口，客户端升级可能改变路径、字段、加密或 UA 校验；相关逻辑全部收敛在 `providers/workbuddy`，并提供诊断入口与明确错误信息。
- 凭据加密依赖本机安装的桌面端二进制；Linux 没有官方桌面端时只能依赖明文凭据或用户显式提供（环境变量/配置），不做猜测。
- HTTP 只适合回环；开放到非回环必须由用户显式开启访问控制。
- 流式代理要处理客户端提前断开、上游挂起超时、服务关闭时的 goroutine 清理；不记录 prompt 内容以降低隐私风险。
- 本地 token 计数是统一口径的近似值（`heuristic-v1`），不声称与各厂商 tokenizer 完全一致；切换计数方法必须更换 `Counter` 名称。
- MyGo / mygo-antdesign 均为预发布版本，跨平台行为随版本变化，需要锁版本并在 CI 固定。
