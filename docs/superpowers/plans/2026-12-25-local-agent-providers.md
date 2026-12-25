# 本地智能体模型来源（DSH / Claude Code / Codex）实现计划

> **面向 AI 代理的工作者：** 必需子技能：使用 superpowers:subagent-driven-development（推荐）或
> superpowers:executing-plans 逐任务实现此计划。步骤使用复选框（`- [ ]`）语法来跟踪进度。

> **执行状态（2026-12-25）：** 全部任务已完成。实现期间对配置组合、URL 语义与流式边界做了经独立
> 审查确认的修正；最终设计以 [`docs/design/providers/local-agents.md`](../../design/providers/local-agents.md)
> 和 `HANDOFF.md` §15 为准。验证记录（全量测试、真实 E2E、桌面验收与已知非阻断限制）见这些文档。

**目标：** 把 DSH、Claude Code、Codex 当前配置实际使用的模型，接入为与其他 Agent 共享的 OpenAI /
Anthropic 兼容模型 API。

**架构：** 三个 provider 各自读取本机配置与显式 API 凭据，经共享的 `localagent` 运行时和两个新增上游
协议客户端（Anthropic Messages、OpenAI Responses）调用模型；DSH 复用现有 OpenAI Chat Completions
编码器。所有对外协议、鉴权、别名、用量与流式响应继续使用现有网关。

**技术栈：** Go 1.27.3、纯 Go、`gopkg.in/yaml.v3`、`github.com/pelletier/go-toml/v2`、现有
`internal/wire/openai`、Gin 路由与 `httptest`。

---

### 任务 1：Anthropic Messages 上游客户端

**文件：**
- 创建：`internal/wire/anthropic/chat.go`
- 创建：`internal/wire/anthropic/chat_test.go`

- [x] **步骤 1：写编码与 SSE 解码失败测试。** 在 `chat_test.go` 覆盖：
  - system/developer 合并到 `system`，user/assistant/tool_result/tool_use/thinking 的原顺序；
  - `max_tokens` 缺省填 4096，`max_completion_tokens` 优先，`temperature/top_p/top_k/stop_sequences`；
  - tool schema 的 `input_schema`、`tool_choice` 的 `auto/any/tool`；无工具时拒绝指定工具的拒绝行为；
  - `thinking.budget_tokens` 存在时发送 `thinking:{"type":"enabled","budget_tokens":N}` 且 budget 小于
    max_tokens；从 effort 映射 budget 时必须满足同一约束；
  - SSE：`message_start`、`content_block_start/delta/stop`（thinking、signature、text、tool_use）、
    `message_delta`、`message_stop` 产生 start、reasoning、signature、text、tool call start/delta、finish
    的正确顺序；一次响应中多个工具调用；`stop_reason=tool_use` → `FinishToolCalls`；
    `max_tokens` → `FinishLength`；`stop_sequence` 保留序列；
  - 取消/emit 错误停止读取；`event: error` 的 Anthropic 类型映射到 core 错误。

- [x] **步骤 2：运行测试确认缺失。** `go test ./internal/wire/anthropic -count=1` 预期因包不存在失败。

- [x] **步骤 3：实现 `EncodeChatRequest(req core.ChatRequest) ([]byte, error)` 与
  `DecodeSSE(r *bufio.Reader, emit func(core.StreamEvent) error) error`。**
  请求结构使用以下字段名（Anthropic 原生大小写不转换）：
  `model, max_tokens, system, messages, tools, tool_choice, temperature, top_p, top_k, stop_sequences,
  thinking, stream`；永远发送 `stream:true`。系统文本用 `[{type:"text",text:...}]`；消息块只用
  `text` / `image`（data URI 解成 base64+media_type，http URL 使用 url source）/ `tool_use` /
  `tool_result` / `thinking` / `redacted_thinking`。工具调用参数字符串需解析成 JSON 对象；非法参数返回
  `invalid_request` 错误。解码只根据 `data` JSON 的 `type` 分流，事件中缺 `message_start` 时在首个需要
  事件前补 `EventStart`。schema 验证通过 `json.Valid`，不重新排序工具参数。

- [x] **步骤 4：运行定向测试与格式化。**
  `gofmt -w internal/wire/anthropic; go test ./internal/wire/anthropic -count=1 -v` 预期 PASS。

- [x] **步骤 5：自审并提交。**
  `git add internal/wire/anthropic && git commit -m "feat(wire): add Anthropic Messages upstream client"`。

