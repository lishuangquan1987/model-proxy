# WorkBuddy Provider

`workbuddy` 是第一个 provider：把本机 WorkBuddy 桌面端已登录账号的模型，接入 `model-proxy`。对 Agent 免 API Key，但要求用户已在本机 WorkBuddy 桌面端登录。

以下上游事实来自参考项目 [ddGuo/dsh-workbuddy-switcher](https://github.com/ddGuo/dsh-workbuddy-switcher)（MIT）的实测实现，属于非官方接口，可能随 WorkBuddy 客户端升级而变化。

## 1. 上游事实

### 区域与地址

| 区域 | 聊天 / 模型目录基址 |
| --- | --- |
| CN（国内版） | `https://copilot.tencent.com` |
| Global（WorkBuddy AI） | `https://www.workbuddy.ai` |

| 用途 | 方法与路径 |
| --- | --- |
| 聊天（SSE） | `POST /v2/chat/completions` |
| 模型目录 | `GET /v3/config` |
| 刷新令牌 | `POST /v2/plugin/auth/token/refresh` |

区域由登录凭据里的 `domain` 判定：空或非 `workbuddy.ai` 视为 CN；`workbuddy.ai` 及其子域视为 Global。凭据文件名也区分区域。

### 登录凭据位置

按平台探测，取最近修改且存在的一份（升级过的客户端可能同时留下新旧目录）：

- Windows：`~/.workbuddy/auth/`、`%LOCALAPPDATA%\CodeBuddyExtension\Data\Public\auth\`、`%APPDATA%\CodeBuddyExtension\Data\Public\auth\`
- macOS：`~/Library/Application Support/CodeBuddyExtension/Data/Public/auth/`
- Linux：`$XDG_CONFIG_HOME/CodeBuddyExtension/Data/Public/auth/`、`$XDG_DATA_HOME/CodeBuddyExtension/Data/Public/auth/`、`~/.workbuddy/auth/`

文件名：CN 为 `workbuddy-desktop.info`，Global 为 `workbuddy-desktop-ai.info`。

覆盖方式：`WORKBUDDY_AUTH_FILE`（CN）、`WORKBUDDY_AI_AUTH_FILE`（Global）。

文档结构有两种：嵌套 `{ "auth": {...}, "account": {...} }` 或扁平结构。需要读取的核心字段：

- `auth.accessToken`、`auth.refreshToken`、`auth.expiresAt`（秒或毫秒）、`auth.refreshExpiresAt`、`auth.domain`
- `account.uid`、`account.enterpriseId`
- `account.phoneNumber` 等仅用于脱敏展示，不用于调用

### 加密字段（WorkBuddy 5.6+）

`accessToken` / `refreshToken` 可能不是字符串，而是：

```json
{ "$wbEncrypted": 1, "envelope": "<base64 of JSON>" }
```

信封 JSON：`{ "suite": 1, "keyId": "<16 hex>", "nonce": "<base64 12B>", "authTag": "<base64 16B>", "ciphertext": "<base64>" }`。

解密方式：

1. 运行**本机已安装的 WorkBuddy 桌面端可执行文件**一次，`ELECTRON_RUN_AS_NODE=1`，执行：
   `process.stdout.write(String(process._linkedBinding("electron_browser_workbuddy_storage").loggerGet()))`
2. 解析输出 `{ "version": 1, "atRestSecretKey": "<base64 32B>" }`。
3. `key = sha256(atRestSecretKey 的 UTF-8 字符串)`；`keyId = sha256(key).hex[:16]`。
4. 用 AES-256-GCM 解信封，AAD 构造固定为：
   `"WB-AAD\0"` + `0x01` + 长度前缀(`"WBEV1"`) + 长度前缀(`"sym-v1"`) + 4 字节大端 suite + 长度前缀(`keyId`) + `0x02 0x00 0x00`（长度前缀为 4 字节大端长度 + 内容）。

可执行文件定位：macOS 默认 `/Applications/WorkBuddy.app/Contents/MacOS/Electron`（Global 为 `WorkBuddy AI.app`）；Windows 默认 `%LOCALAPPDATA%\Programs\WorkBuddy\WorkBuddy.exe`；另支持环境变量 `WORKBUDDY_ELECTRON_BIN` / `WORKBUDDY_AI_ELECTRON_BIN` 显式指定。解密只用于读取，**绝不修改桌面端自己的文件**。

### 模型目录

`GET /v3/config`，带 `Authorization: Bearer <accessToken>` 与身份头。返回的 `data`（或整个文档）中：

- `models[]`：模型行，取 `id`、`name`、`maxInputTokens`、`maxOutputTokens`、`supportsImages`、`disabled`、`supportsReasoning`、`reasoning.supportedEfforts` 等；
- `agents[]` 中 `name == "cli"` 的 `models[]`：当前客户端身份可用的模型 id 白名单。

处理规则：丢弃 `disabled: true`、缺少有效 `maxInputTokens` / `maxOutputTokens` 的行；若存在 cli 白名单，按其顺序取交集。参考项目内置了离线快照作为兜底（CN 19 个、Global 20 个，如 `hy3`、`deepseek-v4.1-flash`、`glm-5.3`），本 provider 同样保留一份快照。

### 聊天请求的硬约束

上游是 OpenAI chat completions 形状的 SSE，但有以下实测约束：

- 只接受 `stream: true`；非流式由网关聚合。
- `role: "developer"` 会被拒绝，需改写为 `system`。
- `tool_choice` 只接受字符串形态；对象形态要压平（`auto` / `required` / 工具名），`none` 则删除 `tool_choice` 和 `tools`。
- `reasoning_effort` 仅接受 `low | medium | high | xhigh | max`；`off` 要删除；不支持的档位收敛到模型声明的最近档位。
- Global 网关要求首条消息必须是 `system`，没有则补 `"You are a helpful assistant."`。
- 每次请求带三个新 UUID：`X-Conversation-ID`、`X-Conversation-Request-ID`、`X-Conversation-Message-ID`。
- 必须带客户端身份头：`X-User-Id`（无则 `X-No-User-Id: 1`）、`X-Enterprise-Id`（无则 `X-No-Enterprise-Id: 1`）、`X-Domain`（无则 `X-No-Department-Info: 1`）、`X-IDE-Type: WorkBuddy`、`X-IDE-Name: WorkBuddy`、`X-IDE-Version`、`X-Product: SaaS`、`Authorization: Bearer <accessToken>`。
- User-Agent 为 `WorkBuddy/<ver> WorkBuddy/<ver>`（Global 产品名为 `WorkBuddy AI`，可带 `CLI/<cliVer>`）。目录请求使用 CLI 形态 UA（`CLI/2.63.2 CodeBuddy/2.63.2`），Global 用 `WorkBuddyAI/<ver>`。
- 常见错误：`401/403` 登录失效；`402` 或 `429` 额度不足/限流（消息里常见“积分不足/额度不足”）；`400` 参数或渠道校验问题；`5xx` 上游故障。

### 令牌刷新

`POST /v2/plugin/auth/token/refresh`，带 `X-Refresh-Token: <refreshToken>`、`X-Auth-Refresh-Source: workbuddy` 与通用头。响应 `data.accessToken`、可选 `data.refreshToken`、`data.expiresIn`、`data.domain`。刷新结果只写代理自己的缓存（`<dataDir>/workbuddy-auth.json`，权限 0600），不回写桌面端文件。

## 2. 在 model-proxy 中的落地

目录与职责：

```
internal/providers/workbuddy/
  provider.go   实现 core.Provider、可选 Refresher/Diagnoser
  auth.go       凭据定位、解析、令牌刷新、自有缓存
  electron.go   Electron 可执行文件定位与 at-rest 密钥获取
  crypto.go     信封解析与 AES-256-GCM 解密
  catalog.go    /v3/config 拉取、解析、缓存、内置兜底
  upstream.go   chat 请求头/请求体规整、上游错误映射
  detect.go     本地发现：只读探测凭据文件、安装路径与版本
  fallback.go   离线模型快照
```

### 对齐 core 接口

- `Meta()`：id `workbuddy`；名称按检测到的区域显示 WorkBuddy / WorkBuddy AI。
- `Status(ctx)`：快速返回，不发起远端请求。读取已缓存的凭据状态与最近错误，给出 `State`（`ready` / `needs_login` / `degraded` / `unavailable`）、脱敏账号标签、凭据文件路径与格式（明文/加密）、Electron 路径等 `Details`；绝不包含 token。
- `Models(ctx)`：优先返回内存/磁盘缓存（未过期）；过期则尝试上游拉取，失败回退到最近缓存，再失败回退内置快照，并如实标注 `Source`（`live` / `cache` / `fallback`）。
- `Chat(ctx, req, emit)`：
  1. `service` 已完成别名与白名单，`req.Model` 为上游模型 id；
  2. 取可用凭据（需要时先刷新）；
  3. 用 `wire/openai` 把 `ChatRequest` 编成 OpenAI 请求体，再做 WorkBuddy 特有规整（第 1 节）；
  4. 发请求，把上游 SSE 经 `wire/openai` 解码为 `StreamEvent` 并即时 `emit`，把上游 `usage` 放进 `finish` 事件（缺失时由网关估算）；
  5. 上游错误映射为 `core.Error`（401/403 → `needs_login`；402/429 → `rate_limited`；400 → `invalid_request`；5xx/网络 → `upstream_unavailable`）。
- `Refresher`：刷新凭据并强制重拉模型目录，供 UI 按钮调用。
- `Diagnoser`：返回探测过的凭据路径、文件格式、Electron 路径、密钥是否已缓存、目录来源等。

### 凭据策略

- 桌面端文件只读；自己缓存刷新后的凭据，二者比较时：不同 `uid` 以桌面端为准（用户切换了账号），同 `uid` 以刷新令牌寿命更长 / access token 更新的一份为准。
- access token 距过期不足 5 分钟且存在 refresh token 时自动刷新；刷新失败但当前 token 未过期则继续使用；已过期则报 `needs_login`。
- 上游返回 401 时，若存在 refresh token，强制刷新并重试一次，仍失败才报 `needs_login`。
- 值只在进程内使用；日志、错误信息、管理 API 一律不输出 token。

### 配置块

`providers.workbuddy`（均可留空自动探测）：

```json
{
  "enabled": true,
  "authFile": "",
  "electronBin": "",
  "appVersion": "",
  "cliVersion": ""
}
```

`authFile` 留空时按平台自动探测（CN + Global 两份文件取最近修改）；只配置一个 `workbuddy` 入口，区域随实际登录文件/`domain` 判定。

## 3. 版本范围

v1 做什么：

- 单账号（本机当前登录账号）；
- 凭据明文与 `$wbEncrypted` 加密字段；
- 模型目录：实时 / 缓存 / 内置兜底；
- 聊天：流式与非流式（网关聚合）、工具调用、图片输入（模型支持时）、推理档位映射；
- 令牌自动刷新与 401 重试一次。

v1 不做什么（后续可加）：多账号与额度冷却轮换、每日签到、余额查询、账号导入导出；这些放在独立模块，不进入 `Provider` 主接口。

平台说明：CN / Global 桌面端目前在 Windows、macOS 有可验证的凭据布局与 Electron 位置；Linux 没有官方桌面端时，只能用环境变量指定明文凭据文件或由用户显式提供 token，不做猜测。

## 4. 风险与测试

- **接口非公开**：路径、字段、UA、加密格式都可能变化；相关代码全部收敛在 `providers/workbuddy`，改动只落在这个目录。
- **加密依赖桌面端二进制**：定位失败或 keyId 不匹配时要给出可操作的提示（例如设置 `WORKBUDDY_ELECTRON_BIN`），不能表现为笼统的“未登录”。
- **不要碰桌面端文件**：只读；自有刷新缓存单独存放。
- **测试**：
  - 加解密：用固定密钥与自造信封做往返测试（不涉及真实凭据）；
  - 目录解析：用 fixture 覆盖 `agents[].models` 白名单、disabled 行、字段缺失；
  - 流式聊天：用 `httptest.Server` 模拟 `/v2/chat/completions` 的 SSE，覆盖文本、推理、工具调用、错误码映射；
  - 凭据刷新：模拟 refresh 接口，验证缓存写回、失败降级、401 重试一次；
  - 真实上游只放在手动集成测试，不进入 CI。
