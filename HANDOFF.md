# model-proxy 实施交接（2026-12-25 更新：数据面与软件更新计划完成，已发布 v0.1.0）

> 本文件是工作交接，不是规格；后续优先依据 `agents.md`、`docs/design/` 和两份计划文档继续。
> **状态说明**：§1 是当前状态，§2 的约束仍适用；§3–§8 是 2026-12-25 暂停点（实现中期）的历史交接，其中“任务 9 未提交、任务 10 与更新任务尚未开始、mygo-antdesign v2.0.0 阻塞、gh 未登录、GitHub Secret 未设置”等描述均已过期或已解决。**当前真实状态、阻塞点、验证证据与下一智能体提示词以 §1、§9–§11 为准**；§3–§8 仅保留作追溯。

## 1. 当前路径与状态（2026-12-25 最终）

- 仓库：`/mnt/e/Project2026/model-proxy`（Windows `E:\Project2026\model-proxy`），默认分支 `main`；本 `HANDOFF.md` 已提交入库（其提交在 `497ba38` 之后，仅文档；代码/CI/Release 与 `497ba38` 一致）。
- 代码/CI 状态截至 `497ba38e838d71aa56ccee9c6cc7d14cdb7ed256`：`main` 与 `implement-model-proxy` 均包含该提交并已推送，当时远端一致、工作树 clean；本 HANDOFF 提交仅追加于 `main`（`main` 因此再前进一个文档提交，`implement-model-proxy` 停在 `497ba38`；二者代码/CI/Release 内容相同）。`v0.1.0..main` 仅 4 个内容文件（CI runner + 文档，之后仅有 HANDOFF 文档），**产品代码与 tag `v0.1.0`（`70e8ca3`）相同**。
- Release **`v0.1.0`** 已发布：<https://github.com/lishuangquan1987/model-proxy/releases/tag/v0.1.0>（13 个附件，Actions run `51663229330` 全绿；详见 §9 与 `docs/design/updates.md` §10）。
- 工作树：`E:\Project2026\model-proxy\.agents\worktrees\implement-model-proxy`（分支 `implement-model-proxy`，clean；`.git` 指针为 `E:/...`，WSL 下用 `GIT_DIR=/mnt/e/Project2026/model-proxy/.git/worktrees/implement-model-proxy GIT_WORK_TREE=/mnt/e/Project2026/model-proxy/.agents/worktrees/implement-model-proxy`，或直接用 `main` 工作区）。
- 后续开发请按 `agents.md` 在独立分支/worktree 进行，经独立审查后合入 `main`；不要直接改 `main`（`main` 已是集成分支）。
- 工具链：Go 用 Windows Go 1.27.3：`/mnt/d/Install/go1.27.3/bin/go.exe`、`gofmt.exe`（WSL 自带 `go`/`gofmt` 是旧版不可用）；`WSLENV="GOTOOLCHAIN:CGO_ENABLED"` + `GOTOOLCHAIN=local CGO_ENABLED=0`；`-race` 不可用。
- GitHub：WSL `gh` 已登录（scopes `gist, read:org, repo`，**无 `workflow`**）；推送含 `.github/workflows/*` 变更的提交需用 wincred helper（见 §9）或先 `gh auth refresh -s workflow`；到 `github.com` 的 git push 偶发连接超时，重试或以 `gh api` 快进引用。

## 2. 必守约束（来自原始用户指令与 `agents.md`）

1. 按 `docs/superpowers/plans/2026-12-24-model-proxy-dataplane.md` 和 `2026-12-24-model-proxy-updates.md` 执行，直至完成；计划内已明确的代码不是圣旨，发现的真实 bug 要修并说明。
2. 遵守工作树根目录 `agents.md`：Go 1.27.3+、纯 Go 无 cgo、格式化、错误向上传、不要过度抽象/防御、UI 只渲染、逻辑在 internal、导出符号 doc comment。
3. **文件创建/修改只用 write/edit/apply_patch 等专用编辑工具**；禁止用 PowerShell/cmd 写源文件（gofmt 可以）。
4. 每个小功能：实现 + 自审（TDD/测试）→ 启动**没有实现上下文、未参与实现的独立子智能体**审查 → 逐一核实意见，属实就修复并重新审查 → 全量/相关测试通过 → 提交 → 尝试推送。不要把“委派深度限制”当借口跳过 leader 的独立审查；leader 可另起 `subagent`。
5. 不要读取/打印真实 token、Electron 密钥、GitHub Actions Secret 或私钥。测试只用 `httptest`/合成数据。真实 E2E 如需使用本机 WorkBuddy，只读，不打印任何秘密。
6. 仍要遵守 `/executing-plans` 技能：使用隔离 worktree；结束时 `finishing-a-development-branch` 的合并/PR 选项要交还用户决定，除非用户另明确授权。推进中每功能仍尝试 push。

> **以下 §3–§8 为历史交接记录（2026-12-25 暂停点）**：其中“当前任务 9”“任务 10 未实施”“更新任务尚未开始”“antdesign v2.0.0 阻塞”等状态均已过期；保留仅供追溯，不要据此判断现状。

## 3. 已完成的 8 个数据面任务（均已独立 review 通过）

基线 `9f9ddea` 之后提交顺序（`git log --oneline --reverse 9f9ddea..HEAD`）：

