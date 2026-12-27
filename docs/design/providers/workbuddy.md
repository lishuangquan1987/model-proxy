# WorkBuddy Provider

`workbuddy` 是第一个 provider：把本机 WorkBuddy 桌面端已登录账号的模型，接入 `model-proxy`。对 Agent 免 API Key，但要求用户已在本机 WorkBuddy 桌面端登录。

> **v1 范围（A17）**：只接入 **WorkBuddy 国内版（CN）**，国际版（Global）延后支持。探测、凭据、模型目录、上游地址、UA 与内置快照在 v1 均仅面向 CN；预留 `candidate` 字段与区域判定逻辑以便后续扩展。

以下上游事实来自参考项目 [ddGuo/dsh-workbuddy-switcher](https://github.com/ddGuo/dsh-workbuddy-switcher)（MIT）及公开实测实现（[workbuddy-bridge.mjs](https://raw.githubusercontent.com/Ianzhyh/workbuddy-to-dsh/main/bridge/workbuddy-bridge.mjs)），属于非官方接口，可能随 WorkBuddy 客户端升级而变化。加密解密链已在开发机 WorkBuddy 5.12.3（Windows）上只读实测验证（A15）。

## 1. 上游事实

### 区域与地址

| 区域 | 聊天 / 模型目录基址 | v1 |
| --- | --- | --- |
| CN（国内版） | `https://copilot.tencent.com` | ✅ 实现 |
| Global（WorkBuddy AI） | `https://www.workbuddy.ai` | ⏸ 后续版本 |

区域由登录凭据里的 `domain` 判定：空或非 `workbuddy.ai` 视为 CN；`workbuddy.ai` 及其子域视为 Global。v1 仅接入 CN，遇到 Global 凭据时给出明确提示「当前版本仅支持 WorkBuddy 国内版」。

### 登录凭据位置

按平台探测，各区域内取最近修改且存在的一份（v1 只探测 CN 文件名）：

- Windows：`~/.workbuddy/auth/`、`%LOCALAPPDATA%\CodeBuddyExtension\Data\Public\auth\`、`%APPDATA%\CodeBuddyExtension\Data\Public\auth\`
- macOS：`~/Library/Application Support/CodeBuddyExtension/Data/Public/auth/`
- Linux：`$XDG_CONFIG_HOME/CodeBuddyExtension/Data/Public/auth/`、`$XDG_DATA_HOME/CodeBuddyExtension/Data/Public/auth/`、`~/.workbuddy/auth/`

文件名：CN 为 `workbuddy-desktop.info`（Global 为 `workbuddy-desktop-ai.info`，v1 不启用）。历史快照文件名形如 `workbuddy-desktop.<ts>.<pid>.<uuid>.info`，不作为首选，仅在当前活动文件缺失时兜底。

覆盖方式：`WORKBUDDY_AUTH_FILE`（CN）、`WORKBUDDY_AI_AUTH_FILE`（Global，v1 不启用）。优先级：显式配置 `authFile` > 环境变量 > 自动探测。

文档结构有两种：嵌套 `{ "auth": {...}, "account": {...} }` 或扁平结构。需要读取的核心字段：

- `auth.accessToken`、`auth.refreshToken`、`auth.expiresAt`（秒或毫秒；按数值量级 `>1e11` 判毫秒归一化）、`auth.refreshExpiresAt`、`auth.domain`
- `account.uid`、`account.enterpriseId`
- `account.phoneNumber` 等仅用于脱敏展示，不用于调用

### 加密字段（WorkBuddy 5.6+）

`accessToken` / `refreshToken` / `account.nickname` 可能不是字符串，而是：

```json
{ "$wbEncrypted": 1, "envelope": "<base64 of JSON>" }
```

信封 JSON：`{ "suite": 1, "keyId": "<16 hex>", "nonce": "<base64 12B>", "authTag": "<base64 16B>", "ciphertext": "<base64>" }`；`suite = 1` 为 AES-256-GCM，nonce 12 字节，tag 16 字节。

**解密方式（A15，逐字节定稿并在 WorkBuddy 5.12.3 真机验证）**：

1. 运行**本机已安装的 WorkBuddy 桌面端可执行文件**一次，`ELECTRON_RUN_AS_NODE=1`，执行：
   `process.stdout.write(String(process._linkedBinding("electron_browser_workbuddy_storage").loggerGet()))`
   注意 stdin 必须为 ignore（Electron 二进制在 stdin 开管道时会 EBUSY）；超时 20s；进程内 singleflight 合并并发请求，密钥只缓存于内存、绝不落盘。
2. 解析输出 `{ "version": 1, "atRestSecretKey": "<base64 32B 的字符串>" }`。
3. `key = sha256(atRestSecretKey 的 UTF-8 字符串)`（**哈希 base64 文本，不是解码后的字节**）；`keyId = hex(sha256(key))[:16]`（16 位小写 ASCII hex 字符串），应与信封 `keyId` 一致。
4. 用 AES-256-GCM 解信封（Go `cipher.NewGCM` 的 `Seal`/`Open` 输入为 `ciphertext || authTag`），**AAD 精确字节序列**为：

   ```
   "WB-AAD\0"                   // 8 字节 ASCII，末尾单个 0x00
   || 0x01                      // 版本字节
   || u32be(len("WBEV1")) || "WBEV1"       // 格式 ID，4 字节大端长度前缀
   || u32be(len("sym-v1")) || "sym-v1"     // scheme，4 字节大端长度前缀
   || u32be(suite)              // 4 字节大端 suite（通常为 1）
   || u32be(len(keyId)) || keyId           // keyId 的 16 字节 ASCII hex 字符串，4 字节大端长度前缀
   || 0x02 0x00 0x00            // 固定 3 字节：framing code(field)=2, sequence absent=0, final absent=0
   ```

   其中长度前缀为 4 字节大端字节数，作用于字符串 UTF-8 字节。这是 `field` framing；`keyblob` 文件使用 `file` framing（`WBEF1` + `0x01 0x00 0x00`）且是独立层级，**不在凭据字段解密链上**，本项目不需要解 keyblob。

5. **自造测试向量**（用于 `crypto_test.go` 往返测试，不涉及真实凭据）：

   ```json
   {
     "secret_utf8": "synthetic-at-rest-secret-only-for-unit-test",
     "key_hex": "a1c5cd5b0a72f94421219b7c21cde41d54c9d52b01dcee1bc38f4fac4f8c4d10",
     "key_id": "eb716cf3205fbc1d",
     "suite": 1,
     "nonce_hex": "00112233445566778899aabb",
     "aad_hex": "57422d41414400010000000557424556310000000673796d2d7631000000010000001065623731366366333230356662633164020000",
     "plaintext": "hello-workbuddy",
     "ciphertext_hex": "8b04531dcc6d9ac1be1e77d68b2a22",
     "auth_tag_hex": "1e618d4e05784bf5a7c59cf8bcbefb90",
     "envelope_base64": "eyJzdWl0ZSI6MSwia2V5SWQiOiJlYjcxNmNmMzIwNWZiYzFkIiwibm9uY2UiOiJBQkVpTTBSVlpuZUltYXE3IiwiYXV0aFRhZyI6IkhtR05UZ1Y0Uy9XbnhaejR2TDc3a0E9PSIsImNpcGhlcnRleHQiOiJpd1JUSGN4dG1zRytIbmZXaXlvaSJ9"
   }
   ```

可执行文件定位（A15 实测补充）：
- Windows 默认 `%LOCALAPPDATA%\Programs\WorkBuddy\WorkBuddy.exe`；实测开发机安装在 `D:\Install\WorkBuddy\`，运行中的主程序为 `D:\Install\WorkBuddy\versions\5.12.3\WorkBuddy-app.exe`。因此除静态路径与注册表 `DisplayIcon` / `UninstallString` 外，还需探测 `versions\<ver>\WorkBuddy-app.exe` 与运行中进程路径（`versions\` 下的主程序优先，外层 launcher 作为退路）。
- macOS 默认 `/Applications/WorkBuddy.app/Contents/MacOS/Electron`。
- 另支持环境变量 `WORKBUDDY_ELECTRON_BIN` / `WORKBUDDY_AI_ELECTRON_BIN` 显式指定。解密只用于读取，**绝不修改桌面端自己的文件**。
- 定位失败或 `keyId` 不匹配时返回 `CodePermission` 或 `CodeInternal` 并附可操作提示（例如设置 `WORKBUDDY_ELECTRON_BIN`），不能表现为笼统的“未登录”。

### 模型目录

`GET /v3/config`，带 `Authorization: Bearer <accessToken>` 与身份头。返回的 `data`（若 `data` 缺失则回退解析整个文档）中：

- `models[]`：模型行，取 `id`、`name`、`maxInputTokens`、`maxOutputTokens`、`supportsImages`、`disabled`、`supportsReasoning`、`reasoning.supportedEfforts` 等；
- `agents[]` 中 `name == "cli"` 的 `models[]`：当前客户端身份可用的模型 id 白名单。

处理规则：丢弃 `disabled: true`、缺少有效 `maxInputTokens` / `maxOutputTokens` 的行；若存在 cli 白名单，按其顺序取交集。缓存策略（A18）：
- 内存缓存 TTL 10 分钟；磁盘缓存 `<dataDir>/providers/workbuddy/catalog.json`，TTL 24 小时；失败回退最近缓存时**不刷新**缓存时间戳。
- 内置离线快照（CN 19 个，如 `hy3`、`deepseek-v4.1-flash`、`glm-5.3`）用 `go:embed` JSON 嵌入 `fallback.go`；快照内容以实测导出为准，能力字段缺失时保守设 `false` / `0`。
- 目录不可用时返回快照并标 `Source=fallback`，仅无快照时返回 error（与 `interfaces.md` 的 `Source` 语义一致）；未登录时 `/v1/models` 仍可返回内置快照。

### 聊天请求的硬约束

上游是 OpenAI chat completions 形状的 SSE，但有以下实测约束：

- 只接受 `stream: true`；非流式由网关聚合。
- `role: "developer"` 会被拒绝；实际发送时它与 `system` 的指令一起搬入首条 `user` 消息（见下方渠道校验护栏），不再以 `developer` 角色下发。
- `tool_choice` 只接受字符串形态；对象形态压平：`auto` / `required`；指定工具名时**降级为 `required`**（A10，不把工具名当字符串下发，避免上游 400）；`none` 则删除 `tool_choice` 和 `tools`。
- `reasoning_effort` 档位有序序列 `low < medium < high < xhigh < max`（A9）；`off` 要删除；Anthropic `thinking.budget_tokens` → effort 近似映射：≤2k→low、≤8k→medium、≤24k→high、≤64k→xhigh、>64k→max，并按模型 `reasoning.supportedEfforts` 收敛到最近档位；`supportsReasoning=true` 但 `supportedEfforts` 为空时不下发 effort。
- CN 网关不强制首条 `system` 消息；如上游返回 400 提示缺 `system`，由 provider 补 `"You are a helpful assistant."`（Global 扩展时再启用该规则）。
- 每次上游 HTTP 请求带三个新 UUID：`X-Conversation-ID`、`X-Conversation-Request-ID`、`X-Conversation-Message-ID`；401 重试视为新上游请求，重新生成三 UUID。
- 必须带客户端身份头：`X-User-Id`（取 `account.uid`，无则 `X-No-User-Id: 1`）、`X-Enterprise-Id`（取 `account.enterpriseId`，无则 `X-No-Enterprise-Id: 1`）、`X-Domain`（取 `auth.domain`，无则 `X-No-Department-Info: 1`）、`X-IDE-Type: WorkBuddy`、`X-IDE-Name: WorkBuddy`、`X-IDE-Version`、`X-Product: SaaS`、`Authorization: Bearer <accessToken>`。
- **渠道校验与正文护栏（2026-12-26 实测，2026-12-27 补强判定）**：CN 上游除检查请求头外，还会对聊天正文里 `system`/`assistant` 等角色的长文本做内容校验，命中时返回 HTTP 400、业务码 `11128`、`Illegal API invocation from an unapproved channel`（`displayMsg.zh` 为「请求被拦截，请重新发送」）。短 system 可通过，而 DSH 失败会话当时的 24,878 字符 system 提示词可稳定复现；换 URL、模型名或请求头均无关。Provider 在编码前把全部 `system`/`developer` 指令原样合并进首条 `user` 消息（以 `[Operating instructions — authoritative for the entire conversation]` 框架承载），`system` 只保留中性占位句；同一消息的多个文本 Part 以空行保留段落边界；工具声明始终不改写，首次发送不改写原始 `user`/`assistant`/`tool` 消息。渠道拒绝只接受 HTTP 400，并解析 JSON 顶层的 `code`/`extError.code` 精确等于 `11128`（数字或字符串），或已知拒绝短语；`requestId` 等字段里碰巧含 `11128` 不触发重试。400 错误检测最多读取 64 KiB（其他状态仍限 4 KiB）。若判定为渠道拒绝且尚未发出任何流式事件，则重试一次：除先前的搬移外，对 `system`/`developer`/`assistant` 与框架承载文本在词边界加可见的 ` · ` 分隔（约每 24 个字符）并拆开已实测短语；普通 `user` 消息、工具声明、`tool_calls` 参数与 `tool_result` 不改写。非渠道 400 不重试，重试仍失败则按既有错误映射返回；401 刷新与重试只处理鉴权。语义对齐 `dsh-workbuddy-switcher@0.4.6` 的 `channel-guard`，不依赖单一会变化的黑名单短语。
- 身份版本来源优先级（A18）：配置 `appVersion` / `cliVersion` > 安装目录 `resources/install-manifest.json` 的 `appVersion` 与 `resources/app.asar.unpacked/cli/package.json` 的 `version` > 保守实测常量（聊天 UA 回退 `WorkBuddy/5.9.3 WorkBuddy/5.9.3`，CLI 目录 UA 回退 `CLI/2.165.0 CodeBuddy/2.165.0`）。目录请求使用 CLI 形态 UA；聊天 User-Agent 为 `WorkBuddy/<appVersion> WorkBuddy/<appVersion>`，`cliVersion` 非空时末尾追加 ` CLI/<cliVersion>`，否则不加。上述常量均可由配置覆盖。
- 请求头清单：
  - `/v2/chat/completions`：三 UUID + 全部身份头 + `Authorization` + `Content-Type: application/json` + 聊天 UA。
  - `GET /v3/config`：全部身份头 + `Authorization` + CLI 目录 UA（不强制三 UUID）。
  - `POST /v2/plugin/auth/token/refresh`：`X-Refresh-Token: <refreshToken>`、`X-Auth-Refresh-Source: workbuddy` + 全部身份头 + `Authorization`（不强制三 UUID）。
- 上游 SSE 事实：文本增量 `choices[].delta.content`，推理增量 `choices[].delta.reasoning_content`，工具调用 `choices[].delta.tool_calls[]`（后续 chunk 仅带 `index` 与 `function.arguments` 片段），结束标志 `data:[DONE]`；上游可能返回 `usage`，wire 层解析但**立即丢弃**，不入库、不对外透传（对外 usage 由网关本地合成）。
- 常见错误：`401` 登录失效；`403` 权限拒绝；`402` 或 `429` 额度不足/限流（消息里常见“积分不足/额度不足”）；`400` 参数或渠道校验问题（上游 `extError.code` 可用于区分确定性与瞬时错误）；`5xx` 上游故障。

### 令牌刷新

`POST /v2/plugin/auth/token/refresh`，带 `X-Refresh-Token: <refreshToken>`、`X-Auth-Refresh-Source: workbuddy` 与通用头。响应 `data.accessToken`、可选 `data.refreshToken`、`data.expiresIn`、`data.domain`。刷新结果只写代理自己的缓存（`<dataDir>/providers/workbuddy/auth-cache.json`，POSIX 0600 / Windows ACL 限制当前用户+SYSTEM），不回写桌面端文件。

## 2. 在 model-proxy 中的落地

目录与职责：

```
internal/providers/workbuddy/
  provider.go   实现 core.Provider、Refresher、Diagnoser、Configurable
  auth.go       凭据定位、解析、令牌刷新、自有缓存
  electron.go   Electron 可执行文件定位与 at-rest 密钥获取
  crypto.go     信封解析与 AES-256-GCM 解密（含 AAD 精确字节与测试向量）
  catalog.go    /v3/config 拉取、解析、缓存、内置兜底
  upstream.go   chat 请求头/请求体规整、上游错误映射
  detect.go     本地发现：只读探测凭据文件、安装路径与版本
  fallback.go   离线模型快照（go:embed）
```

### 对齐 core 接口

- `Meta()`：id `workbuddy`；v1 名称固定 `WorkBuddy`。
- `Status(ctx)`：只读进程内缓存态，100ms 预算，不读盘、不发网络。服务启动时后台调用可选的 `Warm(ctx)` 读取凭据并预热缓存（不拉模型目录、不发上游请求）；失败先等 5s、之后逐次退避至最长 30s 重试，成功后每 30s 重读本地凭据以反映登录/换号或凭据内容更新，运行时关闭会取消并等待在途预热及 Electron 查询。因此仅轮询 `/api/state` 也能从 `needs_login` 变为 `ready`，不必先请求 `/models`。`Status` 给出 `State`（`ready` / `needs_login` / `degraded` / `unavailable`）、脱敏账号标签、凭据文件路径与格式（明文/加密）、Electron 路径等 `Details`；绝不包含 token。
- `Models(ctx)`：优先内存/磁盘缓存（未过期）；过期则尝试上游拉取，失败回退最近缓存，再失败回退内置快照，并如实标注 `Source`（`live` / `cache` / `fallback`）。
- `Chat(ctx, req, emit)`：
  1. `service` 已完成别名、白名单与能力校验，`req.Model` 为上游模型 id；
  2. 取可用凭据（需要时先刷新）；
  3. 用 `wire/openai` 把 `ChatRequest` 编成 OpenAI 请求体，再做 WorkBuddy 特有规整（第 1 节）；
  4. 发请求（`stream: true`），把上游 SSE 经 `wire/openai` 解码为 `StreamEvent` 并即时 `emit`（忽略上游 `usage` 字段，不解析、不传递；统计由网关本地完成）；
  5. 上游错误映射为 `core.Error`（`401` → `needs_login`；`403` → `permission`；`402`/`429` → `rate_limited`；`400` → `invalid_request`；`5xx`/网络/超时 → `upstream_unavailable`），透传 `retry-after`，摘要 ≤200 字节脱敏。
- `Refresher`：刷新凭据并强制重拉模型目录，供 UI 按钮调用，超时 15s、防重入。
- `Diagnoser`：只读展示已缓存的详情（探测过的凭据路径、文件格式、Electron 路径、目录来源等），不主动启动 Electron、不请求上游，不含 token。
- `Configurable`：MVP 暴露 `authFile`、`electronBin` 两个可编辑字段，其余只读展示在 `Diagnose`。

### 凭据策略

- 桌面端文件只读；自己缓存刷新后的凭据，二者比较时：不同 `uid` 以桌面端为准（用户切换了账号），同 `uid` 以刷新令牌寿命更长 / access token 更新的一份为准；加密凭据无法读取 `refreshToken` 时以桌面端为准，不覆盖缓存。
- access token 距过期不足 5 分钟且存在 refresh token 时自动刷新；刷新失败但当前 token 未过期则继续使用；已过期则报 `needs_login`。
- 上游返回 `401` 时，若存在 refresh token 且**尚未发出首个事件**，强制刷新并重试一次，仍失败才报 `needs_login`；emit 后禁止重试。
- 值只在进程内使用；日志、错误信息、管理 API 一律不输出 token。

### 配置块

`providers.workbuddy`（均可留空自动探测）：

```json
{
  "enabled": true,
  "candidate": "cn",
  "authFile": "",
  "electronBin": "",
  "appVersion": "",
  "cliVersion": ""
}
```

`authFile` 留空时按平台自动探测 CN 登录文件；v1 固定 CN 区域。显式 `authFile` / `WORKBUDDY_AUTH_FILE` > `candidate` 推导 > 自动探测。内置快照（CN 19 个）的完整模型清单由 M1 从参考项目实测导出整理并作为交付物落盘到 `fallback.go`（`go:embed` JSON），能力字段缺失时保守设 `false`/`0`。

## 3. 版本范围

v1 做什么：

- 仅 WorkBuddy 国内版、单账号（本机当前登录账号）；
- 凭据明文与 `$wbEncrypted` 加密字段；
- 模型目录：实时 / 缓存 / 内置兜底；
- 聊天：流式与非流式（网关聚合）、工具调用、图片输入（模型支持时）、推理档位映射；
- 令牌自动刷新与首个事件前 401 重试一次。

v1 不做什么（后续可加）：WorkBuddy 国际版、多账号与额度冷却轮换、每日签到、余额查询、账号导入导出；这些放在独立模块，不进入 `Provider` 主接口。

平台说明：CN 桌面端在 Windows、macOS 有可验证的凭据布局与 Electron 位置（开发机实测 Windows 5.12.3）；Linux 没有官方桌面端时，只能用环境变量指定明文凭据文件或由用户显式提供 token，不做猜测。

## 4. 风险与测试

- **接口非公开**：路径、字段、UA、加密格式都可能变化；相关代码全部收敛在 `providers/workbuddy`，改动只落在这个目录。
- **加密依赖桌面端二进制**：定位失败或 keyId 不匹配时要给出可操作的提示（例如设置 `WORKBUDDY_ELECTRON_BIN`），不能表现为笼统的“未登录”。
- **不要碰桌面端文件**：只读；自有刷新缓存单独存放。
- **测试**：
  - 加解密：用第 1 节的固定测试向量做 AES-256-GCM 解密断言 + 自造信封往返测试（不涉及真实凭据）；
  - 目录解析：用 fixture 覆盖 `agents[].models` 白名单、disabled 行、字段缺失；
  - 流式聊天：用 `httptest.Server` 模拟 `/v2/chat/completions` 的 SSE，覆盖文本、推理、工具调用、错误码映射、上游 usage 被丢弃；
  - 凭据刷新：模拟 refresh 接口，验证缓存写回、失败降级、首个事件前 401 重试一次；
  - 真实上游只放在手动集成测试，不进入 CI。