### 任务 2：OpenAI Responses 上游客户端

**文件：**
- 创建：`internal/wire/responses/chat.go`
- 创建：`internal/wire/responses/chat_test.go`

- [x] **步骤 1：写编码与 SSE 解码失败测试。** 在 `chat_test.go` 覆盖：
  - system/developer → `instructions`；user text/image、assistant text/tool call、tool result →
    `input` items（`message` / `function_call` / `function_call_output`），按原顺序；不发送空项；
  - `tools:[{type:"function",name,description,parameters}]`、`tool_choice`、`max_output_tokens`、
    `temperature`、`top_p`、`reasoning:{effort:...}`、`stream:true`、`store:false`；
  - 用真实观测到的事件形状：`response.created` → start；`response.reasoning_text.delta` 和
    `response.reasoning_summary_text.delta` → reasoning；`response.output_text.delta` → text；
    `response.output_item.added` 的 `function_call`（`call_id`、`name`、`output_index`）→ tool start，
    `response.function_call_arguments.delta` → tool delta；`response.completed` → finish；
    `response.incomplete` 的 `incomplete_details.reason=max_output_tokens` → `FinishLength`；
  - 存在 function_call 时 completed 即使 status=completed 也必须用 `FinishToolCalls`；
  - `response.failed`/`error` 事件变成带 code 的 core 错误；SSE 多行 data、取消与 emit 错误可靠传播。

- [x] **步骤 2：运行测试确认缺失。** `go test ./internal/wire/responses -count=1` 预期失败。

- [x] **步骤 3：实现 `EncodeChatRequest(req core.ChatRequest) ([]byte, error)` 与
  `DecodeSSE(r *bufio.Reader, emit func(core.StreamEvent) error) error`。**
  `input` 的正文采用 `[{type:"input_text",text}]` / `[{type:"input_image",image_url}]`；
  assistant 文本用 `role:"assistant",content:[{type:"output_text",text}]` 或字符串，但 tool call 与
  tool result 必须用顶层 `function_call`（`call_id`, `name`, `arguments`）/ `function_call_output`
  （`call_id`, `output`）；图片中文档的顺序与多段内容不能丢失。按 `output_index` 和 `item.id` 关联
  function call；用递增工具序号而非 output_index 作为对外 `Index`。未知 SSE 事件忽略，缺终止事件时仅当
  EOF 时补 `FinishStop`；`response.failed` 不得伪装成成功。

- [x] **步骤 4：运行定向测试并格式化。**
  `gofmt -w internal/wire/responses; go test ./internal/wire/responses -count=1 -v` 预期 PASS。

- [x] **步骤 5：自审并提交。**
  `git add internal/wire/responses && git commit -m "feat(wire): add OpenAI Responses upstream client"`。

### 任务 3：共享本地 Agent provider 运行时

**文件：**
- 创建：`internal/providers/localagent/provider.go`
- 创建：`internal/providers/localagent/provider_test.go`

- [x] **步骤 1：写生命周期与协议调度测试。** 用子包测试桩/内存 Source 覆盖：
  - `Warm` 成功后 `Status` 为 ready，含来自于 snapshot 的脱敏 Details 与 Account；失败时按
    `LoadError.State` 为 needs_login/degraded，并保存安全消息；
  - `Models` 每次读取 Source.Load 并返回 `SourceLive` 的目录；失败不返回旧目录；`Chat` 使用已加载
    快照并按协议选择 OpenAI Chat Completions、Anthropic Messages、Responses 编码器和 URL 拼接；
  - 缺 `/v1` base URL 的 OpenAI 路由自动使用 `/v1/chat/completions`（带 `/v1` 的 base 只加
    `/chat/completions`），Anthropic 使用 `/v1/messages`，Responses 使用 `/responses`；
  - 401 → needs_login、403 → permission、402/429 → rate_limited、400/422 → invalid_request、
    5xx/网络 → upstream_unavailable；错误不泄漏合成 token；读取失败时不继续用旧快照；
  - `Refresh` 重读配置；并发 Models/Warm 不产生数据竞争；`Close` 不泄漏资源。

- [x] **步骤 2：运行测试确认缺失。** `go test ./internal/providers/localagent -count=1` 预期失败。

