# 更多本地 agent provider 设计（DeepSeek TUI / Qwen Code / OpenCode）

日期：2026-12-27

在现有 `dsh`、`claude-code`、`codex` 读取本机显式 API 配置的基础上，再新增三个本地 agent provider：
`deepseek`（DeepSeek TUI）、`qwen`（Qwen Code）、`opencode`（OpenCode）。三者与既有本地 provider 一样，
只读取用户显式配置的端点/API Key/模型，不启动 CLI、不借用 OAuth/订阅登录态；通过统一 `core.Provider`
接口与 `localagent` 共享流式/工具调用/用量/错误映射，经 `/deepseek/v1/*`、`/qwen/v1/*`、
`/opencode/v1/*` 提供 OpenAI / Anthropic 兼容入口。

三者默认为启用（`gateway.DefaultConfig().Providers` 新增 `<id>: {"enabled":true}`，旧配置加载时补齐）；
在未配置/文件不存在时为 `needs_login`，不阻止其他 provider 使用。

## 通用约定

- 每个 provider 包：`provider.go`（`Kind` + `New`）、`config.go`（`source` 实现 `localagent.Source`），
  配置字段与 `dsh`/`claude-code`/`codex` 一致：`home` / `configDir` / `configPath` 等路径覆盖字段不保存凭据；
  `ConfigFields/GetConfig/SetConfig` 暴露这些非敏感路径字段。`GetConfig` 仅返回路径字段，不返回 Token。
- 状态/Details 只展示配置路径、上游 `scheme://host`、协议、模型数、凭据引用名（envKey/文件名等），
  不含 Key、完整 URL path、请求头或原始文件内容；`localagent` 对快照内全部 Key 脱敏。
- 支持模型 ID 与上游原 ID 的映射（Qwen 多组/OpenCode 多提供商可用对外前缀区分同名模型）；
  `localagent.Snapshot` 单端点或 `Routes` 按模型路由。
- 本阶段仍只读配置；`SetConfig` 只改路径字段。未新增管理 API/UI 表单；CLI 配置只读，不修改源文件。

## 1. `deepseek`（DeepSeek TUI）

参考公开配置文档（DeepSeek TUI / TUI `CONFIGURATION.md` 与用户本机 `~/.deepseek/config.toml` 结构）：

- **配置路径**：provider `configPath` > 环境变量 `DEEPSEEK_CONFIG_PATH` > `home/config.toml`；
  `home` 覆盖字段 > `~/.deepseek`。支持 `home`/`configPath` 配置字段。
- **文件结构（TOML）**：
  ```toml
  api_key = "..."        # 顶层默认
  base_url = "https://..."
  default_text_model = "deepseek-v4-flash"
  provider = "openai"
  reasoning_effort = "max"

  [providers.openai]
  api_key = "..."
  base_url = "https://token.sensenova.cn/v1"
  model = "deepseek-v4-flash"
  ```
- **生效路由**：`provider`（缺省 `deepseek`）选择 `[providers.<provider>]` 表；表中 `api_key`、`base_url`、
  `model` 缺省时回退顶层 `api_key`、`base_url`、`default_text_model`（表外的 `default_text_model` 未设置时
  再尝试顶层 `model`）。模型 ID 按 provider 表的 `model`/`default_text_model`、顶层 `default_text_model`、
  顶层 `model` 的顺序收集并去重——同时存在且不同则都暴露；至少一个。若表不存在则完全用顶层。
- **协议/端点**：OpenAI Chat Completions（`https://.../v1` 形式 base_url，localagent 追加
  `/chat/completions`）；`base_url` 必须为绝对 http(s) URL（可无 `/v1`，按实际服务地址填写）。
- **鉴权**：`Authorization: Bearer <api_key>`；空 api_key → `needs_login`。
- **模型能力**：配置未声明能力目录，保守 `Tools=true, Reasoning=false, Images=false`；容量 0（不伪造）；
  模型显示名=模型 ID。
- **状态**：文件不存在/空 api_key → `needs_login`；TOML 解析失败、无模型、base_url 非法 → `degraded`。
  Details：`DeepSeek 配置`（文件路径）、`上游`（host）、`上游协议`、`模型数`、`provider`。
- **范围限制**：不读项目级 `.deepseek/config.toml` overlay、不读 `.env` 覆盖、不读 CLI `--config`；
  仅用户级配置文件；不解析模型目录远端接口（模型来自本地配置字段）；不修改 DSH/DeepSeek 源文件。

## 2. `qwen`（Qwen Code）

参考 Qwen Code 官方 `modelProviders` 文档：

- **配置路径**：provider `configDir` 覆盖 > 环境变量 `QWEN_HOME` > `~/.qwen`；读取
  `<configDir>/settings.json`（支持 JSONC 注释/尾逗号）。另读取 `<configDir>/.env` 作为凭据回退。
