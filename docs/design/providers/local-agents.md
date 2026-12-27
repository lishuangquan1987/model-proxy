# 本地智能体 provider：DeepSeek Harness / Claude Code / Codex / DeepSeek TUI / Qwen Code / OpenCode

日期：2026-12-25（2026-12-27 增补 DeepSeek TUI / Qwen Code / OpenCode）

`dsh`、`claude-code`、`codex`、`deepseek`、`qwen`、`opencode` 是六个本地模型来源 provider。Model Proxy 只读取这些应用已经显式配置的模型、端点和 API 凭据，再通过现有 OpenAI / Anthropic 入站协议转发模型调用。

它们不启动对应 CLI，不调用这些应用自己的工具、文件访问或会话，也不借用 OAuth / 订阅登录态。模型 id 在不同 provider 前缀下互不冲突；DSH 内部的 WorkBuddy 连接器仍由 `/workbuddy` 提供，不在 `/dsh` 重复导入。

## 入口

| provider id | 名称 | OpenAI 入口 | Anthropic 入口 | 默认启用 |
| --- | --- | --- | --- | --- |
| `dsh` | DeepSeek Harness | `/dsh/v1/chat/completions` | `/dsh/v1/messages` | 是 |
| `claude-code` | Claude Code | `/claude-code/v1/chat/completions` | `/claude-code/v1/messages` | 是 |
| `codex` | Codex | `/codex/v1/chat/completions` | `/codex/v1/messages` | 是 |
| `deepseek` | DeepSeek TUI | `/deepseek/v1/chat/completions` | `/deepseek/v1/messages` | 是 |
| `qwen` | Qwen Code | `/qwen/v1/chat/completions` | `/qwen/v1/messages` | 是 |
| `opencode` | OpenCode | `/opencode/v1/chat/completions` | `/opencode/v1/messages` | 是 |

每个前缀下还有 `GET /{provider}/v1/models`，与原有协议一样支持 OpenAI 和 Anthropic 两种列表形状。六个 provider 都由 `cmd/model-proxy/main.go` 的插件表注册，并加入 `gateway.DefaultConfig()`；已有配置缺少这六个键时会在加载时补回默认启用项，不会覆盖已有的显式配置。

OpenAI SDK 的 `base_url` 填到 `/v1`，例如 `http://127.0.0.1:5678/dsh/v1`。Anthropic SDK / Claude Code 的 `ANTHROPIC_BASE_URL` 填到 provider 这一层，例如 `http://127.0.0.1:5678/claude-code`。仅显式回环且 `server.apiKey` 为空时，客户端 API key 可填任意非空占位符；已自动生成或手动设置 `server.apiKey` 时必须填实际网关访问令牌。若为该 provider 单独配置了 `apiKey`，则使用该 provider 的专属 key（覆盖网关令牌）。

六个 provider 共用统一的流式/非流式、工具调用、别名/白名单、模型能力校验、鉴权、日志与本地用量统计。它们只做模型调用，不借用这些应用自身的本地执行能力。

## 配置读取与凭据

路径优先级为：provider 配置块里的覆盖字段（`home` / `profile` / `configDir` / `configPath` / `authFile`）→ 对应环境变量 → 平台默认用户目录（OpenCode 在目录中按 `opencode.jsonc` → `opencode.json` 的顺序取第一个存在的文件）。读取本地文件是只读操作；`Warm`、`Refresh` 与 `Models` 不会探测上游，也不发起生成请求。

凭据只在进程内存的快照里使用，不写回 Model Proxy 的 `config.json`，也不会出现在 `/api/state`、诊断、错误摘要或用量记录中。状态、诊断展示配置路径、模型目录路径、上游 `scheme://host`、协议、模型数量、路由名与凭据引用名（只显示引用名称，不显示值）；错误文本会脱敏和限长。

### `dsh`（DeepSeek Harness）