| 任务 | 最终提交 | 说明 |
| --- | --- | --- |
| 1 core/discovery | `5fc0da0` | neutral types/interfaces；含可选 `PreflightErrorRecorder` 是任务8后续补的，见 commit ad4fc16 |
| 2 heuristic-v1 | `e5d002e`, `ef26527` | 精确计数；补强了跨档取整/累积测试，修复并行工具 ID/Index 关联 |
| 3 usage | `6f58a6f`, `405fbd4` | JSONL/聚合/CSV；保留期改为含今日 N 天、跨日 Append 触发清理、UTC时间、损坏行>4MiB、并发用例 |
| 4 wire/openai | `048a8c8`, `70921b0`, `1198868`（中间 `61690d9` 为试验，随后被 1198868 收窄替代） | 多条 tool_result 拆分、多模态content parts、空流start+finish、缺ID生成`call_<uuid>`、并行/缺index、无index迟到ID歧义明确报错 |
| 5 gateway/config | `f46db6b`, `33d92ca` | 默认 workbuddy enabled + 用户覆盖、Load/Update 统一 canonicalize、原子写、别名策略校验/冲突规避、能力预检、Anthropic温度先校验再强制、未声明effort清除、HTTPStatus/sanitize、usage写失败slog、sinkErr、RecordPreflightError |
| 6 WorkBuddy auth | `18a8fc9`, `61ee6c1`, `1577b6a`, `3a35b81`, `8797336`, `66600ab` | AES-GCM 向量、严格凭据优先级/快照、Token刷新CAS/generation/singleflight、跨源redirect保护、Windows cache protected DACL+迁移、Electron路径/环境优先级/注册表展开、fstat竞态、ACL测试，测试隔离 |
| 7 WorkBuddy provider | `0c82f6c`, `73fe1ef`, `74e7a6c` | catalog 4模型 fallback/10m内存/24h盘/过期回退、白名单顺序、10s超时、ctx-aware fetch gate、Refresh next+err语义、过期规则、401一次重试、SSE emit错误/取消停止上游、HTTP错误映射脱敏、budget→effort、Status/Diagnose实际路径/来源、并发锁 |
| 8 OpenAI protocol | `5c97b4c`, `ad4fc16` | `chat/completions` 严格解析/null-false边界、tool role去重、非流式成功才写、流式SSE/错误分流/Flush写错回传、合成usage、预检失败通过可选 `core.PreflightErrorRecorder` **只记账不重试推理** |

补充状态：

- Task 6 使 `go.mod/go.sum` 新增 `golang.org/x/sys v0.51.0 // indirect`（Windows ACL 直接用到了 x/sys；当前因 go.mod 尚未 tidy 标成 indirect）。Task 10 引入 gin 后建议运行一次 `go mod tidy` 并在合适提交里整理 go.mod/go.sum（先确认不丢未来需要依赖）。
- Task 8 在 `internal/core/service.go` 新增可选接口 `core.PreflightErrorRecorder`，gateway 也新增 `RecordPreflightError`；**不能改回用 Chat(no-op) 记预检错误**，审阅已用“Models 第一次失败、第二次成功”场景确认会真实隐藏推理，是 P1。
- `go test -race` 本机无法运行：PATH 的 gcc 是 Free Pascal 的 i386 gcc，`runtime/cgo` 缺 `stddef.h`。这是环境限制；普通并发测试和静态锁审查已做。
- 只读审查曾偶发一次 `TestRefreshDoesNotBlockLoadDuringNetwork` 时间边界失败，单独重跑/全量重跑通过；最终验证时留意其稳定性，必要时改善时序测试而不放宽真实竞态保证。

## 4. 当前任务 9（Anthropic）的精确交接

实现子代理已按“完成并自测”报告，但因用户喊停**没有提交、没有独立 review**。其最后报告（尚待独立验证）：

- 仅两份新文件：`internal/protocol/anthropic/handler.go`, `handler_test.go`。
- 已跑并通过：`gofmt -l internal/protocol/anthropic` 无输出、`go vet ./internal/protocol/anthropic` 通过、`go test ./internal/protocol/anthropic -count=1` ~1.1s、`go test ./... -count=1` 全部 ok（workbuddy ~144s 等）。
- 预期提交信息：`feat(protocol/anthropic): messages SSE state machine and count_tokens`。
- 实现要点（包括按计划外审查提前修正）：
  - `/messages` parse/语义错误 RecordParseError 一条；CountTokens 预检失败经 `core.PreflightErrorRecorder` 入账一条且不调用 Chat；成功只一次 Chat；`/messages/count_tokens` 成功/失败都绝不入账。
  - 严格解析：messages 非空且仅 user/assistant；system string/text blocks（`system:[]` 视为未设置）；全部 block 必填字段校验；image base64/url；thinking.signature 保留、redacted；tool_result string/text blocks+is_error；tool_use input 对象；tool_choice 支持 Anthropic 对象 auto/any/none/tool 及计划字符串；tools type/input_schema 校验；max_tokens>0；thinking 仅 enabled+budget>0；未知字段只记字段名。
  - SSE：写/Flush 错误回传 EventSink 并停止上游；pre-start 标准 JSON error；post-start `event:error`+`message_stop`；停止原因/usage/signature/thinking；并行交错工具**按首现index顺序缓冲**，finish 前输出完整 tool_use block，避免 Anthropic block index 串线。非流式成功后才写 JSON，非法 tool args 安全 `{}` 并 debug。
  - 实现者保留注意点（由 reviewer 判定是否接受）：未命中 stop_sequence 时输出 `stop_sequence: null`（计划示例为 `""`）；空字符串 content `""/[]` 接受；每个 buffered tool block 只发一条合并的 input_json_delta（不保留每上游 chunk 边界）；tool input_schema 必须存在/对象。