- **schema（JSON/JSONC）**：
  ```json
  {
    "env": {"OPENAI_API_KEY": "sk-..."},
    "modelProviders": {
      "openai": [
        {
          "id": "gpt-5.1",
          "name": "GPT-5.1",
          "envKey": "OPENAI_API_KEY",
          "wireApi": "responses",
          "baseUrl": "https://api.openai.com/v1",
          "generationConfig": {
            "contextWindowSize": 128000,
            "modalities": {"image": true}
          }
        }
      ],
      "anthropic": [
        {"id": "claude-3-5-sonnet", "envKey": "ANTHROPIC_API_KEY", "baseUrl": "https://api.anthropic.com/v1"}
      ]
    },
    "providerProtocol": {"my-openai": "openai", "my-responses": "openai-responses"}
  }
  ```
- **协议解析**：有效协议来自 `providerProtocol[providerID]`（缺省用 providerID）：
  - `"openai"` / `"openai-responses"`（含映射到这两类的自定义 providerID）：模型 `wireApi` 明确给出时优先：
    `"chat-completions"` → `ProtocolOpenAIChat`，`"responses"` → `ProtocolResponses`；空值时按基础协议：
    `"openai"` → `ProtocolOpenAIChat`，`"openai-responses"` → `ProtocolResponses`。
  - `"anthropic"` → `ProtocolAnthropic`（固定）；模型显式写非空 `wireApi` → `degraded`。
  - 其他（`gemini`、`vertex-ai`、`qwen-oauth` 等原生/OAuth 类型）本版本不支持；若 modelProviders 中出现
    则整个 provider `degraded` 并说明不支持的 provider id（不静默跳过、不借用 OAuth）。
- **凭据**：每个模型 `envKey`（缺省按协议：openai/responses → `OPENAI_API_KEY`，anthropic →
  `ANTHROPIC_API_KEY`）；解析顺序与 Qwen Code 一致：进程环境变量 > `<configDir>/.env` 的 `KEY=VALUE`
  （支持 dotenv 引号与行内注释）> settings `env[envKey]`（最低）。
  非空 apiKey 参与 `localagent` 脱敏；全部模型都没凭据 → `needs_login`。
- **baseUrl**：模型 `baseUrl` 优先；缺省：providerID 为 `openai` → `https://api.openai.com/v1`，
  `anthropic` → `https://api.anthropic.com`；其他自定义 provider id 缺 baseUrl → `degraded`。
- **模型元数据**：`id` 必填；`name` 缺省=id；`contextWindow=generationConfig.contextWindowSize`；
  `images=generationConfig.modalities.image`；`Tools=true`（OpenAI/Anthropic 兼容默认）、`Reasoning=false`、
  `MaxOutput=0`；`description` 不展示在模型表（忽略）。同 provider 内重复 id → `degraded`（不静默丢弃）。
- **对外命名**：只有一个 provider ID 组时模型裸 ID；多个组时对外模型 ID 与名称加 `<providerID>-` 前缀
  （如 `openai-gpt-5.1`、`anthropic-claude-3-5-sonnet`），`Routes` 记录每模型自己的协议/baseUrl/凭据/
  原始 ID；不同组同名模型互不冲突；加前缀后仍冲突（如组内重复/跨组拼接碰撞）→ `degraded`。
- **状态**：settings 文件缺失 → `needs_login`；JSONC/JSON 解析失败 → `degraded`；无 `modelProviders`
  → `needs_login`；空模型列表/不支持的协议/缺 baseUrl/模型缺 id → `degraded`；部分模型缺 env 解析到的
  凭据时若至少一个可用？**fail-closed**：任一模型没有可用凭据 → `needs_login` 并列出 envKey 名称（不列值）；
  避免静默隐藏已配置模型。Details：`Qwen Code 配置`、`Qwen Code .env`（路径）、`上游`（去重 host）、
  `上游协议`、`Qwen 提供商`（providerID 列表）、`模型数`。
- **范围限制**：只读用户级 `settings.json` + `<configDir>/.env` + 进程 env；不合并项目/本地设置、--settings
  overlay、`security.auth.apiKey` 或 OAuth 存储；只读取显式 `modelProviders`；不支持 Gemini/Vertex/OAuth
  原生协议（不新增对应 wire）。

## 3. `opencode`（OpenCode）

参考 OpenCode 配置文档与 `@ai-sdk/*` provider 结构（本机 `~/.config/opencode/opencode.jsonc`）：

- **配置路径**：provider `configPath`（文件）> 环境变量 `OPENCODE_CONFIG`（文件）>
  `~/.config/opencode/opencode.jsonc` > `~/.config/opencode/opencode.json`；`configDir` 覆盖字段可改目录。
  支持 JSONC（注释/尾逗号）。