- **配置位置**：`DSH_HOME`（默认 `~/.dsh`）下 `profiles/<DSH_PROFILE 或 desktop>/cordis.patch.yml`，以及优先级更高的 `$DSH_HOME/cordis.patch.yml`。两个 patch 按 profile → home 顺序组合；provider 配置可覆盖 `home` 与 `profile`（profile 名不能包含路径分隔符）。
- **读取的路由**：`@deepseek-ai/dsh-llm-pi-ai` 行的 `providers` 字典，以及 `@deepseek-ai/dsh-llm-pi-ai/provider` 行。`providers` 每次声明整体替换上一层的字典；provider 行属于插入项，组合顺序上覆盖同路由的字典项。这对应 DSH 的 patch 组合语义，而不按文本行号猜优先级。
- **凭据**：每个站点的 `apiKeyEnv` 先在 `<DSH_HOME>/.credentials.yaml` 的 `refs.<名称>` 里解析，再回退到进程环境变量 `<名称>`。`refs` 优先于环境变量；任一站点未配置凭据时状态为 `needs_login`。空 `apiKeyEnv` 视为该站点无鉴权请求。
- **协议**：只支持 `api: openai-completions`，上游复用 `internal/wire/openai`。多个站点（`providers` 字典的键）各自声明 `baseURL` 与 `apiKeyEnv`，请求按模型所属站点使用对应的端点与凭据，不猜测、不混用。任一站点协议不受支持、端点非法、没有模型或凭据缺失时整体失败关闭（fail-closed），不会静默跳过该站点。
- **多站点模型命名**：仅一个站点时对外模型 ID/名称保持配置原值。配置多个站点时对外模型 ID 与显示名都加 `<站点>-` 前缀（站点是 `providers` 的键，不是 `displayName`）：例如站点 `yofc` 的 `deepseek-v4.1-flash-1214` 暴露为 `yofc-deepseek-v4.1-flash-1214`。不同站点的同名原始模型靠前缀区分；加前缀后仍与另一模型冲突时 `degraded` 并提示冲突站点。客户端用带前缀的模型 ID 调用 `/dsh/v1/*`，转发上游前恢复该站点声明的原始模型 ID。
- **模型元数据**：模型 `id/name`、`contextWindow`、`maxTokens`、`input` 含 `image`、`reasoningEfforts`。路由或模型的容量未填时使用 DSH 默认值 1,000,000 上下文 / 128,000 最大输出。`reasoningEfforts: false` 表示无推理档位；映射里的非 `off`、非空 wire value 是暴露给上游的 effort 拼写（例如 `max: ultra` 暴露 `ultra`）。`input` 含 `image` 时标记图片能力；能力默认 `Tools=true`。
- **路径拼接**：`openai-completions` 在配置的 base URL 后直接追加 `/chat/completions`（与 OpenAI SDK/DSH 一致），不会自动插入 `/v1`。因此 `https://ai-router.yofc.com` 会请求 `https://ai-router.yofc.com/chat/completions`；base 自带 `/v1` 时仍请求 `/v1/chat/completions`。

示例（仅结构，`baseURL` 与凭据引用名按实际配置）：

```yaml
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      example:
        apiKeyEnv: EXAMPLE_API_KEY
        api: openai-completions
        baseURL: https://router.example
        models:
          - id: example-model
            contextWindow: 262144
            maxTokens: 8192
```

**v1 的范围限制**：不读 DSH 的基础 bundle 或 CLI `--patch` overlay，只组合上述两个确定的用户 patch 文件；`disabled`、`headers`、`compat`、`defaultInput`、`modelOverrides` 等未建模字段目前不会生效（会被忽略）。如果当前 DSH 配置依赖这些字段的语义，应先用最小显式路由配置或等待后续支持；不要把它当作完整的 DSH 配置兼容层。

### `claude-code`（Claude Code）