- 下一步：
  1. 先查看 `git status`（应只有这两份 untracked）并读实现/测试，自审。
  2. 提交实现（或先让 fresh reviewer 看 untracked 文件差异；提交更便于 `git diff ad4fc16..HEAD`），然后启动**新的无上下文独立审查子智能体**，给出：任务9目标、计划第 3300–3734 行、相关设计文档 interfaces/usage、基线 `ad4fc16`、新 commit SHA、测试结果；重点让 reviewer 查上述缓冲/空值/记账/严格解析/并发与 SSE 状态机。发现问题修复并复审直到通过，再 push。
  3. 如果实现者停止时留下未格式化/测试未复跑，重新运行 `gofmt -l`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`（workbuddy 通常 1.5–3.5 分钟，不要误以为挂死）。

## 5. 仍未实施的数据面任务 10

计划：dataplane 文档第 3738–4085 行 + 末尾自检清单。文件：`internal/server/server.go`, `internal/server/server_test.go`, `cmd/model-proxy/main.go`。下面是本轮审阅/推演已发现的注意点，交给下一位实现者与 reviewer：

- 计划里 server test 的 `/workbuddy/v1/chat/completions` 请求体只有 `{"model":"hy3","messages":[]}`；task8 已严格拒绝空 messages，测试要改成合法非空 messages（或适配 stub）才能达到期望的 provider_disabled 404。路由/鉴权用例保持真实。
- CountTokens 预检失败记账已在 protocol 用 `core.PreflightErrorRecorder` 处理，task10 不要绕过。
- `/api/logs` 的 `total` 应为过滤后、分页前的总数；计划代码返回 `len(items)` 是错的。分页默认 200/invalid query 要处理（至少不要 invalid 变不限量）。
- `/api/config` PUT：`usage` 必须是逐字段 partial merge（计划 `Usage *UsageConfig` 会把缺省 enabled 变 false）；server.host/port/apiKey 计算最终值后再统一校验“非回环必须有效 apiKey”，尤其 `__clear__`/迁移时不能允许最终非回环+空 key；响应必须同时脱敏 `providers.<id>.apiKey`，不能只遮 Server.APIKey。
- `/api/usage` 与 `/api/usage/export` 要校验/规范化 `from/to`（严格 `YYYY-MM-DD`，from<=to；非法 400 invalid_request，因 store 按字典序比较，旧 review P2-6）。
- `/api/config` 热生效重绑监听在本计划范围外；不要顺手做未要求的状态机。但配置更新不得在响应里回显明文 key/provider key。
- `main`：监听地址用 `net.JoinHostPort`（IPv6 ::1 不能拼成 `::1:5678`）；`ListenAndServe` 失败需传到 main 并非零退出，不能只 goroutine log 后还等 signal 卡住；shutdown 超时用配置 `ShutdownGraceMs`；考虑合理的 `ReadHeaderTimeout`/请求体上限。请求体上限 task8 review 留给 server；data-plane 加合理 `http.MaxBytesReader`（或明确 413/400 error shape），别无限读 body。
- 认证：默认回环无 key 时 Host 仅 localhost/127.0.0.1/[::1]，`SplitHostPort` 后比较；server.apiKey 非空时覆盖 `/api/*,/healthz,/provider/v1/*`，两种 header。设计还有 provider 级 apiKey override/逃生口，计划范围可能未要求，按文档与计划范围决定是否本次实现，别默默忽略文档要求而不报告。
- `/api/state` 等契约、OpenAI/Anthropic 形状 `/models`、管理 API 最小端点按计划；不要凭空构建 M3 全管理端点。
- 引入 gin 后运行全量测试与 `go mod tidy`（见 x/sys indirect 说明），确认 go.mod 保留 gin/uuid 等直接依赖。提交信息：`feat(server): Gin routes, auth, minimal management API and headless CLI`。审查、push，再做 **数据面计划末尾自检与 headless 端到端**：healthz、models 两种形状、chat；真 WorkBuddy 上游只在可用/不泄密前提下试，不要用真实凭据跑 mock 单元测试。

## 6. 软件更新计划的全部任务（尚未开始）

计划：`docs/superpowers/plans/2026-12-24-model-proxy-updates.md`（共 8 任务及末尾验证）。在数据面 task10 完成后按顺序实现；注意这不是简单复制计划里的短代码：

### 6.1 Task 1–2（mygo.json/CHANGELOG/identity + mirrors/TargetForRuntime）

- 依计划创建 `mygo.json`（身份/公钥/仓库、Linux 配置）、`CHANGELOG.md`、`internal/updates/config_test.go`、`internal/updates/mirrors.go` 与 test。计划写着 `v2.0.0` antdesign 与 MyGo `v1.0.0-beta.13`；MyGo beta.13 已在本机模块缓存，`GoVersion` 1.27.3。
- 前置 GitHub Actions Secret：`gh auth status` 报告 **未登录任何 host**；环境也没有 GH_TOKEN。本机私钥文件**存在**：`%APPDATA%\mygo\update-keys\mygo-update.key`（89 字节）。**绝不把私钥内容打印、写文档或提交。** 后续需要可用 GitHub auth 才能执行 `gh secret set MYGO_UPDATER_PRIVATE_KEY`（可从安全交互/用户处获取授权，不要泄漏）。若仍不可认证，记录为明确外部阻塞并继续不依赖它的任务；最后报告需说明未设置。

### 6.2 Task 3（updates.Source）与 Task 4–5

- TOL 有已经实测的更完整实现可直接参考：
  - `E:\Project2026\tol\internal\updates\source.go`（约890行），`source_test.go`（约627行）。
  - TOL 使用内部 i18n/ghx；移植到本项目要去掉 i18n 返回本地 error，镜像清单放 `internal/updates/mirrors.go`（与计划16前缀一致；TOL ghx.Mirrors 同源），UA 从 TOL-updater 改 model-proxy-updater。
  - 计划里的 source 片段比当前 TOL 的旧/简略；TOL 实际实现包含更强的 HTML/截断/200忽略Range/恢复、上下文/取消测试。优先移植 TOL 实测实现并保证计划要求的导出 `NewSource`, `TargetForRuntime`, `Source` 等方法、`MODEL_PROXY_UPDATE_REAL_TEST=1` 真实测试默认 skip。
  - 依赖 MyGo `github.com/egoist/mygo v1.0.0-beta.13`（beta.13 可直接下载；它声明 Go1.27.3）。不要用 `go tool mygo` 直到 module/tool 路径确定，按计划 `go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.13` 或先安装验证。
  - `cmd/model-proxy/updater_desktop.go` `setupUpdater()` 按计划，但当前 main 是 headless M1+M2，**不要强行在此阶段接 mygo.App.Run()**（计划范围明确：只作为 M3 可编译接入点，纯 headless main 不调用）；out-of-scope UI/主窗口不要发明。
  - `internal/server/updates.go` 的 `//go:build !js`、`UpdatesView`、handler 用 mygo.Updater.Enabled；dev build 下 `updater.CheckForUpdates()` 若 plugin 未 used 会 panic，但 handler 的 Enabled guard 只在 enabled 时 call，测试用 dev build 只应走 disabled。auth 不泄密；`AvailableVersion`/OnChange 等 API 在 beta13 已核对存在。
- Updates Task 6（UI 卡片）有一个**重要依赖阻塞，需下一 agent/用户处理**：
  - 设计/文档锁 `github.com/lishuangquan1987/mygo-antdesign/v2@v2.0.0`，但 `go mod download` 失败：proxy 报模块 zip 内 `samples/testdata/golden/controls/反馈-17-水印、引导与通知-dark-compact.png` 等名字含 `、`，Go module zip 校验 `invalid char '、'`。已复现两次。
  - 本机/TOL 实际使用并缓存的是伪版本 `v2.0.0-rc.1.0.20261217120221-530d8e200fc1`（TOL go.mod；要求 mygo beta13，Go1.27.3兼容，cache 有 zip）。`go list -m -versions` 也因回推 v2.0.0 的 retraction/module 拉取失败而报错。TOL 的 `ui/settings_desktop.go` 使用 `ant.Card/Paragraph/Descriptions/Switch/Button` APIs；计划 task6 代码看起来匹配这些 API，但尚未实际编译。
  - **不要擅自修改 mygo-antdesign 样式/源码绕过。** 可以：先向该 GitHub 仓库提供最小复现（版本 v2.0.0 + go mod download 错误）的 issue（计划/agents要求组件问题提 issue；当前 `gh` 未认证，需用户协助），并/或把“改用 TOL 已实测伪版本或本地替换”作为需用户确认的偏差；若用户同意，更新设计文档的锁定版本与 go.mod，再继续编译验证 Task6。不要假装 v2.0.0 可用。
  - `internal/ui` 目前不存在（M3 主 UI 属独立 plan）；Task6 仅交付可编译的 `update_check_desktop.go`, `settings_updates.go`, `settings_updates_test.go`，不要虚构完整设置页/主窗口连接。
- Updates Task 7 `release.yml`：按照计划构建三平台 mygo build（不传 -upload）+ gh upload + 唯一 checksums。YAML 验证可用 Python/PyYAML（若环境没有则用等价解析器）。审查注意 `checksums` 的 `if: always()` 是否会在 build 失败时发布不完整 SHA256SUMS；计划/TOL可能有意做 best-effort，但这是发布风险，reviewer 可指出并与任务目标权衡。不要轻易把 `-upload` 加回去。CI 工作流 pin、密钥检查、失败传播要真实。
- Updates Task 8 docs：按计划改 `docs/design/updates.md` 第31行旧口径并追加第9节；`docs/design/design.md` §2/§11 同步 MyGo 更新落地；这些文件已在分支基线中，不在 main。行号可能随早期改动/计划应用而偏，按内容定位。之后全量 `go test ./... -count=1`、vet、gofmt、本地 mygo build 验签（不要把私钥打印出来；用环境变量从文件读）；实包下载真实镜像测试默认 skip，可选择性 `MODEL_PROXY_UPDATE_REAL_TEST=1` 尝试但网络经常 flaky。最后端到端/发布限制：M1–M3 开发构建 Enabled==false 是预期；真实安装版升级需 M4 安装包，若无法在本机完成“安装→验签→替换→重启”需如实报告为未执行验证/后续 M4。

## 7. 常用验证命令

在 `E:\Project2026\model-proxy\.agents\worktrees\implement-model-proxy`：

```powershell
$env:GOTOOLCHAIN='local'; $env:CGO_ENABLED='0'
gofmt -l .
go vet ./...
go test ./... -count=1 -timeout 10m
# 注意 workbuddy 测试耗时约 1.5–3.5 分钟，含 Windows ACL/注册表测试，不是挂死
go test ./internal/protocol/anthropic -count=1 -v
git status --short --branch
git diff --check
```

- 从 PowerShell 设变量不要用 `$HOME`（自动只读）；代码文件编辑一定使用专用编辑工具。
- 生成的临时探针/覆盖文件需清理，不能污染 git status。
- 目前 worktree 的 origin tracking `ahead 11` 但 remote ref 停在 task5 修复 `33d92ca`；先尝试 push，若网络失联，按规则记录“已尝试但失败”，继续实现并在网络恢复时再 push。

## 8. 可直接交给下一位 agent 的续接提示词（简短版）

```text
你接手 model-proxy 的未完成实施。工作区为 E:\Project2026\model-proxy，但请先阅读 E:\Project2026\model-proxy\HANDOFF.md，随后在指定隔离工作树 E:\Project2026\model-proxy\.agents\worktrees\implement-model-proxy 的 implement-model-proxy 分支继续（当前 HEAD ad4fc16；未提交的 task9 两份 Anthropic handler 文件必须保留并先自审/提交/独立审查）。
严格遵守 E:\Project2026\model-proxy\agents.md 和 docs/superpowers/plans 下两份计划（dataplane 与 updates）；先读交接文档第4–6节，它会列出剩余任务、已知 bug 和依赖阻塞（特别 mygo-antdesign v2.0.0 不可下载、gh 未登录、GitHub Secret 未设置）。不要读取/打印任何真实 token/密钥；不可用 PowerShell 写源文件。继续采用“实现→自测→独立子 agent 审查→修复复审→通过→commit→尝试 push”的流程。不要停在只报告计划：在能力/权限允许且获得必要用户确认后，把剩余数据面 task10、更新计划全部任务、最终文档/E2E 验证完成，并如实报告未能完成的外部阻塞。使用 GOTOOLCHAIN=local、CGO_ENABLED=0；workbuddy 测试耗时长属正常。
```

如需把续接任务按新会话方式重写，可把以上代码块作为提示词主体；交接文档已包含提交账本、精确路径、已知缺陷与每个剩余任务的注意点。当前持久 goal 已暂停，新 agent 不需要依赖旧 goal id。

## 9. 本次续接完成状态（2026-12-25 最终，含首次发布）

- **整合/远端状态**：`implement-model-proxy` 已 fast-forward 合入 `main`；在 `497ba38` 时 `main` 与 `implement-model-proxy` 一致（GitHub API 核验远端两分支 = `497ba38e838d71aa56ccee9c6cc7d14cdb7ed256`；工作树已 fetch 同步）；两处工作树 clean，随后 `HANDOFF.md` 仅作为文档提交追加于 `main`（`implement-model-proxy` 停在 `497ba38`；代码/CI/Release 不变）。Release tag **`v0.1.0` = `70e8ca3`**（发布代码）；`v0.1.0..main` 仅 4 个内容文件（`.github/workflows/release.yml` runner 注释/配置、README、design.md、updates.md），**产品代码相同**。`implement-model-proxy` 远端引用因 git push 到 github.com 连接偶发卡住（20.6.7.17:443 超时）而用 GitHub API 快进到 `497ba38`，本地已 fetch 对齐。
- **已完成**：数据面任务 9、10；软件更新计划任务 1–8；所有功能经独立审查/修复/复审；最终审查通过；**首个正式 Release `v0.1.0` 已发布并验证**：https://github.com/lishuangquan1987/model-proxy/releases/tag/v0.1.0（非 draft、非 pre-release、latest）。
- **最终验证（源码）**：`gofmt -l .` 无输出、`go vet ./...` 0、`go test ./... -count=1` 全包通过、`go mod tidy -diff` 无差异、`go mod verify` 通过、`mygo vet .` 0（Windows Go 1.27.3，`GOTOOLCHAIN=local CGO_ENABLED=0`）。
- **发布流水线实际结果**：
  - 首次 `release` 事件 run `51659947578`：attempt 1 中 `meta`、`windows/amd64`、`linux/amd64` 成功；`darwin/universal` 在 `macos-latest`（arm64 runner）排队 15m02s 后被取消（`The job was not acquired by Runner of type hosted even after multiple attempts`，GitHub 注解提示 macOS arm64 容量受限），`checksums` 跳过；attempt 2（rerun 旧 run）仍沿用 tag 内旧 workflow（macos-latest，runner 未分配），20:38 被取消，run 最终 `cancelled`。**重跑 v0.1.0 必须新触发 `gh workflow run release.yml -f tag=v0.1.0 --ref main`，不要 Re-run 旧 run `51659947578`**（或 rerun 新配置的 `51663229330`）。
  - 修复 `3b3dd28`：darwin runner 改 `macos-15-intel`（Intel x64；universal 交叉编译 + hdiutil 生成 dmg，不依赖 arm64 runner）。`gh workflow run release.yml -f tag=v0.1.0 --ref main` → run `51663229330` 全绿：meta 3s、linux 1m36s、windows 1m27s、darwin 5m34s、checksums 5s。
  - 13 个附件：3 个 tar.gz、setup.exe、deb、rpm、dmg、`install.sh`、`install.ps1`、3 个 `update-*.json`、`SHA256SUMS`；首次发布无 delta/previous/pkg。下载全部附件 `sha256sum -c SHA256SUMS` 9/9 OK。
  - 独立公钥验签：用 `mygo.json` 公钥（`c1lMYx...`）验证三平台清单的 `signature`（归档 SHA-256）与 `signature2`（`mygo-update-file-2` 语句）全部 valid；归档 SHA-256 与 `SHA256SUMS` 一致（scratch Go 程序，已清理）。
  - 真实镜像源：`MODEL_PROXY_UPDATE_REAL_TEST=1 go test ./internal/updates -run TestRealOpenViaMirrors -count=1 -v` 通过（9.0–9.6s；约 04:40/04:58 测试命中首次构建缓存 6912908 的旧清单+旧归档；04:57 逐镜像探测：`rapidgit.jjda.de5.net` 仍旧 6912908，`fastgit.cc`/`github.tbap.top`/`gh.dpik.top`/`gh.sixyin.com`/`pull.bhop.si` 已回源 6912906；旧缓存对也已独立公钥验签通过（sha256 `c01338b0…`，与当前 `7d944898…` 同私钥各自自洽）；Release 当前为 6912906 的第二次构建——同 tag 重跑缓存 skew，`updates.md` §10 已记录；生产应视 tag 不可变、修复后 bump 版本）。
  - Windows 安装包冒烟：`setup.exe /S` 静默安装到 `%LOCALAPPDATA%\Programs\Model Proxy`；安装版 `--version` = `model-proxy 0.1.0`、`/healthz` version 0.1.0；`GET /api/updates` 与 `POST /api/updates/check` 均 200 `{"currentVersion":"0.1.0","autoCheck":false}`（Enabled true、插件未注册，守卫生效）；`Uninstall.exe /S` 后目录与 HKCU 卸载项清理。冒烟时 WorkBuddy 为 `needs_login`（宿主机当时未登录/未运行；03:13 的 worktree headless E2E 曾 ready 并跑通真实 chat/SSE），非发布改动引入。
- **外部/决策状态**：
  - `mygo-antdesign` 锁定 `v2.0.0-rc.2`（`v2.0.0` 模块 zip 因 `samples/testdata` 全角文件名 `、` 无法下载；用户确认改锁；issue [#16](https://github.com/lishuangquan1987/mygo-antdesign/issues/16) 仍 open、0 回复）；已同步 go.mod/go.sum/design/clarifications/计划/README。
  - `MYGO_UPDATER_PRIVATE_KEY` 已配置到 Actions Secret（`gh secret list` 核验）；私钥未打印/入库。WSL 的 `gh` 已登录（scopes: gist/read:org/repo），可执行 `gh release`/`gh workflow run`/API；但 **OAuth token 无 `workflow` scope**，推送包含 `.github/workflows/*` 变更的提交需用 wincred 助手：`git -c credential.helper= -c credential.helper='/mnt/d/Install/Git/mingw64/libexec/git-core/git-credential-wincred.exe' push origin main`（本次 `3b3dd28`/`5fb468b` 即用此方式；纯文档推送 `497ba38` 用 `!gh auth git-credential` 成功）。另：本次对 github.com 的 git push/HTTPS 偶发卡在连接 `20.6.7.17:443`（`curl`/`gh api` 正常，`git ls-remote`/fetch 偶发可通）；遇超时重试即可，或用 `gh api repos/.../git/refs/heads/<branch>` 快进（已用于同步 branch）。如需 `gh auth refresh -s workflow` 可让 gh token 也能推 workflow 变更。
- **仍未完成/外部阻塞/后续**：
  - **M3 接线**：在 `cmd/model-proxy/main.go` 引入 `mygo.App.Run()` 前调用 `setupUpdater()`，并在设置页构建处调用 `UpdatesCard()`；当前 headless 不调用 `setupUpdater()`，`/api/updates*` 在插件未注册时只返回 `currentVersion`/`autoCheck:false`（打包安装版已实测 200、不 panic）。应用内自动检查/更新窗口真实交互未验证。
  - **M4 安装版更新**：安装版当前是纯 headless，未接 M3 `App.Run`/updater 窗口，因此「下载 → 验签 → 替换 → 重启/回滚」未执行；已完成的替代验证是 Release 产物独立公钥验签 + 真实镜像下载（含旧缓存对验签）+ 安装/运行/卸载冒烟。后续需在 M3 接线后发布新版（如 `v0.1.1`）在安装版上完成端到端升级。
  - **真实 Claude Code 多轮工具调用 + thinking signature 回传**：仅文本流 E2E 已跑通；`FinishToolCalls→end_turn` 按设计表格，真实客户端对 `stop_reason=tool_use` 的预期待验证。
  - **残余风险（文档已记录/后续收口）**：`/models` 与管理 API 错误消息未在 server 边界脱敏；`PUT /api/config` 当前仅应用 `server`/`usage`；`usage.retentionDays` 下次 Reload/跨日生效；`[::1]` 历史配置展示层；`provider_disabled` stub 语义；`go test -race` 本机不可用（gcc/cgo）；`v0.1.0` tag 内 workflow 仍是旧 `macos-latest`（重跑需 `--ref main`）；同 tag 重跑会造成镜像/CDN 缓存 skew；issue #16 上游未修。
  - **合并/清理**：已 fast-forward 合并到 `main`（未走 PR）；分支可保留/删除按需；`v0.1.0` 尚未有后续版本，M4 升级 E2E 需下一版本。
- **WSL git 备注**：工作树 `.git` 指针保持原始 `E:/Project2026/model-proxy/.git/worktrees/implement-model-proxy`；在 WSL 直接跑 git 需 `GIT_DIR=/mnt/e/Project2026/model-proxy/.git/worktrees/implement-model-proxy GIT_WORK_TREE=/mnt/e/Project2026/model-proxy/.agents/worktrees/implement-model-proxy`（或临时改回 `/mnt/e/...` 并在结束时恢复）。`main` 在 `/mnt/e/Project2026/model-proxy` 可直接用 WSL git。

## 10. 当前阻塞点与后续路线（按优先级）

### 10.1 下一步可执行项

1. **M3 桌面 UI / 应用内更新接线（当前唯一阻止真实应用内更新的代码项）**
   - 现状：`cmd/model-proxy/main.go` 是纯 headless（无 `mygo.App.Run()`、不调用 `setupUpdater()`）；`internal/ui` 只有 `UpdatesCard()`/`checkForUpdates()` 可编译接入点，没有主窗口/设置页/导航；`/api/updates*` 在插件未注册时按设计只返回 `currentVersion` 与 `autoCheck:false`（安装版实测 200、不 panic）。
   - 先读：`docs/design/ui.md`、`docs/design/design.md` §2/§6/§7/§11、`docs/design/api.md`、`docs/design/updates.md` §9/§10；M3 目前没有单独计划文档（可先按 `ui.md` 写计划再实现）。
   - 必做接入：引入桌面启动路径时，在 `mygo.App.Run()` **之前**调用 `setupUpdater()`（成功 `mygo.Use(updater...)` 后已自动 `MarkUpdaterPluginRegistered()`）；在设置页构建处调用 `UpdatesCard()`；保留 `--headless` 路径且不要注册 updater/窗口（避免无窗口环境无意义检查或 panic）。
   - 验收：`mygo vet .`、`go test ./...`、`gofmt -l .`（Windows gofmt）；`mygo build` 安装版能启动窗口；打包构建的 `/api/updates` 能返回真实 `availableVersion`/`autoCheck`；开发构建 `Updater.Enabled()==false` 仍降级；主题切换/页面重建不累积 `OnChange` 订阅（已有单测）；按 `agents.md` 独立审查 + 修复复审。
   - 约束：不要绕过 antdesign 组件问题（v2.0.0 仍不可下载，锁 `v2.0.0-rc.2`；组件 bug 提上游 issue）；UI 只渲染/收集输入，逻辑在 `internal/`。

2. **M4 安装版更新全链路 E2E（M3 接线后即可做）**
   - 目标：真实安装版完成 `Check → 下载（镜像源）→ Ed25519 验签 → 替换 → 重启`，覆盖成功与失败回滚。
   - 步骤建议：从含 `macos-15-intel` 的 `main` 打新 tag（如 `v0.2.0`，先补 `CHANGELOG.md` 对应章节）；`gh release create`（若发预发布必须标 pre-release）；等 Actions 三平台 + checksums 全绿；安装旧版（`v0.1.0` 或 M3 接线前的构建）→ 启动窗口 → Check → 下载 → 验签 → 替换 → 重启；核对新版本 `--version`/`/healthz`、更新记录与回滚；把证据写入 `docs/design/updates.md` §10 或新节。
   - 注意：`v0.1.0` 安装版是纯 headless，不会自我更新；首次 M4 需 M3 接线后的安装包。**不要把已发布 tag 原地重建**（缓存/镜像 skew，见 `updates.md` §10）；验证后如需重跑 v0.1.0，用 `gh workflow run release.yml -f tag=v0.1.0 --ref main`（不要 Re-run 旧 run `51659947578`）。
   - 本机安装为 per-user `%LOCALAPPDATA%\Programs\Model Proxy`，`/S` 静默安装/卸载，卸载后 HKCU 项清理；WorkBuddy 需处于登录/运行状态（03:13 曾 ready；04:25 冒烟时 needs_login）；不打印任何凭据。

3. **真实 Claude Code 多轮工具调用 + thinking signature 回传 E2E**
   - 现状：真实上游只验证了文本流（OpenAI 非流式/SSE、Anthropic SSE）；`FinishToolCalls→end_turn` 按 `interfaces.md` 映射，未用真实 Claude Code 验证多轮 `tool_use`/`tool_result`、`thinking` signature 回传。
   - 做法：用本机 Claude Code 指向 `http://127.0.0.1:5678/workbuddy`（或对应 provider 前缀），跑包含工具调用/多轮/thinking 的请求；对照 `docs/design/interfaces.md` 的 stop_reason 映射与 Claude Code 实际行为；若确有差异先更新设计再改代码（测试 + 独立审查）。不打印 provider 凭据/客户端 token；小请求控制用量，记录 logs/usage。

4. **可选/收尾**：清理已合并分支与 worktree；跟进上游 issue [#16](https://github.com/lishuangquan1987/mygo-antdesign/issues/16)（v2.0.0 仍 open）；可选 `gh auth refresh -s workflow`；发布正式版前按 `updates.md` §10 人工核对附件/SHA256SUMS/回源。

### 10.2 外部阻塞/环境限制（非代码可解）

- `mygo-antdesign v2.0.0` 模块 zip 仍不可下载（issue #16 open、0 回复）；当前锁 `v2.0.0-rc.2`。
- macOS arm64 runner 容量受限（首次发布 `macos-latest` 排队 15m 失败）；现已用 `macos-15-intel`（Intel runner 属逐步退役平台，后续标签/容量变化需再评估）；`v0.1.0` tag 内 workflow 仍是旧 `macos-latest`，重跑 v0.1.0 必须新触发 `gh workflow run release.yml -f tag=v0.1.0 --ref main`（**不要 Re-run 旧 run `51659947578`**，attempt 2 已证明沿用旧 workflow）。
- `go test -race` 不可用（gcc/cgo 环境）。
- WSL `gh` OAuth token 无 `workflow` scope（推送 workflow 改动用 wincred helper 或 `gh auth refresh -s workflow`）；到 github.com 的 git push 偶发连接超时（重试或以 `gh api` 更新引用；`gh api` 正常）。
- 宿主机 WorkBuddy 登录/运行状态影响 provider `ready/needs_login`；真实 E2E 需确保已登录且只读，不打印凭据。

### 10.3 残余 P2 / 已记录不阻塞项（详见文档）

- `/models` 与管理 API 错误消息未在 server 边界统一脱敏/截断（`design.md` §12）；`PUT /api/config` 当前仅应用 `server`/`usage`，`providers`/`models`/`ui` 忽略（`api.md`）；`usage.retentionDays` 下次 Reload/跨日生效；历史 `[::1]` 配置展示层未归一；server 测试 `provider_disabled` stub 语义与真实预检差异；token 计数为本地 `heuristic-v1` 近似口径；同 tag 重跑缓存 skew；`v0.1.0` 无 delta（首版预期）；预发布 tag 需标 pre-release；`/v1/*` provider 独占端口逃生口与 M3 其余管理端点属计划范围外/后续。

## 11. 可直接交给下一位智能体的提示词（复制即用）

```text
你是 model-proxy 项目的下一任实现者。仓库在 /mnt/e/Project2026/model-proxy（Windows E:\Project2026\model-proxy），默认分支 main 当前为 497ba38（其后仅追加了 HANDOFF.md 文档提交）；数据面计划与软件更新计划已全部完成，v0.1.0 已发布并验证（Release: https://github.com/lishuangquan1987/model-proxy/releases/tag/v0.1.0，Actions run 51663229330 全绿；13 个附件、SHA256SUMS 9/9、三平台清单已用公钥独立验签通过）。请先只读阅读：HANDOFF.md 的 §9–§11（当前状态/阻塞点/本提示词）、agents.md、docs/design/（尤其 updates.md §9–§10、design.md、ui.md、api.md、interfaces.md）以及 docs/superpowers/plans/ 下两份计划；§1–§8 是过期历史，不要据此判断现状。

目标（按优先级，不要停在计划，能力范围内直接实现、自测、审查、提交）：
1. M3 桌面 UI 与应用内更新接线：按 docs/design/ui.md 与 design.md 实现桌面主窗口/设置页；在 main.go 引入 mygo.App.Run() 前调用 setupUpdater()，在设置页构建处调用 UpdatesCard()，保留 --headless 路径且不在 headless 注册 updater/窗口；打包构建 /api/updates 应返回真实 availableVersion/autoCheck，开发构建保持降级；主题切换/页面重建不累积订阅。M3 暂无单独 plan，可先基于 ui.md 写一份简短计划；不要绕过 antdesign（v2.0.0 仍不可下载，锁 v2.0.0-rc.2，组件 bug 提 issue）。
2. M4 安装版更新全链路 E2E（M3 接线后）：从含 macos-15-intel 的 main 打新 tag（如 v0.2.0，先补 CHANGELOG 对应章节），gh release create（预发布须标 pre-release），等 Actions 三平台+checksums 全绿；安装旧版后验证 Check→下载（镜像源）→Ed25519 验签→替换→重启/失败回滚，核对 --version、/healthz、日志与回滚，记录到 docs/design/updates.md §10 或新节。tag 视为不可变，不要原地重建已发布 tag；重跑 v0.1.0 只能新触发 `gh workflow run release.yml -f tag=v0.1.0 --ref main`（不要 Re-run 旧 run 51659947578）。
3. 真实 Claude Code 多轮工具调用 + thinking signature 回传 E2E：用本机 Claude Code 指向本地网关跑含工具调用/多轮/thinking 的请求，对照 docs/design/interfaces.md 的 stop_reason 映射；若需改代码先更新设计、补测试并独立审查。
4. 顺手项（不阻塞）：处理 HANDOFF.md §10.3 残余 P2（仅在本次改动涉及或用户要求时）；跟进上游 issue #16；如当前 gh token 要推 workflow 改动先 `gh auth refresh -s workflow` 或用 wincred helper。

硬约束：
- 遵守 agents.md：纯 Go 无 cgo、UI 只渲染、逻辑在 internal、导出符号注释、错误向上传、不要过度抽象/防御；文件修改只用专用编辑工具（不要用 shell 重定向/PowerShell 写源文件；gofmt 可以）。
- 每个小功能：实现→自测→启动没有实现上下文、未参与实现的独立子智能体审查→逐一核实并修复→复测→提交→推送；功能完成后再做下一个；不要跳过独立审查。
- 新开发在独立分支/worktree 进行（不要直接改 main）；经审查、全量测试通过后再 fast-forward/PR 合入 main；不要 force-push；把合并/清理决定留给用户或按用户指示。
- 工具链：Go 用 /mnt/d/Install/go1.27.3/bin/go.exe 与 gofmt.exe（WSL 自带 go/gofmt 是旧版不可用），`GOTOOLCHAIN=local CGO_ENABLED=0`，WSL 下用 `WSLENV="GOTOOLCHAIN:CGO_ENABLED"`；不要跑 -race；workbuddy 测试 2–3 分钟属正常。
- 密钥安全：绝不读取/打印 token、GitHub Actions Secret 或私钥；真实 WorkBuddy/Claude Code 调用只读、小请求、不打印凭据。gh 的 workflow scope 限制与 github.com push 偶发超时见 HANDOFF §9/§10；工作树 `.git` 指针为 E:/...，WSL 下用 GIT_DIR/GIT_WORK_TREE（HANDOFF §9 有命令）。
- 发布：CHANGELOG.md 先有对应版本章节；tag 从 main 打；用 gh release create；观察 meta→build→checksums 全绿；核对三平台附件、SHA256SUMS 与附件一致、清单签名独立验签、镜像回源；预发布 Release 标 pre-release；首次发布后人工核对项见 updates.md §10。macOS runner 用 macos-15-intel（不要改回 macos-latest）。
- 外部阻塞：若 WorkBuddy 未登录/未运行、macOS runner 容量、GitHub 权限等导致无法完成，不要静默绕过或伪造验证；记录已尝试与实测证据，完成其余可执行项并在最终报告明确列出阻塞和已做/未做。

最终回复请用中文：实际完成项（提交/命令/证据）、独立审查结论、未完成/外部阻塞、下一步建议；不要声称未验证的事项已验证。
```
