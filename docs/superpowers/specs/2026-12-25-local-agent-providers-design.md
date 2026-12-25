# 本地智能体模型来源（DSH / Claude Code / Codex）设计

日期：2026-12-25

## 目标

把本机已安装并已配置的 DeepSeek Harness、Claude Code、Codex 当前实际使用的模型，接入为 Model Proxy
的模型来源。其他智能体通过现有 OpenAI Chat Completions / Anthropic Messages 兼容入口即可调用这些
模型，不需要再填写上游 API key。与 WorkBuddy 一样，调用方只需传占位 key。

已确认的范围：

- 模型来自三者当前显式配置，不另行申请或伪造官方品牌模型；不抓取 OAuth 订阅凭据。
- 只做模型调用：使用调用方传入的 messages、system、tools、采样与推理参数，返回文本、推理与工具
  调用。不启动这三个 CLI，不借用它们的本地工具、文件访问或会话。

## 入口与模型来源

新增三个 provider，注册进现有 `providers.Plugin` 列表并默认启用：

| provider id | 名称 | 标准入口 | 当前模型来源 |
|---|---|---|---|
| `dsh` | DeepSeek Harness | `/dsh/v1/*` | DSH profile 中 `llm-pi-ai` 路由的模型 |
| `claude-code` | Claude Code | `/claude-code/v1/*` | Claude Code `settings.json` 配置的模型 |
| `codex` | Codex | `/codex/v1/*` | Codex `config.toml` 选中的 provider 与 `models.json` 目录 |

三者使用现有 OpenAI / Anthropic 入站协议、流式与非流式、工具调用、模型别名/白名单、鉴权与用量统计。
不新增对外协议。模型 id 在不同 provider 前缀下互不冲突。

DSH 的 WorkBuddy 连接器提供的模型继续由已有的 `/workbuddy` 提供，不在 `/dsh` 重复导入；同一模型名
可以在不同 provider 下出现，因为它们代表不同来源配置。

## 配置与凭据读取

路径优先级为 provider 配置覆盖 → 对应应用的环境变量 → 平台默认用户目录。配置读取是本地只读操作，
不做网络探测。默认路径：

- DSH：`DSH_HOME`（默认 `~/.dsh`）+ `profiles/<DSH_PROFILE 或 desktop>/cordis.patch.yml` 与更高优先级的
  `<DSH_HOME>/cordis.patch.yml`；凭据从 `<DSH_HOME>/.credentials.yaml` 的 `refs` 按 `apiKeyEnv` 名称解析；
  refs 优先于进程环境变量。读取 `@deepseek-ai/dsh-llm-pi-ai` 的 `providers` 字典（每次声明整体替换上一层）
  与 `@deepseek-ai/dsh-llm-pi-ai/provider` 路由行（组合顺序上覆盖同路由）。不读取基础 bundle 或 CLI overlay。
  v1 只支持 `api: openai-completions`；其它 `api` 明确报不支持。模型元数据取 `id/name/contextWindow/
  maxTokens/input/reasoningEfforts`（reasoningEfforts 的 wire value 作为公开档位；false 表示无推理），
  缺省容量按 DSH 默认 1,000,000 / 128,000。`disabled`、`headers`、`compat` 等未建模字段见实现文档的
  范围限制。
- Claude Code：`CLAUDE_CONFIG_DIR`（默认 `~/.claude`）下的 `settings.json`。读取 `env.ANTHROPIC_BASE_URL`、
  `ANTHROPIC_AUTH_TOKEN` 或 `ANTHROPIC_API_KEY`，以及配置的模型 ID。存在 `ANTHROPIC_BASE_URL` 时才接入；
  只支持显式配置的 API 通道，不读取 OAuth/keychain。`ANTHROPIC_AUTH_TOKEN` 使用 Bearer 鉴权，
  `ANTHROPIC_API_KEY` 使用 `x-api-key`。
- Codex：`CODEX_HOME`（默认 `~/.codex`）下的 `config.toml`。读取当前 `model_provider` 对应
  `[model_providers.<name>]` 的 `base_url`、`wire_api`、`experimental_bearer_token`（并支持 `env_key`
  引用的环境变量），模型来自 `model_catalog_json` 或同目录 `models.json`。只支持 `wire_api = "responses"`；
  只读取显式 bearer/API-key 配置，不读取 ChatGPT OAuth token。