- **配置位置**：`CLAUDE_CONFIG_DIR`（默认 `~/.claude`）下的 `settings.json`；provider 配置可覆盖 `configDir`。读取其中的 `env` 与可选顶层 `model`，不读取 `.credentials.json`、OAuth、keychain、`auth.json` 或历史会话。
- **必须显式配置**：`env.ANTHROPIC_BASE_URL` 存在才接入；没有则 `needs_login`。鉴权优先 `env.ANTHROPIC_AUTH_TOKEN`（`Authorization: Bearer`），其次 `env.ANTHROPIC_API_KEY`（`x-api-key`）；两者都没有则 `needs_login`。不读取 Claude Code 的 OAuth 登录态。
- **模型列表**：扫描 `env.ANTHROPIC_MODEL`、顶层 `model`、所有 `env.ANTHROPIC_DEFAULT_*_MODEL`、`env.ANTHROPIC_REASONING_MODEL`、`env.CLAUDE_CODE_SUBAGENT_MODEL`，去重并保持稳定顺序。`sonnet` / `opus` / `haiku` / `fable` 四个别名按对应的 `ANTHROPIC_DEFAULT_*_MODEL` 解析；其它保留别名（如 `best`、`default`、`opusplan`）不展开，会按字面模型 ID 处理，建议直接配置实际模型 ID。
- **协议**：上游使用 `internal/wire/anthropic` 的 Anthropic Messages 协议，携带 `anthropic-version: 2023-06-01`。base URL 已以 `/v1` 结尾时在尾部追加 `/messages`，否则追加 `/v1/messages`。
- **能力**：配置里没有可靠的模型能力目录，v1 保守地固定 `Tools=true`、`Reasoning=true`、`Images=false`、不声明 reasoning 档位（thinking 预算通道仍可用）。若实际模型不支持其中某项，请求由上游返回错误。

示例（只展示结构，替换为实际模型与占位凭据）：

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "https://api.example",
    "ANTHROPIC_AUTH_TOKEN": "your-explicit-api-credential",
    "ANTHROPIC_MODEL": "your-model-id"
  }
}
```

### `codex`（Codex）

- **配置位置**：`CODEX_HOME`（默认 `~/.codex`）下的 `config.toml`；provider 配置可覆盖 `home`。读取顶层 `model_provider` 指向的 `[model_providers.<name>]`，只支持 `wire_api = "responses"`，其它值 `degraded`。不读取 `auth.json` 或 ChatGPT OAuth 登录态。
- **凭据**：优先 `experimental_bearer_token`，其次 `env_key` 指名环境变量的值；都没有则 `needs_login`。两个来源都只作为 Bearer token 发给当前 provider 的 `base_url`，不改用其它登录态。
- **模型目录**：`model_catalog_json` 可填绝对路径、相对 `CODEX_HOME` 的路径或 `~/...`；缺省读 `<CODEX_HOME>/models.json`。只暴露 `visibility == "list"` 且未被 `supported_in_api: false` 排除的条目，`slug` 是模型 ID；元数据取 `display_name`、`context_window`、`max_output_tokens`、`input_modalities` 含 `image`、`supported_reasoning_levels[].effort`。目录里被显式排除的默认模型不会回加；若目录缺失，或目录没有列出该默认模型且未显式排除它，会把 `config.toml` 的 `model` 作为回退模型加入。回退只声明 `Tools=true`，不伪造上下文、推理或 effort 档位。
- **协议与路径**：上游复用 `internal/wire/responses` 的 OpenAI Responses 流式协议；在 base URL 后直接追加 `/responses`，不自动插入 `/v1`。

示例（仅结构）：

```toml
model = "your-model-id"
model_provider = "example"
model_catalog_json = "models.json"