- **schema**：
  ```json
  {
    "provider": {
      "custom-gateway": {
        "npm": "@ai-sdk/openai-compatible",
        "name": "Custom Gateway",
        "options": {"baseURL": "https://api.example.com/v1", "apiKey": "{env:CUSTOM_KEY}"},
        "models": {
          "example-coder": {"name": "Example Coder", "limit": {"context": 128000, "output": 8192}}
        }
      }
    }
  }
  ```
- **协议解析（npm）**：`@ai-sdk/openai-compatible` → OpenAI Chat（`baseURL` 后 `/chat/completions`）；
  `@ai-sdk/openai` → OpenAI Responses（`/responses`）；`@ai-sdk/anthropic` → Anthropic Messages。
  其他 npm/缺 npm → 该 provider 不支持；整个 `opencode` provider `degraded` 并列出 provider id（fail-closed）。
- **apiKey 解析**：`provider.options.apiKey` 支持字面值与 `{env:NAME}` 替换（进程环境变量）；替换为空则视为
  未设置。未设置时回退到 OpenCode auth 文件中的 **API 类型**条目（`{"<providerID>":{"type":"api","key":"..."}}`）：
  provider `authFile` 覆盖 > 环境变量 `XDG_DATA_HOME`/opencode/auth.json >
  `~/.local/share/opencode/auth.json`（若存在；`LOCALAPPDATA%/opencode/auth.json` 作为 Windows 兜底）。
  只接受 `type=="api"` 的 key，忽略 OAuth 条目；仍无 key → `needs_login`。
- **baseURL**：`options.baseURL` 必填、http(s) 绝对 URL；缺/非法 → `degraded`。
- **模型元数据**：models 为 map（key 为上游模型 ID）；`name` 缺省=key；`limit.context`→ContextWindow、
  `limit.output`→MaxOutput（负数 → `degraded`）；能力保守 `Tools=true, Images=false, Reasoning=false`；
  所有 provider 的 models 均为空/无 provider → `needs_login`（未配置；空 models 的 provider 会被跳过并
  不参与命名/路由）；同 provider 多个模型按模型 ID 稳定排序（保证测试/输出确定性）。
- **对外命名**：仅一个配置 provider 时模型裸 ID；多个 provider 时对外 ID/名称 `<providerID>-<模型ID>`
  （配置了名称时显示名也带同一前缀），Routes 按模型记录各自协议/baseURL/凭据/原始模型 ID；
  前缀冲突/同组重复 → `degraded`。Details 显示 `OpenCode 配置`、`上游`、`上游协议`、`模型数`；
  若凭据来自 auth.json 回退，另显示 `OpenCode auth`。
- **范围限制**：不加载项目级 opencode 配置、不解析内置 models.dev 目录、不读取 OAuth token/refresh；
  只暴露 `provider` 下显式声明且可映射协议的条目；不修改 OpenCode 文件。

## 注册、文档与测试

- `cmd/model-proxy/main.go` plugins 追加三个内置插件（顺序：现有内置 + `deepseek`、`qwen`、`opencode`）；
  `gateway.DefaultConfig().Providers` 加三者默认 enabled；更新 `gateway/config_test.go` provider 列表断言。
- 新增包单测：各自配置路径覆盖/env、解析 schema、单/多模型路由与对外命名、key 解析与脱敏、错误状态、
  无源文件修改。`internal/jsonc` 小工具（strip 注释/尾逗号）单测，供 `qwen`/`opencode` 使用。
- `cmd/model-proxy` runtime 测试：三个新 provider 在临时配置/合成上游下 `/api/state` 出现、目录可读、
  DeepSeek 走 `/deepseek/v1/chat/completions` 或 Qwen/OpenCode 走 `/qwen`/`opencode` 实际调用到 httptest
  上游并返回 200（至少两条协议路径覆盖），确认 key 不泄漏。
- 真实 E2E：本机 `.deepseek/config.toml` 当前显式配置可读取 `/api/providers/deepseek/models`（不打印 Key），
  若上游可用则发起小请求验证；Qwen/OpenCode 本机配置无显式 API provider，合成配置 + httptest 验证。
- 文档：`docs/design/providers/local-agents.md` 增加三节/入口表、范围限制；README、`design.md` 默认配置
  schema/目录/增量；`HANDOFF.md` §19 记录。

## 非目标

- 不新增原生 Gemini/Vertex 协议 wire 实现；不读取 OAuth/订阅登录态（gemini、vertex-ai、qwen-oauth、
  OpenCode OAuth auth 条目不支持）。
- 不自动发现上游 `/models`；不读取项目级 overlay/CLI `--settings`；不提供应用内管理 API/UI 表单变更。
- 不修改已安装客户端文件、不启动它们的 CLI/工具。
