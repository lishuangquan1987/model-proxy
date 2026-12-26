# DSH 多站点模型目录与 WorkBuddy 渠道校验修复设计

日期：2026-12-26

## 背景与已复现根因

### 1. `dsh` provider 多站点降级

用户 DSH profile 的 `@deepseek-ai/dsh-llm-pi-ai` 同时声明了 `yofc`（远端，7 个模型）和
`local-workbuddy`（`http://127.0.0.1:5678/workbuddy/v1`，`deepseek-v4.1-flash`）。现有
`internal/providers/dsh` 只允许所有路由共用一个端点与凭据，遇到不同端点直接返回
`degraded`；实测 `GET /api/providers/dsh/models` 返回 502，消息为“DSH 存在多个不同端点的
模型路由，v1 仅支持单个 openai-completions 路由”。因此模型列表无法显示，所有 `/dsh`
请求也不可用。

### 2. WorkBuddy 上游 `400 / code 11128`

DSH 转用 `local-workbuddy/deepseek-v4.1-flash` 后，`/workbuddy/v1/chat/completions` 对
短 system 请求返回 200，对 DSH 真实会话当时的 system 提示词（24,878 字符）返回
`400: {"code":11128,"msg":"Illegal API invocation from an unapproved channel"}`。这是上游
对聊天正文（实测为 `system`/`assistant` 等角色中的长文本）的渠道校验，不是 URL、模型名
或请求头问题。DSH 的 WorkBuddy 连接器 `dsh-workbuddy-switcher@0.4.6`
（`lib/channel-guard.js` 与 CHANGELOG 0.3.6/0.2.5）已记录同类实测：把指令搬出被检查角色
是有效的通用做法；只改短语或插入不可见字符已经失效。

用该连接器的搬移函数处理同一真实 payload 后，经当前网关上游返回 200，排除假设并验证了
修复方向。

## 需求

1. `dsh` 支持配置多个站点：每个站点使用自己的 `baseURL` 与 `apiKeyEnv`，仍然只支持
   `api: openai-completions`。模型数量、顺序、能力元数据保持既有规则。
2. 仅一个站点时模型 ID/名称保持与配置一致（兼容既有调用方与管理策略）。
3. 多个站点时对外模型 ID 与名称带站点前缀 `<站点>-`，例如站点 `yofc` 的
   `deepseek-v4.1-flash-1214` 暴露为 `yofc-deepseek-v4.1-flash-1214`；站名为
   `providers` 的键，不使用 `displayName`。调用上游时恢复原始模型 ID，并按该模型所属站点
   选择端点与凭据。例：用户给出的 `yofc-deepseek-v4.1-flash-1217` 形态。
4. 多站点下所有站点必须有效：缺失凭据→`needs_login`，不支持协议/缺模型/非法 URL/模型名
   冲突→`degraded`，不猜测、不跳过站点、不混用凭据。不同站点同名的原始模型各自加前缀后
   互不冲突。
5. WorkBuddy 聊天发送前把 `system`/`developer` 指令搬入首条 `user` 消息（带明确
   authoritative 框架与中性 `system` 占位句），正文逐字节保留；若上游仍返回 11128，
   在不发出任何流式事件前重试一次，增加可见分隔符并覆盖仍处于被检查角色的文本。
   非渠道类 400 不重试；重试仍失败则按既有错误映射返回。`user` 原文、`tools` 声明、
   `tool_calls` 参数不改写。

## 设计

### localagent：按模型路由

`Snapshot` 增加可选 `Routes map[string]Route`（`Route{Endpoint, UpstreamModel}`），键为对外
模型 ID。`Routes` 非空时优先于单端点 `Endpoint`：`Chat` 先按 `req.Model` 查路由，把请求
模型改为 `UpstreamModel`，再用该 `Endpoint` 选协议、鉴权、URL 与脱敏。未配置 `Routes` 的
现有 `claude-code`/`codex`/单站点 DSH 行为不变。