- [x] **步骤 3：实现运行时类型。** 核心 API：
  ```go
  type Protocol string
  const (
      ProtocolOpenAIChat Protocol = "openai-completions"
      ProtocolAnthropic Protocol = "anthropic-messages"
      ProtocolResponses Protocol = "responses"
  )
  type Endpoint struct { Protocol Protocol; BaseURL, APIKey string }
  type Snapshot struct {
      Models []core.Model
      Endpoint Endpoint
      Account string
      Details []core.Detail
  }
  type Source interface {
      Load(context.Context) (Snapshot, error)
      ConfigFields() []core.ConfigField
      GetConfig() json.RawMessage
      SetConfig(context.Context, json.RawMessage) error
  }
  type LoadError struct { State core.State; Message string }
  func (e *LoadError) Error() string
  func LoadErrorf(state core.State, format string, args ...any) error
  type Provider struct { ... }
  func New(meta core.Meta, client *http.Client, source Source) *Provider
  ```
  `Provider` 实现 `core.Provider`、`core.Refresher`、`core.Diagnoser`、`core.Configurable` 和可选的
  `Warm(context.Context) error`。`reload` 用独立互斥串行化 Source.Load，再用短锁提交快照，保证
  `Status` 不读盘/不联网且不受加载阻塞。`Chat` 调用对应 wire 编码器，设置
  `Content-Type: application/json` 与鉴权头（Bearer / Anthropic `x-api-key` 由协议决定），HTTP 非 2xx
  读取限长正文并脱敏映射 core 错误；SSE 交给协议解码器；客户端取消/emit 错误停止读取。
  `Snapshot.Endpoint.BaseURL` 与 APIKey 只在内存，不出现在日志。

- [x] **步骤 4：实现 provider 状态/目录/配置转发。**
  `Status` 从内存返回 `State/Account/Message/Details`；`Models` 返回 `core.Catalog{Models: copy,
  Source:SourceLive, FetchedAt:now}`；`Diagnose` 返回当次 Details 和最近安全错误；`ConfigFields/
  GetConfig/SetConfig` 转发 Source。`SetConfig` 成功后立即重读（失败通过 Status 可见，不把错误吞掉）。

- [x] **步骤 5：运行测试并提交。**
  `gofmt -w internal/providers/localagent; go test ./internal/providers/localagent -count=1 -v`，然后
  `git add internal/providers/localagent && git commit -m "feat(provider): add shared local-agent provider runtime"`。

### 任务 4：DSH 配置读取与 `dsh` provider

**文件：**
- 创建：`internal/providers/dsh/config.go`
- 创建：`internal/providers/dsh/provider.go`
- 创建：`internal/providers/dsh/config_test.go`
- 创建：`internal/providers/dsh/provider_test.go`

- [x] **步骤 1：写合成配置测试。** 在临时 HOME/DSH_HOME 下用合成 YAML 文件覆盖：
  - 解析 `@deepseek-ai/dsh-llm-pi-ai` 的 `providers`、`apiKeyEnv/baseURL/api/models` 与
    `@deepseek-ai/dsh-llm-pi-ai/provider` 的插入路由；支持 `api: openai-completions`；
  - 模型 `id/name/contextWindow/maxTokens/input`、`reasoningEfforts` 到 `core.Model`；
    缺失的 reasoning 不能伪造档位；未知 `api` 返回 `LoadError{State:StateDegraded}`；
  - `.credentials.yaml` 的 `refs` 中按 `apiKeyEnv` 取值，refs 优先于进程 env；
    缺 ref/env → needs_login；配置文件不存在 → needs_login；坏 YAML → degraded；
    配置中不允许出现/读出无关键里的文字到错误消息；
  - 路径优先级 config.home/profile → DSH_HOME/DSH_PROFILE → `~/.dsh/profiles/desktop`；
    生成 config 字段 `home`, `profile`；
  - 首个 `Load` 快照的 Details 包含配置文件路径、协议、上游 host 与模型数，绝不含 `apiKey`。
- [x] **步骤 2：运行失败测试。** `go test ./internal/providers/dsh -count=1` 预期失败。
- [x] **步骤 3：实现配置解析。** `New` 实现 `providers.Plugin` 的 `New` 回调：解析 JSON
  `{home,profile}`（未知字段用标准 logger 警告，遵循 WorkBuddy 风格），用 `yaml.v3` 读用户层
  `cordis.patch.yml`。`Load` 通过 `localagent.Source` 返回需要字段；只读文件，不启动 DSH。
  `V1` 只支持 `api: openai-completions`，base URL 无 `/v1` 或为其它值时保留原值给运行时拼接。
