# 待澄清问题（已全部答复并定稿）

> 本文由主智能体归纳两份独立审查（架构/接口契约、产品交互/可验收性）后统一整理，已去重并剔除文档中已有答案的项。
> **状态**：A1–A32、C1–C6 已全部答复，结论已回写至 README.md 与 `docs/design/` 各设计文档（新增 `docs/design/api.md`）。
> **非默认答复**：A1 选 A；A2 接受 `mygo build` 各平台安装包；A3 选 A+②；A4 按 MyGo 窗口启动同时启动 Gin、请求经 provider 转换与本地 Agent 交互的描述；A5 选 B（关窗隐藏托盘、Gin 继续服务）；A15 本机 WorkBuddy 5.12.3 只读实测验证通过并补测试向量；A17 v1 仅 WorkBuddy 国内版；其余全部采纳建议默认。
> 复核状态：第二轮独立审查发现的 P0 已逐项修复（候选字段统一为 `candidate`、UI 经 `/api/*` 调用、托盘与开机自启口径、完整 API JSON 契约、10s draining 与 usage 入账、`/api/usage` 响应结构、合成 usage 数据流、`/v1/models` 形状、apiKey 作用域、里程碑验收、thinking/采样硬约束、Diagnoser 只读语义、core 类型定义等）。
> 「建议默认」为历史记录，与最终定稿冲突时以各设计文档为准；非默认答复见上一段。

---

## 0. 文档硬矛盾速查（需优先拍板）

| 编号 | 矛盾 | 位置 |
| --- | --- | --- |
| C1 | 「不读取上游 usage」vs OpenAI/Anthropic SDK 强依赖响应 `usage` 字段 | `usage.md:6,48` / `design.md:75` |
| C2 | 上游 `403` 映射 `needs_login`(401) vs `permission`(403) | `docs/providers/workbuddy.md:116` / `docs/design.md:201` |
| C3 | 要求返回 404 `provider_disabled`，但 `core.ErrorCode` 无此值 | `docs/ui.md:53,102` / `docs/interfaces.md:248` |
| C4 | `MaxTokens int` vs「指针字段表示未传」 | `docs/interfaces.md:38` vs `:48` |
| C5 | `mygo-antdesign v2` 依赖 `MyGo beta.14`，但已发布 tag `v2.0.0-rc.2` / `v2.0.0` 实际依赖 `beta.13` | `docs/design.md:49` |
| C6 | WorkBuddy CN/Global「取最近修改一份」的两处表述不一致 | `docs/providers/workbuddy.md:26` vs `:141` |

**答复（C1–C6 可一并回复，或分别在对应 A 题中答复）**：

---

## 1. 技术选型与交付边界