[model_providers.example]
name = "Example"
base_url = "https://api.example"
wire_api = "responses"
env_key = "EXAMPLE_API_KEY"
```

**范围限制**：只建模上述显式 API 配置；Codex 的其它 provider 字段、`model_reasoning_effort` 对能力的暗示、自定义 provider headers、OAuth 等不会生效。

### `deepseek`（DeepSeek TUI）

- **配置位置**：`configPath` > 环境变量 `DEEPSEEK_CONFIG_PATH` > `<home>/config.toml`；`home` 覆盖字段 > `~/.deepseek`。只读用户级 `config.toml`（TOML）。
- **生效路由**：顶层 `api_key` / `base_url` / `default_text_model` / `provider` / `model`。`provider` 缺省 `deepseek`，用于选择 `[providers.<provider>]` 表；表中 `api_key`、`base_url` 回退顶层同名值，表不存在时只用顶层。模型 ID 按 provider 表的 `model` / `default_text_model`、顶层 `default_text_model`、顶层 `model` 的顺序收集并去重，至少一个。
- **协议与鉴权**：上游为 OpenAI Chat Completions，`Authorization: Bearer <api_key>`。`base_url` 必须是绝对 http(s) URL（不得含 userinfo）；按实际服务地址填写，`/v1` 不会自动补，localagent 只在末尾追加 `/chat/completions`。
- **凭据**：仅使用配置中的 `api_key`（表值优先，否则顶层）；空值 → `needs_login`，不读 `.env`、OAuth 或其他登录态。
- **模型元数据**：`id = name =` 配置的模型 ID；能力保守固定 `Tools=true`、`Reasoning=false`、`Images=false`；容量为 0（不伪造）。
- **状态**：文件不存在/空 `api_key` → `needs_login`；TOML 解析失败、无模型、`base_url` 缺失或非法 → `degraded`。Details 为 `DeepSeek 配置`（文件路径）、`上游`（`scheme://host`）、`上游协议`、`provider`、`模型数`。
- **范围限制**：不读项目级 overlay、`.env` 或 CLI `--config`，不自动发现上游 `/models`，不修改 DeepSeek TUI 配置。

示例（仅结构）：

```toml
provider = "openai"
default_text_model = "your-model-id"

[providers.openai]
base_url = "https://api.example/v1"
api_key = "your-explicit-api-credential"
model = "your-model-id"
```

### `qwen`（Qwen Code）

- **配置位置**：`configDir` 覆盖字段 > 环境变量 `QWEN_HOME` > `~/.qwen`；读取 `<configDir>/settings.json`（支持 JSONC 注释与尾逗号）及同目录 `.env`（仅作凭据回退）。
- **模型声明**：`settings.json` 的 `modelProviders` 是 `providerID → 模型数组`。`providerProtocol[providerID]` 可覆盖协议类型，缺省用 providerID。支持 `openai`（`wireApi` 缺失或 `chat-completions` → OpenAI Chat，`responses` → OpenAI Responses）、`openai-responses`（缺省 OpenAI Responses，但显式 `wireApi` 可覆盖为 Chat 或 Responses）以及映射到这两类 OpenAI 协议的自定义 providerID；`wireApi` 优先于基础协议。`anthropic` 固定 Anthropic Messages，模型上非空 `wireApi` 会被判为配置错误。`gemini`、`vertex-ai`、`qwen-oauth` 等其它类型不支持；`modelProviders` 中一旦出现，整个 provider `degraded` 并指出类型，不静默跳过。
- **凭据**：每个模型用 `envKey`；缺省按最终协议取 `OPENAI_API_KEY`（OpenAI Chat / Responses）或 `ANTHROPIC_API_KEY`（Anthropic）。解析顺序与 Qwen Code 一致：进程环境变量 > `<configDir>/.env` 的 `KEY=VALUE`（支持 dotenv 引号与行内注释）> settings 的 `env[envKey]`（最低）。任一模型解析不到凭据 → `needs_login`，消息列出 envKey/provider/模型名（不列值）；每个模型使用自己 `envKey` 解析到的凭据（可与其他模型不同）。
- **baseUrl**：模型 `baseUrl` 优先，必须为绝对 http(s) URL；仅 providerID 为 `openai` 时缺省 `https://api.openai.com/v1`、为 `anthropic` 时缺省 `https://api.anthropic.com`；其它 providerID 缺 `baseUrl` → `degraded`。
- **模型元数据**：`id` 必填；`name` 缺省等于 `id`；`contextWindow = generationConfig.contextWindowSize`（不得为负）；`images = generationConfig.modalities.image`；`Tools=true`、`Reasoning=false`、`MaxOutput=0`。
- **命名与路由**：只有一个 providerID 组时模型 ID 为裸 `id`；多个组时对外模型 ID 与显示名都加 `<providerID>-` 前缀。由于同一组内不同模型的 `wireApi`、`baseUrl`、`envKey` 可以不同，Qwen 始终使用按模型的 `Routes`（每模型自己的协议、端点、凭据与原始上游模型 ID）。组内重复 ID 或加前缀后冲突 → `degraded`。
- **状态与 Details**：settings 缺失或没有 `modelProviders` → `needs_login`；JSON/JSONC 解析失败、空模型组、模型缺 id、非法协议/`wireApi`/`baseUrl`/容量、命名冲突 → `degraded`。成功时 Details 包含 `Qwen Code 配置`、`Qwen Code .env`、`上游`（去重 host）、`上游协议`、`Qwen 提供商`、`模型数`；Account 为 providerID 列表。任一组失败即整体失败关闭。
- **范围限制**：只读用户级 `settings.json` + `<configDir>/.env` + 进程环境变量；不合并项目/本地 settings、`--settings` overlay、`security.auth.apiKey` 或 OAuth 存储；不新增 Gemini/Vertex 原生协议。