- [x] **步骤 4：实现 `Kind`/`New`/provider 测试。** `Kind = discovery.Kind{ID:"dsh", Name:"DeepSeek Harness"}`；
  构造后 `Meta.ID == "dsh"`；`Load` 成功时模型目录为配置的 7 个（合成测试用 2 个）；
  `Warm` 不访问 HTTP（假 client 断言零调用）。
- [x] **步骤 5：运行测试并提交。** `gofmt` + `go test ./internal/providers/dsh -count=1 -v`；
  `git add ... && git commit -m "feat(dsh): add DeepSeek Harness model provider"`。

### 任务 5：Claude Code 配置读取与 `claude-code` provider

**文件：**
- 创建：`internal/providers/claudecode/config.go`
- 创建：`internal/providers/claudecode/provider.go`
- 创建：`internal/providers/claudecode/config_test.go`
- 创建：`internal/providers/claudecode/provider_test.go`

- [x] **步骤 1：写合成配置测试。** 覆盖临时 `CLAUDE_CONFIG_DIR/settings.json`：
  - `env.ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`（Bearer）或 `ANTHROPIC_API_KEY`（x-api-key）优先
    级与缺失状态；`ANTHROPIC_MODEL`、各 `ANTHROPIC_DEFAULT_*_MODEL`、`ANTHROPIC_REASONING_MODEL`
    去重后作为模型目录；缺 base URL/模型/凭据分别为 needs_login/degraded；
  - 不读 `.claude.json`、credentials、OAuth 字符串；缺文件 → needs_login；坏 JSON → degraded；
  - `configDir` 覆盖优先于 `CLAUDE_CONFIG_DIR`、用户目录默认；Details 只包含路径、主机、模型数与协议；
  - 合成 token 不出现在 Status/Details/错误。
- [x] **步骤 2：运行失败测试。** `go test ./internal/providers/claudecode -count=1` 预期失败。
- [x] **步骤 3：实现配置读取。** `settings.json` 只解 JSON 的 `env` 和可选顶层 `model`。`Load` 返回
  protocol 固定 `anthropic-messages`、base URL 原值、内存 token、`Models`（Tools=true；图片能力不从
  配置猜；提供 BudgetToken 推理通道），Account 用 endpoint host。`New` 支持 JSON `configDir`；
  配置变更/新文件通过 Warm/Models 重新读取。
- [x] **步骤 4：用 httptest 断言 provider 发到 `/v1/messages` 的请求含**
  `anthropic-version: 2023-06-01`、正确鉴权、`stream:true`、工具与模型正确；`Status` 不访问假 client。
- [x] **步骤 5：运行测试并提交。** `gofmt` + `go test ./internal/providers/claudecode -count=1 -v`；
  `git add ... && git commit -m "feat(claudecode): add Claude Code configured-model provider"`。

### 任务 6：Codex 配置读取与 `codex` provider

**文件：**
- 创建：`internal/providers/codex/config.go`
- 创建：`internal/providers/codex/provider.go`
- 创建：`internal/providers/codex/config_test.go`
- 创建：`internal/providers/codex/provider_test.go`

- [x] **步骤 1：写合成配置测试。** 临时 `CODEX_HOME/config.toml` 覆盖：
  - 顶层 `model_provider` 取 `[model_providers.<name>]` 的 `base_url/wire_api/
    experimental_bearer_token/env_key`；`wire_api` 非 `responses` → degraded；
  - `model` 为默认与模型目录 fallback；读取 `model_catalog_json` 或同目录 `models.json`；
    `slug`（不是 id）→ `core.Model.ID`，`display_name`、`context_window`、`input_modalities`、
    `supported_reasoning_levels[].effort` 映射；只列 `visibility=="list"` 与 `supported_in_api != false`；
  - token 缺失 → needs_login；坏 TOML → degraded；不支持 OAuth（`auth.json` 的 tokens 字段不被读取）；
  - HOME/CODEX_HOME 优先级、`home` 覆盖、Details 不含 token。
- [x] **步骤 2：运行失败测试。** `go test ./internal/providers/codex -count=1` 预期失败。
- [x] **步骤 3：实现配置读取。** `github.com/pelletier/go-toml/v2` 解析
  `config.toml` 到带指针/`map[string]any` 的结构；读取显式 bearer 或 env。`Load` 返回
  protocol `responses`、base URL、模型目录；`New` 支持 JSON `home`。模型目录读取失败不上网络。
