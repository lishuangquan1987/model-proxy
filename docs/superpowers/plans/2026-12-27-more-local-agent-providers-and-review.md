# 更多本地 agent provider 与全盘审查计划

参考设计：`docs/superpowers/specs/2026-12-27-more-local-agent-providers-design.md`

## A. 新 provider（每个先写配置/状态/路由单测，再实现）

1. **共享 JSONC 工具**：新增 `internal/jsonc/jsonc.go` + `jsonc_test.go`：去除 `//`、`/* */` 注释与尾逗号
   （保留字符串内内容、转义）；用于 Qwen settings 与 OpenCode config。
2. **`deepseek`**：新增 `internal/providers/deepseek/{provider.go,config.go,config_test.go,provider_test.go}`：
   - `Kind{ID:"deepseek",Name:"DeepSeek TUI"}`；config fields `home`/`configPath`。
   - 路径优先级 configPath > `DEEPSEEK_CONFIG_PATH` > `home` > `~/.deepseek` + `/config.toml`；
   - TOML 解析顶层/provider 表、回退与模型去重；Bearer/OpenAI Chat；needs_login/degraded 状态、脱敏 Details。
   - 测试：合成 TOML 顶层/表回退/模型合并、缺 key、坏 TOML、非法 URL、路径覆盖、GetConfig/SetConfig。
3. **`qwen`**：新增 `internal/providers/qwen/...`：
   - `Kind{ID:"qwen",Name:"Qwen Code"}`；config `configDir`；`QWEN_HOME`/`~/.qwen`；
   - JSONC settings + `<configDir>/.env` + 进程 env 凭据解析；`modelProviders`/`providerProtocol`/`wireApi`
     映射 OpenAI Chat/Responses/Anthropic；单/多组命名与 Routes；unsupported auth type/缺 key/degraded/
     needs_login；contextWindowSize/modalities.image；Details 不含 key。
   - 测试：JSONC 单组 openai chat、responses wire、anthropic、多组前缀与路由、envKey settings/env/.env
     优先级、缺 env、unsupported qwen-oauth/gemini、坏 JSON、默认 baseUrl、路径覆盖、无密钥泄漏。
4. **`opencode`**：新增 `internal/providers/opencode/...`：
   - `Kind{ID:"opencode",Name:"OpenCode"}`；config `configPath`/`configDir`/`authFile`；
     OPENCODE_CONFIG/`~/.config/opencode/opencode.jsonc|json`；JSONC；
   - `provider` map + npm 映射 openai-compatible/openai(Responses)/anthropic；baseURL、options.apiKey literal/
     `{env:VAR}`；auth.json 仅 `type:api`；models/limit；单/多 provider 前缀与 Routes；fail-closed 状态。
   - 测试：三 npm 协议路由与路径/鉴权头、env 替换与 auth API 回退、OAuth 条目忽略（needs_login）、
     多 provider 前缀、重复/冲突、坏 JSON/JSONC 注释、缺 baseURL/npm、GetConfig 无 key。
5. **注册**：`cmd/model-proxy/main.go` plugins + `gateway.DefaultConfig` + 默认 provider 测试；新增 runtime
   测试覆盖三 provider 状态/目录/至少两条实际 HTTP 路径（DeepSeek OpenAI Chat 与 Qwen Anthropic/Responses 或
   OpenCode）。
6. **文档**：`docs/design/providers/local-agents.md` 三节；README、`design.md` schema/目录/增量；
   HANDOFF §19。验证 `gofmt`/`go vet`/全仓测试；自审 + 独立子智能体只读审查；修复复核；提交并推送。
7. **真实 E2E**：隔离新端口读取本机真实 `.deepseek/config.toml` 的 `/deepseek/v1/models`（不打印 key），
   小请求验证（若上游返回鉴权/网络错误如实记录）；Qwen/OpenCode 用临时合成配置 + httptest 验证。

## B. 全盘代码审查（多智能体并行，反复到通过）

1. 主智能体先做基线：`gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`、`git status`。
2. 并行启动无上下文、只读审查子智能体（互不重叠领域，报告附文件/行号/严重度/证据）：
   - A：`internal/gateway`、`internal/server`、`internal/core`（管理/数据面路由、鉴权、限流/预算、错误映射、
     用量记录口径、并发/快照/死锁风险）。
   - B：`internal/protocol/{openai,anthropic}`、`internal/wire/{openai,anthropic,responses}`（协议转换、
     SSE 状态机、工具调用、思考/签名、流错误/取消、兼容边界）。
   - C：`internal/providers/{workbuddy,localagent,compatible,dsh,deepseek,qwen,opencode}`（SSE/重试/防护栏、
     路由/配置解析/凭据脱敏/状态/资源关闭/竞态/数据校验）。
   - D：`internal/ui`、`internal/updates`、`internal/usage`、`internal/tokens`、`cmd/model-proxy`、测试基础设施
     （UI 信号/线程、更新验签/回滚、CSV/聚合、CLI/单实例、测试盲区）。
   - E（可选第二轮）：跨模块/文档一致性/错误处理/资源泄漏/安全（凭据泄漏、路径穿越、SSRF、Doors）。
3. 汇总去重，主智能体逐条**核实**（读代码/最小复现/测试），区分真实 bug/质量问题与超范围/风格；形成修复清单
   与优先级（P0 阻塞、P1 应修、P2 质量）。用户要求“确认一遍，确实存在则修改，然后再审查，如此往复”。
4. 修复：小批次提交前自审 + 重新 `gofmt`/`go vet`/定向/全仓测试；每个修复避免过度抽象、补回归测试。
5. 重新启动独立审查（至少复审修复区域，必要时新一轮全盘审查并行）；直到无属实 P0/P1/P2 或无发现。
6. 提交并推送修复与交接记录（`git push` 失败重试；最终 `git status` clean、HEAD=origin/main）。

## 验收

- 三个新 provider 均默认登记、单测/运行时/E2E 通过；文档同步。
- 全盘审查至少两轮（初次并行 + 修复后复审），所有属实问题关闭有证据；未关闭的如实记录边界。
- 全仓 `gofmt -l .` 无输出、`go vet ./...` 通过、`go test ./... -count=1 -timeout 10m` 全绿。
- 目标全部完成后才调用 `update_goal complete`；未完成则保持 goal active 并报告当前轮进展/遗留。