### `opencode`（OpenCode）

- **配置位置**：`configPath`（文件）> 环境变量 `OPENCODE_CONFIG`（文件）> `<configDir>/opencode.jsonc` > `<configDir>/opencode.json`；`configDir` 覆盖字段缺省为 `~/.config/opencode`。显式文件只读该文件；目录模式按 `.jsonc` → `.json` 取第一个存在的文件。文件按 JSONC 解析。
- **模型声明与协议**：`provider.<id>.npm` 选择上游协议：`@ai-sdk/openai-compatible` → OpenAI Chat，`@ai-sdk/openai` → OpenAI Responses，`@ai-sdk/anthropic` → Anthropic Messages；缺失或其它 npm → 整个 `opencode` `degraded` 并指出 provider id。`options.baseURL` 必填且须为绝对 http(s) URL（不含 userinfo）；缺失或非法 → `degraded`。
- **apiKey**：`options.apiKey` 可为字面值或含 `{env:NAME}` 引用（按进程环境变量替换；替换后为空视为未设置）。未设置时回退 OpenCode auth 文件：`authFile` 覆盖 > `XDG_DATA_HOME/opencode/auth.json` > `~/.local/share/opencode/auth.json` >（Windows）`%LOCALAPPDATA%/opencode/auth.json`，取第一个存在的候选（显式 `authFile` 只读该文件）。只接受 `{"<providerID>":{"type":"api","key":"..."}}` 的非空 key；忽略 OAuth 条目；都无 key → `needs_login`。需要 key 且 auth 文件损坏/不可读 → `degraded`。
- **模型元数据**：`models` 是 `上游模型ID → 配置` 的 map，按模型 ID 排序以保证确定性；`name` 缺省等于 key；`limit.context → ContextWindow`、`limit.output → MaxOutput`（不得为负）；能力保守固定 `Tools=true`、`Images=false`、`Reasoning=false`。没有含模型的 provider（`provider` 缺失或各 `models` 均为空）→ `needs_login`；没有模型的 provider 不参与命名与路由。
- **命名与路由**：仅一个含模型的 provider 时对外 ID 为裸模型 key；多个 provider 时对外 ID 与显示名都加 `<providerID>-` 前缀。始终使用按模型的 `Routes`（每模型自己的协议、baseURL、凭据、原始上游模型 ID）。前缀后仍冲突 → `degraded`。
- **状态与 Details**：成功时 Details 包含 `OpenCode 配置`（实际读取的文件路径）、`上游`（去重 host）、`上游协议`、`模型数`；若 API Key 来自 auth.json 回退，另显示 `OpenCode auth` 路径。Account 为参与路由的 providerID 列表。
- **范围限制**：不加载项目级配置或内置 models.dev 目录，不读取 OAuth token/refresh，不修改 OpenCode 配置。