### A1. 版本锁定（对应 C5）
- **依据**：`docs/design.md:49,263`；`README.md:23,68`
- **问题**：文档写「mygo-antdesign v2 预发布（对齐 antd 6.7.2，依赖 MyGo `v1.0.0-beta.14` 与 Go 1.27.3+）」。经核实：[v2.0.0-rc.2/go.mod](https://raw.githubusercontent.com/lishuangquan1987/mygo-antdesign/v2.0.0-rc.2/go.mod) 与 [v2.0.0/go.mod](https://raw.githubusercontent.com/lishuangquan1987/mygo-antdesign/v2.0.0/go.mod) 均要求 `mygo v1.0.0-beta.13`，只有 [main/go.mod](https://raw.githubusercontent.com/lishuangquan1987/mygo-antdesign/main/go.mod) 要求 `v1.0.0-beta.14`。请三选一：
  - A. `mygo-antdesign/v2@v2.0.0` + `mygo@v1.0.0-beta.13` + Go 1.27.3（可复现 tag）
  - B. `mygo-antdesign/v2@main` 某固定 commit + `mygo@v1.0.0-beta.14`（beta.14 正确但依赖未打 tag 的源码）
  - C. 等待 v2 发布依赖 beta.14 的正式 tag
- **建议默认**：A；CI 固定 Go 1.27.3、`CGO_ENABLED=0`，禁止 toolchain 自动下载。
- **答复**：A
- **后续修订（2026-12-25）**：`v2.0.0` 的模块 zip 因 `samples/testdata` 全角文件名（含 `、`）被 Go module zip 校验拒绝，goproxy 与本地均无法下载（上游 issue [#16](https://github.com/lishuangquan1987/mygo-antdesign/issues/16)）；`v2.0.0-rc.2` 是上游修复后的已发布 tag，同样要求 `mygo v1.0.0-beta.13` 与 Go 1.27.3。经用户确认，锁定版本改为 `mygo-antdesign/v2@v2.0.0-rc.2`，仍符合 A1 的“可复现 tag + beta.13”约束。

### A2. 打包形态与目标平台
- **依据**：`docs/design.md:20,50,263`；`docs/updates.md:40,79-82`；`README.md:23`
- **问题**：MyGo 原生 UI + mygo-antdesign 确实纯 Go 无 cgo，但 `mygo build` 产出的是平台安装包/App bundle（macOS .app + dmg、Windows NSIS 安装器、Linux deb/rpm/AppImage），不是「一个可执行文件」到处跑。请确认：
  - ① 是否接受「核心二进制单文件 + 发布各平台安装包」？是否需要额外提供免安装单 exe / AppImage 直跑版？
  - ② Windows 是否要求 NSIS 安装器（影响 `%LOCALAPPDATA%\Programs` 自更新路径与 CI 依赖）？
  - ③ MVP 必须支持的平台：仅 Windows / Windows + macOS / Windows + macOS + Linux？
  - ④ MyGo 原生 UI 在 Linux 需要 GTK 4.14+，是否可接受？
- **建议默认**：核心单二进制 + 各平台安装包，另输出 Windows 便携 exe 与 Linux AppImage；MVP 必保 Windows + macOS，Linux 编译通过但不做真机凭据验收；Windows 用每用户 NSIS 安装器。
- **答复**：mygo build可以直接产出各个平台的安装包。

### A3. 控件缺口与趋势图实现
- **依据**：`docs/ui.md:86`；`docs/usage.md:109`；`docs/design.md:219`
- **问题**：核对 [mygo-antdesign 控件页](https://lishuangquan1987.github.io/mygo-antdesign/controls/)：Layout/Switch/Tag/Badge/Tabs/Table/Descriptions/Statistic/Empty/Tooltip/Drawer/Message 均有；**没有堆叠面积图控件**（`ant.ChartPlot` 只是坐标轴/绘图区封装，需自绘），也没有 `Toast` 控件（`ant.Message` 对应全局提示）。请确认：
  - ① 趋势图选：A. `ant.ChartPlot` 自绘按日输入/输出双色堆叠柱状图或折线；B. M3 先不做图，仅保留按日数字排行表；C. 引入其他纯 Go 图表库。
  - ② 文案中的「Toast」是否统一更正为 `ant.Message` / MyGo Toast？
- **建议默认**：A + ② 是，并更新 `docs/ui.md:86`。
- **答复**：A+2

### A4. UI 与内嵌 Gin 的关系
- **依据**：`docs/design.md:36-46,212`；`docs/ui.md:95`
- **问题**：架构图写「MyGo 窗口 + 共享 service 层 + Gin :5678」，但 `docs/ui.md:95` 写「开关状态来自 `/api/providers`」。请确认：
  - A. UI 同进程直连 gateway/service（信号驱动），`/api/*` 仅给外部调用/测试用，用契约测试保证等价
  - B. UI 通过 HTTP 调 `127.0.0.1:5678/api/*`（MyGo 主线程必须后台 goroutine + `win.Update`，不能同步发 HTTP）
  - C. 混合（读走直连，变更走 API）
- **建议默认**：A。
- **答复**：Mygo窗口启动的时候，就启动gin监听5678端口。当一个请求进来后，,经过provider转换，与provider对应的agent进行交互，然后返回给外部。每个provider可以被禁用，当被禁用后，请求进来返回该provider被禁用。

### A5. 关窗行为、托盘与开机自启
- **依据**：`docs/design.md:51-52`；`docs/ui.md:81,98`；`docs/updates.md:79`
- **问题**：`docs/design.md:51` 写「关窗时优雅关闭 HTTP 服务并取消进行中的流式请求」，`docs/design.md:52` 又说「托盘不是 MVP 硬要求」，`docs/ui.md:81` 设置页却出现「托盘」。MVP 选：
  - A. 关最后一个窗口即退出进程、停止 Gin（无托盘）
  - B. 关窗隐藏到托盘、Gin 继续服务（需实现托盘 +「退出」菜单）
  - C. 设置项「关闭窗口时最小化到托盘」开关，默认 A
  - 另确认 macOS Cmd+Q / Windows Alt+F4 / SIGINT / SIGTERM 是否走同一退出序列。
- **建议默认**：C（MVP 默认关窗即退出并释放端口，托盘/开机自启灰显「M4 支持」）；上述信号统一走退出序列。
- **答复**：B 

---

## 2. 协议与数据面契约

### A6. 对外响应 `usage` 字段（对应 C1）
- **依据**：`docs/usage.md:6,48,116`；`docs/design.md:75-76`；`docs/interfaces.md:142-152,348`
- **问题**：文档只规定「不读取上游 usage、不展示」，未规定**对客户端**的响应是否带 `usage`。请确认：
  - ① OpenAI 非流式 `chat.completion.usage`、Anthropic 非流式 `message.usage`、Anthropic SSE `message_start.message.usage` / `message_delta.usage`，是否用本地 `heuristic-v1` 计数**合成**？
  - ② 客户端传 `stream_options.include_usage=true` 时是否发末尾 usage chunk？
  - ③ 若不合成，是否接受部分 SDK 反序列化失败/上下文统计为 0？
- **建议默认**：① ② 合成对外 usage（内部仍完全忽略上游 usage，不入库、UI 标注本地口径）；协议层用 `Service` 提供的本地计数结果填充。
- **答复**：接受默认建议

### A7. `core.ChatRequest` 字段与入站映射（对应 C4）
- **依据**：`docs/interfaces.md:33-48,97-115`；`docs/design.md:75-76`；`docs/providers/workbuddy.md:74-80`
- **问题**：
  - ① `MaxTokens` 改为 `*int`（区分「未传」与 0）？
  - ② OpenAI 入站同时出现 `max_tokens` 与 `max_completion_tokens` 时哪个优先，冲突时报错还是取其一？
  - ③ 两者都未传时是否补默认值（具体数值）？
  - ④ Anthropic 出站必填 `max_tokens`，其取值如何受 `core.Model.MaxOutput` 限制？
  - ⑤ OpenAI `role: "developer"`：A. core 归一为 `RoleSystem`；B. core 保留 `RoleDeveloper`、在 `wire/openai` 上游编码时降级为 `system`（建议）；C. 直接拒绝？
  - ⑥ Anthropic 顶层 `system`（string 或带 `cache_control` 的块数组）是否归一为前置 `RoleSystem` 消息的多段 `PartText`？`cache_control` 丢弃还是保留为 core 字段？
  - ⑦ 是否补 `TopK *int`、`N int`？
  - ⑧ 未知字段与已知但 v1 不支持的字段（`response_format`、`n>1`、`logprobs`、`parallel_tool_calls`、`service_tier` 等）：一律忽略 + debug 日志、还是返回 `unsupported` 400？
- **建议默认**：① `*int`；② `max_completion_tokens` 优先，冲突报 400 `invalid_request`；③ 不下发；④ 默认 4096 且不超过 `MaxOutput`；⑤ B；⑥ 归一为前置 `RoleSystem`，v1 忽略 `cache_control`；⑦ 补 `TopK *int`（`n>1` 明确不支持）；⑧ 未知字段忽略+debug 日志，已知不支持字段（`n>1`、`response_format`、`logprobs`）返回 `unsupported` 400。
- **答复**：接受默认建议

### A8. 多段内容与保真
- **依据**：`docs/interfaces.md:51-77,142-152`；`docs/providers/workbuddy.md:74,150`
- **问题**：
  - ① 是否允许 `RoleUser` 消息含多个 `PartToolResult`（Claude Code 多工具调用回放必需）？Anthropic 入站保持单条 user 消息多 Parts，OpenAI 出站按序拆为 `role: tool` 消息，Anthropic 出站把连续 `role: tool` 消息合并进 `role: user` content blocks，确认？
  - ② `PartThinking` 是否增加 `Signature string` / `Redacted bool`，`StreamEvent` 是否增加 `signature_delta`？（不回传 signature，所有「thinking → 工具调用 → 回传历史」的多轮会话都会在 Anthropic 侧 400）
  - ③ `core.Image` 是否增加 `Detail string`？
  - ④ 入站 http(s) 图片 URL 是否由网关拉取并转 base64（默认不拉取），data URI 原样透传？WorkBuddy 上游接受 data URI 还是必须公网 URL？
  - ⑤ 模型不支持图片时返回 `unsupported` 400 还是删掉图片段？
- **建议默认**：① 是；② 是（signature 仅在 Anthropic 链路保留，OpenAI 侧 reasoning 映射为 `reasoning_content`）；③ 是；④ 不主动拉取、data URI 原样透传；⑤ 返回 `unsupported` 400（由 gateway 前置按 `ModelCapabilities` 校验）。
- **答复**：接受默认建议

### A9. 推理档位与采样参数
- **依据**：`docs/interfaces.md:111-114`；`docs/providers/workbuddy.md:79,82`；`docs/design.md:249`
- **问题**：
  - ① `Reasoning.Effort` 与 `BudgetTokens` 同时非空时谁优先（或报 400）？
  - ② `workbuddy.md:79`「收敛到模型声明的最近档位」的有序序列是否为 `low<medium<high<xhigh<max`（`off` 删除）？Anthropic `budget_tokens`→effort 是否按 ≤2k→low、≤8k→medium、≤24k→high、≤64k→xhigh、>64k→max 近似映射？
  - ③ `supportsReasoning=true` 但 `reasoning.supportedEfforts` 为空时怎么处理？
  - ④ Anthropic `thinking` 要求 `temperature=1` 且 `budget_tokens < max_tokens`，网关是否自动强制/校验？
  - ⑤ OpenAI temperature 0..2 / Anthropic 0..1 越界时 clamp 还是 400？
  - ⑥ OpenAI 标准仅 low/medium/high，客户端传 `minimal`/`none`/`xhigh`/`max` 时如何映射？
- **建议默认**：① `BudgetTokens>0` 优先并生成 Anthropic `thinking`；② 序列与近似映射如上；③ 视为不支持推理、不下发 effort；④ 自动强制 `temperature=1`，`budget_tokens >= max_tokens` 返回 400；⑤ 返回 400 `invalid_request`；⑥ 按模型 `Efforts` 收敛，未知档位返回 400。
- **答复**：接受默认建议

### A10. `tool_choice` 与 `stop` 映射
- **依据**：`docs/interfaces.md:97-109,133-140`；`docs/providers/workbuddy.md:78`；`docs/design.md:75-76`
- **问题**：
  - ① OpenAI `none` → 删除 `tools` 与 `tool_choice`？OpenAI `required` ↔ Anthropic `any`、指定工具名 ↔ Anthropic `{type:"tool",name}` 是否确认？
  - ② `workbuddy.md:78`「对象形态压平（auto/required/工具名）」中把工具名作为字符串 `tool_choice: "<name>"` 是否为上游实测支持？若不确定，指定工具名时降级为 `required` 是否可接受？
  - ③ `parallel_tool_calls` / `disable_parallel_tool_use` 是否映射（v1 忽略？）？
  - ④ OpenAI `stop` 支持 string/[]string，Anthropic `stop_sequences` 最多 4 条且不接受空串，超长/空串是截断还是 400？
  - ⑤ 命中停止序列时 Anthropic SSE `stop_reason` 应返回 `stop_sequence` 还是 `end_turn`？（`core.FinishReason` 无 `stop_sequence`，需 `StreamEvent` 增字段才能保留具体串）
- **建议默认**：① 是；② 降级为 `required`（除非你确认字符串工具名实测可用）；③ v1 忽略；④ 返回 400 `invalid_request`；⑤ `StreamEvent` 增加 `StopSequence string`，命中时 Anthropic 返回 `stop_sequence` + 具体串，OpenAI 一律 `stop`。
- **答复**：接受默认建议

### A11. SSE 精确状态机与非流式聚合（最大块）
- **依据**：`docs/interfaces.md:117-163`；`docs/design.md:143-145,149`；`docs/providers/workbuddy.md:74`
- **问题**：请确认或授权按建议实现以下完整映射：
  - ① `EventStart` 是否必发？OpenAI 首 chunk 是否带 `delta:{role:"assistant",content:""}`？Anthropic 是否发 `message_start`（含合成 usage）与 `ping`？
  - ② Anthropic `content_block_start(index, ...)` → `content_block_delta` → `content_block_stop` 何时发？`index` 由 provider 还是协议层分配？
  - ③ `EventReasoningDelta` 在 OpenAI 侧是 `delta.reasoning_content` 还是并入 `content`？Anthropic 侧 `thinking_delta`？
  - ④ `EventToolCallStart/Delta` 在 Anthropic 对应 `content_block_start(tool_use,id,name,input:{})` → `input_json_delta` → `content_block_stop`，在 OpenAI 对应 `delta.tool_calls[{index,...}]`。`StreamEvent` 是否增加 `Index int`？上游不返回 tool_call `id` 时由 provider 生成（格式？）还是协议层生成？`ArgsDelta` 是否为原始 JSON 片段字符串？并行工具调用乱序时如何关联？
  - ⑤ `EventFinish` → OpenAI `finish_reason` + `[DONE]`；Anthropic `message_delta(stop_reason,usage)` + `message_stop`？
  - ⑥ `EventStart.MessageID` / `Model` 上游缺失时如何生成？响应 `model` 字段回显客户端请求的别名还是上游 id？
  - ⑦ 非流式聚合的完整 JSON 字段规则：OpenAI `object`/`id`/`created`/`model`/`content`（无文本时 `""` 还是 `null`）/`tool_calls`（省略还是 `[]`）/合成的 `usage`；Anthropic `content[]` 顺序/`stop_reason`/`stop_sequence`/合成的 `usage`。聚合阶段总超时多少？
  - ⑧ `finish_reason` 双向映射表：`FinishToolCalls` → Anthropic `end_turn` 还是 `tool_use`？Anthropic `stop_sequence`/`refusal`/`pause_turn` → core 哪个值？OpenAI `function_call` → core 哪个值？上游流结束未给 finish_reason 时默认什么？
- **建议默认**：① `start` 必发，OpenAI 首 chunk 带 `role:"assistant"`，Anthropic 发 `message_start` 不发 `ping`；② 协议层按内容类型首次出现时开 block 并递增 index、切换时 stop；③ OpenAI `delta.reasoning_content`、Anthropic `thinking_delta`；④ `StreamEvent` 增 `Index`，`tool_call_start` 必带 `ToolCallID`（缺省 provider 生成 `call_<uuid>`）与 `ToolName`，`ArgsDelta` 为原始 JSON 片段，按 `(Index / ToolCallID)` 关联；⑤ 是；⑥ `MessageID` 空则生成 `msg_<uuid>`，响应 `model` 回显客户端请求模型名，`EventStart.Model` 保持上游 id；⑦ 按上述字段生成，无文本 `content:""`、`tool_calls` 非空才输出、usage 按 A6 合成，聚合总超时同 A12；⑧ `stop→stop/end_turn`、`length→length/max_tokens`、`tool_calls→tool_calls/end_turn`、`content_filter→content_filter/refusal`、`pause_turn→FinishStop`、缺失默认 `FinishStop`。
- **答复**：接受默认建议

### A12. 流中途错误与超时阈值
- **依据**：`docs/interfaces.md:160`；`docs/design.md:145,207,261`；`docs/discovery.md:60`
- **问题**：
  - ① `interfaces.md:160`「必须以 start 开始、以 finish 结束」与「中途出错直接返回 error」是否矛盾？异常时 provider 是否可不发 finish？
  - ② 首个事件前出错返回标准 HTTP 错误体；首个事件之后出错：OpenAI SSE 是发 `data:{"error":{...}}` + `data:[DONE]` 还是直接断流？Anthropic 是 `event:error` + `event:message_stop` 还是直接断流？错误 `type`/`code` 取值表？
  - ③ 401 刷新重试是否仅允许在首个事件发出前（否则流已被污染、usage 重复）？
  - ④ 超时数值表：连接超时、首字超时（TTFB）、逐 delta 空闲超时、整体请求超时、token 刷新超时、目录拉取超时、Electron 解密超时、Detector 超时（2s 是否定稿）？超时后映射哪个 `core.Error.Code` 与 HTTP 状态（502/503/529 还是新增 504）？
- **建议默认**：① `start` 强制必发，异常时可不发 `finish`；② 以「是否发出首个事件」为界，之前返回标准 HTTP 错误体，之后 OpenAI 发 error chunk + `[DONE]`、Anthropic 发 `event:error` + `message_stop`；③ 仅首个事件前允许 401 刷新重试一次；④ 连接 10s / 首字 60s / delta 空闲 30s / 整体 600s / 刷新 10s / 目录 10s / Electron 解密 20s / Detector 2s；超时统一 `upstream_unavailable` → 502。
- **答复**：接受默认建议

### A13. 错误码与映射表（对应 C2、C3）
- **依据**：`docs/interfaces.md:245-263`；`docs/design.md:193-206`；`docs/providers/workbuddy.md:84,116`；`docs/ui.md:53,102`
- **问题**：
  - ① 上游 `403` 统一映射 `permission`(403)，仅 `401`→`needs_login`(401)？还是维持 `workbuddy.md:116` 的「401/403 → needs_login」？
  - ② 新增 `CodeProviderDisabled = "provider_disabled"`（404，OpenAI code=`provider_disabled`，Anthropic `not_found_error`），路由常驻并在 handler 内判断 enabled？还是复用 `not_found` / 不注册路由？
  - ③ `Provider.Chat` 返回 `error` 而非 `*core.Error`：`core.Error` 用值接收还是指针接收实现 `error`？非 `core.Error` 的普通 error 由 `Service` 兜底为 `internal`(500)？
  - ④ 请确认 `core.Code` → HTTP 状态 + OpenAI `error.type/code` + Anthropic `error.type` 的固定映射表，`unsupported` 取 400 还是 501，`upstream_unavailable` 如何选 502/503/529？
  - ⑤ `retry-after` 是否透传？上游错误文本摘要长度上限与脱敏规则？
- **建议默认**：① 403→`permission`；② 新增 `CodeProviderDisabled`、路由常驻；③ 指针接收实现 `error`，`errors.As` 兜底 `internal`；④ `invalid_request→400 invalid_request_error`、`unsupported→400 invalid_request_error`、`not_found→404 not_found_error`、`provider_disabled→404 not_found_error(code=provider_disabled)`、`needs_login→401 authentication_error`、`permission→403 permission_error`、`rate_limited→429 rate_limit_error`、`upstream_unavailable→502 api_error`、`internal→500 api_error`；⑤ 透传 `retry-after`，摘要 ≤200 字节并剔除 token/路径。
- **答复**：接受默认建议

### A14. `/v1/models` 与 `/v1/messages/count_tokens`
- **依据**：`docs/design.md:72-78,249`；`docs/usage.md:9,56,97`；`docs/interfaces.md:225-239`
- **问题**：
  - ① `GET /{provider}/v1/models` 判别 Anthropic 形状的条件：「`anthropic-version` 头存在（非空）」还是校验值为 `2023-06-01`？
  - ② OpenAI 形状 `data[].created`/`owned_by` 取值？Anthropic 形状 `display_name`/`created_at`/`first_id`/`last_id`/`has_more` 与 `before_id`/`after_id`/`limit` 分页参数如何处理？
  - ③ 模型列表返回真实 id、别名还是两者？
  - ④ `count_tokens` 是否复用 `heuristic-v1` 与 `Service.Chat` 完全相同的输入计数（含 system/tools/tool_call/tool_result/图片占位）？是否做别名解析与白名单/禁用校验、要求 provider 已启用？是否要求 `anthropic-version` 头？响应是否仅 `{"input_tokens": N}`？不写 UsageRecord 已定，确认？
- **建议默认**：① 头非空即返回 Anthropic 形状；② OpenAI `created = Catalog.FetchedAt` Unix 秒、`owned_by:"local"`；Anthropic `created_at = FetchedAt` Unix 秒、`display_name = Model.Name`、`has_more:false`，v1 接受但忽略分页参数；③ 返回已启用模型 + 合法别名（详见 A20）；④ 复用同一输入计数与预检，不强制版本头，响应 `{"input_tokens": N}`，不写 UsageRecord。
- **答复**：接受默认建议

---

## 3. WorkBuddy 上游实测事实

### A15. AES-256-GCM AAD 逐字节定义
- **依据**：`docs/providers/workbuddy.md:50,57-59`
- **问题**：`workbuddy.md:59` 的 AAD 构造有歧义：① `"WB-AAD\0"` 的 `\0` 是单个 0x00 字节吗？② `长度前缀(keyId)` 中 `keyId` 是 16 字节 ASCII hex 字符串还是 8 字节原始二进制？③ `0x02 0x00 0x00` 是固定 3 字节常量还是有字段语义？④ 长度前缀确为 4 字节大端且作用于 UTF-8 字节？⑤ 能否提供一组固定 key/nonce/ciphertext/authTag 的加密测试向量？
- **核实参考**：公开实现 [workbuddy-bridge.mjs](https://raw.githubusercontent.com/Ianzhyh/workbuddy-to-dsh/main/bridge/workbuddy-bridge.mjs) 为 `Buffer.from('WB-AAD\0','ascii') + 0x01 + u32be(len)+"WBEV1" + u32be(len)+"sym-v1" + u32be(suite) + u32be(len)+keyId + 0x02 0x00 0x00`，其中 `key = sha256(atRestSecretKey as utf8)`、`keyId = hex(sha256(key))[:16]`（16 位 hex 字符串）。
- **建议默认**：按上述逐字节定义写入文档并补自造信封往返测试；若能提供测试向量更佳。
- **答复**：本电脑安装有workbuddy，可以自行测试一下

### A16. 上游请求/响应实测样例与能力矩阵
- **依据**：`docs/providers/workbuddy.md:72-84,114-116,150`；`docs/design.md:116`
- **问题**：请提供脱敏实测样例与字段支持矩阵，或授权我以公开参考实现为实测来源补全文档：
  - ① 上游 `/v2/chat/completions` 对 `tools`/`tool_calls`/`tool_choice`、`image_url`（data URI vs http URL）、`reasoning_effort`、`stop`、`temperature`/`top_p`、`max_tokens`/`max_completion_tokens`、`metadata` 的支持情况；
  - ② 上游 SSE 的 reasoning 字段名（`reasoning_content` 还是 `reasoning`）、工具调用 delta 形状、`finish_reason` 取值集合、是否返回 `usage`、结束标志是否 `[DONE]`、错误 JSON 形状；
  - ③ 上游单请求并发/超时限制。
- **建议默认**：授权参考 [workbuddy-bridge.mjs](https://raw.githubusercontent.com/Ianzhyh/workbuddy-to-dsh/main/bridge/workbuddy-bridge.mjs) 等公开实测实现整理四类脱敏样例（文本/推理/工具/错误）与字段矩阵，上游 `stream` 固定 `true`，上游 `usage` 解析后丢弃不入库。
- **答复**：接受默认建议

### A17. CN/Global 双候选与单 URL 前缀（对应 C6）
- **依据**：`docs/providers/workbuddy.md:22,26-34,141`；`docs/discovery.md:48,82`；`docs/ui.md:72`
- **问题**：
  - ① `workbuddy.md:26`「取最近修改且存在的一份」与 `workbuddy.md:141`「CN + Global 两份文件取最近修改」互相矛盾：是每个区域内取最近修改（共 2 个候选），还是所有路径中只取 1 份？
  - ② 两份凭据都存在时 `/workbuddy/v1/*` 指向哪个区域？切换区域是否改变 `Meta().Name`？
  - ③ 切换区域后，模型别名/禁用配置是否共享？
  - ④ `authFile` 与 `auth.domain` 判定区域冲突时以哪个为准？
  - ⑤ 候选选择持久化到哪个配置字段？
- **建议默认**：每区域各取最近修改的一份，形成 `cn`/`global` 两个候选；v1 由 `providers.workbuddy.candidate: "cn"|"global"` 决定唯一生效区域（缺省取最近修改的一份）；显式 `authFile` 文件名优先、`domain` 次之；切换时重建 provider、清 token/目录缓存，保留别名与禁用配置。
- **答复**：先只考虑workbuddy国内版本，国际版本后面再说

### A18. 身份头、目录缓存与内置快照
- **依据**：`docs/providers/workbuddy.md:65-70,82-83,110,136-137`；`docs/interfaces.md:241`
- **问题**：
  - ① `X-IDE-Version` 与 UA `<ver>` 的来源：配置 `appVersion`/`cliVersion`、安装目录版本探测，还是硬编码？缺省值是多少？`X-Domain` 是 `auth.domain` 呢？`X-User-Id`/`X-Enterprise-Id` 取值确认？
  - ② `GET /v3/config` 与 `POST /v2/plugin/auth/token/refresh` 的完整头清单（是否含三 UUID 头、`X-Product: SaaS`、身份头）？目录 UA `CLI/2.63.2 CodeBuddy/2.63.2` 是固定常量还是可配？
  - ③ 目录内存缓存与磁盘缓存 TTL 各是多少？磁盘缓存路径？失败回退时是否刷新缓存时间？
  - ④ 内置离线快照（CN 19 个、Global 20 个）的完整模型清单从哪里获取？`core.Model` 要求的 `ContextWindow`/`MaxOutput`/`Capabilities`/`Efforts` 若缺失用何保守默认值？如何嵌入（`go:embed` JSON）？区域未知时选哪份快照？
  - ⑤ `interfaces.md:241`「全部不可用时返回 error」与 `workbuddy.md:70`「内置快照兜底」矛盾：目录不可用时返回快照并标 `Source=fallback`，还是报错？未登录时 `/v1/models` 是否仍返回快照？
  - ⑥ `data` 字段不存在时回退解析整个文档的判定规则？
- **建议默认**：① 配置 `appVersion`/`cliVersion` > 安装目录 `install-manifest.json` / CLI `package.json` > 实测常量（请给出可接受的回退值）；`X-Domain` 取 `auth.domain`，为空发 `X-No-Department-Info: 1`；② 明确列出三请求的完整头清单；③ 内存 10 分钟、磁盘 `<dataDir>/providers/workbuddy/catalog.json` 24 小时；④ 由你提供实测导出快照，或授权以公开项目快照整理，缺失能力保守设 false/0；⑤ 返回快照并标 `Source=fallback`，仅无快照时返回 error；⑥ 根节点无 `data` 时回退解析整个文档。
- **答复**：接受默认建议

---

## 4. 配置、安全与生命周期

### A19. 完整配置 schema
- **依据**：`docs/design.md:153-189`（示例 155-181）、`:66,92`；`docs/providers/workbuddy.md:129-139`；`docs/ui.md:81-82`
- **问题**：示例 schema 缺多项文档已提及字段：`providers.<id>.port`（`design.md:66`）、按 provider 的 `apiKey`（`design.md:92`）、候选选择字段、UI 主题与自动更新设置、数据目录环境变量名、schema 版本号。请确认：
  - ① 完整 JSON Schema 与每个字段默认值；
  - ② 未知字段（含拼写错误）：忽略、warn 还是拒绝启动/保存？
  - ③ `server.apiKey` 是全局唯一还是可按 provider 覆盖？
  - ④ `--data-dir` 与环境变量 `MODEL_PROXY_DATA_DIR` 的优先级？
- **建议默认**：补齐 `schemaVersion`、`server.{host,port,apiKey}`、`providers.<id>.{enabled,port,apiKey,candidate,authFile,electronBin,appVersion,cliVersion}`、`ui.{theme,autoCheckUpdates}`、`usage.{enabled,retentionDays,debugDetails}`；未知字段忽略并打 warn 日志；`server.apiKey` 全局生效、按 provider 可选覆盖；优先级 CLI > env > 配置文件 > 默认。
- **答复**：接受默认建议

### A20. 模型别名与 `disabled` 语义
- **依据**：`docs/design.md:137,175,184-185`；`docs/interfaces.md:47`；`docs/usage.md:23,43`
- **问题**：
  - ① `models.<id>.disabled` 是黑名单还是白名单？`design.md:184`「控制对外暴露的模型子集」有白名单语义，但字段名是 `disabled`。
  - ② 别名方向是否为单向「客户端名→上游 id」？是否链式解析（A→B→C）？循环如何处理（保存配置时拒绝，还是运行时报错/限深）？
  - ③ 别名目标不在目录或被 disabled、别名与真实 id 同名时如何处理？
  - ④ 请求一个不在目录中也不在 disabled 中的模型，是透传上游还是 404？
  - ⑤ `/v1/models` 返回真实 id、别名还是两者？
- **建议默认**：① 黑名单（默认全暴露）；② 单向、只解析一跳、禁止链式，保存配置时拒绝自引用/循环/与真实 id 冲突；③ 别名目标必须在当前目录且未被禁用；④ 目录外模型返回 404 `not_found`；⑤ `/v1/models` 列出未被禁用的模型，配置了别名的以别名键替代对应上游 id。
- **答复**：接受默认建议

### A21. 非回环监听的安全边界
- **依据**：`docs/design.md:28,90-94`；`README.md:28`；`docs/ui.md:81`
- **问题**：
  - ① `design.md:92`「应开启访问令牌」与 `README.md:28` / `design.md:28`「可选的本地访问令牌」矛盾：`host` 改为非回环且 `apiKey` 为空时，拒绝保存/启动，还是仅提示？
  - ② 配置 `server.apiKey` 后，校验范围是否包含 `/api/*`、`/healthz`、`/` 控制台，还是仅数据面？
  - ③ 接受哪些头：`Authorization: Bearer <key>`、`x-api-key`？
  - ④ 回环无鉴权时是否校验 Host 头防 DNS rebinding（仅允许 `localhost`/`127.0.0.1`/`[::1]`）？
  - ⑤ MyGo UI 与 Gin 同进程时如何携带令牌？
- **建议默认**：① 非回环且 `apiKey` 为空时拒绝保存/启动；② 校验覆盖 `/api/*`、`/healthz`、`/{provider}/v1/*`（控制台静态资源可放行）；③ 两种头都接受；④ 校验 Host；⑤ UI 进程内调用自动注入令牌（若选 A4-A 则无需）。
- **答复**：接受默认建议

### A22. 逃生口端口、配置热生效矩阵与原子写入
- **依据**：`docs/design.md:66,153,189`；`docs/ui.md:90,97`
- **问题**：
  - ① 逃生口 `providers.<id>.port` 的监听 host 是否跟随 `server.host`？是否随 provider 启停动态绑定/解绑？根路径是否仅挂载 `/v1/*`（不含 `/api/*`、`/healthz`）？与 `server.port` 或其他 provider 端口冲突时如何处理？是否受 `server.apiKey` 保护？
  - ② 「热生效；一般只需重建对应 provider」的具体矩阵：`models.*`、`providers.<id>.{authFile,electronBin,candidate}`、`server.host/port`、`server.apiKey`、`usage.*` 各自是直接生效、重建 provider 还是重绑监听？重建 provider 时在途流按 10s 宽限还是立即取消？
  - ③ 「原子写入」是否为临时文件 + fsync + `os.Rename` + 进程内串行锁？写失败如何回滚内存态？
  - ④ 用户手工改配置文件是否 watch/重载？
- **建议默认**：① `port > 0` 时随 provider 启停动态监听 `server.host:port`，仅挂 `/v1/*` 并复用鉴权，端口冲突则启用失败并回滚配置；② `models.*`/`server.apiKey`/`usage.*` 即时生效，`providers.<id>` 凭据字段重建该 provider（10s 宽限），`server.host/port` 先 bind 新地址成功再切换并关旧监听（失败保留旧端口），`data-dir` 仅启动读取；③ 临时文件 + fsync + rename + 串行锁；④ 不监听外部文件修改。
- **答复**：接受默认建议

### A23. 单实例、退出收尾与 Windows 权限
- **依据**：`docs/design.md:51-52,153,188`；`docs/ui.md:98`；`docs/updates.md:79-80`
- **问题**：
  - ① 单实例锁基于 MyGo `RequestSingleInstanceLock`/`OnSecondInstance` 聚焦，还是数据目录文件锁 / 端口占用？若第二实例携带 `--data-dir` 或不同端口参数是忽略还是透传？5678 被**非本应用**占用时报错退出、自动顺延端口还是弹窗让用户改？headless 模式是否参与单实例锁？
  - ② 关窗/更新前收尾序列：是否立即取消所有流，还是也等最多 10s？如何保证 usage JSONL 刷盘与 5678 端口释放？
  - ③ `0600` 权限在 Windows 无效：是否用纯 Go Windows ACL 限制仅当前用户与 SYSTEM 可读写？macOS/Linux 用 0700 目录 + 0600 文件？
  - ④ 数据目录是否与 MyGo `PathUserData` 统一（updater 状态在 `PathUserData/updater.json`），还是保持独立的 `%USERPROFILE%\.local-model-proxy`？
- **建议默认**：① MyGo `RequestSingleInstanceLock` + `OnSecondInstance` 聚焦；5678 被外部占用时报错退出并提示，不自动改端口；headless 持有锁但不聚焦；② 停接新请求 → 等最多 10s → cancel 在途流 → 同步刷盘 usage → 关 HTTP 服务并释放锁；③ Windows 显式设置当前用户 + SYSTEM 的 NTFS ACL，POSIX 用 0700/0600；④ 保持独立的 `~/.local-model-proxy`（Windows `%USERPROFILE%\.local-model-proxy`），与 `PathUserData` 分离。
- **答复**：接受默认建议

---

## 5. 本地发现与 Provider 扩展

### A24. 多候选 UI、发现状态与启用条件
- **依据**：`docs/discovery.md:17,30-33,47,48,73,78-82`；`docs/ui.md:29,47,72`；`docs/providers/workbuddy.md:155`
- **问题**：
  - ① 左栏每 Kind 一行，开关绑定「当前选中候选」还是 Kind？候选在左栏行内下拉/展开切换，还是仅在详情页「设置」里切换？切换候选是否需要先禁用再启用、是否自动迁移配置、是否持久化 `providers.<id>.candidateID` 还是直接写 `authFile`/`electronBin`？
  - ② `AuthReady` / `AuthUnknown` / `AuthNeedsLogin` 的精确判定规则是什么？（探测阶段不解密，如何判定 `ready`？）
  - ③ `ui.md:47`「启用需 Discovery 找到可用候选」与 `workbuddy.md:155` / `design.md:153`「Linux 手填明文凭据/环境变量」冲突：手填 `authFile` 或设 `WORKBUDDY_AUTH_FILE` 但无安装候选时能否启用？
  - ④ 多个候选按最近修改时间排序，按哪个路径的 mtime（凭据文件还是安装目录）？
  - ⑤ 已启用 Provider 的 `Provider.Status=needs_login` 与重新扫描得到 `AuthReady` 冲突时，UI 以哪个为准？
- **建议默认**：① 左栏每 Kind 一行，行内显示当前候选标签与切换下拉（详情页设置也可切换），选中候选持久化到 `providers.<id>.candidateID`，切换走「禁用→重建→启用」，默认按 `Auth` 优先（ready>unknown>needs_login）再按 mtime 选择；② `AuthReady` = 明文凭据存在且未过期或有 refreshToken，`AuthUnknown` = `$wbEncrypted` 加密格式，`AuthNeedsLogin` = 无文件或明确过期且无 refreshToken；③ 手填 `authFile`/环境变量视为有效候选、允许启用；④ 按凭据文件 mtime；⑤ 已启用项以 `Provider.Status` 为准，未启用项以 Discovery `AuthState` 为准。
- **答复**：接受默认建议

### A25. Provider 契约细节与通用配置渲染
- **依据**：`docs/interfaces.md:180-206,270-282,312-334`；`docs/discovery.md:54-58,60`；`docs/providers/workbuddy.md:88`；`docs/ui.md:72`
- **问题**：
  - ① `Plugin.New` 的 `raw json.RawMessage` 是 `config.providers[id]` 吗？是否包含 `enabled`？
  - ② `Deps.DataDir` 具体路径是什么？与 `workbuddy.md:88`「`<dataDir>/workbuddy-auth.json`」冲突（Deps 注释为「本 provider 可用的私有数据目录」）。
  - ③ 禁用时是否构造 Provider？`ui.md:57` 说「路由不注册」，`ui.md:49` 说「未登录时状态显示 needs_login，请求返回 401，不阻止启用」——禁用后 `Status`/`Diagnose` 是否仍可查询？
  - ④ `Detector.Detect(ctx) []Candidate` 无 error 返回值，`discovery.md:60`「某个 Detector 出错只影响该 Kind」如何实现（改为 `([]Candidate, error)` 还是调度层 recover）？
  - ⑤ 「设置」页 provider 配置字段如何通用渲染以兑现「新增 provider 不改 UI」：A. 新增可选 `Configurable` 接口返回字段定义与读写；B. 仅渲染 `Status.Details`/`Diagnose` 只读键值（凭据路径靠环境变量/手改配置）；C. UI 写死 workbuddy 字段？
  - ⑥ `Refresher.Refresh(ctx)` 与 `Diagnoser.Diagnose(ctx)` 的按钮映射：「刷新登录」与「刷新模型」是否同一个方法？诊断是否允许启动 Electron/请求上游（与 `Status` 只读快速返回如何区分）？超时、防重入、结果是否持久化？
- **建议默认**：① `raw` 为 `config.providers[id]` 去掉 `enabled`；② `Deps.DataDir = <dataDir>/providers/<id>`，WorkBuddy 缓存改为 `<dataDir>/providers/workbuddy/auth-cache.json`（0600）；③ 禁用时仍构造 Provider 供 `Status`/`Diagnose` 使用但不注册路由、不启后台刷新；④ `Detect` 改为 `([]Candidate, error)`；⑤ A，新增可选 `Configurable` 接口，MVP workbuddy 仅暴露 `authFile`/`electronBin` 两个可编辑字段，其余只读展示；⑥ Refresher 统一「刷新凭据 + 强制重拉目录」，超时 15s、防重入；Diagnoser 只读详情、不主动启动 Electron，结果仅展示在详情页并更新内存状态。
- **答复**：接受默认建议

---

## 6. 管理 API、统计与交互

### A26. `/api/*` 完整端点清单与 JSON 契约
- **依据**：`README.md:40`；`docs/design.md:60`；`docs/ui.md:62-63,69-82`；`docs/usage.md:95-99`；`docs/discovery.md:61`
- **问题**：文档明确列出的 `/api/*` 只有 `GET /api/providers`、`PATCH /api/providers/{id}`、`GET /api/usage`、`GET /api/usage/export`。UI/设计还要求：全局配置读写、候选切换、模型启停与别名、刷新目录、刷新登录、诊断、测试连通、重新扫描发现、日志查询、概览指标、更新状态。请确认：
  - ① 是否授权按下列清单落地（统一错误体 `{"error":{"code","message"}}`，`code` 对齐 `core.ErrorCode`；`server.apiKey` 非空时 `/api/*` 与数据面均校验 `Bearer`）？
  - ② 每个端点的请求/响应 JSON 结构是否需要逐一列出，还是按常识实现并补契约测试？
  - ③ `/healthz` 响应体与就绪语义（`200 {"status":"ok","version","time"}`？是否受 apiKey 保护？）
  - ④ UI 状态刷新频率（Provider Status/Catalog 缓存 TTL、UI 轮询 1s/2s/5s 或 SSE 事件）？
- **建议清单**：
  | 方法 | 路径 | 说明 |
  | --- | --- | --- |
  | GET | `/api/state` | 一次性返回 gateway 状态 + providers + 发现候选 + 今日指标（UI 2s 轮询） |
  | GET / PUT | `/api/config` | 读写主配置（脱敏显示 apiKey） |
  | GET | `/api/providers` | `id,name,description,enabled,supported,installed,candidates,status,stopping` |
  | PATCH | `/api/providers/{id}` | `{"enabled":bool}` |
  | GET / PATCH | `/api/providers/{id}/models` | 模型目录 + disabled + aliases + source |
  | POST | `/api/providers/{id}/refresh` | 调 Refresher |
  | POST | `/api/providers/{id}/diagnose` | 调 Diagnoser，返回 `[]Detail` |
  | POST | `/api/providers/{id}/test` | 测试连通 |
  | GET / PATCH | `/api/providers/{id}/config` | provider 通用配置字段（见 A25） |
  | POST | `/api/discovery/scan` | 重新扫描 |
  | GET | `/api/logs` + `/api/logs/stream` | 日志列表（筛选+分页）与 SSE 实时推送 |
  | GET | `/api/usage` + `/api/usage/export` | 按 `usage.md:97-99` |
  | GET / POST | `/api/updates` + `/api/updates/check` | 版本、可用更新、自动检查开关 |
  | GET | `/healthz` | `{"status":"ok","version","time"}` |
- **答复**：接受默认建议

### A27. 禁用 10s draining 状态机
- **依据**：`docs/design.md:214`；`docs/ui.md:43,54,105`
- **问题**：「进行中的请求最多等待 10 秒后取消」与「正在停止…」的精确语义：
  - ① 「正在停止…」显示在该 Provider 行/详情页徽标，还是全局提示？
  - ② 10 秒内新请求立即 404 `provider_disabled` 还是排入 draining？
  - ③ 10 秒超时后流式请求如何收尾（协议错误事件 / 直接断流）？usage 记 `cancelled` 还是 `error`，ErrorCode 是什么？
  - ④ 10 秒内用户再点启用，是立即恢复还是等 draining 结束？
  - ⑤ 后台刷新（目录、登录态）是否也受 10s 宽限还是立即停止？
  - ⑥ 10s 硬编码还是可配置？
- **建议默认**：禁用瞬间切 `stopping`，新请求立即 404 `provider_disabled`，左栏行内 Spinner +「正在停止…」；10s 后 cancel 上游并发送该协议错误事件，usage 记 `cancelled`/`code=provider_disabled`；停止中不允许启用，完成后落 `disabled`；后台刷新立即停止；10s 为常量并预留 `shutdownGraceMs`。
- **答复**：接受默认建议

### A28. `heuristic-v1` 精确公式与常数
- **依据**：`docs/usage.md:49-57,121`；`docs/interfaces.md:346-348`
- **问题**：文档只写「CJK 1 token/字，其他字符约 4 字符/token，向上取整；结构开销用固定常数」，未给具体数值与切分规则。请逐项定值：
  - ① 每条消息固定结构开销 = ?（建议 4 token）
  - ② 每个 tool_call（名称+参数 JSON）除文本计数外的固定开销 = ?（建议 4 token）
  - ③ 每个 tools 定义条目（名称+描述+JSON Schema）固定开销 = ? 还是只计文本总和？
  - ④ 角色标签（system/user/assistant/tool）是否另计？
  - ⑤ 「其他字符约 4 字符/token」是整段合并后 `ceil(len(nonCJK)/4)` 还是逐 token 取整？是否先剔除空白/标点？
  - ⑥ CJK 精确 Unicode 范围？
  - ⑦ 图片 256 token 的适用范围：仅输入 `PartImage` 还是包含输出图片？data URI 与 http URL 都按 256？多轮重复出现是否每张都计？
  - ⑧ 输出计数时 `reasoning_delta` 与 `text_delta` 是分别累积后相加（`ceil(R/4)+ceil(T/4)`）还是拼接后合并计数？`tool_call_start` 名称与 `ArgsDelta` 是否同样单独取整？
  - ⑨ 多轮对话历史按「每次请求完整 messages」计数（历史每轮重复计入），还是只计新增部分？
  - ⑩ `/v1/messages/count_tokens` 是否与 `UsageRecord.InputTokens` 严格一致？
- **建议默认**：CJK 范围 `U+4E00–U+9FFF`, `U+3400–U+4DBF`, `U+F900–U+FAFF`, `U+3000–U+303F`, `U+FF00–U+FFEF`, `U+20000–U+2FA1F` 计 1 token/字；其余所有字符（含空白、标点）合并后 `ceil(非CJK字符数/4)`；每段独立向上取整；输入 = Σ per message (`4` + text `CountText` + thinking `CountText` + tool_call `4 + CountText(name) + CountText(string(Arguments))` + tool_result `CountText(Content)` + image `256`) + Σ per tool (`CountText(Name) + CountText(Description) + CountText(string(Schema))`)，角色名不计；输出 = `CountText(累积 text_delta)` + `CountText(累积 reasoning_delta)` + Σ per tool_call (`CountText(ToolName) + CountText(累积 ArgsDelta)`)；多轮按请求完整 messages 计数；count_tokens 与输入同公式。
- **答复**：接受默认建议

### A29. 统计日期边界、CSV 与内存容量
- **依据**：`docs/usage.md:12,36,75-79,93,97-99,102,119`
- **问题**：
  - ① `range=today|7d|30d` 的 7d/30d 是含今日共 7/30 个本地自然日，还是「过去 7×24 小时」？自定义 `from`/`to` 是否包含两端？切日按 `t.In(time.Local).Format("2006-01-02")` 吗？用户改系统时区后同一天记录归属哪个文件（按写入时刻本地日期还是 UTC 日期）？
  - ② `range` 与 `from/to` 同时传时谁优先？`groupBy` 缺省值？
  - ③ `usage.md:99`「导出 CSV 明细（可选参数 `groupBy`）」中明细与分组互斥，到底导出明细还是聚合？CSV 列顺序与时间格式（UTC RFC3339 还是本地）？
  - ④ 「启动时加载 90 天文件到内存聚合」的容量假设、内存预算与超限策略？跨日清理与刷新内存聚合的触发时机？
- **建议默认**：① 7d/30d 为含今日的 N 个自然日，`from/to` 闭区间，按写入时刻 `t.In(time.Local)` 切日、记录时间存 UTC RFC3339；② `from/to` 优先于 `range`，`groupBy` 默认 `day`；③ 无 `groupBy` 导出明细 CSV（列顺序按 `UsageRecord`），有 `groupBy` 导出聚合 CSV（列：date/provider/model/protocol/counter/requests/input_tokens/output_tokens/total_tokens/avg_duration_ms/avg_first_token_ms，按日期+维度升序）；④ 按 90 天 × 1000 请求/天（约 9 万条 ≈ 45MB）设计，超过 20 万条时告警并降级为最近 30 天明细 + 90 天按日聚合。
- **答复**：接受默认建议

### A30. 交互细节（日志、调试明细、测试连通、＋、主题、指标）
- **依据**：`docs/design.md:217,220`；`docs/ui.md:16,31,69,74,80-87`；`docs/usage.md:10,101,110,120`
- **问题**：
  - ① 「实时请求表」如何实现：轮询 `/api/logs`（间隔？）、SSE 还是 WebSocket？日志与 usage 是否共用同一内存记录？保留期是否共用 `usage.retentionDays`？
  - ② 「可按需开启调试明细」开关存在哪（主配置 `usage.debugDetails` 还是 UI 临时态）？开启后记录哪些字段、存哪里、保留多久？与 `usage.md:10,120`「不存 prompt 或响应内容」如何共存？详情抽屉展示哪些字段？
  - ③ 「测试连通」具体发什么请求、用哪个模型、是否计入消耗统计、判定标准、超时与展示字段？
  - ④ 左栏 `＋` 按钮的具体行为：打开「发现的应用」抽屉/页、手动添加自定义 provider，还是仅触发重新扫描？
  - ⑤ 主题（浅色/深色/跟随系统）如何持久化与生效（mygo-antdesign v2 视图只构建一次，切主题需 `ant.Apply` + 重建子树）？
  - ⑥ 指标缩写阈值与悬停精确值规则；「今日 vs 昨日对比」是否做？
  - ⑦ 空状态与首次启动引导的主操作文案；日志「跳转到对应 Provider」的落点？
- **建议默认**：① SSE `GET /api/logs/stream` + 首屏 `GET /api/logs?limit=200&...`，与 usage 共用记录与保留期；② `usage.debugDetails` 默认 false，开启后仅在内存环形缓冲保留最近 100 条脱敏请求/响应摘要，不落 JSONL、不进持久化 API、重启清空，UI 显示黄色警告；Drawer 展示 `UsageRecord` 全字段 + Counter 口径提示；③ 直调 `Service.Chat` 发 `messages=[{role:user,content:"ping"}]`, `max_tokens=1`, `stream=false`，用第一个启用模型，超时 15s，**计入 usage 并明确告知用户会产生消耗**；④ `＋` 打开「发现的应用」抽屉/页（含重新扫描），无候选时仍可打开显示空状态；⑤ 主配置 `ui.theme`（默认 `system`），`ant.Apply` + `win.Update` 重建根视图；⑥ ≥1000 缩写 K/M/B 保留 1 位小数、Tooltip 显整数，昨日对比 M4 再做；⑦ 空状态标题「未发现可用的本地模型来源」+ 主操作「重新扫描」+ 次操作「查看探测位置」，跳转切到该 Provider 详情页并预置日志筛选。
- **答复**：接受默认建议

---

## 7. 发布与里程碑

### A31. 更新身份、密钥与发布流程
- **依据**：`docs/updates.md:14,16-26,37-40,79-82,86-90,104-126`；`README.md:67`
- **问题**：实际仓库 `lishuangquan1987/model-proxy` 已存在（公开，当前仅 README.md + docs/），无 `mygo.json`、无 `CHANGELOG.md`、无 Release。请确认：
  - ① 仓库归属是否就是 `lishuangquan1987/model-proxy`？`identifier: "com.lishuangquan.model-proxy"`、`name: "Model Proxy"` / `slug: "model-proxy"`、首版 `0.1.0` 是否定值？（注意 MyGo 配置字段是 `name` + `slug` + `identifier`，没有 `appName`）
  - ② 更新源用 GitHub Releases（`v<version>`）还是 M4 就切国内镜像 `updates.url`（`github` 与 `url` 二选一、无 mirrors）？
  - ③ 谁执行 `mygo keygen` 并保管私钥？CI Secret 名称与 tag 触发的 GitHub Actions 流水线是否启用？是否加 CI 校验「tag 去前缀 == `mygo.json.version`」？
  - ④ `CHANGELOG.md` 是否由你在首版发布前创建并维护 `## <version>` 章节？
  - ⑤ macOS 公证 / Windows 安装包签名证书是否具备，首版是否跳过系统级签名？
  - ⑥ M1–M3 是否关闭自动更新，M4 才启用更新签名？
- **建议默认**：① 沿用现有仓库 + `identifier: com.lishuangquan.model-proxy` + `name: "Model Proxy"` / `slug: "model-proxy"` + `0.1.0`；② 首版 GitHub Releases + `v<version>`，镜像 M4+ 可选；③ 你生成 Ed25519 密钥对并保管私钥，CI Secret `MYGO_UPDATER_PRIVATE_KEY`，加 tag/config 一致性校验；④ 是；⑤ 首版跳过系统签名并说明安装安全提示；⑥ 是。
- **答复**：接受默认建议

### A32. 里程碑验收标准与 CLI 参数
- **依据**：`docs/design.md:153,245-254`；`docs/ui.md:100-106`；`docs/providers/workbuddy.md:155-167`
- **问题**：
  - ① 启动参数清单与优先级：是否支持 `--headless`（不创建 MyGo 窗口但保持 Gin）、`--data-dir`、`--host`、`--port`、`--version`、`--help`？优先级 CLI > env > 配置文件 > 默认？headless 下 SIGINT/SIGTERM 如何退出？
  - ② M1–M5 每个里程碑的可运行验收标准/命令（例如 M1：`go test ./...` + `--headless` 启动 + curl `/workbuddy/v1/models` 与 mock 上游 chat 成功）？
  - ③ 目标平台矩阵（见 A2）与 M5「新增 `coder` provider」的验收是否要求真实本机登录态，还是用 `httptest` 模拟上游即可？
- **建议默认**：① 参数清单如上，优先级 CLI > env > 配置文件 > 默认，SIGINT/SIGTERM 走统一优雅关闭；② M1 含 `--headless` + mock 上游端到端测试，M2 含 Anthropic SSE golden 测试，M3 含 UI 启停/状态持久化验收，M4 含统计导出/打包/更新验收，M5 用 `httptest` + 真实发现路径验证；③ 见 A2，M5 不要求真实 coder 登录态。
- **答复**：接受默认建议

---

## 附：答复汇总模板（可选）

可直接复制下面模板填写后发回：

```text
除以下外全部按建议默认：
A1: 
A2: 
...
（C1–C6 若有单独结论请注明）
```