provider 配置可以覆盖读取位置：`dsh` 支持 `home`、`profile`，`claude-code` 支持 `configDir`，`codex`
支持 `home`。这些是可编辑配置字段，不保存 token。

密钥只在内存中使用，不复制到 Model Proxy 配置、日志或 usage；状态、诊断和错误摘要只显示配置路径、
上游 origin 主机名与模型数量。不要打印或返回完整 URL query、Authorization 或任何凭据值。

## 上游协议

- DSH 的 `openai-completions` 复用现有 `internal/wire/openai` 的请求编码与 SSE 解码；在配置的 base URL
  后直接追加 `/chat/completions`，不自动补 `/v1`（与 OpenAI SDK/DSH 行为一致）。
- 新增 `internal/wire/anthropic`：将 `core.ChatRequest` 编成 Anthropic Messages 流式请求，并把 SSE
  转成统一事件。保留 system、图片、工具与 tool_result、thinking/signature；输出文本、推理、工具调用与
  结束原因。上游缺少 `max_tokens` 时使用 4096；thinking budget 与它满足 Anthropic 的约束。
- 新增 `internal/wire/responses`：将统一请求编成 OpenAI Responses 流式请求（instructions、input items、
  tools、tool_choice、reasoning），解析 output text/reasoning/function call 及结束事件。工具调用参数
  原样 emit，分片按 `core.StreamEvent` 规则输出。若协议要求无法从统一请求得到的字段，返回明确错误，
  不静默猜测。
- 上游 401/403、402/429、400/422、5xx/网络错误按既有 `core.ErrorCode` 映射（needs_login、permission、
  rate_limited、invalid_request、upstream_unavailable），错误摘要脱敏并限长。客户端取消或写入失败时停止
  读取上游。
- 仅支持已经确认的配置协议；看到不支持的 `api` / `wire_api` 时状态为 `degraded` 并说明，不自动改用其他
  协议。

## 状态与刷新

每个 provider 实现 `Warm(ctx)`（使用 WorkBuddy 修复新增的运行时预热循环）和可选 `Refresher/Diagnoser/
Configurable`：

- 启动后、以及成功后的每 30 秒在后台读取本地配置；失败按现有 5s→10s→20s→30s 退避重试。只读配置，不发
  上游请求。`Status` 只读内存，不读盘、不联网。
- 配置缺失或凭据缺失：`needs_login`；配置解析失败、缺少模型或不支持的协议：`degraded`；可用：`ready`
  且显示来源应用和模型数。诊断包含配置文件路径、上游 origin 与协议，不含 token。
- `Models` 返回当前配置的目录；配置变化后无需重启。`Refresh` 重新读取本地配置。禁用 provider 时不预热、
  不读配置、不发上游。
- 配置重读使用快照，避免一次请求中混用两份配置；并发重读与请求不得数据竞争。没有有效配置时不返回
  伪造的模型快照。
- 不读取订阅 OAuth，不启动 Electron/CLI，不写入三个应用的配置。只读 DSH 的凭据引用和
  Claude/Codex 的显式 API 配置。

## 测试与验收

- 合成配置 + `httptest` 单测：三种上游协议（含 SSE、工具调用、tool result、推理、取消与错误映射）、
  YAML/TOML/JSON 读取、缺配置/坏配置/不支持协议的状态、配置变化后的刷新、provider 默认配置与路由。
- 安全测试：真实或合成 token 不能出现在 `Status`、诊断、错误、日志或用量记录中；只用合成凭据做自动
  测试，真实凭据只用于小请求 E2E。
- 真实 E2E：用当前 DSH、Claude Code、Codex 配置分别通过 `/dsh/v1`、`/claude-code/v1`、`/codex/v1`
  发起一个小的 OpenAI 或 Anthropic 协议请求，验证流式响应与模型列表；不打印凭据。WorkBuddy 仍保持可用。
- 全量 `gofmt`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`，随后进行独立审查；更新设计文档与
  README 中 provider 表和接入示例。最终实现与上述收敛规则的偏差、真实 E2E 证据和已知非阻断边界记录在
  `docs/design/providers/local-agents.md` 与 `HANDOFF.md`。

## 非目标

不接入 Anthropic/OpenAI 官方订阅账号或官方品牌模型；不提供 `/v1/responses` 入站协议；不提供任务执行、
worktree、终端工具、会话历史、多账号轮换或代理全局上游。后续需要时按现有可选接口增量扩展。