## 生命周期与状态

六个 provider 共用 `internal/providers/localagent` 运行时：

- 启动后由既有运行时预热循环读取本地配置，后续按现有退避/定时策略刷新；`Status` 只读内存，不读盘也不联网。没有读取过时是 `unavailable`。
- 本地文件缺失 / 未配置模型或必要凭据：`needs_login`；配置解析失败、缺少模型、不支持协议、非法端点、空模型组、加前缀后模型名冲突或非法目录：`degraded`；可用：`ready`。每种失败都带可读消息，成功时显示来源应用与模型数；多站点时诊断按站点分别列出上游 host 与凭据引用名（不含凭据值）。
- `Refresh` 和 `Models` 重新读取本地配置文件；不请求上游目录。配置变化后在下一次读取时生效，不需要重启。配置重读以不可变快照整体替换，避免一次请求混用两份配置。
- 禁用 provider 时不预热、不读配置文件、不发上游请求；禁用错误遵循统一 `provider_disabled`。退出时关闭 provider 会释放内存中的快照凭据。
- 上游 HTTP 错误按既有 `core.ErrorCode` 映射：401 → `needs_login`，403 → `permission`，402/429 → `rate_limited`，400/413/415/422 → `invalid_request`，404 → `not_found`，其余/网络错误 → `upstream_unavailable`。流解码错误会脱敏为 `upstream_unavailable`；客户端取消或写入失败时停止读取上游。

## 验证范围

自动测试使用合成配置和 `httptest` 上游，覆盖三种上游协议（SSE、工具、tool result、思考/签名、取消、错误映射）、配置读取/组合、状态与刷新、脱敏、默认路由以及 DSH 多站点各自端点/凭据/上游模型 ID 的映射。新增三家的单测覆盖 TOML/JSONC/JSON 配置读取、路径优先级、模型元数据、单组裸 ID 与多组前缀、按模型路由、env/.env/auth.json 凭据回退、失败状态、密钥脱敏，以及经 `localagent` 向合成上游的真实请求（DeepSeek→OpenAI Chat、Qwen→OpenAI Responses、OpenCode→Anthropic Messages）。真实 E2E 只使用当前本机配置发起小请求，不打印凭据；已验证前三家（`dsh`、`claude-code`、`codex`）的标准入口均为 `ready`，模型列表来自当前配置，流式与非流式文本、推理/思考内容与工具调用均能通过网关工作，WorkBuddy 保持可用。本机真实配置核对中，DeepSeek TUI 为 `ready`、模型目录 1 个；Qwen/OpenCode 当前无显式模型配置为 `needs_login`；经 `/deepseek/v1/chat/completions` 的聊天请求到达上游但返回 HTTP 400 `ResourcePoolNoMatchingBinding`（代理映射为 400 `invalid_request`，属上游资源池错误）。真实 E2E 的入口和当前结果记录在 `HANDOFF.md` 的本地智能体交接章节。

已知非阻断边界：DSH 的 `disabled` / `headers` / `compat` 等字段、Claude Code 的少数保留别名、极端情况下新旧 API 密钥互为子串时的脱敏替换顺序属于后续增量的低风险项。`go test -race` 在本机因 cgo 头文件环境（`stddef.h: Invalid argument`）无法运行，不能视为已通过。