- [x] **步骤 4：用 httptest 断言 provider 发到 `/responses` 的 JSON 包含**
  `stream:true`、`store:false`、Responses tool 数组及正确 `Authorization: Bearer`；`Status` 不访问假
  client；模型 `reasoningEfforts` 映射到 `core.Capabilities.Efforts`。
- [x] **步骤 5：运行测试并提交。** `gofmt` + `go test ./internal/providers/codex -count=1 -v`；
  `git add ... && git commit -m "feat(codex): add Codex configured-model provider"`。

### 任务 7：注册、默认配置和文档

**文件：**
- 修改：`cmd/model-proxy/main.go`（插件列表）
- 修改：`internal/gateway/config.go`（DefaultConfig 的三个新 provider 默认 `{"enabled":true}`）
- 修改：`internal/gateway/config_test.go`（默认配置断言）
- 修改：`internal/server/server_test.go`（state/provider 路由测试如受影响）
- 创建：`docs/design/providers/local-agents.md`
- 修改：`README.md`、`docs/design/design.md`、`docs/design/interfaces.md`、`docs/design/discovery.md`

- [x] **步骤 1：注册 `dsh`、`claude-code`、`codex` 的 `Plugin{Kind, New}` 到 main.go 的 `plugins`。**
  确认 New 失败时日志不输出原始 secret；验证 `/api/state` 与现有 UI provider 列表列出三项。
- [x] **步骤 2：DefaultConfig 添加三条 `enabled:true` 默认项；** 现有用户配置经 canonicalize 自动补齐，
  明确默认启用与 WorkBuddy 一致。更新所有会断言 provider 数量/默认 JSON 的测试。
- [x] **步骤 3：补 config/runtime 集成测试：** `setupRuntime` 启动后只轮询 `/api/state` 能让新
  provider 进入 ready（用隔离的临时 HOME/DSH_HOME/CLAUDE_CONFIG_DIR/CODEX_HOME 和合成配置，不触真实
  凭据）；禁用的 provider 不 Warm；`/dsh/v1/models`、`/claude-code/v1/models`、`/codex/v1/models` 经标准
  路由返回模型形状；无 provider key 也可访问。
- [x] **步骤 4：写 provider 文档。** 记录三者的配置/凭据位置、协议、限制、base URL 与接入示例
  （`sk-local` 占位 key）。更新 README provider 表与 docs 的 “新增本地 Agent” 说明：`coder/codex`
  占位替换为实际 `claude-code/codex/dsh`；不夸大支持官方 OAuth。
- [x] **步骤 5：运行 full tests 并提交。**
  `gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`、
  `git add ... && git commit -m "feat: wire local-agent providers into gateway and docs"`。

### 任务 8：真实 E2E、独立审查与最终验收

- [x] **步骤 1：启动隔离数据目录的 headless 网关**（另取端口），用真实当前配置做小请求：
  - `/dsh/v1/chat/completions`、`/claude-code/v1/messages`、`/codex/v1/chat/completions` 各一发
    `stream:true` 的短请求，断言有文本/推理/工具结束事件；模型列表三个都有当前预期模型；
  - WorkBuddy 用现有凭据验证 `/workbuddy/v1/models` 与一个最小请求仍可用；不打印 token。
  - 先做一次工具调用 E2E，确认三个来源都能把工具调用按 OpenAI/Anthropic 契约返回。
- [x] **步骤 2：独立审查。** 给未参与实现的子智能体任务、规格、diff、测试结果，重点查协议转换、
  凭据泄漏、状态刷新、默认启用与并发；修复 P0/P1 并复核通过。
- [x] **步骤 3：构建并打开桌面程序（新端口/临时数据目录）**，通过 UI 能看到新 provider 状态和模型；
  由独立外部客户端（curl/httpx）用 OpenAI/Anthropic 标准协议调用成功。保存验收证据到文档/交付摘要，
  不在仓库里包含任何凭据。
- [x] **步骤 4：更新 HANDOFF/记录最终状态，提交并尝试推送；** 确认工作树干净、`main` 最终包含
  新功能（如当前分支未合并时按项目流程整合），目标完成时调用 `update_goal` 标记 complete。