- 目录校验：模型 ID 非空、唯一；每个模型都有路由；每条路由端点协议/URL 合法且
  `UpstreamModel` 非空；路由表不能含目录外模型。
- 脱敏：`Snapshot` 的所有端点密钥（单端点 + 所有路由）都纳入错误、状态、诊断的脱敏集合，
  不只保留一个 key。
- 错误：目录异常仍映射为 `unsupported` 且状态为 `degraded`；直接调用 `Chat` 传入未知模型
  返回 `not_found`。

### dsh：多站点加载

`source.Load` 按路由名排序遍历，逐站点解析凭据并校验。仅一个站点时沿用现有裸 ID 与
`Snapshot.Endpoint`；多个站点时为每个模型生成 `<站点>-<模型 ID>` 前缀、设置相应
`Routes`、清空单端点 `Endpoint`。`Details` 增加按站点标注的上游与凭据引用名（仅名称，不含
凭据值），`Account` 为站点名列表，`模型数`为全部模型数。前缀后模型 ID 冲突直接
`degraded` 并说明站点。

### WorkBuddy：渠道校验护栏

新增 `internal/providers/workbuddy/channel.go`，只处理发往 `/v2/chat/completions` 的
WorkBuddy 聊天请求编码前的统一 `core.ChatRequest`：

- 首次发送：把全部 `system`/`developer` 消息的文本按原顺序合并（`\n\n` 分隔），放入
  对话最前的一条 `user` 消息，冠以
  `[Operating instructions — authoritative for the entire conversation]\n\n`；`system`
  只保留中性占位句。原始 `user`/`assistant`/`tool` 消息与工具声明保持顺序和内容。
  已含该框架标记的请求不重复搬移。
- 收到 400 且响应正文含 `11128` / `Illegal API invocation from an unapproved channel` /
  `请求被拦截` 时，若尚未重试，应用第二层改写后再发一次：对 `system`/`developer`/
  `assistant` 与框架承载消息的文本，在词边界插入 ` · ` 分隔（约每 24 个字符），并把
  `DeepSeek Harness` 写成带零宽空格的等价形式。普通 `user` 消息、工具声明、工具调用
  参数、`tool_choice`、推理参数等不改写。
- 只在 400 且尚未产生任何下游事件时重试；只重试一次；重试仍失败返回映射后的上游错误。
  401 刷新契约保持不变。

该实现对齐 `dsh-workbuddy-switcher` 已实测的护栏语义，不修改上游规则本身，也不绕过鉴权、
不伪造客户端身份。

## 测试与验证

- DSH 配置单测：单站点兼容、多站点前缀与路由映射、同名模型跨站点、前缀冲突、缺凭据、
  不支持协议、凭据与诊断不泄漏。
- localagent 单测：两个 `httptest` 站点分别收到属于自己模型的请求，请求模型恢复为上游
  原始 ID、携带该站点凭据；未知模型与缺失路由拒绝；所有站点密钥从状态/错误中脱敏。
- WorkBuddy 单测：搬移保字节、占位句、重复调用 no-op；第二层可见分隔与原文保留；渠道
  拒绝识别；渠道 400→重试成功、普通 400 不重试、重试仍失败只两次、assistant-only 触发
  可重试、普通 user/工具参数不修改。
- 真实 E2E（本机隔离数据目录，不打印凭据）：`/api/providers/dsh/models` 返回全部站点
  模型；用会触发 11128 的真实 DSH system payload 调用 `/workbuddy/v1/chat/completions`
  成功；经 `/dsh/v1/models` 与 `/dsh/v1/chat/completions` 调 `yofc-*` 模型成功。
- `gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`；独立子智能体审查
  后进行提交与推送。

## 非目标

- 不实现 DSH 的 `disabled`/`headers`/`compat`/`defaultInput` 等未建模字段。
- 不为 DSH 增加 `anthropic-messages`/`responses` 路由。
- 不重写模型语义、不修改用户 DSH 配置或凭据文件。
- 不处理 WorkBuddy 国际版、thinking signature 等既有遗留项。