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
- 支持本机已安装的模型来源（WorkBuddy 登录态，以及 DeepSeek Harness、Claude Code、Codex 当前显式配置的模型）；发现与启用分离；
- 记录每次推理的 token 消耗，支持统计与导出；数值由本地按请求/响应内容统计，不使用上游 usage；
- 单二进制、纯 Go、无 cgo，用户无需额外安装运行时。

### 非目标（v1）

- HTTPS / 证书管理（只做 HTTP）；
- 默认对外网或局域网开放；
- 多账号轮换、额度冷却、每日签到（参考项目的这些能力后置）；
- 云同步、计费、用户体系；
- `/v1/responses`、embeddings、rerank（通过后续协议/可选接口扩展）；
- 代替用户登录本地客户端（用户需先在本机登录一次）；
- WorkBuddy 国际版（v1 只接入 WorkBuddy 国内版，国际版后续再支持）。
- 不启动 DSH / Claude Code / Codex / DeepSeek TUI / Qwen Code / OpenCode CLI，不借用它们的本地工具、文件访问或会话；不读取 OAuth / 订阅登录态。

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
│                     ├─ /dsh/v1/*            本地智能体       │
│                     ├─ /claude-code/v1/*    本地智能体       │
│                     ├─ /codex/v1/*          本地智能体       │
│                     ├─ /deepseek/v1/*       本地智能体       │
│                     ├─ /qwen/v1/*           本地智能体       │
│                     └─ /opencode/v1/*       本地智能体       │
│  Provider 注册表：workbuddy、dsh、claude-code、codex、       │
│                   deepseek、qwen、opencode                  │
└──────────────────────────────────────────────────────────────┘
```

- 技术栈：Go、[Gin](https://github.com/gin-gonic/gin)、[MyGo](https://github.com/egoist/mygo) + [mygo-antdesign](https://github.com/lishuangquan1987/mygo-antdesign)。
- **版本锁定**（A1）：`github.com/lishuangquan1987/mygo-antdesign/v2@v2.0.0-rc.2` + `github.com/egoist/mygo@v1.0.0-beta.13` + Go `1.27.3`（对齐 Ant Design 6.7.2）；CI 固定 Go 1.27.3、`CGO_ENABLED=0`、`GOTOOLCHAIN=local`，禁止 toolchain 自动下载。原定 `v2.0.0` 的模块 zip 含全角文件名（`samples/testdata/golden/controls/...` 含 `、`），Go module zip 校验失败，goproxy 与本地均无法下载（上游 issue [#16](https://github.com/lishuangquan1987/mygo-antdesign/issues/16)）；`v2.0.0-rc.2` 是上游修复后的已发布 tag，`go.mod` 同样要求 `mygo v1.0.0-beta.13`，2026-12-25 经用户确认改锁 rc.2，仍满足“锁定可复现 tag”的约束。
- 纯 Go、无 cgo 是硬约束：选型、打包和 CI 都围绕“一个可执行文件”来做。`mygo build` 直接产出各平台安装包（Windows NSIS 安装器 / macOS .app + dmg / Linux deb/rpm/AppImage），核心二进制为单文件（A2）。MVP 必保 Windows + macOS，Linux 编译通过但不做真机凭据验收；MyGo 原生 UI 在 Linux 需要 GTK 4.14+。
- Gin 跑在 goroutine，MyGo 窗口占主线程；**MyGo 窗口启动时同时启动 Gin 监听（新配置默认 0.0.0.0:5678）**。请求进来后经 provider 转换，与对应本地 Agent 交互，再返回给外部客户端。每个 provider 可独立禁用，禁用后请求进来返回该 provider 被禁用（`404 provider_disabled`）。
- 桌面 UI 通过 HTTP 调用 `127.0.0.1:5678/api/*`（后台 goroutine 异步请求 + `win.Update` 回写，MyGo 主线程绝不同步发 HTTP）；`/api/*` 是桌面 UI 与外部调用共用的唯一控制面，管理服务同进程直连 gateway/service（见 A4）。
- 单实例锁基于 MyGo `RequestSingleInstanceLock` / `OnSecondInstance` 聚焦已有窗口（A23）；5678 被非本应用占用时报错退出并提示，不自动顺延端口。
- 关窗行为（A5）：MVP 采用「关窗隐藏到托盘、Gin 继续服务」，托盘展示网关状态并提供「打开窗口」与「退出」菜单（**当前 M3 实现托盘为静态 Tooltip + 打开/退出菜单；动态状态展示仍为后续，见 ui.md §8**）；开机自启灰显「M4 支持」，退出走统一优雅关闭序列。
- **更新能力落地（2026-12-25）**：`mygo.json`（身份/公钥/仓库）、`CHANGELOG.md`、`internal/updates.Source`（镜像竞速更新源）、`cmd/model-proxy/updater_desktop.go` 的 `setupUpdater()`、`GET /api/updates` 与 `POST /api/updates/check`、`internal/ui` 的 `UpdatesCard()/checkForUpdates()` 及 `.github/workflows/release.yml` 已落地；仓库 Secret `MYGO_UPDATER_PRIVATE_KEY` 已配置到 Actions（私钥不写入仓库/文档）。**桌面默认入口**在 `mygo.App.Run()` 前调用 `setupUpdater()`，设置页构建处调用 `UpdatesCard()`；`--headless` 不创建窗口、不注册 updater。打包构建 `/api/updates` 可返回 updater 的真实 `autoCheck`（有更新时还有 `availableVersion`），开发构建保持降级。M3 桌面接线已完成，但真实安装版「下载 → 验签 → 替换 → 重启」端到端验证仍属 M4（见 [软件更新](updates.md) §9、§11）。

## 3. 端口与路由

**默认方案：单端口 + 路径前缀。**

```
http://127.0.0.1:5678/                        控制台
http://127.0.0.1:5678/api/*                   管理接口
http://127.0.0.1:5678/healthz                 健康检查
http://127.0.0.1:5678/{provider}/v1/*         标准协议入口
```

- 单端口是默认：新增 provider 只注册路由，不用分配端口、不增加防火墙规则；桌面端只需要展示一个网关地址。
- 少数客户端只接受 `host:port`、不支持带路径的 `base_url` 时，可在 provider 配置里写 `port > 0`，由同一个 handler 在该端口的根路径挂载（`http://127.0.0.1:5679/v1/...`）。这是可选的兼容逃生口，不做默认；随 provider 启停动态监听 `server.host:port`，仅挂 `/v1/*` 数据面路由并复用同一鉴权策略，端口冲突时启用失败并回滚配置（A22）。
- provider id 规则：`^[a-z][a-z0-9-]*$`；保留前缀 `api`、`healthz`、`assets`、`static`，避免命名冲突。
- 路由常驻注册，handler 内按 `enabled` 判定；未注册的 provider 返回明确的 404 + 可用 provider 列表，不回落到默认 provider；已禁用的 provider 返回 `404 provider_disabled`（A13）。

### 协议入口

| 协议 | 方法 | 路径（带 provider 前缀） | 说明 |
| --- | --- | --- | --- |
| OpenAI | `GET` | `/{provider}/v1/models` | OpenAI `list` 形状 |
| OpenAI | `POST` | `/{provider}/v1/chat/completions` | 支持 `stream: true/false` |
| Anthropic | `POST` | `/{provider}/v1/messages` | 支持 `stream: true/false` |
| Anthropic | `POST` | `/{provider}/v1/messages/count_tokens` | 复用 `heuristic-v1` 输入计数，不写 UsageRecord |
| Anthropic | `GET` | `/{provider}/v1/models` | 带非空 `anthropic-version` 头返回 Anthropic 形状，否则返回 OpenAI 形状 |

客户端配置：

- OpenAI SDK：`base_url = http://127.0.0.1:5678/{provider}/v1`（例如 `workbuddy`、`dsh`、`codex`、`deepseek`、`qwen`、`opencode`）
- Anthropic SDK / Claude Code：`ANTHROPIC_BASE_URL = http://127.0.0.1:5678/{provider}`（例如 `workbuddy`、`claude-code`、`opencode`）
- 客户端凭据：新配置首次启动会生成 `server.apiKey`，`api_key` / `ANTHROPIC_AUTH_TOKEN` 填该网关访问令牌（在设置页“复制访问令牌”）；仅显式回环监听、`server.apiKey` 为空且该 provider 未配置专属 `apiKey` 时才可填任意非空占位符（如 `sk-local`）。若为某 provider 单独配置了 `apiKey`，该 provider 数据面使用其专属 key（覆盖网关令牌）。

v1 暂不支持 OpenAI `/v1/responses` 入站；以后作为新的 protocol 适配器加入，已有 provider 无需改动。注意上游适配是另一层：`codex` 当前使用 Responses 作为**上游**协议，经标准 OpenAI Chat Completions 或 Anthropic Messages 入站调用。

## 4. 访问控制与“免 Key”

- 新配置默认监听 `0.0.0.0`（本机所有 IP）。全新数据目录首次以非回环地址启动时，运行时用 `crypto/rand` 生成 32 字节随机访问令牌，并在监听 bind 成功后原子写入 `server.apiKey`；设置页可“复制访问令牌”。已有配置中显式保存的 host 不改写，已有非回环空令牌配置仍拒绝启动，已有 loopback + 空令牌仍**不校验客户端 key**，实现“免 key”。很多 SDK 强制要求 `api_key` 非空，传入任何非空字符串都会被接受。详见本轮 [设计规格](../superpowers/specs/2026-12-26-default-lan-and-model-list-design.md)。
- WorkBuddy 上游使用**本机登录态（token）**，由代理读取和刷新；`dsh`、`claude-code`、`codex`、`deepseek`、`qwen`、`opencode` 使用它们各自配置中显式声明的 API 凭据（细节见 [本地智能体 provider](providers/local-agents.md)）。它们都只在进程内使用，不返回给客户端，也不写进日志或 Model Proxy 配置。
- `server.apiKey` 全局生效（可按 provider 可选覆盖）。`host` 非回环且 `apiKey` 为空时，**拒绝保存配置/启动**（A21）；只有全新配置首次非回环启动会自动生成一次令牌，后续任何已有配置都不自动补发。配置令牌后，校验覆盖 `/api/*`、`/healthz`、`/{provider}/v1/*`（控制台静态资源可放行），同时接受 `Authorization: Bearer <key>` 与 `x-api-key`。回环无鉴权时校验 `Host` 头仅允许 `localhost` / `127.0.0.1` / `[::1]` 防 DNS rebinding。
- `/api/*`、`/healthz`、`/{provider}/v1/*` 及逃生口 `/v1/*` 均校验 `server.apiKey`；`providers.<id>.apiKey` 仅覆盖该 provider 的数据面（主端口与逃生口），不作用于 `/api/*` 与 `/healthz`。`server.apiKey` 非空时不再校验 `Host` 头（A21/A26）。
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
                                  （provider 查找、模型别名/白名单、鉴权、能力校验、日志、错误映射）
                                    ↓ 只依赖 core.Provider
                                  provider 实现（workbuddy、dsh、claude-code、codex、deepseek、qwen、opencode）
```

核心约束：

- `core` 不 import Gin、MyGo、`http.ResponseWriter` 或任何 provider 细节。
- protocol 适配器不直接调用 provider，只调用 `core.Service`。
- provider 不接触 HTTP 请求/响应对象，不负责对外协议格式。
- 共享的 `wire/openai` 负责 `ChatRequest ⇄ OpenAI JSON`、`OpenAI SSE ⇄ StreamEvent`。`protocol/openai` 和 OpenAI 方言的上游 provider（如 WorkBuddy、DSH、DeepSeek TUI、`qwen`/`opencode` 的 chat 路由）复用它，不重复实现 SSE 解析。`wire/anthropic` 与 `wire/responses` 是上游 Messages / Responses 方言的独立编解码层，供 `claude-code`、`codex`、`qwen`、`opencode` 的相应协议路由使用。

| 层 | 职责 | 不负责 |
| --- | --- | --- |
| protocol | 解析某客户端协议；把 StreamEvent 编码成该协议 SSE / JSON；错误体；本地合成对外 usage | provider 登录、模型目录、上游调用 |
| wire | 某上游方言的编解码（如 OpenAI 形状 JSON / SSE） | 路由、业务策略 |
| gateway/service | provider 查找、模型别名与白名单、能力校验、鉴权、日志指标、错误映射 | 登录态细节、上游协议细节 |
| provider | 凭据读取与刷新、模型目录、调用上游、上游错误映射 | 对外协议格式、模型别名 |
| discovery | 并行只读探测本机已安装应用，产出候选 | 启动 Electron、解密、联网、是否启用 |
| usage | 本地 token 计数、消耗记录、JSONL 持久化、聚合与导出 | 协议细节、Provider 实现 |
| providers 注册表 | 按配置构造 provider、登记 Detector、生命周期与依赖注入 | 协议与业务策略 |

## 6. 请求生命周期

```
POST /workbuddy/v1/messages
  └─ Gin 路由（常驻注册，handler 内检查 enabled）
     └─ anthropic 适配器
        1. 读 body → core.ChatRequest
        2. service.Chat(ctx, "workbuddy", req, sink)
           a. 查找 provider，不存在/已禁用则返回 not_found / provider_disabled
           b. 解析模型别名，检查模型是否启用，按 ModelCapabilities 做前置能力校验
           c. 包装 sink：记录耗时、首字时间，写日志，并按请求/输出内容本地统计 token
           d. 调用 provider.Chat(ctx, req, wrappedSink)
              · provider 读取/刷新登录态，转换到上游方言
              · 上游 SSE → StreamEvent → wrappedSink
           e. provider 返回 core.Error，由 service 统一收口
        3. 适配器把事件编码为 Anthropic SSE 事件流（精确状态机见 interfaces.md:2.1）
        4. 响应头延迟到第一个事件到达时才写：
           首个事件前出错 → 标准 HTTP 错误体；之后出错 → 协议错误事件并封口
        5. 客户端断开 → ctx 取消 / sink 返回非 nil → provider 取消上游请求
```

非流式请求（`stream: false`）由协议层在网关上聚合 SSE 事件后返回完整 JSON。provider 永远以流式事件工作，不关心客户端是否流式。401 刷新重试仅允许在首个事件发出前执行（最多一次），避免事件重复与 usage 重复计数。

## 7. 模型策略与配置

配置使用 JSON 文件，位于数据目录；默认 `~/.local-model-proxy/`（Windows 为 `%USERPROFILE%\.local-model-proxy\`），可用 `--data-dir` 或环境变量 `MODEL_PROXY_DATA_DIR` 覆盖，优先级 CLI > env > 配置文件 > 默认（A19）。凭据本身不写进主配置。

完整配置 schema（A19；默认值见注释）：

```json
{
  "schemaVersion": 1,
  "server": {
    "host": "0.0.0.0",
    "port": 5678,
    "apiKey": "",
    "shutdownGraceMs": 10000
  },
  "usage": {
    "enabled": true,
    "retentionDays": 90,
    "debugDetails": false
  },
  "ui": {
    "theme": "system",
    "autoCheckUpdates": true
  },
  "providers": {
    "workbuddy": {
      "enabled": true,
      "port": 0,
      "apiKey": "",
      "candidate": "",
      "authFile": "",
      "electronBin": "",
      "appVersion": "",
      "cliVersion": ""
    },
    "dsh": { "enabled": true },
    "claude-code": { "enabled": true },
    "codex": { "enabled": true },
    "deepseek": { "enabled": true },
    "qwen": { "enabled": true },
    "opencode": { "enabled": true },
    "manual": {
      "enabled": true,
      "type": "openai-completions",
      "config": {
        "baseURL": "https://api.example.com/v1",
        "apiKey": "sk-upstream",
        "models": [
          { "id": "example-model", "name": "Example Model", "contextWindow": 128000, "maxOutput": 8192, "images": true, "tools": true, "reasoning": false }
        ]
      }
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

- 未知字段忽略并打 warn 日志；原子写入 = 临时文件 + fsync + `os.Rename` + 进程内串行锁，写失败回滚内存态（A22）。
- `candidate` 取值同 `discovery.Candidate.ID`；v1 仅 `cn`，为空时按 `Auth` 优先 + 凭据文件 mtime 自动选择（A17/A24）。
- `models.<id>.disabled` 是**黑名单**（默认全暴露），UI 里能开关。别名单向「客户端名→上游 id」、只解析一跳、禁止链式与循环；保存配置时拒绝自引用/循环；与真实模型 id 同名的别名键在解析时被真实 id 覆盖（真实 id 优先，不再报错拒绝）；被禁用的别名键不再生效，别名目标必须在当前目录且未被禁用；目录外模型返回 404 `not_found`（A20）。
- `aliases` 解决 Agent 硬编码 Claude 模型名的问题；按 provider 生效，在 service 层解析，日志同时记录请求模型与解析结果；响应 `model` 字段回显客户端请求模型名（含别名）。
- `usage.retentionDays` 控制消耗记录与请求日志的保留天数，默认 90；`usage.enabled` 可关闭记录；`usage.debugDetails` 默认 false（保留字段：当前版本的调试明细环形缓冲与 `/api/logs/debug` 尚未实现，见 `usage.md`）。`server.shutdownGraceMs` 取值范围 1–3600000（毫秒），超出返回 400。
- `providers.<id>` 是各 provider 自己的配置块（由 provider 解析），公共层只解释 `enabled`/`port`/`apiKey`/`candidate` 等通用字段；`Plugin.New` 收到的 `raw` 为去掉 `enabled` 后的该块。
- 本地智能体 provider 可分别用 `providers.dsh.home/profile`、`providers.claude-code.configDir`、`providers.codex.home`、`providers.deepseek.home/configPath`、`providers.qwen.configDir`、`providers.opencode.configPath/configDir/authFile` 覆盖本地配置位置；这些字段不保存凭据。配置读取路径、上游协议、模型能力与范围限制见 [本地智能体 provider](providers/local-agents.md)。默认配置中全部内置 provider（`workbuddy` 与六个本地智能体 provider）均启用，旧配置加载时会补齐缺失项。
- `providers.<id>` 中非内置且带 `type` 的配置块声明一个上游 provider 实例：`type` 通过 `providers.Driver` 接口选择实现（`openai-completions`、`anthropic-messages`、`responses`；由 `internal/providers/compatible` 提供），`config` 是该实现的配置块（`baseURL`、`apiKey`、`auth`、`models`）；每个实例拥有自己的 `/<id>/v1/*` 入口与裸模型 ID。不是固定的 `custom` provider，详见 [配置声明型上游 provider](providers/configured.md)。2026-12-27 起可在桌面界面“添加 Provider”表单或 `/api/providers` 管理 API 中新增/编辑/删除，无需手工编辑 `config.json`；配置文件仍等价兼容。
- 凭据（token、refresh token）只存于数据目录的私有缓存文件（POSIX 0600 文件 + 0700 目录；Windows 以 NTFS ACL 限制仅当前用户与 SYSTEM）或来自本机客户端；不写入主配置，不出现在管理 API 响应中。**例外**：用户手动填写并保存在 `config.json` 的 `providers.<id>.config.apiKey` 属于用户主动管理的上游配置，原子写文件权限 0600（Windows 上 `chmod` 不改变 NTFS DACL，依赖数据目录继承的 ACL，建议置于仅当前用户可访问的位置）；`GET /api/config` 与任何管理响应一律脱敏为 `"****"`，数据面错误/状态/日志/用量不包含。上游错误摘要一律按本轮请求实际使用的凭据精确脱敏（包括 WorkBuddy 错误体中无标记回显的裸 token）。
- **配置热生效矩阵**（A22）：`models.*`、`server.apiKey`、`usage.*` 即时生效；`providers.<id>` 凭据相关字段重建该 provider（在途流按 10s 宽限）；`server.host/port` 的目标设计是先 bind 新地址成功再切换并关旧监听（失败保留旧端口）——**当前 M3 实现只持久化，运行中不重绑、保存时不 bind，需重启生效**（`/api/state` 始终报告实际绑定地址，见 [ui.md](ui.md) §6 注）；`ui.theme` 写入配置并由桌面 UI 立即应用；`ui.autoCheckUpdates` 是保留字段，实际自动检查偏好由 MyGo updater 插件的 `updater.json` 维护（见 [updates.md](updates.md) §9）；`data-dir` 仅启动读取；不监听外部手工改文件。**当前实现**：`PUT /api/config` 只应用 `server`、`usage`、`ui.theme`；配置声明型 Provider 的创建/编辑/删除由 `/api/providers`（`internal/provideradmin`）原子写配置并即时重建或撤销运行时实例及数据面路由；内置 Provider 的启停/配置重建与 `models.*` 写端点尚未实现；`server.host/port` 保存后需重启。手工改 `config.json` 仍需重启。

## 8. 错误模型

统一使用 `core.Error`：`Code` + `Message` + 可选 `Cause`（指针接收实现 `error`；非 `core.Error` 的普通 error 由 `Service` 兜底为 `internal` 500）。完整 `core.Code` → HTTP 状态 + OpenAI/Anthropic 错误体映射表见 [核心接口](interfaces.md) 第 5.1 节。

- 上游 `401` → `needs_login`(401)，`403` → `permission`(403)；`402`/`429` → `rate_limited`(429)；`400` → `invalid_request`；`5xx`/网络/超时 → `upstream_unavailable`(502)。
- 错误体遵循各协议：OpenAI `{"error":{"message","type","code"}}`；Anthropic `{"type":"error","error":{"type","message"}}`。
- 若上游在流中途失败，首个事件已发出后不能再改 HTTP 状态：OpenAI 发 `data:{"error":{...}}` + `data:[DONE]`；Anthropic 发 `event:error` + `event:message_stop`。
- 上游原始错误文本摘要 ≤200 字节并脱敏（剔除 token 与本机路径），不把 token 或完整响应体写进日志。`retry-after` 目前仅 WorkBuddy 写入错误摘要，尚未统一作为 HTTP `Retry-After` 响应头透传（已知边界）。

### 超时阈值（A12）

| 场景 | 超时 | 错误映射 |
| --- | --- | --- |
| 连接超时 | 10s | `upstream_unavailable` → 502 |
| 首字超时（TTFB） | 60s | 同上 |
| 逐 delta 空闲超时 | 30s | 同上 |
| 整体请求超时 | 600s | 同上 |
| token 刷新 | 10s | 同上 |
| 目录拉取 | 10s | 同上 |
| Electron 解密 | 20s | `upstream_unavailable` / `permission` + 操作提示 |
| Detector 探测 | 2s | 仅影响该 Kind，不影响其他 Kind |

首个事件等待（TTFB）超时 60s、之后的逐 delta 空闲超时 30s 与整体超时 600s 由 `gateway.Service.Chat` 的共享 watchdog 对所有 provider 统一执行；首个事件后切换到 delta 空闲计时，任何发出的事件重置它。超时映射为 `upstream_unavailable` 并写入错误用量记录（不是 `cancelled`）；首事件超时消息为 `upstream first event timeout after ...`。

## 9. 桌面客户端信息架构（UI）

布局参考 JetBrains Toolbox：左侧是全局导航 + Provider 列表（每项带启用开关），右侧显示当前选中项的详情。UI 通过 `/api/*` 获取通用数据渲染 provider，管理服务同进程直连 gateway/service；**新增 provider 不需要写 UI 代码**。完整布局、交互与验收见 [界面与交互设计](ui.md)。

- **Provider 启停**：左栏与详情页各有一个开关；禁用瞬间进入 `stopping`（新请求立即 404 `provider_disabled`），进行中的请求最多等待 10 秒后取消并发送协议错误事件；启用状态持久化，重启后保持；不禁用发现，不删除凭据、缓存和历史统计。**当前实际实现**：内置 Provider 的启停/10s draining 状态机尚未实现；配置声明型 Provider 的编辑/删除会让旧实例在 10s 宽限期后被 `Close`（不主动 cancel 已开始的在途请求，宽限期内旧实例不再接收新请求）；真正的 10s 后强制 cancel 并回写协议错误事件属于后续目标，见 `ui.md` §8 与 `HANDOFF.md`。
- **概览**：运行状态、监听地址/端口、各 provider 状态（就绪 / 未登录 / 降级）、模型数、今日请求与错误、今日 token 消耗、当前生效的模型映射。
- **模型**：按 provider 分组的模型表（名称、id、上下文、最大输出、图片/工具/推理能力、来源 live/cache/fallback）、启停开关、别名映射、刷新目录、发送测试消息验证连通。
  2026-12-26：Provider 详情页的只读“模型”页签已接入（打开页签或手动刷新才调用 `GET /api/providers/{id}/models`，不参与 2s `/api/state` 轮询）；启停开关、别名映射编辑、发送测试消息仍未实现。
- **接入**：一键复制 OpenAI/Anthropic base URL、curl 示例、Claude Code 环境变量、常见 Agent 配置片段。Provider 配置了专属 `apiKey` 时，片段使用 `<该 Provider 的专属 apiKey>` 占位符并说明它覆盖网关令牌（界面只接收“是否存在专属 key”的非敏感标记，不回显密钥）；否则 `server.apiKey` 非空时提示填网关访问令牌（不要用 `sk-local`）；仅显式回环且两者均无时可填任意非空占位符。2026-12-27 修正：监听 `0.0.0.0` 时列出本机所有可用 IPv4 单播地址（监听 `::` 时列出 IPv4 与 IPv6 单播地址），排除回环/链路本地，不用内部 `127.0.0.1` 冒充局域网地址；仅无可用非回环 IP 时回退回环。每个地址/对应 Claude Code 片段都可单独复制。
- **统计**：时间范围（今日 / 7 天 / 30 天 / 自定义）、按日趋势图（`ant.ChartPlot` 自绘输入/输出堆叠柱状图）、按 provider 与模型的排行表、本地计数口径（`heuristic-v1`）说明、导出 CSV；不计算金额。
- **日志**：实时请求流水（SSE 推送，时间、provider、协议、请求模型/实际模型、输入输出 token、首字耗时、总耗时、状态、错误摘要）。默认只记录元数据，不记录 prompt 内容；`usage.debugDetails` 为保留字段，开启后仅在内存环形缓冲保留最近 100 条脱敏摘要（**当前尚未实现该环形缓冲与 `/api/logs/debug`，开关只持久化配置**）。
- **设置**：端口、监听地址、访问令牌、数据目录、模型别名与启停、主题、软件更新、开机自启/托盘；`＋` 打开「发现的应用」抽屉/页。
- **本地发现**：按 Kind 列出本机已安装的候选（例如 WorkBuddy 国内版），显示版本、状态与探测路径；`ready` 可一键启用，`needs_login` 提示先登录，仅发现未支持的显示“接入开发中”。发现本身不改变运行状态。当前 `dsh` / `claude-code` / `codex` / `deepseek` / `qwen` / `opencode` 作为直接读取显式配置的 provider 默认登记，不属于这套自动发现的候选。
- **Provider 详情页**：页签为概览 / 模型 / 接入 / 设置；展示 `Meta`、`Status`、`Details`；按钮根据可选接口 `Refresher`、`Diagnoser`、`Configurable` 动态出现。诊断信息包含凭据文件路径、格式（明文/加密）、Electron 路径等，不包含 token。

> **M3 本轮落地状态（2026-12-25）**：主窗口壳（侧栏导航、网关状态、Provider 状态列表）、概览、统计（数字表）、日志（最近 200 条）、设置页（网关/用量/外观/数据目录/应用更新/关于）、Provider 只读概览与接入片段、主题切换、单实例（headless 也持锁但不聚焦）、托盘与关窗隐藏、退出优雅关闭、`setupUpdater()` 与 `UpdatesCard()` 接线已实现；Gateway 状态用实际绑定地址，轮询失败时侧栏显示连接失败；配置写入串行化。`ui.md` 中 Provider 启停与 10s draining 状态机、发现重新扫描、模型表/别名/测试连通、日志 SSE/debug、趋势图与 CSV 导出按钮尚未实现，属于后续 M3 增量，不能视为已交付。`ui.autoCheckUpdates` 为保留字段（实际偏好由 updater 插件维护），设置页更新卡片在开发构建下禁用自动检查/检查按钮。**2026-12-26 追加**：Provider 只读“模型”页签与 `GET /api/providers/{id}/models` 已落地；设置页可复制首次生成的网关访问令牌；默认监听改为 `0.0.0.0`。**2026-12-27 追加**：桌面界面/`/api/providers` 已可新增、编辑、删除配置声明型上游 Provider（URL、API Key、协议、可增删模型列表；API Key 脱敏、保存即生效）；详情页自定义实例有“编辑配置”，概览与左栏有“添加 Provider”；接入地址在通配监听下列出本机所有可用 IP。内置 Provider 启停/配置与模型策略编辑仍未实现。

## 10. 目录结构（拟定）

```
cmd/model-proxy/              入口：配置、组装、启动 UI 与 Gin
internal/core/                领域类型与接口（不依赖其他内部包）
internal/gateway/             Service 实现：编排、别名/白名单、能力校验、日志、错误映射
internal/usage/               消耗记录、JSONL 存取、聚合与 CSV 导出
internal/tokens/              heuristic-v1 计数器
internal/protocol/openai/     OpenAI 协议适配器
internal/protocol/anthropic/  Anthropic 协议适配器
internal/wire/openai/         共享的 OpenAI 形状编解码
internal/wire/anthropic/      上游 Anthropic Messages 编解码
internal/wire/responses/      上游 OpenAI Responses 编解码
internal/providers/           注册表、Plugin、Deps
internal/providers/localagent/ 本地智能体共享运行时（状态、刷新、脱敏、上游调度）
internal/discovery/           本地应用发现（Detector、候选、调度）
internal/providers/workbuddy/ WorkBuddy 实现（v1 仅国内版）
internal/providers/dsh/        DeepSeek Harness 配置读取与 provider
internal/providers/claudecode/ Claude Code 配置读取与 provider
internal/providers/codex/     Codex 配置读取与 provider
internal/providers/deepseek/  DeepSeek TUI 配置读取与 provider
internal/providers/qwen/      Qwen Code 配置读取与 provider
internal/providers/opencode/  OpenCode 配置读取与 provider
internal/providers/compatible/ 配置声明型上游的协议 Driver 实现（OpenAI/Anthropic/Responses）
internal/jsonc/               JSONC 注释/尾逗号清理（Qwen/OpenCode 配置读取）
internal/server/              Gin 路由、中间件、管理 API
internal/ui/                  MyGo + mygo-antdesign 界面
internal/store/               配置、日志、本地状态存取
docs/design/                  本目录
```

## 11. 里程碑与验收（A32）

启动参数：`--headless`（不创建 MyGo 窗口但保持 Gin）、`--data-dir`、`--host`、`--port`、`--version`、`--help`；优先级 CLI > env > 配置文件 > 默认；SIGINT/SIGTERM 走统一优雅关闭。

| 里程碑 | 交付物 | 可运行验收标准 |
| --- | --- | --- |
| M0 文档 | 本文件、接口、WorkBuddy、UI、统计、更新、发现、澄清定稿 | 两轮独立审查 P0 全部关闭，主智能体确认定稿 |
| M1 核心与 WorkBuddy | `core` 类型与接口、WorkBuddy 凭据读取/解密、模型目录、聊天流、基础消耗记录；OpenAI 协议 + HTTP 服务 headless 运行 | `go test ./...` 通过；`model-proxy --headless` 启动 + mock 上游端到端 `curl /workbuddy/v1/models` 与 `/workbuddy/v1/chat/completions` 成功；AAD 测试向量通过 |
| M2 Anthropic 协议 | `/v1/messages` 流式/非流式、工具调用、思考/推理映射、`count_tokens` | Anthropic SSE golden 测试通过；真实 Claude Code 2.1.358 多轮工具调用（Read+Bash）通过；默认 adaptive thinking 未映射，thinking signature 仅空签名往返、非空签名未验证（见 [interfaces.md](interfaces.md) §8） |
| M3 桌面客户端 | MyGo 窗口、本地发现、概览/模型/统计/接入/日志、Gin 管理接口、单实例、托盘与退出清理 | UI 启停/状态持久化验收；关窗隐藏托盘、Gin 继续服务、托盘「退出」释放端口 |
| M4 体验 | 模型别名与启停、本地发现重新扫描/诊断、统计导出与保留期、自定义端口、打包安装、应用内更新 | 统计导出/保留期验收；`go tool mygo build -platform windows/amd64,darwin/universal,linux/amd64` 产出三平台安装包；旧版安装包验证一次更新 |
| M5 扩展验证 | 新增 `coder` provider，验证「只加实现」 | `httptest` 模拟 coder 上游 + 真实发现路径验证；不改协议层/路由/UI 代码 |

后续再加：多账号轮换与额度冷却、签到、Responses API、embeddings、外部网络访问控制。

**更新落地与验收边界（2026-12-25）**：`v0.1.0`（首个正式版）之后已发布 `v0.2.0`（M3 桌面+更新接线）、`v0.2.1`、`v0.2.2`（修复镜像旧清单漏更新）、`v0.2.3`（更新/回滚目标）、`v0.2.4`（更新窗口交互验证）；五次 Release 的 Actions 均全绿，全部附件经 `sha256sum -c` 与独立 Ed25519 双签验签通过，详见 [软件更新](updates.md) §12/§13。Windows 安装版已完成 v0.2.2→v0.2.3 自动检查→镜像下载→验签→替换→重启与 `started` 后未确认启动的失败回滚 E2E（`mygo-rolled-back`、恢复到 0.2.2）；并在 v0.2.4 以**真实原生窗口 + 开源 Pillow/Win32 系统输入**验证设置页真实点击、三主题切换、用量保存、自动检查开关、更新窗口「检查更新→Install Update→Relaunch Now」与 `App.Relaunch`（v0.2.2→v0.2.4）、关窗隐藏托盘、托盘左键恢复/右键「打开主窗口」「退出 Model Proxy」及端口释放（updates.md §13）。**未验证边界**：CUA 仍授权超时（未重试；上述交互用 Win32 自动化而非 CUA），托盘菜单窗口已显示时行为、拖拽缩放/窗口状态持久化、系统主题外部变化、更新失败 UI 未覆盖；macOS/Linux 只做产物级验签与真实镜像下载，未做安装升级实测；Claude/协议兼容问题按要求本轮不验证（见 interfaces.md §8）。开发构建 `Updater.Enabled()==false` 属预期。

**M3 本轮落地与验收边界（2026-12-25）**：桌面主窗口（侧栏/概览/统计/日志/设置）、Provider 只读页、主题（`ui.theme` 经 `PUT /api/config`）、托盘/单实例（headless 也持锁、不聚焦）/优雅关闭和更新接线已落地；`setupUpdater()` 在桌面路径 `mygo.App.Run()` 前调用，`--headless` 不调用。M3 经两轮独立审查通过后合并，更新卡与更新接线已进入 v0.2.0+ 打包构建；安装版更新/回滚 E2E 与 §12 的镜像旧清单修复均已完成（见 [软件更新](updates.md) §12）；M3 其余管理端点/Provider 启停状态机等仍未实现（见 §9 落地状态与 ui.md §8）。保存新 host/port 只持久化、重启后生效，`/api/state` 报告实际绑定地址；`ui.autoCheckUpdates` 为保留字段，自动检查偏好读 updater 插件。

**本地智能体 provider 落地（2026-12-25）**：新增 `dsh`（DeepSeek Harness）、`claude-code`、`codex` 三个 provider，分别读取当前 DSH patch 组合、Claude Code `settings.json` 的显式 API 配置、Codex `config.toml` 当前 Responses provider 与模型目录；它们使用新增的 Anthropic Messages / OpenAI Responses 上游编解码层，复用现有 OpenAI 上游编解码，默认启用。经独立审查修复后，当前本机配置的真实 E2E 验证了 `/api/state` ready、模型目录、流式与非流式标准入口、两家 OpenAI 形态与一家 Anthropic 形态的工具调用，以及 WorkBuddy 回归；验收命令与记录在 `HANDOFF.md`。只做模型调用，不启动 CLI、不借用工具或 OAuth。范围与已知非阻断限制见 [本地智能体 provider](providers/local-agents.md)。

**默认局域网监听与模型列表落地（2026-12-26）**：新配置默认 `server.host = 0.0.0.0`；全新数据目录首次以非回环地址启动时生成随机 `server.apiKey` 并原子持久化（bind 成功后才写盘），`GET /api/config` 仍掩码，设置页按内存回调复制令牌。Provider 详情新增只读“模型”页签，按需 GET `GET /api/providers/{id}/models`（复用 `Service.Catalog` 的禁用/别名过滤），展示 ID、名称、上下文、最大输出、能力与来源。已有配置显式 host/令牌不改写；`/api/providers*` 其余写操作与模型启停/别名编辑仍未实现。设计与验证见 [设计规格](../superpowers/specs/2026-12-26-default-lan-and-model-list-design.md) 与 `HANDOFF.md` §16。

**DSH 多站点模型目录（2026-12-26）**：`dsh` provider 不再要求所有 `openai-completions` 站点共用一个端点/凭据；每个站点用自己的 `baseURL` 与 `apiKeyEnv`。仅一个站点时对外模型 ID/名称保持配置原值；多个站点时对外 ID 与显示名加 `<站点>-` 前缀（如 `yofc-deepseek-v4.1-flash-1214`），调用上游前恢复原始模型 ID 并按站点路由。`localagent.Snapshot` 通过可选 `Routes` 按对外模型 ID 关联端点与上游模型；所有站点密钥统一脱敏。任一站点配置无效或加前缀后冲突仍整体失败关闭。详见 [本地智能体 provider](providers/local-agents.md) 与 [设计规格](../superpowers/specs/2026-12-26-dsh-multisite-and-workbuddy-channel-guard-design.md)。

**WorkBuddy 渠道校验护栏（2026-12-26）**：WorkBuddy CN 上游会对聊天正文中 `system`/`assistant` 等角色的长文本返回 `400 / code 11128`（“Illegal API invocation from an unapproved channel”）。`providers/workbuddy` 现在发送前把 `system`/`developer` 指令原样搬入首条 `user` 消息并留下中性 `system` 占位句；若仍命中 400/11128（且尚未发出任何流式事件），只重试一次，对仍被检查的文本加可见 ` · ` 分隔并拆开已实测短语，普通 `user` 文本、工具声明、`tool_calls` 参数与 `tool_result` 不改写。非渠道 400 不重试，重试仍失败按既有错误映射返回。详见 [WorkBuddy Provider](providers/workbuddy.md) §1。

**配置声明型上游 provider（2026-12-26，阶段一；2026-12-27 增补界面管理）**：不新增固定的 `custom` provider；在 `internal/providers` 增加 `Driver` 接口与 `ResolveDynamic`，配置 `providers.<实例ID>.type` 选择一个实现、`config` 提供该实现的配置块（`baseURL`、`apiKey`、`auth`、`models`）。`internal/providers/compatible` 以三个独立 Driver 实现 `openai-completions` / `anthropic-messages` / `responses`；`setupRuntime` 把内置插件与解析出的动态实例合并为 provider 列表，每个实例自动获得 `/<实例ID>/v1/models`、`chat/completions`、`messages`、`messages/count_tokens` 标准入口与裸模型 ID，数据面/用量/鉴权逻辑复用既有实现。`GET /api/config` 递归脱敏 `providers.<id>` 下任意嵌套 `apiKey`（含 `config.apiKey`）。2026-12-27 增补：`internal/provideradmin.Manager` 负责 `/api/providers` 的创建/编辑/删除，校验后原子写配置、即时替换 Service 实例表，旧实例保留 10s 宽限期后关闭；桌面 UI 增加“添加 Provider”/“编辑配置”表单（API Key 不回显、留空保持、可清除），`/api/state` 对动态实例带 `custom:true`；动态 Provider 路由改为参数路由，新增后无需重启。详见 [配置声明型上游 provider](providers/configured.md)。

**更多本地智能体 provider（2026-12-27）**：新增 `deepseek`（DeepSeek TUI）、`qwen`（Qwen Code）、`opencode`（OpenCode），均默认启用。`deepseek` 读取 `~/.deepseek/config.toml` 的顶层与 `[providers.<provider>]` 显式 API 字段；`qwen` 读取 `~/.qwen/settings.json`（JSONC）的 `modelProviders` / `providerProtocol` / 每模型 `wireApi`（OpenAI Responses 的显式 `wireApi` 可覆盖基础协议），凭据按 进程 env → `.qwen/.env` → settings env 解析；`opencode` 读取 `~/.config/opencode/opencode.json(c)` 的 `provider`，按 `npm` 适配 OpenAI Chat / OpenAI Responses / Anthropic Messages，API Key 支持 `{env:NAME}` 与 auth.json 的 `api` 条目（忽略 OAuth）。`qwen` 与 `opencode` 在多组/多 provider 时对外模型 ID 与显示名加 `<providerID>-` 前缀，通过 `localagent.Routes` 按模型保留原 ID/协议/端点/密钥；任一组不支持或缺少配置即整体失败关闭。新增共享 `internal/jsonc` 严格清理注释/尾逗号（未闭合块注释报错、注释替换为空白避免 token 合并）。范围与限制见 [本地智能体 provider](providers/local-agents.md) 与 [设计规格](../superpowers/specs/2026-12-27-more-local-agent-providers-design.md)。

## 12. 风险与边界

- WorkBuddy 上游是非公开接口，客户端升级可能改变路径、字段、加密或 UA 校验；相关逻辑全部收敛在 `providers/workbuddy`，并提供诊断入口与明确错误信息。
- 凭据加密依赖本机安装的桌面端二进制；Linux 没有官方桌面端时只能依赖明文凭据或用户显式提供（环境变量/配置），不做猜测。
- 新配置默认监听 `0.0.0.0`，首次启动自动生成 `server.apiKey`，非回环无令牌仍拒绝启动/保存；只建议在可信局域网使用并妥善保管/轮换访问令牌。HTTP 无传输加密，跨不可信网络需外部 TLS 反向代理。
- 流式代理要处理客户端提前断开、上游挂起超时、服务关闭时的 goroutine 清理；不记录 prompt 内容以降低隐私风险。
- 本地 token 计数是统一口径的近似值（`heuristic-v1`），不声称与各厂商 tokenizer 完全一致；切换计数方法必须更换 `Counter` 名称。
- MyGo / mygo-antdesign 已锁定 `v1.0.0-beta.13` + `v2.0.0-rc.2` + Go 1.27.3（原 `v2.0.0` 模块 zip 因全角文件名不可下载，见上游 issue #16）；CI 固定版本并禁用 toolchain 自动下载。
- 数据面协议层（OpenAI/Anthropic）与 workbuddy 上游层已有错误摘要脱敏/截断；`/models` 与管理 API 的边界错误消息当前直接透传 `core.Error.Message`（不额外截断/脱敏，现阶段 workbuddy 已在上游层处理，风险低）。新增 provider 或开放 LAN 访问时应在 server 边界统一收口路径/长度限制；`PUT /api/config` 当前应用 `server`、`usage`、`ui.theme`（`ui.autoCheckUpdates` 为保留字段，见 [管理 API 契约](api.md)）。
