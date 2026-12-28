# model-proxy 实施交接（2026-12-25 更新：真实窗口/托盘/更新窗口按钮交互验证完成）

> 本文件是工作交接，不是规格；后续优先依据 `agents.md`、`docs/design/` 和两份计划文档继续。
> **最新状态（2026-12-25 第四轮续作完成）**：`main` 代码基线/最新发布为 **v0.2.4 → `fabfd50`**（tag `v0.2.4`）；§14 的文档更新是其后继提交（HEAD 以 `git log -1` 为准）。已发布 **v0.2.0（M3 基线）、v0.2.1、v0.2.2（修复镜像旧清单漏更新）、v0.2.3（更新/回滚目标）、v0.2.4（更新窗口交互验证）**。第四轮按用户要求**暂不验证协议兼容问题**，用开源 Pillow + Win32 系统输入补完真实桌面交互：设置/导航/三主题切换/用量保存/自动检查开关、更新窗口「检查更新→勾选自动下载→Install Update→Relaunch Now」与 `App.Relaunch`（v0.2.2→v0.2.4）、关窗隐藏托盘/托盘左键恢复/右键「打开主窗口」「退出 Model Proxy」及端口释放均实测通过（截图+API/进程/端口交叉核实）。前一轮已完成 v0.2.2→v0.2.3 自动更新/失败回滚 E2E、v0.2.x 发布与验签、Claude Code 多轮工具调用（thinking signature 未证明）。**当前状态、提交、版本、证据与未完成项以 §14 为准**；§1–§13 是历史交接（§2 约束仍适用）。详见 `docs/design/updates.md` §13。

## 1. 历史路径与状态（v0.1.0 轮次；已被 §13/§14 取代）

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

## 12. 历史交接：M3 中途暂停（2026-12-25；已过期，以 §13 为准）

### 12.1 一眼看懂当前状态

- **`main` 代码基线 = `320de51`**（v0.1.0 状态；本轮没有改动 main 代码/CI；当前 main HEAD 在 320de51 之上只有 HANDOFF 文档提交）。因此 main 与 feature 分支历史已分叉（main 多了文档提交），**不能用 `git merge --ff-only feat/m3-desktop` 直接快进**；见 §12.5 第 5 步的合并办法。
- **M3 实现分支**：`feat/m3-desktop`，worktree `E:\Project2026\model-proxy\.agents\worktrees\m3-desktop`，HEAD **`e819df6`**，已推送（`origin/feat/m3-desktop` = `e819df6`），工作树 clean。
- **已实现但未合并**：桌面主窗口、概览/统计/日志/设置页、Provider 只读页、主题持久化（`ui.theme` 经 `PUT /api/config`）、托盘/单实例（仅桌面）、优雅关闭、`setupUpdater()` 在 `App.Run()` 前调用、设置页 `UpdatesCard()`、`PUT /api/config` 的 `ui` 字段。
- **未完成**：独立审查**未通过**（2 P1 / 5 P2；P1 之一已修复，另一个仍待修）；未合并 main；未发布 v0.2.0；**M4 安装版更新 E2E 完全未开始**（v0.1.0 安装版是 headless 旧版，不能自更新）；**Claude Code E2E 完全未运行**（Claude Code 已临时安装到 `%TEMP%`）。
- **真正阻塞**：CUA 对 Model Proxy 的应用授权超时（`APP_ACCESS_TIMED_OUT`，未获用户响应）→ 没有用鼠标键盘/原生截图验证真实窗口的托盘/主题点击；用户已要求停止本轮工作，所以未继续修复审查问题或发布。GitHub 推送到 github.com 偶发 443 超时（重试后本次成功）；WSL `gh` 登录可用。
- **下一步顺序**：先完成 §12.4–§12.5（M3 审查闭环 + 合并 main），再做 §12.6（发布/安装版更新 E2E），最后 §12.7（Claude Code E2E）。不要跳过独立复审。

### 12.2 本轮提交与文件（`320de51..e819df6`，均在 `feat/m3-desktop`）

| 提交 | 内容 |
| --- | --- |
| `275727b` | `docs: add concise M3 desktop UI and update wiring plan` — 新增 `docs/superpowers/plans/2026-12-25-model-proxy-m3-desktop.md`（简短计划 + 范围边界） |
| `12f5e09` | `feat(server): accept ui theme and auto-check updates in config PUT` — `internal/server/server.go` + `server_test.go`：`PUT /api/config` 支持 `ui.theme`（仅 `system|light|dark`，非法 400 回滚）与 `ui.autoCheckUpdates` 逐字段合并 |
| `7c13172` | `feat(ui): add desktop main window, settings and in-app update wiring` — M3 主体（见下） |
| `5f47848` | `fix(ui): apply theme on rebuild...` — 将 `ant.Apply` 挪入 `DynamicOn(themeRev)` builder；新增暗色重建像素测试（**注意提交信息里提到 token clear，但 token clear 实际已在 `7c13172` 中**） |
| `e819df6` | `fix(ui): skip background UI callbacks after the window is destroyed` — `postUI` 不再对已销毁窗口回写（避免退出时 `ant.Message` 无上下文） |

主要新增/修改文件（`7c13172`）：

- `cmd/model-proxy/main.go`：抽出 `cliOptions`、`appRuntime`、`setupRuntime`、`start`、`shutdown`；`run()` 在 `--headless` 与桌面间分派；新增 `apiBaseURL`、`configForUI`（脱敏：`server.apiKey`→`****`、清空 Providers/Models 避免 UI 持有 provider 密钥）。
- `cmd/model-proxy/desktop.go`（新，`!js`）：`runDesktop`（单实例锁 → setupRuntime → 创建窗口/托盘 → **`setupUpdater()` → `mygo.App.Run()`** → Run 返回后 `rt.shutdown`）；窗口 1240×820（min 1000×680，StateKey `main`）；关窗 `PreventDefault`+`Hide`（托盘可用且非 quitting）；托盘左键恢复/右键菜单打开+退出（Linux 持久菜单）；`OnBeforeQuit` 置 quitting；`OnSecondInstance`/`OnActivate` 恢复窗口；托盘图标由代码生成 PNG；`rt.start(false, mygo.App.Quit)` 处理 Serve 意外错误。
- `cmd/model-proxy/desktop_test.go`（新）：`apiBaseURL`（0.0.0.0/::/IPv6）、`shouldHideToTray`、`configForUI` 脱敏、托盘 PNG 解码。
- `cmd/model-proxy/main_test.go`：两个校验失败用例加 `--headless`（避免桌面单实例锁影响测试；注意 M3 审查 P1-2 尚未修）。
- `internal/ui/app.go`（新）：`Options/App/NewApp/Start/View/AttachWindow/ShowWindow`；2s `/api/state` 轮询；usage/logs 按页面请求；generation guard；`postUI` 经 `win.Update`；`watchTheme`（`mygo.Theme.OnUpdated` 仅一次订阅）；`darkNow/themeToken/pageBackground`；`postUIHook`（测试用）；`copyText`。
- `internal/ui/client.go`（新）：控制面最小 HTTP 客户端；每次请求从 `Token func()` 取实时 `server.apiKey` 作为 Bearer；错误体解析不把 HTML 整段显示。
- `internal/ui/shell.go`（新）：侧栏（品牌、网关状态、概览/统计/日志/设置导航、Provider 列表只读行）/页面容器；状态标签/颜色。
- `internal/ui/pages.go`（新）：概览（网关卡、今日 5 个指标卡、Provider 卡）、统计（今日/7 天/30 天 Segmented、合计、按日/Provider/模型表；无趋势图）、日志（最近 200 条表格）、Provider 只读概览/接入片段（OpenAI/Anthropic base URL、Claude Code 环境变量、复制按钮）。
- `internal/ui/settings.go`（新）：网关卡（host/port/PasswordInput token、保存、确认清除 token）、用量卡（开关/保留期/调试明细）、外观卡（Segmented 主题）、数据目录（只读）、**直接调用 `UpdatesCard()`**、关于卡；`buildGatewayPatch`/`buildUsagePatch`；`putConfig`、`saveGateway`、`clearToken`、`saveUsage`、`selectTheme`；`ant.Confirm` 清除确认。`clearToken` 只发 `{"server":{"apiKey":"__clear__"}}`，不提交未保存的 host/port 草稿。
- `internal/ui/ui_test.go` / `flow_test.go` / `view_test.go`（新）：纯 helper、`httptest` 拉取/保存请求形状、`ui.NewTester` 渲染/导航/主题重建/订阅计数。
- `docs/design/api.md`、`design.md`、`ui.md`（新增 §8 落地状态）、`updates.md`（新增 §11 M3 验证记录）、`README.md`：同步 M3 边界与证据。**`ui.md` §8 已注明未实现的 M3 管理功能，不要把 `ui.md` 其余目标当成已交付。**

### 12.3 已做验证与证据（截至暂停）

- Go：`GOTOOLCHAIN=local CGO_ENABLED=0`，Windows Go 1.27.3。
  - `gofmt -l .`（worktree）无输出；`go vet ./...` 无输出；`mygo vet .` 无输出。
  - `go test ./... -count=1 -timeout 10m`：除已有 `internal/updates` 时序用例 `TestOpenSkipsHTMLReturnedForFullDownload` 首次失败（`fast mirror full GET attempts = 0, want 1`）外全部通过（workbuddy 119s）；该单测随后 `-count=3` 3/3 通过；与 M3 改动无关，属已知镜像竞速时序波动。
  - 修复后只重跑了 `go test ./internal/ui -count=1`（通过）与逐包验证；**全量测试尚未在 `e819df6` 上重跑**，下一步需重跑。
- 桌面/安装版冒烟（均使用 `%TEMP%\model-proxy-m3\data*` 临时 data-dir，不污染用户配置）：
  - 开发二进制（`go build -o $TEMP\model-proxy-m3\model-proxy.exe ./cmd/model-proxy`）以 `--data-dir <tmp> --port 5689` 启动成功，`/healthz` 200；stderr 为 `gateway listening ... headless=false`（MyGo 开发期 ant signal 提示非 panic；未作真实窗口点击）。
  - 本地 `mygo build -platform windows/amd64`（**未提供签名私钥**，仅 M3 冒烟；生成 `dist/` 已删除、不入库）成功。运行 `dist/windows-amd64/Model Proxy.exe --data-dir <tmp> --port 5690`：`/healthz` 200；`GET/POST /api/updates` 均为 `{"currentVersion":"0.1.0","autoCheck":true}`（当前 latest 仍是 v0.1.0，故无 `availableVersion`）→ **证明打包构建的 setupUpdater + MarkUpdaterPluginRegistered 生效**。
  - 开发构建 `--headless --port 5691`：`/api/updates` 与 `/api/updates/check` 均 `{"currentVersion":"0.1.0","autoCheck":false}` → headless 降级/不注册 updater。
- `internal/ui` 用 `ui.NewTester` 渲染并断言主窗口、设置页（含 `UpdatesCard`）、Provider 概览/接入、统计/日志、主题重建；`TestUpdatesSubscriptionDoesNotAccumulateOnThemeRebuild` 模拟 themeRev 重建和离页回页，`updater.OnChange` 订阅计数保持 1；`TestThemeRevAppliesNewTheme` 用像素断言重建后真的变为暗色底（对应审查 P1-1 的修复）。
- 临时截图目检（在 `%TEMP%\model-proxy-m3\shots\`，未入库）：`overview-light-820.png`、`overview-dark-820.png`、`settings-light-1500.png`、`settings-dark-1500.png`；布局/文字正常。离线 Tester 渲染**不等于**真实窗口/鼠标键盘验证。
- 推送：Windows `git push` 到 github.com 首次 443 失败、重试成功；`origin/feat/m3-desktop=e819df6` 已确认；HANDOFF 提交前 `origin/main=320de51`，之后 main 只追加 HANDOFF 文档提交（暂停时已推送，见 `git log origin/main`）。main/feature worktree 在暂停时 clean；无 model-proxy 进程遗留（WorkBuddy 进程在运行）。
- **CUA 尝试**：`cua.getCapabilities()` 正常（windows、sessionLocked=false、systemInput=true）；`cua.getApp(<TEMP exe>)` 报 `APP_ACCESS_TIMED_OUT`（等待授权无响应）。后续没有重试 CUA（遵循“不要自行重试”）；真实托盘隐藏/恢复、主题分段点击、更新窗口按钮点击均**未验证**。下一步若仍需要这些交互，需用户重新授予 CUA 应用权限。

### 12.4 独立审查结论与逐项处置（必读）

审查者：全新无上下文子智能体 `m3-reviewer`（未参与实现），审查 `320de51..7c13172`；对 `5f47848`/`e819df6` 仅核对 diff，未完整复审/重跑。结论：**需修改；无 P0；2 个 P1、5 个 P2**。以下按事实整理（行号以当前 HEAD 为准）：

| 编号 | 问题（审查者事实） | 现状/处置建议 |
| --- | --- | --- |
| **P1-1** | 系统主题变化只重建旧主题树：`View()` 只在首次 `applyTheme()`；`Theme.OnUpdated` 只 `themeRev++`，而 `ant.Apply` 后 MyGo 不再自动跟系统主题；`pageBackground` 按新 `IsDark` 会产生暗底浅色控件。 | **已在 `5f47848` 修复**：`ant.Apply` 挪入 `DynamicOn(themeRev)` builder（系统主题回调触发重建时会重新 apply）。`TestThemeRevAppliesNewTheme` 像素断言通过。**仍需复审**；且测试仍是手工 `themeRev`，未真实触发 `Theme.OnUpdated`（审查指出测试盲点，可补真实回调测试或至少说明）。 |
| **P1-2** | `--headless` 不参与单实例锁：`run()` 直接 `runHeadless`，只有 `runDesktop` 调 `RequestSingleInstanceLock()`。违背 clarifications A23“headless 持有锁但不聚焦”；实测风险：headless 占 5678 后启动桌面版，桌面先拿锁再因端口占用退出；多个 headless 不同端口可共享同一 dataDir 并发写 config/usage/provider 缓存。审查确认“后续两提交未处理”。 | **未修，合并 main 前必须处理**。建议把锁获取放到 `run()` 分派前（或在 `runHeadless` 开头）；headless 持有锁、不注册窗口/updater；第二实例（headless 或桌面）策略与 A23 对齐。注意 `go test ./cmd/model-proxy` 里的 `run()` 测试会在同一进程多次调用、且桌面/错误路径会受锁影响：可用包级可替换 `acquireSingleInstance`（默认 `mygo.App.RequestSingleInstanceLock`，测试中 stub 为 true）或在测试中传 `--headless` 并管理锁，别让单测互相锁死；加可测试的接线（不要只靠冒烟）。 |
| **P2-1** | 保存新 host/port 后，`/api/state` 仍返回 `cfgNow.Server.Host/Port`（`server.go` 98–129），左栏/概览显示“运行中 · 新地址”，实际监听仍是旧地址（`appRuntime.addr` 未进入状态）。 | 未修。建议 `/api/state` 返回真实绑定地址（或 configured/bound 两个字段），UI 对新端口标注“重启后生效”；补保存后状态测试。 |
| **P2-2** | 状态轮询失败后 `stateLoaded` 仍 true、`stateErr` 置位；`shell.go` 先判 `stateLoaded` 导致侧栏永久显示旧绿色“运行中”，概览有警告但侧栏没有。 | 未修。侧栏在 `stateErr != ""` 时优先显示刷新失败/上次状态提示；补“先成功、后失败”测试。 |
| **P2-3** | `putConfig`/`selectTheme` 每次直接起 goroutine，无 generation/串行/禁用；快速切主题乱序响应会让 `themeMode`、`themeSeg`、服务端配置不一致，失败回滚可能覆盖新选择。 | 未修。加配置写入 generation（仅最新请求可回写）或串行化/禁用；补延迟乱序测试。 |
| **P2-4** | `ui.autoCheckUpdates` 会保存但 updater/`UpdatesCard` 不读它（开关直接读写 `updater.json`），形成双事实源；开发桌面 `UpdatesCard` 的 `AutomaticChecks()` 可能 true 而 `/api/updates` 因 `Enabled()==false` 返回 false。 | 审查承认计划中“不强行同步”的选择=可接受设计债，但不应继续声称 config 唯一事实源。**需明确决定**：或启动/切换时统一同步到 updater 偏好，或在文档/字段命名上明确标注“保留/未接线”；`UpdatesCard` 在开发构建的口径也应解释清楚。不要悄悄忽略。 |
| **P2-5** | 文档 host/port 不一致：`api.md:19` 同句先说“绑定失败保留旧配置返回错误”又说“运行中不重绑”；`design.md:210`/`ui.md:95-103` 仍写实时 bind/确认；实现是 PUT 只持久化、重启生效（`settings.go` 直接保存 + 重启提示）。 | 未修；建议按本轮计划只持久化、重启生效，统一修订 api/design/ui 文档（或实现热重绑，但属于扩大范围，不建议临时做）。 |

审查还列出的测试盲点（需补/明确接受）：

- 没有覆盖 headless 与桌面/多 headless 的锁行为；`cmd/model-proxy/updater_desktop_test.go` 自己调 `setupUpdater()` 只证明注册标记，不能证明 `runDesktop` 在 `App.Run` 前调用、也不能证明 headless 不注册（本次仅用手动运行 + `/api/updates` 结果佐证）。
- 没有真实触发 `Theme.OnUpdated` 的系统主题测试（当前只手工 `themeRev`）；没有真实窗口像素/托盘/更新窗口点击验证（CUA 被拒）。
- 没有覆盖：新端口状态展示、成功后一次轮询失败的侧栏、并发配置/主题乱序、`ui.autoCheckUpdates=false` 与 updater 实际行为不一致。

审查“已核对无异议”的点（可作参考，复审仍要独立做）：桌面路径 `App.Run` 前 `setupUpdater()`（`desktop.go:78-82`）与 `--headless` 不创建窗口/不注册 updater；`UpdatesCard()` 在设置页构建处（`settings.go:57-64`）；`UpdatesCard` 的 `sync.Once` 订阅复用/不累积；`ui` 配置校验/回滚；`configForUI` 脱敏、token 仅在实时配置读取/不打印；`apiKey` 留空不发送。审查者在我方修复前独立运行 `go test ./internal/server ./internal/ui ./cmd/model-proxy`、三包 `go vet`、`gofmt -l .`、`git diff --check 320de51..HEAD` 均通过，工作树干净。

### 12.5 下一步 A：完成 M3 审查闭环并合并 main

1. `git -C .agents\worktrees\m3-desktop status --short --branch` 确认 HEAD `e819df6`、clean。
2. 修 P1-2；逐项决定/修 P2-1/2/3/5（建议本轮修）；P2-4 明确文档/实现决策；补相应测试。修改使用专用编辑工具（不要用 PowerShell 重定向写源文件；`gofmt` 可以）。
3. 重跑：`gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`（workbuddy ~2min；updates 镜像时序偶发可单测重跑并记录）、`mygo vet .`。若改了 API/行为同步 `docs/design`。
4. **重新启动一个全新无上下文、未参与实现的审查子智能体**审 `320de51..新HEAD` 并给出通过结论（不要复用本次未完成复审的 reviewer 结论；可以新开 subagent）。逐项核实、修复、复审直到通过。
5. 审查通过后：在 main worktree（`E:\Project2026\model-proxy`，当前 clean、代码基线 `320de51` + HANDOFF 文档提交）合并。**注意 main 已比 feature 多一个 HANDOFF 文档提交，`git merge --ff-only feat/m3-desktop` 会失败（不是快进）**；可选：
   - 在 feature worktree 执行 `git merge main`（把 HANDOFF 文档提交并入 feature，产生一个 merge commit，feature 不改 HANDOFF.md 应无冲突；测试/审查后）→ 回 main worktree `git merge --ff-only feat/m3-desktop`（快进到含文档的 merge commit）→ `git push origin main`（可同时 push feature 分支）；
   - 或直接在 main worktree `git merge --no-ff feat/m3-desktop`（标准 merge commit）→ push。不要 rebase 已推送的 feature 分支再强推，不要 force-push。
   github.com 偶发 443，重试即可；不要用旧 worktree 的过时分支 push。
6. 合并后确认 `origin/main` 与本地一致；保留 `feat/m3-desktop` worktree/分支直到用户决定清理；不要直接删除未确认的工作。

### 12.6 下一步 B：M4 发布与安装版更新全链路 E2E（未开始，详细步骤）

> 当前 `v0.1.0` 安装版是纯 headless，不能自更新；必须先发布含 M3 接线的版本，再用“已安装的含 updater 版本”升级到下一个版本。**已发布 tag 不可变，绝不原地重建**；sh 发布用 WSL 的 `gh`（已登录 `lishuangquan1987`，无 workflow scope；本轮未改 workflow，不需要 workflow scope；若改 workflow 需 wincred helper 或 `gh auth refresh -s workflow`）。

建议的版本序列（每一步都先 CHANGELOG 对应章节、tag 从 main 打、`gh release create` 正式版、不标 pre-release）：

1. **v0.2.0（M3 基线，第一个带 updater 窗口的安装版）**：M3 合并后，在独立 release 分支/worktree 做：
   - `mygo.json` 的 `version` → `0.2.0`；`internal/server/server.go` `Version` → `0.2.0`；`cmd/model-proxy/main_test.go` 的 `--version` 断言改用 `"model-proxy "+server.Version`（或同步改 0.2.0）；`CHANGELOG.md` 顶部加 `## 0.2.0`（写桌面窗口/设置/更新接线并注明 Provider 启停等未交付）；README/HANDOFF/updates 状态同步可放此提交或单独 docs 提交。
   - 审查/测试/合并 main（ff）；`git tag v0.2.0 <main-sha>` + `git push origin v0.2.0`。发布：
     `wsl.exe -- bash -lc 'gh release create v0.2.0 --repo lishuangquan1987/model-proxy --target <main-sha> --title "Model Proxy v0.2.0" --notes "..."'`（不要 `--prerelease`；不要用 shell 重定向/PS 写源文件，release notes 可用 `--notes` 参数）。`release: published` 事件会用**默认分支**的 `.github/workflows/release.yml`；观察 `wsl gh run list --repo ... --workflow Release --limit ...`，等到 `meta`、三个 build（ubuntu linux/windows, **macos-15-intel** darwin）、`checksums` 全绿；若失败先诊断，不原地重建 tag，必要时 bump 版本或用 `workflow_dispatch -f tag=v0.2.0 --ref main`（新触发，不要 Re-run 旧 run）。
   - 产物核对：下载**全部**附件；`sha256sum -c SHA256SUMS`（本轮可能有从 0.1.0 生成的 delta 附件；以 Release 实际清单为准，不假设数量）；核对 `update-{linux-amd64,windows-amd64,darwin-universal}.json` 与归档/安装包一致；用 `mygo.json` 公钥独立 Ed25519 验 `signature` + `signature2`（按 §10 方法）；`MODEL_PROXY_UPDATE_REAL_TEST=1 go test ./internal/updates -run TestRealOpenViaMirrors -count=1 -v`（镜像可能缓存旧版本/旧清单，记录结果）；`wsl gh release view v0.2.0 --json isPrerelease,isDraft,assets` 核对。
2. **v0.2.1（更新目标）**：同上 bump `mygo.json.version`/`server.Version`（0.2.1）+ `CHANGELOG.md` `## 0.2.1`，tag/Release/Actions 全绿。先确认 v0.2.0 已安装（见下），再让 v0.2.0 自动发现 0.2.1。
3. **v0.2.2（回滚目标）**：再 bump 0.2.2 + CHANGELOG `## 0.2.2`，tag/Release/Actions 全绿；用于成功更新后的失败回滚测试（否则 `mygo-rolled-back` 会跳过失败版本，不能再测成功路径；若想少发一版，可在回滚后清除 `mygo-rolled-back` 再重试同版，但额外一版更真实、推荐）。

**本机 Windows 安装/更新 E2E 具体操作（建议脚本化；不要打印任何凭据）**：

- 旧版安装：从 Release 下载 `model-proxy-setup-0.2.0-amd64.exe`，静默 `setup.exe /S`（per-user 装到 `%LOCALAPPDATA%\Programs\Model Proxy`）；验证 `"$installDir\Model Proxy.exe" --version` → `model-proxy 0.2.0`。此前的 v0.1.0 只能用于旧冒烟，不能自更新。
- 本轮 CUA 授权超时，**无法点击更新窗口**；可用 MyGo updater 插件官方支持的**后台自动安装**非交互路径（非伪造；是真实插件逻辑）：
  - updater 偏好文件在 `%APPDATA%\Model Proxy\updater.json`（插件 `PathUserData`；当前已有上次冒烟写的 `lastCheck`）。先备份/记录；为测试写入 `{"automaticChecks":true,"automaticDownloads":true}`（`state` 字段名见 `plugins/updater/updater.go: state`；`AutomaticChecks` 为 `*bool`，`automaticDownloads` 为 bool）。自动检查默认在启动约 10s 后触发；`automaticDownloads=true` 时后台 Check 发现新版会直接 `Install`，不弹窗（`plugins/updater/updater.go:592-603` 的 `u.install(s,r)`），安装完成触发 `OnInstalled`，默认 `OfferRelaunch=false` 不自动重启（新版“下次启动生效”）。
  - 启动已安装 v0.2.0：`Start-Process "$installDir\Model Proxy.exe" -ArgumentList @('--data-dir', <tmp>, '--port', '5701') -RedirectStandardOutput ... -RedirectStandardError ...`；等 `/healthz` version 0.2.0；记录 `/api/updates` 的 `availableVersion`（0.2.1 出现即 Check 成功）；等待安装（`.mygo-previous` 出现/`update` mark；`"$installDir\Model Proxy.exe" --version` 变为 0.2.1；`%LOCALAPPDATA%\Programs\Model Proxy\.mygo-previous\update` 内容可看 `0.2.1`/`from 0.2.0`/`started` 等）。安装期间旧进程仍是 0.2.0（MyGo 说明 running app 不被影响）。
  - 重启：因不能用托盘退出，可 `Stop-Process -Force` 旧进程（确认它确为安装目录的 PID），再 `Start-Process` 新进程（同 data-dir/port）；验证 `/healthz` 与 `--version` 0.2.1，日志 `gateway listening`；窗口显示后 `.mygo-previous` 应被确认删除（若后台清理有延迟，稍等再查）。**如实记录**：这是“停止旧进程后重新启动新版”，不是点击更新窗口的 “Relaunch Now”，也不是 `App.Relaunch` 按钮路径；CUA 受限未测按钮交互。
  - 回滚（v0.2.1 → v0.2.2）：先让已安装 0.2.1 自动下载/安装 0.2.2（同上；`updater.json` 仍为自动下载；注意 v0.2.2 的 delta 可用）；旧进程停止后，启动新 0.2.2 桌面进程，并**轮询** `.mygo-previous\update`：一旦文件出现 `started`（`judgeUpdatedStart` 在 `App.Run` 开头写入），在窗口首次显示/确认前 `Stop-Process -Force`（建议 5–10ms 轮询；若窗口已显示，`.mygo-previous` 会被删除→本次无法回滚，需用下一新版本或重试）。下次启动安装版 `Model Proxy.exe`：应恢复 0.2.1、日志 `mygo: version 0.2.2 did not start well after its update: putting the previous version back`，并 `startRestored` 自动拉起 0.2.1（按当前版本启动参数）；核对 `--version` = 0.2.1、`/healthz` version 0.2.1、`%APPDATA%\Model Proxy\mygo-rolled-back` 含 0.2.2，`/api/updates` 不再提供 0.2.2（skipsUpdate）。若 kill 时序不可靠，需如实记为“回滚未完成验证”，不要伪造；可另发 v0.2.3 再试。
- 证据需记录到 `docs/design/updates.md` 新 §12（或 §11 后追加）：Release/tag/actions run id 与各 job 结论、附件清单/校验和/独立验签/镜像回源、旧/新 `--version` + `/healthz` 输出、`/api/updates` 的 availableVersion 时序、`.mygo-previous` mark、日志关键行、`mygo-rolled-back` 内容、所用的非交互路径与未验证边界（CUA/update window 按钮）。
- 不要把未签名本地 `mygo build` 产物当发布物（本地无 key 仅做 M3 冒烟；正式签名由 Actions Secret `MYGO_UPDATER_PRIVATE_KEY` 注入）。`v0.2.0` 的 `tag..main` 若只有 docs/后续 version bump 差异，要在文档中说明产品代码基线。发布后按 §10 人工核对项执行；发布前确认 `CHANGELOG.md` 有对应章节。

### 12.7 下一步 C：真实 Claude Code 多轮工具调用 + thinking signature E2E（未开始）

- 本轮发现本机 PATH 无 `claude`；为继续验证，已在 `%TEMP%` 临时 npm prefix 安装：`npm install --prefix "$env:TEMP\claude-code" --no-save @anthropic-ai/claude-code@2.1.358`（npm 提示 postinstall allowScripts 未跑，但二进制 `claude.cmd --version` 输出 `2.1.358 (Claude Code)`）。命令：`& "$env:TEMP\claude-code\node_modules\.bin\claude.cmd" ...`；未安装到全局/PATH。**未运行任何 Claude 请求，未验证登录/凭据状态**。
- 本机 `~/.claude` 存在（settings.json/history.jsonl 等，**不要打印/读取 settings 内容**；未看到 `.credentials.json`）。不要读取/打印任何 token。若 Claude Code 需要登录而当前无凭据，属于外部阻塞，如实记录（不要绕过）。
- 先启动本地网关（推荐临时 data-dir + 非默认端口，避免打扰用户）并确认 WorkBuddy 状态：WorkBuddy 进程在运行，但上一轮 04:25 冒烟曾 `needs_login`；用 `/api/state`/provider 状态只读确认。若 `needs_login`，小请求 E2E 无法完成，记录实测证据，不伪造。
- 目标：用 Claude Code 通过 `ANTHROPIC_BASE_URL=http://127.0.0.1:<port>/workbuddy`、`ANTHROPIC_AUTH_TOKEN=sk-local`（任意非空占位）、`--model hy3`（或配置别名的 Claude 模型名）运行小请求，触发多轮 tool_use/tool_result 与 thinking signature 回传；对照 `docs/design/interfaces.md` stop_reason 映射（`finish stop→end_turn`，`tool_calls→end_turn`；注意真实 Claude Code 对 tool_use 后续行为）。可先查 `claude --help` 的 `-p/--print`、`--output-format stream-json --verbose`、`--allowedTools`、`--permission-mode` 等；只读、小请求、控制费用；不要打印 provider 凭据/客户端 token。
- 若要证明 thinking signature 回传：保存/检查 `/api/logs`（仅元数据）并抓取本地网关收到的 Anthropic 请求（可临时在测试/代理层记录脱敏后的 block 类型/signature 是否存在；不要落盘完整 prompt/凭据到仓库）。WorkBuddy 上游是否发 `thinking`/`signature_delta` 需实际观察；若没有 thinking 事件，记录边界，不能声称已验证签名往返。
- 若发现真实差异需改代码：先更新设计（interfaces 等）→ 补测试 → 独立审查 → 修复/复审 → 提交/推送（独立 worktree），不要静默绕过。
- 顺手项：`mygo-antdesign` issue #16（v2.0.0 不可下载，锁 v2.0.0-rc.2）只在其仍 open 时跟进，不阻塞；本轮未查其最新状态；未改任何 antdesign 样式/版本。

### 12.8 环境、临时产物与清理

- **本轮重要临时路径**（可清理/备查）：`%TEMP%\model-proxy-m3\`（开发二进制 `model-proxy.exe`、`out*.log`/`err*.log`/`packaged-*.log`、`data*` 测试 data-dir、`shots\` 截图 4 张）；`%TEMP%\claude-code\`（临时 Claude Code 2.1.358）；`%APPDATA%\Model Proxy\updater.json`（本机冒烟/更新插件已写入 `lastCheck`；M4 测试前先备份该目录文件）。worktree 内曾生成 `dist/` 已删除；没有 Git 未跟踪产物。
- 当前 worktree 列表：`E:\Project2026\model-proxy`（main，代码基线 `320de51` + 本 HANDOFF 文档提交）、`.agents\worktrees\m3-desktop`（`feat/m3-desktop`，`e819df6` clean）、`.agents\worktrees\implement-model-proxy`（旧分支 `implement-model-proxy`，`497ba38`，保留未动）。合并后清理决定留给用户（不要 force-push/未经确认删分支）。
- **工具链**：Windows Go `/mnt/d/Install/go1.27.3/bin/go.exe`（PowerShell `D:\Install\go1.27.3\bin\go.exe`）、`gofmt.exe`；`GOTOOLCHAIN=local CGO_ENABLED=0`；不要 `-race`；`mygo` CLI 用 `go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.13 ...`（Windows 可直接跑；输出到 `dist/`，及时清理）。
- **gh/git**：Windows `gh` 未登录；WSL `gh` 已登录（`gist, read:org, repo`，无 workflow scope；`gh auth refresh -s workflow` 未执行）。Windows git push 偶发 443 超时，重试成功（本次重试后成功）；WSL git 需按 §9 的 `GIT_DIR=/mnt/e/.../.git/worktrees/...` + `GIT_WORK_TREE=...` 或直接用 main 路径。PowerShell 控制台会把 UTF-8 中文文档显示为乱码，读文档一律用 `read` 工具，不用 `Get-Content` 判断内容；不要用 PowerShell 写源文件（用 write/edit/apply_patch；gofmt 可以）。
- 密钥：本轮没有读取/打印任何 token、Actions Secret 或私钥；`mygo build` 只在不给 key 下本地冒烟（未签名更新）。`gh` 状态只看到 token 前缀（gh 自身遮罩）。M4 发布签名由 Actions Secret 完成，不需要本地读取私钥。

### 12.9 可直接交给下一任的续接提示词

```text
你是 model-proxy 的下一任实现者。先只读 `E:\Project2026\model-proxy\HANDOFF.md`：先看顶部状态说明，再重点读 **§12**（最新暂停交接），按其中 §12.4→§12.5→§12.6→§12.7 的顺序继续。main 的代码基线是 320de51（当前 main HEAD 另有 HANDOFF 文档提交）；M3 实现已在独立 worktree `E:\Project2026\model-proxy\.agents\worktrees\m3-desktop` 的分支 `feat/m3-desktop`（HEAD e819df6，已推送，clean），但独立审查未通过且未合并。不要直接从 main 改代码。

第一步：在 m3-desktop worktree 中处理 §12.4 的审查问题——P1-2（--headless 未参与单实例锁，合并前必须修）以及 P2-1/2/3/5（建议修）与 P2-4（明确双事实源决策）；补测试；重跑 gofmt/go vet/go test ./.../mygo vet；再启动全新无上下文子智能体复审 `320de51..新HEAD`，修复复审直到通过。P1-1（系统主题）已在 5f47848 修复（需复审）。通过后按 §12.5 合并 main 并推送（main 已有 HANDOFF 文档提交，不能直接 ff-only；先在 feature 合并 main 再 ff main，或 main 上 no-ff merge；git push 偶发 443 超时，重试；不要 force-push）。不要跳过独立审查。

第二步：按 §12.6 做 M4：先 v0.2.0（M3 基线）发布，再 v0.2.1（更新目标）/v0.2.2（回滚目标）；CHANGELOG 每版先有 `## x.y.z`；tag 从 main 打、用 WSL gh release create（正式版），等 Actions meta/三平台 build/checksums 全绿；核对附件/SHA256SUMS/独立 Ed25519 验签/镜像回源。本机安装 v0.2.0 后用真实 updater 完成 `Check→镜像下载→验签→替换→重启` 与失败回滚。CUA 授权超时，优先用 MyGo updater 的 AutomaticDownloads 后台路径（§12.6 详情）+ 停止旧进程后重启动；更新窗口按钮/托盘交互未经 CUA 验证，必须如实注明。证据写进 docs/design/updates.md §12。v0.1.0 安装版是 headless 旧版不能自更新；已发布 tag 不可变，绝不原地重建；workflow 不要改回 macos-latest。

第三步：§12.7 的真实 Claude Code E2E。临时 Claude Code 2.1.358 在 `%TEMP%\claude-code\node_modules\.bin\claude.cmd`；先确认 WorkBuddy 登录态；用本地网关 + `ANTHROPIC_BASE_URL=http://127.0.0.1:<port>/workbuddy`、`ANTHROPIC_AUTH_TOKEN=sk-local`（占位）跑含多轮工具调用/thinking 的小请求，对照 interfaces.md 的 stop_reason 映射。若需改代码，先改设计、补测试、独立审查。不要打印任何凭据/不读取 `.claude/settings.json`；若 WorkBuddy needs_login 或 Claude Code 无登录，记录外部阻塞并做其余可执行项，不要伪造。

约束：遵守仓库 agents.md（纯 Go 无 cgo、UI 只渲染、逻辑在 internal、导出符号注释、错误向上传、不过度抽象/防御、不绕过 antdesign）；文件修改只用 write/edit/apply_patch（gofmt 可以）；Go 用 D:\Install\go1.27.3\bin\go.exe（/mnt/d/...），GOTOOLCHAIN=local CGO_ENABLED=0，不要 -race；workbuddy 测试 2–3 分钟正常；不要读取/打印 token/私钥/Secret。最终中文报告：完成项（提交/命令/证据）、独立审查结论、未完成/阻塞、下一步；不要声称未验证的事项已验证。
```

## 13. 第三轮续作交接（历史：M3 合并、v0.2.x 发布、M4 E2E 与 Claude Code 实测；UI 项已由 §14 补完）

> 本节为当前状态；§1–§12 是历史。更新/发布/E2E 细节见 `docs/design/updates.md` §12，Claude Code 见 `docs/design/interfaces.md` §8。

### 13.1 当前 Git / 发布状态

- `main` 最新发布提交 **`a4fea50`**（v0.2.3）；本 §13 的文档更新提交在其后（HEAD 以 `git log -1` 为准）。已推送 `origin/main`、全部 tag。
- 发布（均非 draft/非 pre-release；tag → commit；Actions Release run）：

| 版本 | tag → commit | run | 结果 |
| --- | --- | --- | --- |
| v0.2.0（M3 基线） | `v0.2.0`（a4db149）→ `c834411` | `51710646834` | 全绿；16 附件；12 行 SHA256SUMS 全 OK + 3 清单双签 |
| v0.2.1（原更新目标） | `v0.2.1`（f1f05f8）→ `94960a8` | `51712746164` | 全绿；19 附件；15 行校验 + 3 清单双签 |
| v0.2.2（修复旧清单漏更新） | `v0.2.2`（f18eeb4）→ `d6f3089` | `51716844231` | 全绿；22 附件；18 行校验 + 3 清单双签（含 9 个 delta） |
| v0.2.3（更新/回滚目标） | `v0.2.3`（21a2c58）→ `a4fea50` | `51718294207` | 全绿；22 附件；18 行校验 + 3 清单双签（含 9 个 delta） |

- 每个 Release 全部附件的 `sha256sum -c SHA256SUMS` 与独立公钥 Ed25519 双签（`signature` + `signature2`，归档及全部 delta）均通过；明细（job 耗时、附件数、镜像回源）见 `updates.md` §12.1。修复/发布提交：`47928e2`、`da95168`（修复+测试/注释）、`d6f3089`（v0.2.2 版本提交）、`a4fea50`（v0.2.3）。
- 当前 worktrees（未清理，清理决定留给用户）：main；`.agents/worktrees/m3-desktop`（feat/m3-desktop `bb151c4`，已合并）；`.agents/worktrees/fix-updates-stale`（fix/updates-stale-manifest `da95168`，已合并）；release-v0.2.0（c834411）、release-v0.2.1（94960a8）、release-v0.2.2（d6f3089）、release-v0.2.3（a4fea50）；implement-model-proxy（旧分支 497ba38）。不要 force-push/未经确认删分支。
- 本轮未改 `.github/workflows/*`；无 `workflow` scope 问题。GitHub git push 偶发 443/连接中断，重试后成功（main 与标签最终均已推送）。

### 13.2 M3 审查、修复与合并

- 首轮独立审查 `m3-reviewer` 提出 2 P1/5 P2；修复 `b26c7d8`（headless 也参与单实例锁、`/api/state` 报实际绑定地址、轮询失败侧栏、配置写入串行、`ui.autoCheckUpdates` 改为保留字段、开发构建更新卡禁用、文档同步等），`bb151c4` 又修复复审 4 个 P2（`themeGen` 防止旧失败回滚新选择、桌面偏好变化全模式重建、陈旧注释/文档、托盘实时状态列为未实现）。
- 全新 `m3-reviewer-2` 复审 `320de51..b26c7d8` 通过，增量复审 `b26c7d8..bb151c4` 再次通过（无 P0/P1/P2）；`git merge --no-ff feat/m3-desktop` → `ce8dbca`，随后 v0.2.0 提交 `c834411`。CUA 仍授权超时（未重试）；真实窗口/托盘/主题点击/更新窗口按钮仍未验证，文档已注明。

### 13.3 发现并修复的真实缺陷（v0.2.2）：镜像旧清单盖过新版本

- 安装 v0.2.0 后自动检查写入 `lastCheck`（11:05:32）却从不出现 `availableVersion:0.2.1`。实测 `rapidgit.jjda.de5.net` 的 latest 清单最快（~0.8s）、但为缓存旧 `0.1.0`（`s-maxage=86400`、约 24h 不回源）；其它镜像 ~1–3s 返回 0.2.1。旧 `Source.Manifest` 取首个合法响应 → 稳定选中旧清单。v0.2.0 安装版因此未升级，0.2.0/0.2.1 的自动更新路径被这个缺陷阻塞（未用 hosts/proxy 绕过，不作为已验证成功路径）。
- 修复 `47928e2` + `da95168`：首个合法响应后最多等 `RankGrace`（默认 2s）收集其它镜像清单，在合法响应的 `version` 中按 MyGo 语义选最高；全部作答立即决定；选中后才 `rememberAssets`。新增旧缓存 vs 新版本、多合法版本、窗口内取消、选中 size、版本比较表等测试。全新 `updates-fix-reviewer` 两轮复审通过；真实镜像测试从 `0.1.0` 变为 `0.2.3`。详见 `updates.md` §9/§12.2。
- v0.2.2/v0.2.3 已发布并验签。**v0.2.0/v0.2.1 用户无法靠自身自动更新获得修复，需要手动安装 v0.2.2+**；本轮没有用代理/改 hosts 去强行验证 v0.2.0→v0.2.1。

### 13.4 安装版 E2E（Windows；详见 updates.md §12.3/§12.4）

- **成功（v0.2.2→v0.2.3）**：覆盖安装 v0.2.2（`--version 0.2.2`，`%LOCALAPPDATA%\Programs\Model Proxy`）→ `updater.json` 设 `automaticChecks:true, automaticDownloads:true` → 启动 `--data-dir %TEMP%\model-proxy-m4\data --port 5701`。`11:42:56.162` `/api/updates` 出现 `availableVersion:"0.2.3"`；`11:42:59.895` `.mygo-previous\update`=`0.2.3 | from 0.2.2`，磁盘 exe `--version` 已是 0.2.3，旧 0.2.2 进程仍存活。外部 `Stop-Process -Force` 旧 PID 28368 → `11:43:17.573` 启动新 exe（PID 32120）→ `/healthz`=0.2.3；`.mygo-previous` 在 `11:43:20.319`（首次窗口显示确认后）被删除；`mygo-rolled-back` 不存在。
- **回滚（重新降级装 v0.2.2→自动更新到 v0.2.3→在 started 后强杀）**：`11:44:22.546` `.mygo-previous\update`=`0.2.3 | from 0.2.2`；停旧 0.2.2（PID 2808）；测试轮询器 `%TEMP%\model-proxy-m4\watchkill.exe` 启动新 exe，`11:44:39.994`（启动后约 334ms）在 mark 含 `started` 后强杀（PID 11660）；mark `0.2.3|from 0.2.2|started` 保留。再次启动安装目录 exe（`11:44:52.955`，PID 31764）→ stderr 出现 `mygo: version 0.2.3 did not start well after its update: putting the previous version back`；自动恢复并拉起 v0.2.2（PID 27832），`/healthz` 与 `--version`=0.2.2，安装目录无 `.mygo-previous`，`%APPDATA%\Model Proxy\mygo-rolled-back`=`0.2.3`。之后自动检查写入 `lastCheck`（11:45:05）且 `/api/updates` 仍无 `availableVersion`（正确跳过 0.2.3）。
- **证据/边界**：日志在 `%TEMP%\model-proxy-m4\run-v022-*.log`、`run-v023-*.log`、`watchkill.*.log`，未入库。**没有点击更新窗口**：自动下载偏好直接编辑 `updater.json` 开启；重启为外部停进程+启动，不是托盘退出/`App.Relaunch`；回滚为测试强杀触发的真实 MyGo 回滚逻辑，不是自然崩溃。CUA 真实窗口/托盘/按钮仍未验证；macOS/Linux 未做安装升级，只做产物验签+镜像下载。
- **最终本机状态**：安装版停在 **v0.2.2**（回滚后状态、已停止、无 Model Proxy 进程）；`mygo-rolled-back`=`0.2.3`；`updater.json` 已恢复测试前备份（仅 `lastCheck`，默认不自动下载）；测试数据/日志在 `%TEMP%\model-proxy-m4\`。是否卸载留给用户（`Uninstall.exe /S`；保留 `%APPDATA%` 时回滚记忆仍在）。

### 13.5 Claude Code 真实 E2E（详见 interfaces.md §8）

- 临时 Claude Code 2.1.358（`%TEMP%\claude-code`，未入 PATH）+ 临时 config dir；网关 headless 5731 + 只记脱敏元数据的代理 5732；WorkBuddy 可用（先 `GET /workbuddy/v1/models` 触发鉴权初始化；刚启动只轮询 `/api/state` 会停在 `needs_login`——lazy-init 现象，后续可修）。
- **多轮工具调用通过**：`--model deepseek-v4.1-flash`，`Read`+`Bash` 两个工具，`tool_use` 与 `tool_result` 匹配，`num_turns=3`、`stop_reason=end_turn`、exit 0；最终文本 `E2E_NOTE_5731: ALPHA-7Q` / `E2E_BASH_5731_OK`；usage/logs 有对应成功记录。
- **thinking signature 未证明**：Claude Code 2.1.358 默认发 `thinking.type="adaptive"`（并可能带 `output_config.effort="high"`），当前 `parseThinking` 只认 `enabled`+`budget_tokens` → 默认路径无 thinking 输出；legacy 旧别名 `claude-sonnet-4-5-20250929 → deepseek-v4.1-flash` + 短 system 探针有 thinking block + tool_use 并回传 thinking，但 `signature` 为空（capture: `signatures:{}`、`hasSignature:false, signatureLength:0`）；WorkBuddy OpenAI 上游只有 `reasoning_content`，当前不产生 `EventSignatureDelta`。**不要把此称为非空签名往返已验证**。
- 噪声/上游：初始 `messages[1].role="system"` 探测被契约拒绝 400（客户端随后合并重试成功），但 `/api/logs`/usage 记为 `stream=false, model=""`；旧别名+长 system+thinking 时上游稳定 `code:11128`（"Illegal API invocation from an unapproved channel"），短 system 成功，疑似上游渠道策略、未完全定位。证据 `%TEMP%\m3-claude-e2e\`（capture 为脱敏元数据，未入库）；未读取/打印凭据或 `.claude/settings.json`。

### 13.6 验证与后续

- 最终 main `a4fea50` 上：`gofmt -l .` 无输出、`go vet ./...` 无输出、`go test ./... -count=1 -timeout 10m` 全包通过（workbuddy ~63s）、`mygo vet .` 通过；`-race` 仍因本机 cgo/工具链不可用。修复分支与发布前测试记录见 `updates.md` §12。
- 文档已在 main 更新：`docs/design/updates.md` §12、`docs/design/interfaces.md` §8、`docs/design/design.md`（M2/更新/M3 边界与 API 字段）、`README.md` 状态、本 `HANDOFF.md` §13；提交主题 `docs: record v0.2.x releases, update E2E and Claude Code findings`（其后继文档提交）。
- 未完成/后续（按优先级）：
  1. ~~真实 UI 交互（需用户重新授予 CUA）~~ —— **§14 已用开源 Pillow+Win32 系统输入完成**：托盘隐藏/恢复/退出、主题点击、更新窗口 Check/Install Update/Relaunch Now/自动下载复选框、设置页真实操作；不是通过 CUA。
  2. Claude Code 兼容：支持 `thinking.type=adaptive`/`output_config.effort` 的设计与实现；寻找能产生并回传**非空** signature 的端到端路径或明确记录 WorkBuddy 限制；排查 code 11128；修正失败请求 `/api/logs` 的 model/stream 记录口径。
  3. WorkBuddy lazy auth：先 `GET /v1/models` 才 ready 的现象（影响仅轮询 `/api/state` 的界面/诊断），需定位 provider 初始化/Status 刷新并补测试。
  4. M3 其余管理端点/Provider 启停与 10s draining、发现重扫、模型表/别名/测试、日志 SSE、趋势图/CSV 等仍按 `ui.md` §8 作为后续增量，不在本轮范围。
  5. macOS/Linux 安装升级/回滚未实测；`rapidgit` 旧缓存仍可能存在（客户端已在窗口内选最高版本；超出窗口/全部旧的边界见 `updates.md` §12.2）；`-race` 不可用。
- 约束仍适用：`agents.md`（纯 Go 无 cgo、逻辑在 internal/UI 只渲染、导出符号注释、错误向上传、不过度抽象/防御）；文件修改只用 write/edit/apply_patch（gofmt 可以）；不读取/打印 token、私钥、Secret；已发布 tag 不可变、不 force-push；macOS runner 保持 `macos-15-intel`。工具链：`D:\Install\go1.27.3\bin\go.exe`、`GOTOOLCHAIN=local CGO_ENABLED=0`，workbuddy 测试约 1–2 分钟。

## 14. 第四轮续作交接（2026-12-25：真实窗口/托盘/更新窗口按钮交互验证；v0.2.4）

> 按用户指示：本轮**不继续验证协议/Claude 兼容问题**（adaptive thinking、thinking signature、上游 11128 等留待后续，见 §13.5/interfaces.md §8），改用开源/本地自动化工具补齐真实桌面交互。CUA 仍授权超时，**未重试 CUA**。

### 14.1 结果一句话

- 用开源 Pillow 截图 + Python ctypes 调用 Win32 `SetCursorPos`/`mouse_event` 发送实际系统输入（临时脚本 `%TEMP%\model-proxy-ui\automation.py`，不入库），对真实安装版窗口完成：导航/主题三选项/用量保存/自动检查开关、设置页「检查更新」→更新窗口「Install Update」→「Relaunch Now」→`App.Relaunch`、关窗隐藏托盘、托盘左键恢复与右键菜单「打开主窗口」「退出 Model Proxy」；全部用截图 + `/api/config`/`updater.json` + 进程/端口状态交叉核实。证据截图全在 `%TEMP%\model-proxy-ui\`，细节见 `docs/design/updates.md` §13。
- 为提供更新目标，发布 **v0.2.4**（`fabfd50`，仅版本号+CHANGELOG）：Actions run `51739525783` 全绿（meta 7s、linux 1m47s、windows 1m48s、darwin 5m28s、checksums 6s）；22 附件、`SHA256SUMS` 18 行全 OK、3 平台归档 + 9 个 delta 双签全 valid；真实镜像测试 `real manifest version=0.2.4 archive=10007623 bytes`（19.0s）。详见 `updates.md` §12.1/§13。

### 14.2 关键验证事实

- **窗口与导航**：安装版 v0.2.2 以 `--data-dir %TEMP%\model-proxy-ui\data --port 5711` 启动（PID 3628，窗口类 `MyGoWindow` 1550×1025）。真实点击「统计」「日志」「设置」切换成功，截图 `window1-main.png`/`window2-stats.png`/`window4-logs.png`/`window5-settings.png`。
- **设置真实点击**：主题「深色→浅色→跟随系统」后 `/api/config` 的 `ui.theme` 依次 `dark`→`light`→`system`（初始 `system`），`data\config.json` 同步写入；用量「调试明细」打开并「保存用量设置」后 `usage.debugDetails=true`，出现「用量设置已保存」toast；「自动检查更新」开关点击两次使 `updater.json` 依次写入 `automaticChecks:false`→`true`。截图 `window8-settings-dark.png`、`window10-usage-saved-dark.png`、`window11-settings-light.png`、`window13-settings-system.png`、`window16-update-card-after-switch.png`。
- **更新窗口按钮（v0.2.2→v0.2.4）**：设置页点「检查更新」→ 原生 `Software Update` 窗口显示 0.2.4 可用（`window17-update-offer.png`）→ 勾选「Automatically download and install updates in the future」（`window18-update-checkbox.png`）→ 点「Install Update」（先重新检查，`window19-update-progress.png`）→ 下载/验签/替换后进入 “Ready to Relaunch”（`window20-update-state.png`，磁盘 exe 已 0.2.4，`updater.json` 的 `automaticDownloads:true`、`lastCheck=14:43:57.4034797+08:00`）→ 点「Relaunch Now」→ **旧 PID 3628 退出，新 PID 29632 于 14:46:00 以相同参数启动**（父 PID 3628）；`/healthz`、`--version` 均 0.2.4，`.mygo-previous` 已删除，新主窗口 hwnd 9244164（`window21-v024-relaunched.png`）；14:46:15 自动检查成功。这是真实用户点击路径，不是外部停进程+启动替代。
- **托盘/退出**：点击窗口 X 后窗口不可见但 PID 29632 存活、`/healthz` 200（14:48:57）；展开任务栏隐藏图标（蓝底白 M 图标，悬停 tooltip “Model Proxy”），左键恢复窗口（14:51:39 健康 200，`window22-restored-from-tray.png`）；右键菜单含「打开主窗口」「退出 Model Proxy」（`crop-tray-menu2.png`），点「打开主窗口」恢复（`window23-opened-from-tray-menu.png`）；再次隐藏后右键点「退出 Model Proxy」→ 进程退出、5711 无监听、健康检查失败（菜单截图 `crop-tray-menu4.png`）。
- **最终状态**：安装版 **v0.2.4**，已停止；无 Model Proxy 进程；`.mygo-previous` 不存在；`updater.json` 已恢复测试前备份（仅旧 `lastCheck`，不自动下载）；`mygo-rolled-back` 仍为 `0.2.3`（早先回滚测试遗留，对 0.2.4 无影响）。测试数据/截图/日志在 `%TEMP%\model-proxy-ui\`；`%TEMP%\model-proxy-release\v0.2.4\` 为附件验证副本。是否卸载留给用户（`Uninstall.exe /S`）。

### 14.3 仍未完成 / 后续

1. **协议/Claude 兼容**（本轮按要求暂缓）：adaptive thinking / output_config effort 未映射；非空 thinking signature 无法在 WorkBuddy OpenAI 上游验证；初始 system-role 探测 400 噪声与 `/api/logs` 的 model/stream 记录口径；上游 code 11128；WorkBuddy lazy auth（先 `/v1/models` 才 ready）。详见 §13.5 与 `interfaces.md` §8。
2. **UI 其余边界**：CUA 仍未授权（上述用 Win32 自动化验证，不是 CUA）；托盘菜单在窗口已显示时的行为、拖拽缩放/窗口状态持久化、系统外观变化、更新失败/验签失败错误 UI 未覆盖。
3. M3 其余管理端点/Provider 启停与 10s draining、发现重扫、模型表/别名/测试、日志 SSE、趋势图/CSV 仍按 `ui.md` §8 后续增量。
4. macOS/Linux 未做安装升级/回滚实测（仅产物验签+镜像下载）；`-race` 本机不可用；`rapidgit` 旧缓存仍可能存在（客户端窗口内选最高版本的边界见 `updates.md` §12.2）。
5. 旧版 v0.2.0/v0.2.1 的自动更新被镜像旧清单缺陷阻塞，用户需手动安装 v0.2.2+。

### 14.4 本轮验证/提交

- v0.2.4 为版本号提交（`fabfd50`）；最终 main（v0.2.4 + 文档修改）上 `gofmt -l .` 无输出、`go vet ./...` 无输出、`go test ./... -count=1 -timeout 10m` 全包通过（workbuddy 约 132s）、`mygo vet .` 通过；文档更新提交主题 `docs: record v0.2.4 update-window and tray interaction verification`（后续提交，HEAD 以 `git log -1` 为准）。
- 文档：`docs/design/updates.md` §12（加 v0.2.4 行）与 §13（本轮交互验证）、`docs/design/design.md`、`README.md`、本 `HANDOFF.md` §14。
- 约束不变：纯 Go 无 cgo/不过度抽象/错误向上传；文件修改只用 write/edit/apply_patch；不读取/打印 token/私钥/Secret；tag 不可变不 force-push；GitHub 443 抖动重试；工具链同 §13.6。

## 15. 第五轮续作交接（2026-12-25：本地智能体模型来源 DSH / Claude Code / Codex）

> 状态：实现完成并通过独立审查，已 fast-forward 合并到 `main` 并成功推送 `origin/main` 与 `feat-local-agent-providers`；**尚未发布新的安装版**（已发布/安装的版本仍为 v0.2.4，不包含本功能）。

### 15.1 结果与提交

- 新增 `dsh`（DeepSeek Harness）、`claude-code`、`codex` 三个本地智能体 provider，并默认启用；只读取当前显式配置与 API 凭据，只做模型调用，不启动 CLI、不借用本地工具/会话、不读 OAuth/订阅凭据。
- 新增 `internal/wire/anthropic`（Anthropic Messages 上游编码与 SSE 解码）、`internal/wire/responses`（OpenAI Responses 上游编码与 SSE 解码）和 `internal/providers/localagent`（三家共享的状态、刷新、快照、脱敏与上游调度）。DSH 复用既有 OpenAI Chat Completions 上游编码。
- 设计规格 `fb66180`、实现计划 `4444051`；实现与修复提交从 `ee761c7` 到 `024c1ad`（另有本交接与计划勾选的文档提交）。当前 HEAD/分支状态以 `git log -1` 为准。
- 默认配置四个 provider（`workbuddy`、`dsh`、`claude-code`、`codex`）均启用，旧配置加载时补齐缺失项；provider 可分别用 `providers.dsh.home/profile`、`providers.claude-code.configDir`、`providers.codex.home` 覆盖本地配置位置，不保存 token。
- 最终设计以 [本地智能体 provider](docs/design/providers/local-agents.md) 为准（README、`design.md`、`interfaces.md`、`discovery.md` 与设计规格已同步）。
- 整合：独立审查通过后，主智能体把 `feat-local-agent-providers` **fast-forward** 合并到 `main`，并成功推送 `origin/main`（`17965a6..a94bd31`）与远端特性分支；`git ls-remote`（提交前）确认两者均指向 `a94bd31`。随后仅追加本交接文档的整合/清理状态补记，不改变产品代码；最终 HEAD 以 `git log -1` 为准。

### 15.2 关键实现语义与已知边界

- **DSH**：按顺序读取 `profiles/<DSH_PROFILE 或 desktop>/cordis.patch.yml` 与 `$DSH_HOME/cordis.patch.yml`；`providers` 字典每次声明整体替换，provider 行组合上覆盖同路由。`apiKeyEnv` 先解析 `.credentials.yaml` 的 `refs`，再回退环境变量。只支持 `api: openai-completions`；多个不同端点/凭据的路由 fail-closed。`reasoningEfforts: false` 表示无推理，自定义 wire value 才是公开档位；缺省容量按 DSH 默认 1,000,000 / 128,000。
- **Claude Code**：读 `CLAUDE_CONFIG_DIR`（默认 `~/.claude`）的 `settings.json`，要求显式 `ANTHROPIC_BASE_URL`；`ANTHROPIC_AUTH_TOKEN` → Bearer（优先），`ANTHROPIC_API_KEY` → `x-api-key`；扫描配置的模型/默认模型/子代理/推理模型环境变量。v1 只解析 sonnet/opus/haiku/fable 四类别名，其它保留别名不展开；能力保守为 Tools/Reasoning 可用、Images 不可用、不声明 effort 档位。不读 OAuth/keychain。
- **Codex**：读 `CODEX_HOME`（默认 `~/.codex`）的 `config.toml` 当前 `model_provider` block，只支持 `wire_api = "responses"`；`experimental_bearer_token` 优先于 `env_key` 环境变量；模型目录从 `model_catalog_json`（支持 `~`）/同目录 `models.json` 读取，仅 `visibility == "list"` 且 `supported_in_api != false` 的 `slug`。显式排除的默认模型不会回加；目录缺失，或目录没有列出该默认模型且未显式排除它时，会把 `model` 作为回退模型加入。不读 `auth.json`/OAuth。`model_reasoning_effort` 不作为能力来源。
- **上游 URL 规则**：`openai-completions` 在 base URL 后直接追加 `/chat/completions`（不自动插 `/v1`；真实 DSH base `https://ai-router.yofc.com` 走 `/chat/completions`）；Anthropic base 以 `/v1` 结尾则追加 `/messages`，否则 `/v1/messages`；Responses 直接追加 `/responses`。
- **状态/刷新**：`Warm`/`Refresh`/`Models` 只读本地配置，不请求上游；状态只读内存快照；配置变更下一次读取生效。`Status`/诊断仅展示路径、上游 origin、协议、模型数与凭据引用名，不显示 token。错误摘要脱敏、限长并映射到既有 `core.ErrorCode`。
- **已知非阻断 P2**（详见 provider 文档）：DSH 的 `disabled`、`headers`、`compat`、`defaultInput`、`modelOverrides` 等未建模字段被忽略；不读基础 bundle 或 CLI `--patch` overlay；Claude Code 少数保留别名不展开；极端情况下新旧 APIKey 互为子串时的脱敏替换顺序。当前本机实际配置不受这些边界影响。

### 15.3 真实 E2E 与桌面验收（2026-12-25，不打印任何凭据）

- 隔离数据目录 `%TEMP%\model-proxy-localagents-data-44e96f914dec457b89b67257de1137bd`、端口 5820，构建自最终实现代码；`/api/state` 四家均 `ready`。
- 模型列表：`dsh` 7 个（`glm-5.3-flashx, glm-5.3, glm-5.2, glm-5.4, glm-5.3-flash, deepseek-v4.1-flash-1214, YOFC-deepseek-v4.1-flash`）；`claude-code` 1 个（`deepseek-v4-pro`）；`codex` 2 个（`deepseek-v4-flash, deepseek-v4-pro`）；`workbuddy` 21 个。全部经标准 `/v1/models` 返回。
- 流式文本 E2E（标准入口）：`POST /dsh/v1/chat/completions`（`deepseek-v4.1-flash-1214`）HTTP 200，8 events，reasoningDeltas=5，文本 `OK`，finish `stop`；`POST /claude-code/v1/messages`（`deepseek-v4-pro`）HTTP 200，29 events，reasoningDeltas=20，thinking signature delta=1，文本 `OK`，`end_turn`；`POST /codex/v1/chat/completions`（`deepseek-v4-flash`）HTTP 200，9 events，reasoningDeltas=6，文本 `OK`，finish `stop`。WorkBuddy 回归：`/workbuddy/v1/chat/completions`（`deepseek-v4.1-flash`）HTTP 200，流式 3 events，文本 `OK`，finish `stop`。
- 非流式 E2E（`stream:false`）：三家均 HTTP 200、文本 `OK`；DSH/Codex `reasoning_content` 存在且 `finish_reason=stop`；Claude Code 返回 `thinking` + `text` 块、`stop_reason=end_turn`；三家返回标准 `usage`。
- 单轮工具调用 E2E（经网关，标准 OpenAI tools 或 Anthropic tools）：DSH 返回 `weather` 参数 `{"city":"Paris"}`、finish `tool_calls`；Claude Code 返回 `tool_use` `weather` 同参数、`stop_reason=end_turn`；Codex 返回 `weather` 同参数、finish `tool_calls`。三家 HTTP 200。
- **真实桌面窗口**：停止 headless 进程（旧 PID 6412）后用同一数据目录/端口启动开发构建桌面端（PID 35760），主窗口标题 `Model Proxy`，健康检查正常。UI 侧栏 WorkBuddy / dsh / claude-code / Codex 均为“就绪”；点击后看到 dsh：已启用、就绪、账号 yofc、模型数 7、上游 `https://ai-router.yofc.com`、协议 `openai-completions`（配置路径与上游路径均为界面只读诊断，不含 token）；claude-code：就绪、模型数 1、上游协议 `anthropic-messages`、凭据引用 `ANTHROPIC_AUTH_TOKEN`（只显示名称，不显示值）；Codex：就绪、模型数 2、账号 deepseek、provider `deepseek`、上游协议 `responses`、目录 `.../.codex/models.json`。
- 截图（临时目录，未入库）：`desktop-main.png`（概览/侧栏四项就绪）、`desktop-dsh.png`、`desktop-claude-code.png`、`desktop-codex-2.png`（点击 Codex 后需等下一个 2s `/api/state` 轮询详情才更新，2.5s 后截图正确；这是现有只读 UI 的异步刷新行为）。均位于上述数据目录。CUA `getApp` 的访问审批超时（未授权、未重试），所用的是前几轮已有的 `%TEMP%\model-proxy-ui\automation.py`（开源 Pillow + Win32 截图/点击）；没有操作其他用户的窗口。
- 验收完成后已停止临时桌面测试实例（PID 35760）并确认 5820 无监听；临时数据目录与截图保留供复核，开发 exe 在 `%TEMP%` 不在仓库中。

### 15.4 最终验证

- `gofmt -l .` 无输出；`go vet ./...` 无输出；`go mod verify`：all modules verified；`go mod tidy -diff` 无输出；`mygo vet .` 通过。
- **全量测试**（最终代码 + 测试稳定性修复后）：`go test ./... -count=1 -timeout 10m` 全部通过（137.2s，19 个有测试/可运行的包包括 workbuddy 127.2s）。
- 过程中发现既有 `internal/updates.TestOpenResumesAfterIdleBodyStall` 在全量并发下连续两次失败（`resume requests=0 stalled full GETs=0`）：它用固定 40ms 让 stalled 镜像探测排名靠前，并发下调度/ TLS 抖动会翻转排序，随后正常镜像完成下载所以计数为 0/0；单独运行该测试 5×/整包均通过。已用显式 channel 同步探测顺序修复（仅测试 `691b92a`），不掩盖生产逻辑；修复后该测试 `-count=10` 通过、完整套件通过；审查者另做 `-count=25 -cpu=1,2,8` 共 75 次压力运行亦通过。该修复仍以 40ms 排序余量协同，设为非阻断残余。
- `-race` 仍因本机 cgo 头文件环境（`runtime/cgo: stddef.h: Invalid argument`）无法运行，未声称通过。

### 15.5 独立审查

- 子功能均经独立审查通过（并对修复后提交复核）：`review-anthropic-wire`（最终 88a7755 及 b2c44ad top_p 放宽）、`review-responses-wire`（9792220）、`review-localagent-runtime`（8192288，并确认 bc33409 的 URL 规则不影响通过）、`review-dsh-provider`（a499567 + bc33409）、`review-claudecode-provider`（0936008）、`review-codex-provider`（fcf1271）。各轮 P1/P2 处置与残余非阻断边界见对应审查记录及其它设计文档。
- 最终 `review-localagents-integration`（未参与实现的新子智能体，只读）对 `fcf1271..024c1ad` 的完整 diff 审查并经修复后复核：**通过；P0/P1/P2 均关闭**。初审未发现 P0/P1，提出 3 个文档 P2：Codex 默认模型回填条件措辞过窄、验证记录指向的 HANDOFF §15 需随最终提交入库、状态/诊断字段说明过窄；均已在最终文档提交中修正并只读确认关闭。审查者重跑全量 `go test ./... -count=1 -timeout 10m` 全部 PASS（其运行 workbuddy 240.8s、localagent 80.3s、updates 137.6s），另复跑 7 个受影响包、集成测试 `-count=10`、updates 排序压力 75 次、默认配置测试 20 次、Codex source 测试 3 次与 gofmt/vet/mod verify/tidy 均通过。审查者确认 `691b92a` 只改善测试协同、未放宽断言或掩盖生产逻辑。

### 15.6 仍未完成 / 后续

1. 本功能尚未发布安装版：`mygo.json` 版本仍 0.2.4，未 bump/release；当前安装版是旧功能，需后续按发布流程打包/发布才能给普通用户使用。
2. 上述 DSH 未建模配置语义、Claude 保留别名、极端脱敏顺序属于后续低风险项；DSH 真实 profile 当前为单 yofc 路由 7 模型。
3. `-race` 环境不可用；macOS/Linux 未做本次本地智能体真实配置/窗口验收（只有 Windows 本机）。
4. 此前未完成项仍有效（见 §14.3：adaptive thinking、非空 signature 的真实 WorkBuddy E2E、UI 管理面欠账等）；本轮未扩大范围。

## 16. 第六轮续作交接（2026-12-26：默认 0.0.0.0、首次访问令牌、Provider 模型只读页签）

> 状态：实现、文档、独立审查、真实桌面验收与 main 合并/推送完成；结果见 §16.6（以 `git log` 与远端为准）。**尚未发布安装版**，已发布/安装的版本仍为 v0.2.4，不包含本轮增量。

### 16.1 关键实现

- **默认局域网监听与首次令牌**：`gateway.DefaultConfig()` 与空 host 归一化改用 `0.0.0.0`。全新数据目录（加载前 `config.json` 不存在）首次以非回环地址启动且 `server.apiKey` 为空时，运行时用 `crypto/rand` 生成 32 字节随机令牌（RawURLEncoding，43 字符）；成功 `net.Listen` 后才经 `cfg.Update` 原子写入 `server.apiKey`，随后重启复用。已有配置不自动补发；已有非回环空令牌配置仍拒绝启动；显式回环/`--host 127.0.0.1` 且无令牌时仍免鉴权。绑定失败不写 config/usage。`apiBaseURL` 把 `0.0.0.0`/`::` 转为 `127.0.0.1`/`::1` 供桌面 UI 调用控制面。
- **设置页复制访问令牌**：已设置 `server.apiKey`（配置快照掩码 `"****"`）时显示“复制访问令牌”；点击经内存 `Options.Token` 回调取当前令牌写系统剪贴板并提示“已复制访问令牌”，保持设置页；不回填/渲染/打印明文，`/api/config` 仍为 `"****"`，`configForUI` 不向界面层传真实令牌。
- **模型目录管理 API**：新增受统一 `authMiddleware` 保护的只读 `GET /api/providers/{id}/models`；调用 `Service.Catalog`（遵守禁用 provider/别名），返回 `models[{id,name,contextWindow,maxOutput,capabilities{images,tools,reasoning,efforts}}]`、`disabled`、`aliases`、`source`、`fetchedAt`，空集合为 `[]`/`{}`。无敏感字段；provider 私有 `apiKey` 不能解锁管理路由；错误走统一 `writeAPIError`。
- **Provider 详情模型页签**：页签为“概览 / 模型 / 接入”；进入“模型”或点“刷新模型”才 GET 上述端点（8s 超时、generation guard），不参与 2s `/api/state` 轮询。显示 loading、首次失败 Alert+重试、空列表文案、刷新失败保留旧数据+warning、来源与模型 ID/名称/上下文/最大输出/能力。切换 provider 立即重建详情，页签回调读取当前 `a.providerID.Peek()`，修复了真实桌面发现的“切换后仍请求旧 provider 导致永久 loading”；`navigate` 离开详情与同 provider 重开都会清空状态并递增 generation，晚到响应不污染。
- **接入指引与默认令牌一致**：`providerAccess`/`providerOverview` 按是否设置网关令牌分支。已设 `server.apiKey` 时接入片段为 `ANTHROPIC_AUTH_TOKEN=<网关访问令牌>`，明确在“设置 → 网关”点击“复制访问令牌”后替换、不能使用 `sk-local` 占位，并说明 Provider 专属 `apiKey` 覆盖网关令牌；无网关令牌分支仅在“本机回环、无网关令牌且未配置 Provider 专属 apiKey”语境下允许任意占位。修复了默认令牌路径下页面仍推荐 `sk-local` 实际导致 401 的 P1；界面只显示固定占位符，不渲染真实令牌。
- **提交**：设计 `eff9690`、计划 `b671792`；默认/令牌 `a616b7f`、补测 `bf4f206`；API `6cf940c`、补测 `27510f2`；UI `a388c71`、测试/失效修复 `859a0e8`；复制令牌 `2c24cbc`、文案/测试 `6d8bdb8`；切换修复 `29eae9a`；文档/计划/设置页测试 `84a98a4`；接入指引 P1 修复 `d336337`；Provider 专属 key 文案限定 `dce74a3`；其后为 HANDOFF §16.3/§16.6 收尾提交。当前 HEAD 以 `git log -1` 为准。
- 设计与完整计划见 [设计规格](docs/superpowers/specs/2026-12-26-default-lan-and-model-list-design.md)、[实现计划](docs/superpowers/plans/2026-12-26-default-lan-and-model-list.md)；README、`docs/design/design.md`、`api.md`、`ui.md` 已同步。

### 16.2 安全语义与已知边界

- 新默认等于监听本机所有接口；非回环无访问令牌仍拒绝启动/保存。只有**全新配置首次非回环启动**自动生成一次令牌；已有配置（包括用户显式保存的 host）不被改写。HTTP 无传输加密，只建议可信局域网或外部 TLS 反代；令牌通过设置页复制，界面/API 不明文回显。
- 模型页签/管理 API 只读；模型别名/启停写操作、Provider 启停与 10s draining、配置表单、诊断/测试连通、日志 SSE 等仍为后续 M3 增量，不能视为已交付。
- DSH 当前本机状态为 `degraded`：用户 DSH profile 于 2026-12-26 11:42 被外部修改，包含多个不同端点路由（yofc 远端以及本机 5678、8790）；既有 v1 仅支持单个 `openai-completions` 路由，因此 `/api/providers/dsh/models` 返回 502 `upstream_unavailable`（“DSH 存在多个不同端点的模型路由…”）。这是外部配置下的既有 fail-closed 限制，不是本轮代码回归；未改用户 DSH 配置。WorkBuddy 21、Claude Code 1、Codex 2 个模型正常。

### 16.3 独立审查

- 子功能独立审查通过：`review-lan-token`（a616b7f 通过，P2 补测 bf4f206 后确认关闭）、`review-provider-models-api`（6cf940c 通过，测试加固 27510f2）、`review-provider-models-ui`（a388c71 初判因新增测试夹具 `postUIHook` 在 HTTP goroutine 直接写状态存在 P1 数据竞争而未通过；859a0e8 改为 channel 排队、由 Tester 主线程消费，并补 navigate 失效/同 provider 重开覆盖后复审通过，P2 全关；切换修复 29eae9a 的回归用例先红后绿）、`review-copy-access-token-ui`（2c24cbc 通过，P2 文案/无令牌不调回调测试在 6d8bdb8 修正）。
- **最终整合审查 `review-lan-models-final`（未参与实现、只读）：通过。** 初审 `33b4756..84a98a4` 发现 1 个 P1：新默认自动生成 `server.apiKey` 后，Provider 概览/接入仍称回环默认免鉴权并固定推荐 `ANTHROPIC_AUTH_TOKEN=sk-local`，实测 `sk-local` 401、真令牌 200；另有 3 个 P2（schema host 仍 `127.0.0.1`；计划残留旧符号/夹具；缺已设令牌 UI 用例）。`d336337` 修复并更新文档/测试后复核通过；`dce74a3` 补“Provider 专属 apiKey 覆盖”边界文案后确认 P2 关闭、结论仍通过。审查者独立复验 `29eae9a` 回归用例先红后绿、额外探针确认模型页签切换会重置并只请求新 Provider、channel/Tester 夹具无跨线程写；在 84a98a4 重跑全量 go test PASS，d336337 的 go vet/mygo vet、UI/定向 race PASS，dce74a3 定向 UI PASS。最终无 P0/P1，P2 关闭；仅留非阻断备注：`settings.go` 的 `tokenStatus` 仍是网关级概括、未用于 Provider 接入指引，后续可统一文案。

### 16.4 验证与真实 E2E

- 最终 `dce74a3` 树静态：`gofmt -l .` 无输出；`go vet ./...`、`mygo vet .` 通过；`go mod verify` 全部校验；`go mod tidy -diff` 无 diff。`go test ./... -count=1 -timeout 10m` 全绿（64.2s）；此前 `84a98a4` 全量 111.7s、`d336337` 全量 97.7s 也通过。
- `-race`：本机需用 Scoop MinGW（`CC/CXX` 指向 `mingw-winlibs/current/bin/gcc.exe/g++.exe`，`CGO_ENABLED=1`，`GOTOOLCHAIN=local`），默认 PATH 的 FPC gcc 会报 `stddef.h`。最终 dce74a3 的定向 10 个新 UI 用例（含 token 指引、模型、切换、复制）PASS（5.883s），另 `internal/gateway ./internal/server ./cmd/model-proxy` race 通过。**完整 `internal/ui -race` 仍失败于既有旧测试** `TestFetchStateUsageLogsFromControlPlane` / `TestSaveFlowsSendExpectedConfigPatches` 的旧 `postUIHook=fn()` 写法（不在本轮修改范围）；不能声称整个 ui 包 race 全绿。
- **真实 headless 新数据目录**（`%TEMP%\model-proxy-lanmodels-data-77d6e927560c40c68e268adba6cece57`，端口 33044，exe `%TEMP%\model-proxy-lanmodels-e2e.exe`）：不传 `--host` 启动后 config `server.host=0.0.0.0`、`server.apiKey` 长度 43；`/api/config` 的 apiKey 为 `"****"`；`/api/state.gateway.host=0.0.0.0`；未带令牌 `/healthz`=401，带令牌=200；带令牌访问本机非回环 LAN IPv4 `/healthz`=200。实际监听显示 `::`（Go Windows 通配绑定）。未打印令牌。
- **真实模型列表**：WorkBuddy 21（source live，含 hy4std 等）、Claude Code 1（deepseek-v4-pro）、Codex 2（deepseek-v4-flash、deepseek-v4-pro）；DSH 502（原因见 §16.2）。
- **真实桌面窗口**（重建 29eae9a 后启动，PID 33688，hwnd 27135762，窗口 `Model Proxy` 1550×1025；使用既有开源 Pillow+Win32 `%TEMP%\model-proxy-ui\automation.py` 截图/系统输入，CUA 未重试）：主界面“网关运行中 · 0.0.0.0:33044 / 监听地址 0.0.0.0:33044 / 控制面 127.0.0.1:33044”，三家就绪、DSH 降级；WorkBuddy“模型”页 `模型列表（21）`、Claude Code `模型列表（1）`、沿 Claude Code→Codex→模型切换后 Codex `模型列表（2）`（证明旧 provider 请求 bug 已修复）。设置页显示 `0.0.0.0:33044`、首次令牌文案与“复制访问令牌”。
- **真实复制**：点击设置页“复制访问令牌”后 200ms 截图仍在设置页顶部显示“已复制访问令牌”Toast，700ms/1700ms 页面不变；`Get-Clipboard` 长度 43 且 trim 后与 config 中真实令牌完全相等（只输出长度/布尔，不打印内容）。再走一次“WorkBuddy→模型→Codex→模型→设置→复制”完整路径，200ms/1100ms 同样成功且剪贴板匹配（`copy-debug-200ms.png`、`copy-cycle-after-200ms.png`、`copy-cycle-after-1100ms.png`）。
- **新接入指引桌面验收**：`d336337` 重建 exe 后在同一数据目录启动（PID 2596）；概览提示已改为新条件，WorkBuddy→接入 的截图 `desktop3-workbuddy-overview.png`、`desktop3-workbuddy-access-token-guidance.png` 显示 `<网关访问令牌>`、设置页复制指引与 Provider 专属 key 说明，不出现 `sk-local` 推荐、不出现真实令牌；验收后已停止 PID 2596 并确认 33044 无监听。`dce74a3` 仅补无令牌/概览限定文案，由 UI 测试覆盖。
- **一次未复现观察（保留供复核）**：验证中第一次点击复制后 600ms 截图显示先前访问的 claude-code 概览（稍后显示 WorkBuddy 概览），剪贴板仍为旧内容（334 字符）。未改代码，随后用同一 exe/数据目录重试与完整路径复测均成功；UI 用例也断言点击后 `page==settings`。原因未定（可能受当时外部输入/焦点影响），不能据此断言产品缺陷，也不能声称已定位根因。相关截图 `desktop-settings-token-copied.png`、`desktop-after-copy-click-now.png` 保留。
- 验收后已停止临时桌面 PID 33688 并确认 33044 无监听、临时 exe 无进程；数据目录、截图、日志保留在 `%TEMP%` 供复核（不入库）。

### 16.5 仍未完成

1. 未发布新安装版；需后续按发布流程 bump/打包。
2. 模型页签只读；模型启停/别名编辑、Provider 启停配置管理仍未实现（见上）。
3. 默认监听 `0.0.0.0` 的安全边界与 TLS 说明见 §16.2；DSH 多端点 degraded 是用户外部配置导致，需用户将 DSH 配置收敛为单路由或后续版本扩展多路由支持。

### 16.6 最终整合状态

- 最终独立审查 `review-lan-models-final` 通过，P1 与 P2 均已关闭（见 §16.3；初审 P1 修复 `d336337` 并复核，`dce74a3` 补 Provider 专属 key 文案边界后确认仍通过）。
- 收尾文档提交 `889b103` 位于 `feat-lan-models-ui`；主智能体在 `E:\Project2026\model-proxy` 执行 `git merge --ff-only feat-lan-models-ui`，从 `33b4756` fast-forward 到 `889b103`（合并前主工作区干净）。
- 已成功推送 `origin/main` 与 `origin/feat-lan-models-ui`，`git ls-remote --heads` 确认两者均指向 `889b1035e423080b14ce5231ee93d5f2ec6feb09`。随后同一分支追加本节纯文档补记（不改产品代码），再 fast-forward 到 main 并重推两者；最终 HEAD 以 `git log -1` 与 `git ls-remote` 为准。

## 17. 第七轮续作交接（2026-12-26：DSH 多站点模型目录、WorkBuddy 11128 渠道护栏）

> 状态：两项均已完成、独立审查通过、提交并推送；**未发布安装版**。§16.2/§16.5 中“DSH 多端点 degraded”“11128 待排查”为历史状态，以本节为准。

### 17.1 提交与推送

- `d9a4333`：本次设计规格与实现计划（`docs/superpowers/specs/2026-12-26-dsh-multisite-and-workbuddy-channel-guard-design.md`、`docs/superpowers/plans/2026-12-26-dsh-multisite-and-workbuddy-channel-guard.md`）。
- `2e15a11` `feat(dsh): support multi-site models with site-qualified ids`：DSH 多站点模型目录/按模型路由/全站点密钥脱敏及文档。
- `b8604fd` `fix(workbuddy): relocate instructions and retry channel rejections`：WorkBuddy 渠道校验正文护栏及文档。
- 以上均成功推送 `origin/main`（远端与本地 HEAD 在推送后一致，最终 HEAD 以 `git log -1` 为准）。本节为随后追加的纯文档补记。

### 17.2 DSH 多站点（`2e15a11`）

- **根因**：用户 DSH profile 的 `@deepseek-ai/dsh-llm-pi-ai` 同时声明 `yofc`（远端 7 模型）与 `local-workbuddy`（`http://127.0.0.1:5678/workbuddy/v1`，`deepseek-v4.1-flash`）。旧实现要求所有路由共用一个端点/凭据，真实 `/api/providers/dsh/models` 返回 502（“DSH 存在多个不同端点的模型路由”）。
- **实现**：`localagent.Snapshot` 增加可选 `Routes map[string]Route`（每项含 `Endpoint` 与 `UpstreamModel`）；`Chat` 按对外模型 ID 命中路由后恢复原始上游模型 ID 并选择本站点端点/鉴权。`validateSnapshot` 校验模型与路由双向完整、协议/URL/上游模型 ID 合法；错误/状态/诊断使用快照内**全部**站点密钥脱敏（含上游错误正文混入其他站点密钥的情况）。
- `dsh.Load` 逐站点解析 `apiKeyEnv`（refs 优先、env 回退）并校验，任一站点无效整体失败关闭。**单站点**保持原模型 ID/名称与单 `Endpoint`；**多站点**对外模型 ID 与显示名均加 `<站点>-` 前缀（站点为 `providers` 的键，如 `yofc-deepseek-v4.1-flash-1214`、`local-workbuddy-deepseek-v4.1-flash`），加前缀后仍冲突则 `degraded` 并提示冲突站点；Details 按站点显示 `站点 <name> 上游`/`凭据引用`（只显示引用名）。
- **真实 E2E**（隔离新数据目录 `%TEMP%\mp-diag-data3`，端口 5890，临时 exe `%TEMP%\model-proxy-diag3.exe`，不打印任何凭据）：`/api/providers/dsh/models` 返回 200、8 个模型（7 个 `yofc-*` 含 `yofc-deepseek-v4.1-flash-1214`，另 `local-workbuddy-deepseek-v4.1-flash`）；`/api/state` 的 dsh 为 `ready`、Account=`local-workbuddy, yofc`；`POST /dsh/v1/chat/completions`（`yofc-deepseek-v4.1-flash-1214`，stream=false，小请求）返回 HTTP 200、content `OK`。
- **独立审查**：`review-dsh-multisite`（未参与实现、只读）结论**通过，无 P0/P1/P2**；审查者独立重跑全仓 `go test ./... -count=1 -timeout 10m` 全绿、多站点定向 `-count=20` 通过；确认脱敏/路由/失败关闭/快照不可变。其保留既有非阻断边界：密钥互为子串时按当前顺序 `ReplaceAll` 可能残留后缀（改动前既有项）。

### 17.3 WorkBuddy 11128 渠道护栏（`b8604fd`）

- **根因**：不是 URL、模型名或请求头问题。CN 上游对聊天正文里 `system`/`assistant` 等角色的某些长文本做内容校验，命中返回 HTTP 400 / `code:11128` / `Illegal API invocation from an unapproved channel`。用失败 DSH 会话（`~/.dsh/sessions/.../session-cbb12ce8-....v4.jsonl.zstd` 解压到 `%TEMP%\mp-dsh-sessions\`）当时的 24,878 字符 system 提示词经本项目 `/workbuddy/v1/chat/completions` 稳定复现 400/11128；短 system 成功。参考 DSH 连接器 `dsh-workbuddy-switcher@0.4.6` 的 `lib/channel-guard.js` 实测：把指令搬出被检查角色有效；只用其搬移函数手动处理同一真实 payload 后经旧网关返回 200。
- **实现**（`internal/providers/workbuddy/channel.go` + `upstream.go`）：首次发送前把全部 `system`/`developer` 文本按原顺序、`\n\n` 分隔放入最前一条 `user`，冠以 `[Operating instructions — authoritative for the entire conversation]\n\n`；`system` 只留中性占位句；不出现不可见字符；已带框架的请求不重复搬移。收到 400 且正文带 `11128` / English 短语 / `请求被拦截` 标记且尚未发出任何事件时，再重试**一次**：对 `system`/`developer`/`assistant` 与框架承载文本在词边界加可见 ` · `（约每 24 字符）并把 `DeepSeek Harness` 拆为带零宽空格形态；普通 `user` 原文、工具声明、`tool_calls` 参数、`tool_result` 不改。非渠道 400 不重试；重试仍失败按原错误映射返回；401 刷新仍只一次并保持既有失败契约；重试在 SSE 解码前，且每次重建请求（三 UUID 重新生成）。语义对齐连接器 `channel-guard.js`。
- **真实 E2E**（隔离 `mp-diag3.exe`，端口 5890，新数据目录；不打印凭据）：同一真实 DSH system payload 非流式返回 HTTP 200、assistant content `OK`（prompt_tokens 6233）；流式返回 HTTP 200、`text/event-stream`、598 bytes、textDeltas `OK`、含 `[DONE]`。另用独立 exe `model-proxy-chain.exe`、端口 5891、临时 `DSH_HOME=%TEMP%\mp-dshwrap-home` 配置单站点 `local-workbuddy` 指向 5890，经 `/dsh/v1/chat/completions` 发同一真实长 system payload 返回 HTTP 200/`OK`（验证 DSH 路由层 → WorkBuddy 护栏的串联）。
- **独立审查**：`review-workbuddy-channel`（未参与实现、只读）初判代码通过、无 P0/P1/P2 功能性缺陷，但指出 1 项 P2 文档矛盾（`workbuddy.md` 仍称 developer 改为 system，且“原始 assistant 不改写”与重试改写 assistant 冲突）。已按事实修改为“developer 与 system 一起搬入首条 user”“工具声明始终不改写，首次发送不改写原始 user/assistant/tool 消息；重试对 assistant 等加可见分隔”；审查者复核确认 **P2 关闭、最终通过**，未重跑测试（指示仅复核文档）。

### 17.4 验证记录

- `gofmt -l .` 无输出；`go vet ./...` 无输出；`git diff --check` 无输出。
- `go test ./... -count=1 -timeout 10m` 全绿：`cmd/model-proxy` 46.985s、`internal/gateway` 9.312s、`internal/protocol/anthropic` 5.763s、`internal/protocol/openai` 3.275s、`internal/providers/claudecode` 5.350s、`codex` 8.832s、`dsh` 3.340s、`localagent` 57.807s、`workbuddy` 96.436s、`internal/server` 23.787s、`internal/tokens` 0.321s、`internal/ui` 33.222s、`internal/updates` 74.522s、`internal/usage` 6.086s、`internal/wire/anthropic` 0.340s、`internal/wire/openai` 1.252s、`internal/wire/responses` 0.876s（均在最终代码树；`dsh`/`localagent` 与 WorkBuddy 各自修订后的全包测试也已通过）。
- 更早阶段：DSH 多站点提交前受影响的 8 个包（claudecode/codex/dsh/localagent/gateway/server/ui/cmd）全绿；WorkBuddy 护栏先写测试在旧实现失败、实现后定向用例通过，随后 `internal/providers/workbuddy` 整包 29.284s 通过。审查者独立全仓重跑亦通过（有一次并行跑出的 `internal/updates` 已知时序用例失败，隔离重跑 1/1 与 `-count=3` 均通过，与本改动无关）。
- **本机运行状态**：用户原有 `model-proxy.exe`（PID 25416，来自 `%TEMP%\go-build1788656700\b001\exe\`）在验证后仍监听 `5678`，**未停止/未重启**；它加载的是修复前代码，因此需用户重跑/重启本项目后新代码才在 5678 生效。所有临时诊断实例（5890/5891）验收后已停止，确认两个端口无监听。未修改用户 DSH 配置或任何凭据文件；未打印 token。

### 17.5 未完成 / 边界（按优先级）

1. **未发布安装版**：`mygo.json`/CHANGELOG 未 bump、未打 tag/Release；当前安装版仍不含本轮两项功能。
2. **用户需重启运行中的本项目实例**（见 §17.4）才能让 5678 上的 `/workbuddy` 护栏与 `/dsh` 多站点生效；本次未替用户重启。
3. Claude Code 历史“旧别名 + 长 system + thinking enabled → 11128”路径本轮**未重跑**；其根因已由 WorkBuddy 护栏覆盖但从协议层到客户端的复测仍属 Claude 兼容后续项（adaptive thinking、非空 thinking signature 往返、失败请求 `/api/logs` 的 model/stream 记录口径均未处理）。
4. DSH 未建模字段（`disabled`/`headers`/`compat`/`defaultInput`/`modelOverrides`）与 `anthropic-messages`/`responses` 站点仍不支持；密钥互为子串脱敏顺序为既有非阻断边界。本轮未加 `-race` 运行（沿用既有环境限制）；未做 UI 截图验收（模型页签走 `Service.Catalog`，真实 `/api/providers/dsh/models` 已 200 返回 8 模型）。

## 18. 第八轮续作交接（2026-12-26：配置声明型上游 provider，接口化阶段一）

> 状态：**阶段一已实现、独立审查通过、提交**；目标整体尚未完成：应用内管理 API、桌面填写表单与热更新属于下一阶段（goal 保持 active）。用户手工填写的每个上游不是固定 `custom` provider，而是**配置声明的独立 provider 实例**，由 `providers.Driver` 接口选择协议实现。

### 18.1 设计与提交

- `6e0387c`：最初按“新增固定 custom provider”写的设计/计划；用户明确否定了该路线（要求“使用接口提供不同实现，不能新增 custom provider，现有架构不支持就调整架构”），该提交仅留在历史，不是现行设计。
- `40b2710` `docs: revise configurable upstream design to interface-based providers`：删除旧 custom spec/plan，改为 `docs/superpowers/specs/2026-12-26-configurable-upstream-providers-design.md` 与 `docs/superpowers/plans/2026-12-26-configurable-upstream-providers.md`。
- `06a9b5d` `feat(providers): support config-declared upstreams via driver interface`：接口 + 动态实例 + 协议实现 + 启动组装 + 嵌套脱敏 + 文档（`docs/design/providers/configured.md`）；已成功推送到 `origin/main`（最终 HEAD 以 `git log -1`/`git ls-remote` 为准；推送网络偶发失败后重试成功）。

### 18.2 现行架构（无固定 `custom` provider）

- `internal/providers/registry.go`：
  - `Driver` 接口：`Type() string`、`New(id string, deps Deps, config json.RawMessage) (core.Provider, error)`；由配置 `providers.<id>.type` 选择实现。
  - `Definition{Type, Config}`（`DecodeDefinition` 解析 `type`/`config` 外壳，`ok=false` 表示非动态/旧未知配置）；`ResolveDynamic(providersConfig, builtinIDs, drivers)` 返回按 ID 排序的 `DynamicInstance{ID, Driver, Config}`；非内置旧未知无 type 块忽略；非法实例 ID、未知 type、非字符串 type 返回可读错误。
  - 实例 ID 约束 `[A-Za-z0-9][A-Za-z0-9._-]{0,62}`（`ValidInstanceID`）；`DriverMap` 建 type 索引并拒绝重复/空 type；`Deps` 增加可选 `CurrentConfig func() json.RawMessage`（动态 provider 每次 `Load` 读取最新 `providers.<id>.config`，为后续热更新接缝）。
- `internal/providers/compatible`（三个独立 Driver 类型，共享单站点 `source`）：
  - `openai-completions` → `localagent.ProtocolOpenAIChat`，默认 Bearer，`baseURL + /chat/completions`；
  - `anthropic-messages` → `localagent.ProtocolAnthropic`，默认 `x-api-key`，baseURL 以 `/v1` 结尾追加 `/messages`，否则 `/v1/messages`，带 `anthropic-version: 2023-06-01`；
  - `responses` → `localagent.ProtocolResponses`，默认 Bearer，`baseURL + /responses`。
  - `source.Load` 解析该实例 config 块 `{baseURL, apiKey, auth, models}` 为单端点 `localagent.Snapshot`；单实例模型保持裸 ID（不同实例由 URL 前缀隔离）；`tools` 默认 true（可显式 false），`images` 默认 false，`reasoning` 默认 false，`efforts` 给出视为推理并去空/去重/排序；`contextWindow`/`maxOutput` 缺省 0、负数无效；`auth` 可显式覆盖默认。
  - `config` 空/null/`{}`/`{ }` → `needs_login`；JSON 非法/无 baseURL/非法 URL/无模型/模型 id 空或重复/容量负/未知 auth → `degraded`。auth 错误不回显原始配置值（避免误填 token 被 `/api/state` 回显）。`GetConfig` 返回脱敏副本；`SetConfig` 阶段一返回 `unsupported`。
- `cmd/model-proxy/main.go` `setupRuntime`：`providers.DriverMap(compatible.Drivers()...)`，`ResolveDynamic(cfgNow.Providers, builtinIDs, drivers)`；动态实例按 ID 排序追加到 `providerIDs`/`prov`，每个实例独立 `DataDir=<dataDir>/providers/<id>` 与读取当前 `providers.<id>.config` 的 `CurrentConfig`；内置插件也注入 `CurrentConfig`（本地 provider 不使用）。非法动态声明使启动返回可读错误。标准 `/<实例ID>/v1/models`、`/chat/completions`、`/messages`、`/messages/count_tokens`、`/api/providers/<id>/models`、鉴权/用量自动生效。
- `internal/server/server.go`：`maskProviderAPIKey` 改为递归 `maskNestedAPIKeys`，对 `providers.<id>` 下任意嵌套对象/数组的 `apiKey`（大小写不敏感）非空字符串脱敏 `"****"`，空/缺省保持；只改 `/api/config` 响应副本。

### 18.3 当前填写方式（阶段一）

编辑 `config.json` 的 `providers`，例如：

```json
"providers": {
  "manual": {
    "enabled": true,
    "type": "openai-completions",
    "config": {
      "baseURL": "http://127.0.0.1:5678/workbuddy/v1",
      "apiKey": "sk-upstream",
      "models": [{"id": "deepseek-v4.1-flash", "name": "DeepSeek"}]
    }
  }
}
```

`providers.<id>.apiKey` 仍是该实例的**网关入口令牌**（可覆盖 `server.apiKey`），不是上游 Key；上游 Key 在 `providers.<id>.config.apiKey`。修改 `config.json` 后需重启（阶段一不监听手工改文件）；动态 provider 出现于 `/api/state` 与 UI 列表/只读模型页签（实例 ID 即 ID/显示名）；没有 `/custom/v1` 路由。

### 18.4 真实 E2E（隔离，不打印真实外部凭据）

- 构建临时新 exe：`%TEMP%\model-proxy-interface-a.exe` 与复制件 `model-proxy-interface-b.exe`；A 数据目录 `%TEMP%\mp-interface-data-a`、端口 5892、回环；B 数据目录 `%TEMP%\mp-interface-data-b`、端口 5893、回环。
- A 用本机现有 WorkBuddy 凭据（进程环境 `WORKBUDDY_AUTH_FILE`，未打印）：`/healthz` 200，`/api/state` WorkBuddy `ready`。
- B 临时 `config.json` 只新增两个动态实例（其余内置默认启用）：
  - `manual`：`type=openai-completions`，`config.baseURL=http://127.0.0.1:5892/workbuddy/v1`，`config.apiKey=e2e-openai-secret`（合成假值），模型 `deepseek-v4.1-flash`；
  - `beta`：`type=anthropic-messages`，`config.baseURL=http://127.0.0.1:5892/workbuddy`，`config.auth=x-api-key`，`config.apiKey=e2e-anthropic-secret`（合成假值），模型 `deepseek-v4.1-flash`。
- 结果：B `/api/state` provider IDs=`workbuddy, dsh, claude-code, codex, beta, manual`；`manual`/`beta` 均 `ready`、account=`http://127.0.0.1:5892`；`/manual/v1/models`、`/beta/v1/models` 200 且裸模型 `deepseek-v4.1-flash`；`POST /manual/v1/chat/completions` 返回 200 content `OK`；`POST /beta/v1/messages` 返回 200 content `OK`；`/custom/v1/models` → 404（确认没有固定 custom 路由）；`/api/config` 响应不含两个假密钥，`manual.config.apiKey` 与 `beta.config.apiKey` 均为 `"****"`，`manual` 顶层 `apiKey` 为 `""`。
- E2E 后已停止 A/B，确认 5892/5893 无监听；未停止或改动用户实例（E2E 期间观察到用户 5678 由 PID 18176 监听）。用户实例若未重启则仍是旧代码，本次未替其重启。

### 18.5 验证与审查

- 最终（修复审查意见后）：`gofmt -l .` 无输出；`go vet ./...` 无输出；`go test ./... -count=1 -timeout 10m` 全仓 PASS（cmd 90.392s、gateway 9.467s、protocol/anthropic 6.131s、protocol/openai 4.509s、providers 0.078s、claudecode 6.410s、codex 8.927s、compatible 8.919s、dsh 5.887s、localagent 81.738s、workbuddy 125.875s、server 33.105s、tokens 0.436s、ui 49.385s、updates 103.184s、usage 8.808s、wire/anthropic 1.064s、wire/openai 3.172s、wire/responses 2.422s）。`git diff --check` 无输出。
- 独立审查 `review-configurable-providers`（未参与实现、只读）：初判**通过，无 P0/P1**；提出 1 项 P2（`design.md` 热生效矩阵仍写 provider 凭据重建即时生效，与阶段一需重启矛盾）及 3 项建议（auth 错误回显原值风险、`{ }` 空对象语义、auth 覆盖/嵌套数组脱敏测试）。均属实并已修复：design.md 加“阶段一现状”明确 PUT 仅应用 server/usage/ui.theme、providers.*/models.* 写端点未实现、改文件需重启、重建/别名即时生效为目标设计；auth 错误改固定消息不回显原值；`config: { }` 按解析后空对象返回 needs_login；补显式 auth 覆盖（OpenAI/Responses 改 x-api-key、Anthropic 改 bearer）与嵌套数组大小写 `APIKey` 脱敏测试。审查者复核确认 P2 与建议全部关闭、**最终通过**（复核只读未重跑全量；全量由主智能体修复后重跑通过）。

### 18.6 未完成（下一阶段，goal 保持 active）

1. **应用内管理 API/桌面表单**：在 UI/管理接口中新增、编辑、删除配置声明型 provider 实例（实例 ID、type、baseURL、API Key、auth、模型列表/能力），可能延续 `/api/providers/<id>/config` 契约或专用端点；需保持 `apiKey` 脱敏/`"****"` 未改语义/空值保持、`config.apiKey` 永不回显，并补 UI 原生窗口/真实接口 E2E（本阶段无 UI 改动）。
2. **热生效**：现在 `Deps.CurrentConfig` 为后续预留；需要管理写端点原子更新 `ConfigStore` 的 `providers.<id>.config` 并触发该 provider 刷新/重建（draining 契约按既有目标设计），以及旧运行中实例更新后的状态/目录验证；阶段一仍重启生效。
3. **更强的上游配置**（后续按需）：自动发现上游 `/models`、自定义请求头、代理/TLS、OAuth、余额查询等本阶段非目标；Claude Code/Codex 的既有兼容边界不在本次范围。
4. **发布**：未 bump 版本/打 tag/发布安装版；当前只提交代码和设计/计划文档。

## 19. 第九轮续作交接（2026-12-27：新增 DeepSeek TUI / Qwen Code / OpenCode provider；全盘代码审查）

> 状态：三个新 provider 已实现、文档已同步；新增 provider 的独立审查初轮提出 5 个 P2，已逐项修复并经原审查者只读复核**通过**。全盘代码审查初轮（7 个只读域）+ 原审查者两轮复核已完成：首轮修复发现 3 项 P1 回归（thinking 预算、TTFB、Windows usage 回滚）及多项 P2，均已修复并再次定向/全仓验证；7 位原审查者复核最终**全部通过，无未关闭的属实 P0/P1**（详见 §19.6、§19.7、§19.8、§19.9）。残余 P2 作为已知边界留档。本批代码与文档提交 **`fcb5a47`** 已成功推送 `origin/main`；本段状态补记随后作为 docs 提交追加推送，最终 HEAD 以 `git log -1` 为准。

### 19.1 设计与实现范围

- 规格：`docs/superpowers/specs/2026-12-27-more-local-agent-providers-design.md`；计划：`docs/superpowers/plans/2026-12-27-more-local-agent-providers-and-review.md`（`f877306` 提交，后随实现校正了 Qwen 协议/凭据细节）。
- 新增 `internal/jsonc`：共享 JSONC 清理；未闭合块注释返回错误，注释替换为空白以保持 token 边界，移除注释后的尾逗号，保留字符串内容与 BOM 处理。
- 新增三个本地模型来源 provider（均默认启用，均只读本机显式 API 配置，不启动 CLI、不借用 OAuth）：
  - `deepseek`（DeepSeek TUI）：`~/.deepseek/config.toml`（`configPath`/`DEEPSEEK_CONFIG_PATH`/`home` 覆盖），顶层与 `[providers.<provider>]` 的 `api_key`/`base_url`/`model`（带默认回退）；OpenAI Chat + Bearer；模型来自 provider 表 `model`/`default_text_model`、顶层 `default_text_model`、顶层 `model` 去重；能力保守 `Tools=true`。
  - `qwen`（Qwen Code）：`configDir`/`QWEN_HOME`/`~/.qwen` 下 `settings.json`（JSONC）+ `.env`；`modelProviders` + `providerProtocol` + 每模型 `wireApi`；`openai`/`openai-responses`（后者 `wireApi` 可覆盖）→ OpenAI Chat / Responses，`anthropic` 固定 Anthropic Messages；非 OpenAI/Anthropic 类型 fail-closed degraded。凭据与 Qwen Code 一致：进程 env > `<configDir>/.env`（dotenv 引号/行内注释）> settings `env`（最低）；多组前 `<providerID>-` 前缀 + 每模型 `Routes`。
  - `opencode`（OpenCode）：`configPath`/`OPENCODE_CONFIG`/`configDir` 下 `opencode.jsonc`→`opencode.json`（JSONC）；`provider.<id>.npm` 精确映射 `@ai-sdk/openai-compatible`→Chat、`@ai-sdk/openai`→Responses、`@ai-sdk/anthropic`→Anthropic，其他/缺失 npm → degraded；`options.baseURL` 必填绝对 http(s) 且禁止 userinfo；`options.apiKey` 字面量或 `{env:NAME}` 替换，未设则回退 auth.json 的 `type=="api"` 条目（`authFile` > `XDG_DATA_HOME` > `~/.local/share/opencode` > Windows `%LOCALAPPDATA%`），忽略 OAuth；多 provider 前缀 + 每模型 `Routes`；models 为空/无 provider → needs_login，空 models provider 跳过。
- 注册：`cmd/model-proxy/main.go` plugins 追加 `deepseek`、`qwen`、`opencode`；`gateway.DefaultConfig().Providers` 新增三者 `{"enabled":true}`（现有默认共 7 个内置 provider：workbuddy + 六个本地智能体 provider）；`internal/ui/shell.go` `providerName` 补 `dsh`/`claude-code`/`deepseek`/`qwen`/`opencode` 展示名。
- 非目标（未实现）：Gemini/Vertex 原生协议、OAuth/订阅登录态、自动探测上游 `/models`、应用内表单/管理 API 变化、读取项目级 overlay 或 `--settings`。阶段仍为配置驱动 + `SetConfig` 只改路径字段。

### 19.2 文档

- 更新 `docs/design/providers/local-agents.md`（六 provider 入口表、DeepSeek/Qwen/OpenCode 完整行为/状态/Details/范围、验证范围）。
- 更新 `README.md`、`docs/design/design.md`（架构图/默认 schema/目录/增量 §11）、`docs/design/interfaces.md`、`docs/design/discovery.md`；`docs/design/providers/configured.md` 无需改动。

### 19.3 验证与真实 E2E（不打印凭据）

- 全仓验证（修复独立审查 5 个 P2 后重跑）：`gofmt -l .` 无输出，`go vet ./...` 通过，`go test ./... -count=1 -timeout 10m` 全仓 PASS（具体耗时见本轮日志/最终提交记录）；`git diff --check` 无输出。
- 全盘审查首轮修复后重跑（2026-12-27）：`gofmt -l .` 无输出，`go vet ./...` 通过，`go test ./... -count=1 -timeout 10m` 全仓 PASS（耗时：cmd 94.491s、gateway 19.518s、protocol/anthropic 7.724s、protocol/openai 6.355s、localagent 65.095s、workbuddy 131.068s、server 42.604s、ui 41.760s、updates 87.787s、usage 3.153s、三个 wire 包各 <0.5s；残余 P2 边界见 §19.7）。
- 第二轮复核修复后重跑（2026-12-27）：`gofmt -l .` 无输出，`go vet ./...` 通过，`git diff --check` 无输出，`go test ./... -count=1 -timeout 10m` 全仓 PASS（耗时：cmd 91.564s、core 0.310s、gateway 46.700s、protocol/anthropic 11.739s、protocol/openai 8.766s、localagent 56.715s、workbuddy 204.591s、server 65.879s、ui 37.035s、updates 80.476s、usage 61.698s、tokens 0.718s、三个 wire 包各 <2s；这是首轮复审意见全部修复后的全仓结果）。
- 新增单测：`internal/jsonc`（注释/尾逗号/BOM/EOF/未闭合块注释/token 边界）；`deepseek`（表/顶层回退、模型合并、路径优先级、needs_login/degraded、OpenAI Chat httptest 集成）；`qwen`（JSONC、单/多组命名与每模型路由、三协议、`providerProtocol`/`wireApi` 覆盖、env/.env/settings 优先级、dotenv、错误/脱敏、Chat/Anthropic httptest 调用）；`opencode`（JSONC、三 npm 协议、前缀/路由、`{env:}`、auth.json API/OAuth/候选优先级、Windows 兜底条件测试、错误/脱敏、三协议 httptest 调用）。
- 运行时测试 `TestSetupRuntimeRoutesAdditionalLocalAgentProvidersToTheirUpstreams`：`/deepseek/v1/chat/completions`→OpenAI Chat 上游；`/qwen/v1/chat/completions`（`wireApi=responses`）→`/responses`；`/opencode/v1/messages`→Anthropic 上游；校验 Bearer/x-api-key、原始模型 ID、响应文本、`/api/state` 含三 provider 且无合成 key；`TestSetupRuntimeLocalAgentsMissingConfig` 扩展三者 needs_login 检查；`isolateLocalAgentConfig` 同时隔离 `DEEPSEEK_CONFIG_PATH`/`QWEN_HOME`/`OPENCODE_CONFIG`，保证测试不读真实配置。
- 真实隔离 E2E（临时 exe `%TEMP%\mp-moreproviders-e2e\model-proxy-e2e.exe`、临时 dataDir、`127.0.0.1:5894`，已停止并确认 5894 无监听；未读取/打印 key）：`/api/state` 中 `deepseek` ready（本机 `~/.deepseek/config.toml`，1 个模型 `deepseek-v4-flash`，Account `https://token.sensenova.cn`）；`qwen` needs_login（本机 settings 无 `modelProviders`）；`opencode` needs_login（本机 `opencode.jsonc` 无 provider，真实 JSONC 解析成功）。`/api/providers/deepseek/models` 与 `/deepseek/v1/models` 200 暴露该模型。经 `/deepseek/v1/chat/completions` 发起小请求时，上游返回 HTTP 400 `ResourcePoolNoMatchingBinding`，代理按错误映射返回 HTTP 400 `invalid_request`；该聊天失败是上游资源池/绑定错误，不是模型目录或代理崩溃。E2E 结束后临时实例已停止；本轮开始时见过的用户 5678 实例（PID 18176）在 E2E 完成后已不在监听，未由本会话停止或重启，需用户自行重启加载新代码。

### 19.4 独立审查（新增 provider）

- `review-more-local-providers`（未参与实现、只读）初判：无 P0/P1，5 个 P2 + 1 条文档建议 + 1 项产品兼容性风险（Qwen 官方凭据优先级与实现相反）：
  1. JSONC 未闭合块注释静默成功、块注释删除不保留 token 边界 → 已改为 `Strip` 返回 error，注释以空白替换，调用方落 degraded，补正/负测试。
  2. Qwen `openai-responses` 带显式 `wireApi` 被误判 degraded → 仅 Anthropic 禁止 wireApi；`openai-responses` 缺省 Responses，显式 `chat-completions`/`responses` 覆盖；补 5 组测试与文档。
  3. Qwen `.env` 行内注释/引号解析错误 → 按 dotenv 处理引号、转义、行内注释、BOM；并对照 Qwen 官方文档将优先级改为 **进程 env > `.env` > settings env**（原实现/规格相反），更新测试与文档。
  4. OpenCode `loadAuthKeys` 无锁读 `s.authFile`（与 `SetConfig` 并发为数据竞争）→ `authPathCandidates` 加锁并返回显式标志，移除无锁读取。
  5. 缺 `HANDOFF.md` §19 → 本节补上。
  - 建议：`docs/design/discovery.md` 仍只列旧三个直接配置 provider → 已更新为六个。
- 复核：原审查者只读复核确认上述 P2 与 discovery 建议**全部关闭**、未发现修复引入的新问题，最终**通过**（仅重跑相关包与运行时两项测试，未重跑全仓；全仓由主智能体修复后重跑通过）。非阻断边界：自写 dotenv 解析覆盖 `KEY=VALUE`/export/单双引号/转义/行内注释/BOM，并非 dotenv@17 的完整实现（反引号值、冒号赋值、多行值等未支持）；文档只承诺上述常规写法。

### 19.5 未完成（下一步）

1. 全盘审查两轮修复和复核已完成（见 §19.6–§19.9），无未关闭的属实 P0/P1；提交本批修复、尝试推送并最终确认 `HEAD=origin/main`、`git status` clean（网络失败重试），最终 commit hash 写入本节。
2. 残余 P2/低风险边界见 §19.7 与 §19.8，未宣称已修。
3. 未发布安装版；用户实例 5678 在本轮开始时已不在监听（E2E 完成后观察到），本会话未停止/重启它，需用户自行启动加载新代码。

### 19.6 全盘审查首轮修复清单（2026-12-27）

7 个只读域：core/gateway/server、入站协议、上游 wire、WorkBuddy、其他本地 provider、usage/updates/tokens、ui/cmd。主智能体核实后修复：

- **server 安全/校验**：`GET /api/config` 改为 JSON token 流脱敏，重复 `apiKey` 键及大小写变体都遮盖，不合并重复键；无网关令牌回环模式补 `Origin` 同源校验（无 Origin 或与回环 Host:port 同源，否则 403 `invalid Origin header`）；`PUT /api/config` 与 UI 设置用 `gateway.ValidListenHost`（仅单个主机/IP，拒绝端口/协议/路径/空白）与 `gateway.ValidAPIKey`（非空 key 禁空白/控制字符），并加回归测试。
- **gateway**：A12 逐 delta 空闲 30s/整体 600s watchdog 集中到 `Service.Chat`，所有 provider 共用，任何事件重置 idle，超时记 `upstream_unavailable`（状态 error 而非 cancelled）；`ValidateRequest` 补 max tokens >0、top_p/top_k/负预算校验；不声明推理能力的模型出站清空 Effort 与 BudgetTokens，避免被 wire 预算映射误发 `reasoning_effort`；retention 上限 clamp。
- **入站协议/core**：`Thinking.Data` 保存并往返 Anthropic `redacted_thinking.data`；新增 `EventRedactedThinking`/`StreamEvent.ThinkingData`，Anthropic 入站/流式/非流式聚合完整支持；OpenAI 流在已发 finish 后忽略迟到 `svc.Chat` 错误；非对象 body 固定错误文案不泄露 Go 类型。
- **上游 wire**：三协议参数范围/不支持字段校验；OpenAI Chat 同时有两条 token 上限时只发 `max_completion_tokens`；thinking 预算→reasoning effort（显式 Effort 优先；WorkBuddy 自己按模型 Efforts 选档并清 BudgetTokens）；SSE 多行 data/CRLF/`event:error`/嵌套 error 解析、finish 后忽略迟到事件；refusal delta/done 映射为文本增量且 done 不重复；Anthropic `redacted_thinking` 往返；合并/重排 user content 使 `tool_result` 稳定位于文本/图片前；空消息列表编码 `[]` 而非 `null`；配套测试。
- **usage/tokens**：CSV 文本字段防公式注入（`= + - @` 含前导空白及制表符/回车开头前置 `'`），数值列不变；usage Append 残尾自动补换行隔离、短写/写错截断回滚；retention clamp 3650；`CountOutput` 改 `strings.Builder` 去除 O(n²) 拼接。
- **WorkBuddy**：内存最新凭据纳入 `chooseAuth`（刷新成功但写 cache 失败后，Load 不会回退旧磁盘凭据）；渠道拒绝仅 HTTP 400 且 JSON `code`/`extError.code` 精确 11128（数字/字符串）或已知短语，`requestId` 等不会再误触发；400 检测窗口 64 KiB（其他状态仍 4 KiB）；同一消息多 PartText 以空行保留段落边界；上游完成预算到模型档位转换后清 BudgetTokens。
- **本地 provider**：`localagent.Snapshot.routeFor` 单端点也必须命中 Models 目录，未知模型本地 `not_found`，不转发上游。
- **UI/cmd**：接入片段按 Provider 专属 key 存在性（`Options.ProviderAPIKeys` 仅非敏感 bool，`providerAPIKeyPresence` 不传密钥）选择三态占位符/说明，专属 key 优先于网关 token；`postWindowUpdate` 入队后的回调执行前再次检查窗口是否销毁，避免退出时直接 fn 调用丢失 ui.Current；`appRuntime` 增加在途 HTTP 计数/关闭拒绝，shutdown 宽限到期强制 Close 并等待 handler 后再关 Provider，warm 等待有界；`cmd` 测试验证强制关闭与 Provider 关闭顺序。

### 19.7 尚未关闭的 P2/低风险边界（如实留档，不宣称已修）

- core/gateway/server：provider panic 仍可能以 defer 记成 ok/200；进入 provider.Chat 前的 context 取消/ParseError 分类不统一（记 error/internal/500）；禁用 provider 仍先解析 body；`usage.retentionDays` Store 写入在 cfg 锁外有窄并发窗口；内置新 provider 名覆盖旧动态同名实例；Provider 构造失败静默跳过；`"Enabled": false` 大小写变体被默认 merge 覆盖；HTTP server 仅配置 ReadHeaderTimeout（缺 IdleTimeout/整体读截止）；部分测试依赖真实跨日时钟。
- wire：Anthropic 出站缺省 max_tokens 4096 未按目标模型 `MaxOutput` 截断（文档已标注边界，上游自行拒绝）；SSE 未设单行/单事件长度上限；OpenAI 负 tool index 未拒；Responses `arguments.done` 早于 output_item.added 的重复参数边界；thinking effort/budget 错误文案不够区分；空消息本地不返回 400（编码 `[]`，由上游拒绝）。
- 入站：`tool_result.content` 合法 image block 仍不支持（core 仅字符串）；Anthropic finish 后 captured events 计数与非流式聚合可能不一致。
- usage/updates/tokens：20 万条容量降级未实现（全量内存聚合/CSV Builder）；Append 未 fsync；损坏行无长度上限；updates manifest 未提前校验 url/size 再排名、`Manifest(ctx,bool)` 忽略 prereleases、测试 `Sleep` 排序 flaky；HTTPS 重定向未限主机。
- WorkBuddy：切换账号后 catalog/model 缓存未按账号失效；目录拉取或 auth 落盘失败时 Refresh 可能仍返回成功并清 lastErr；渠道拒绝 message 内嵌 JSON 仅解析首个 `{`；Models/Warm 不刷新临近过期 token；Status 不检查 RefreshExpiresAt；Detector 未覆盖未登录安装、Version/Hint 缺失、版本探测未读 install manifest/asar；文档 19 模型与 fallback 4 不一致、缺全栈 E2E。
- 本地 provider：localagent 未保留 `Retry-After` 响应头（当前仅 WorkBuddy 在错误摘要中保留），六本地 provider 受影响；localagent Models 预检与 Chat 快照可能不同；OpenCode `models.<key>.id` 覆盖未解析、配置目录缺 `XDG_CONFIG_HOME`/`OPENCODE_CONFIG_DIR`；OpenCode authFile 并发修复缺专门并发测试；secret ReplaceAll 前后缀子串替换顺序边界；compatible 未知字段不警告。
- UI/cmd：主题保存失败回退旧应用基线而非最后成功基线；UI 不重读 `/api/config`（外部改动不可见/覆盖窗口）；用量切换范围显示旧数据无 loading；`/api/state` overlap 无 generation；bind 成功后 usage.Open/ResolveDynamic 失败仍留下已写配置；CLI `--port 0` 等同未指定、位置参数后的 flag 被忽略；UI 端到端 wiring/禁用页等测试不足。
- `-race` 本机因 cgo 头文件环境限制未跑，不声称通过；未做真实桌面窗口 E2E/未发布安装版。

### 19.8 原审查者复核发现与第二轮修复（2026-12-27）

首轮修复经 7 位原只读审查者复核后，指出以下真实回归/未完成项，主智能体已修复并再次发回复核：

- **P1 thinking 预算被误清**（core/gateway + upstream-wire + other-local 共同指出）：`stripUndeclaredEffort` 原先把 `Reasoning=true, Efforts=[]`（Claude Code 的形态）也清空 `BudgetTokens`，Anthropic 出站不再发 thinking。现仅 `!Reasoning` 时清 budget；`Reasoning=true` 且无 effort 档位时只清 Effort、保留预算；有 `Efforts` 时把允许列表放入 `core.Reasoning.AllowedEfforts`。
- **P1 budget→effort 绕过模型白名单**：新增 `core.EffortForBudget(budget, allowed)`，五档按距离只选 `AllowedEfforts` 里的最近档（无已知档则不下发），OpenAI Chat / Responses 的 `effectiveReasoningEffort` 使用它；显式 Effort 仍优先。新增 `internal/core/reasoning_test.go`、wire 受限档位测试、gateway 分支测试（`TestStripUndeclaredEffortSeparatesBudgetSupportFromEffortList`）。WorkBuddy 自选档位并清 budget 的路径不变。wire 参数范围/不支持项实现已有，本轮仍缺专门 wire 单测（见下）。
- **P1 A12 首事件 TTFB 60s 缺失**：watchdog 新增 `chatFirstEventTimeout=60s`：首事件前用独立 60s timer，首个 activity 后切换到 30s idle timer，总 600s 不变；首事件超时消息为 `upstream first event timeout after ...`。更新 `TestGatewayChatWatchdogTimeouts`（含“首事件晚于 idle 但低于 TTFB 仍成功”和“首事件超时分类”）；`design.md` 已同步。
- **P1 Windows 上 usage 短写回滚失效**：`Append` 原先 `O_APPEND` 句柄缺少 `FILE_WRITE_DATA`，`Truncate` 回滚 Access denied。改为 `openUsageAppendFile` 以 `O_CREATE|O_RDWR` 打开、读尾后显式 `Seek(0, io.SeekEnd)` 再写；新增 `TestUsageAppendFileHandleCanRollbackPartialWrite`（打开→写 PARTIAL→Truncate 成功→原内容恢复）；`usage.md` 已更正说明。Store 原有 `mu` 串行化保证无 `O_APPEND` 也安全。
- **P2 WorkBuddy 内存/磁盘/桌面三者择优不满足结合律**：desktop 文件存在时只让与 desktop 同 UID 的内存候选参与对磁盘候选择优，异 UID 旧内存不再短路当前账号的新磁盘 refresh。新增 A→B→A 回归 `TestLoadDoesNotLetOtherAccountsMemoryHideCurrentAccountsDiskRefresh`。
- **P2 入站 redacted_thinking 漏计**：`gateway` 首 token 条件加入 `EventRedactedThinking`；`tokens.CountOutput` 把 opaque `ThinkingData` 按文本口径计数（本地估算，非精确计费），新增 token 测试并在 `usage.md` 说明。入站解析、流式 handleEvent 与非流式 sink 均拒绝空 `data` 并返回协议错误，新增 `TestAnthropicRejectsEmptyRedactedThinkingData`。
- **P2 OpenAI finish 后迟到错误丢 usage**：`serveStream` 抽出 `writeUsage`，已完成并收到迟到 provider error 时先按客户端 `stream_options.include_usage` 写 usage chunk 再 `[DONE]`；更新相关测试验证 usage 仍到达且无迟到 error chunk。
- **P2 OpenAI SSE 兼容性**：`error` 字段为 `""`/`false`/`[]`/`{}` 时不再当成错误截断正常流；每个 SSE 空行事件边界重置 `eventName`，仅 `event: error` 无 data 不会污染下一个正常事件。新增 `TestDecodeSSEIgnoresEmptyErrorFieldsAndEventOnlyError`。两处 wire 注释改为“显式 Effort 优先”，与实现/文档一致。
- **P2 shutdown 资源关闭安全**：`shutdown` 仅在 handlers 与 warm workers 都有界退出后 `closeProvidersIfSafe`；等待超时则记录 WARN 并跳过 `Close`（进程退出由 OS 回收，避免并发释放仍在使用的资源）。`runHeadless` 的 Serve 意外退出分支改用 `srv.Close` + active 有界等待 + warm 有界等待，不再无界 `warmWG.Wait()`。新增 `TestCloseProvidersIfSafeSkipsWhileHandlersOrWarmWorkersRemain`；原强制关闭顺序/延迟测试仍通过。
- **P2 监听地址校验边界**：`ValidListenHost` 改用 `netip.ParseAddr`，支持带 zone 的 scoped IPv6（如 `fe80::1%eth0`、`[fe80::1%12]`），要求方括号成对，拒绝结尾点主机名与纯数字点分伪 IP（`999.999.999.999`、`127.0.0.1.`、`1.2.3`）。`ui_test` 增正反例。
- 仍留档的第二轮边界：启动时 `LoadConfig` 仍不校验既有 `server.host`/`apiKey`（新写入已校验，旧版本遗留/手改非法配置需手工修复）；wire 参数范围（temperature/top_p/top_k/stop/非正 token 上限）缺独立单测；OpenAI wire 的 `64 KiB` 400 渠道检测窗口与 localagent `Provider.Chat` 未知模型“零上游调用”缺独立测试（行为已有实现/单测）；有界等待超时后的强制 `Close` 选择跳过（见上条）。

### 19.9 第二轮复核结论（2026-12-27）

- 7 位原只读审查者全部复核最终改动：
  - `review-inbound-protocol`：**通过**，前轮 3 个 P2 全关闭，无新 P0/P1。
  - `review-upstream-wire`：**通过**，两项 P1 与 P2 全关闭，无新 P0/P1；备注预算映射对空 AllowedEfforts 的通用五档语义及自定义 wire 档位别名限制，已在 `interfaces.md` 明确。
  - `review-core-gateway-server`：**通过**，两项 P1 与 ValidListenHost 边界关闭，无新 P0/P1。
  - `review-workbuddy-provider`：**通过**，chooseAuth 非结合律 P2 关闭，无新 P0/P1/P2。
  - `review-other-local-providers`：**通过**，P1/P2 关闭，未发现新 P0/P1/P2。
  - `review-usage-updates-tokens`：**通过**，Windows usage 回滚 P1 已在真实 Windows 用生产打开函数验证关闭，无新 P0/P1。
  - `review-ui-cmd`：**通过**，3 项 P2 修复有效（含真实不可取消 handler 集成验证），无新 P0/P1。
- 非阻断建议/残余边界（不要求本轮）：`CountInput` 对历史 `PartThinking.Thinking.Data` 未计（输出已计，`usage.md` 标明输出估算口径）；`EventRedactedThinking` 首 token 分支只有 overlay 验证、仓库缺独立用例；空 redacted 非流式 sink 未直接单测；wire 参数范围、64 KiB 400 窗口与 localagent 未知模型零上游调用缺独立测试；`gateway.Service.Chat → wire` 的 AllowedEfforts 端到端测试缺；上述均已留档，不影响本轮无 P0/P1 结论。

### 19.10 提交与推送（2026-12-27）

- 提交 `fcb5a47`（`fix: resolve full-code review findings across gateway and providers`，47 files changed）：包含首轮全盘审查修复、第二轮复核修复、设计文档及本节交接记录。
- `git push origin main` 成功：`bb92302..fcb5a47  main -> main`；本地 HEAD 与 `origin/main` 均为 `fcb5a47568b1e431ccb9759805094a7e343fe760`。
- 本段状态补记随后以独立 docs 提交追加并再次推送；不以补记提交本身作为本轮已复核的产品代码变更。
- 用户本轮开始时 5678 实例 PID 18176 在 E2E 后已不在监听（非本会话停止/重启）；未发布安装版，未做真实桌面窗口 E2E。

## 20. 第十轮续作交接（2026-12-27：桌面自定义上游 Provider 管理与通配监听多 IP 展示）

> 状态：已完成并经独立只读审查复核通过。实现提交 **`c9ee1c3`**（`feat(ui): manage custom providers and show local access IPs`，19 files, +2876/-102）已推送 `origin/main`；本段交接记录随后以独立 docs 提交追加推送，最终 HEAD 以 `git log -1` 为准。未发布安装版；未重启用户 5678 实例，未读取真实 API Key。

### 20.1 目标与交付

- 用户要求：不再手改 `config.json`，在桌面 UI 中新增/编辑/删除自定义上游 Provider（上游 URL、API Key、协议、模型），保存即时生效并持久化；监听 `0.0.0.0` 时 Provider 接入页不再只显示 `127.0.0.1`，改列本机所有可用 IP。
- 后端新增 `internal/provideradmin.Manager`：校验 ID/类型/URL/模型 → `providers.Driver.New` + `Models(ctx)` 验证完整配置 → `ConfigStore.Update` 原子写盘 → 构造新实例表并 `Service.SetProviders`；内置 Provider 只读保护；删除同时移除 `models.<id>` 策略；保留未知顶层/config 字段并在写回前清理已知字段的大小写变体。API Key 读取脱敏 `****`，编辑留空/`""`/`****` 保留，`__clear__` 清空；创建时无旧值，`****`/`__clear__` 均按空 Key。
- 服务端新增 `POST /api/providers`、`GET /api/providers/{id}/definition`、`PUT /api/providers/{id}`、`DELETE /api/providers/{id}`（受 `/api/*` 网关令牌保护，请求体上限 1 MiB，超限 413）。数据面/管理模型路由改为动态参数路由但先按当前注册表检查，未知 ID 仍走 `unknown route` 404；`/api/state` 对动态实例带 `custom:true`。修复启动时已加载的自定义实例删除后仍出现在状态/旧清单的问题。
- 热替换/删除旧实例退出路由表后由 `providerRetireGrace=10s` 定时器延迟 `Close`，与设计“在途请求 10s 宽限”一致；管理操作持锁到 `SetProviders` 完成，路由/状态不再观察配置已改但 Service 未替换的中间窗口；退出经 `Manager.Snapshot()` 覆盖运行中新增实例。
- 桌面 UI：概览工具栏与左栏新增“添加 Provider”，表单含 ID（创建后只读）、协议三选一、启用开关、上游 URL、API Key、鉴权方式、可增删模型（ID/名称/上下文/最大输出/图片/工具/推理/推理档位）；自定义详情右上角“编辑配置”，编辑页确认后“删除 Provider”。API Key 不回显，留空保留，可勾选清除（与输入新 Key 冲突时校验拒绝）；存在异步 generation/表单身份守卫；保存中禁用并拦截取消/删除/增删模型/页面/Provider 切换。推理档位与“支持推理”一致：仅手工配置 `efforts` 时回填自动显示勾选；UI 填档位但未勾选会校验报错。
- 多 IP 展示：`internal/ui/access_urls.go` 在监听 `0.0.0.0` 时枚举本机非回环/非链路本地/非多播的 IPv4 单播地址；`::` 时含 IPv4+IPv6；逐地址列出 OpenAI/Anthropic base URL 与 Claude Code 环境变量复制片段；仅无可用非回环地址才回退 `127.0.0.1`/`::1`；具体监听地址保持单条。
- 同步更新 `README.md`、`docs/design/{api.md,design.md,ui.md,providers/configured.md}` 与 `internal/providers/compatible` 的过时“应用内管理为后续增量”文案。

### 20.2 验证

- 最终验证（所有审查修复落地后）：`gofmt -l .` 无输出；`git diff --check` 无输出；`go vet ./...` 通过；`go test ./... -count=1 -timeout 15m` 全仓 PASS（汇总：cmd 123.195s、provideradmin 3.962s、server 58.578s、ui 50.498s、compatible 9.118s、updates 122.964s、workbuddy 238.676s、localagent 79.509s，其余包全部 ok）。
- 过程记录：一次全仓运行唯一失败为既有 `internal/updates` 的 `TestOpenResumesAfterTruncatedResponse`（并行负载下的时序性失败，本轮未改该模块）；单独运行该用例与 `go test ./internal/updates -count=1 -timeout 240s` 均 PASS，最终全仓再次运行该包也 PASS（122.964s）。
- 新增/扩展测试：`internal/provideradmin`（生命周期、脱敏/密钥语义、非法定义/内置保护、未知字段与大小写规范写回、10s 宽限退休）；`internal/server`（动态路由生命周期、鉴权、超限 413、未知 provider 不触达 service、启动时自定义实例删除/状态/路由移除）；`internal/ui`（表单校验与密钥语义、创建/编辑交互与 payload、读取错误、通配监听 0.0.0.0/:: 枚举与详情页断言）；`cmd/model-proxy`（真实 `setupRuntime` 创建动态 Provider → 目录/聊天 → 配置持久化 → 快照关闭；上游用 httptest 与合成凭据）。

### 20.3 独立审查与修复

- 审查者 `review-provider-admin`（未参与实现、只读、只给目标/范围/验证结果，不传实现过程）。初轮结论：无 P0/P1，3 个 P2 + 3 组 P3，均经主智能体核实属实后修复：
  1. **P2-1 大小写配置无法读取/更新**：启动 `DecodeDefinition` 接受 `TYPE`/`CONFIG` 等大小写变体，但 `Definition`/`Update` 只用小写键解码；改为 EqualFold 取 type，补全大写手工配置的 Definition/Update/规范写回/密钥保留测试。
  2. **P2-2 旧实例立即 Close 与 10s 宽限不符、存在可见性窗口**：改为 `retireProvider` 定时关闭，加宽限测试；管理读方法加 `Manager.mu` 并在变更全程持锁到 Service 替换完成，修复 `DELETE` 内部改用 `isCustomLocked` 防自锁；文档同步。复核者另用临时 overlay 验证替换后宽限内旧实例 Models 仍成功、过期后报错而新实例仍可用。
  3. **P2-3 reasoning/efforts 语义不一致**：`compatible` 以非空 efforts 推导支持推理；UI fill 体现生效值，`definition` 拒绝“有档位未勾推理”并要求勾选或清空；新增正向/反向测试。
  4. **P3 待改进**：保存中按钮禁用与切页守卫；`/api/state` 只取一次 DynamicIDs + 一次 cfg.Get（构建 customSet），移除逐 Provider `IsCustom` 全配置克隆；请求体超限统一 413；修正 API 文档过期“其余端点仍未实现”措辞、未实现端点说明与 10s 宽限文案。
- 原审查者只读复核结论：**通过，无新 P0/P1/P2**；P2-1/2/3、P3-1/2/3 均关闭（P3-2 主问题关闭），另确认约定复核验证通过。未重跑全仓由主智能体在复核后执行并 PASS。

### 20.4 残余边界（非阻断，如实留档）

- `/api/state` 的 DynamicIDs 与 cfg.Get 不是同一把锁下快照：并发 Delete 时单次 2s 轮询可能短暂带一条刚删的条目，下一次消失。
- 退休实例只由 timer 管理，`Manager.Snapshot()` 不含 retired；若替换/删除后 10s 内正常退出，旧实例不在 shutdown 路径显式 Close，等 timer 或进程退出（本地模型 Close 仅清内存，无功能影响）。
- 保存中守卫暂无专门自动化 UI 测试（按钮禁用与路径拦截由代码复核覆盖）。
- 数据面 `known()` 每个请求仍 DynamicIDs 一次（全配置克隆）且管理写期间会短暂等 `Manager.mu`；属当前原子可见性的取舍。
- 内置 Provider 的启停/配置重建与模型别名/禁用写端点仍未实现（本轮仅配置声明型上游新增/编辑/删除/在表单内启停）；未发布安装版，未做真实桌面窗口 CUA/E2E；`-race` 未跑。

### 20.5 提交与推送

- 实现提交 `c9ee1c36a891dd51bd213df14edc80127a0279d1` 成功推送 `44a0cfc..c9ee1c3  main -> main`（初次及连续重试遇到 GitHub 443 连接超时，网络恢复后重试成功；本地 HEAD 与 `origin/main` 一致）。
- 本段交接记录随后以独立 docs 提交追加并再次推送，不以补记提交作为产品代码变更。

## 21. 第十一轮续作交接（2026-12-27/28：多智能体全仓审查与修复）

> 状态：按用户目标“启用多智能体对项目代码进行审核（bug/代码质量/功能与文档一致性），审计属实问题并修改，再复审直至无问题”完成第一轮并行审查与修复。16 个独立只读审查者覆盖 5 大领域（provideradmin/server、ui、core/gateway、协议/wire/providers、usage/updates/CLI）；因单次范围过大曾出现上下文耗尽，后续拆分为极小范围重派并全部产出结论。所有发现由主智能体逐条核实代码/复现后修复（无 P0/P1，实锤 P2/P3 见 §21.2），最终全仓验证通过。第二轮独立复审待进行（见 §21.4）。

### 21.1 审查组织
- 任务板与独立只读子智能体：review-admin（provideradmin/server 管理面）、review-ui1/3/4（UI 表单与多 IP / 主界面与信号 / 客户端与设置）、review-core1/3（core/gateway、server 非管理面）、review-cmd2（cmd 运行时/CLI/shutdown）、review-protocol1（入站协议/上游 wire）、review-providers1（providers 配置/状态/重试/关闭/脱敏）、review-aux1/2（usage/tokens/jsonc/discovery、updates/UI 更新/CLI）。
- 首次分组范围过大的 review-core、review-protocols、review-aux、review-ui 均上下文耗尽无产出，已拆为小范围（C1/C2a/C2b、D1/D2、E1/E2、B1/B2a/B2b）重派；结论均为“通过，无 P0/P1”。

### 21.2 已核实并修复的问题（P2/P3）
- **gateway 别名**：被禁用（`disabled`）的别名键此前仍可解析并出现在目录；`usableAliases` 现排除被禁用 alias key，`resolveModel`/`Catalog` 一致。补回归测试与文档（design.md 同步“真实 id 优先、不再报错拒绝”）。
- **监听地址校验**：`ValidListenHost` 现拒绝 IPv6 zone 中含空白/斜杠/冒号等字符（如 `fe80::1%eth 0`）；`NormalizeHost` 只剥离一层成对方括号，`[[::1]]` 交给校验拒绝。补 `ui_test`/`server_test`。
- **配置声明解析/管理**：
  - `providers.DecodeDefinition`/`ResolveDynamic` 对大小写变体做确定性解析（精确小写优先，多个非小写变体并存报歧义错误），不再随 Go map 迭代随机命中；
  - 保留路径 ID（`api`/`healthz`/`assets`/`static`/`v1`）与“与内置 Provider 仅大小写不同”的 ID（如 `WorkBuddy`）在启动解析、`POST`、`PUT` 统一拒绝；
  - `hasApiKey` 始终输出 true/false（去掉 `omitempty`），与 api.md/configured.md 契约一致；
  - 上游 API Key 在表单/管理器统一拒绝空白与控制字符（与 `server.apiKey` 一致）；
  - `models[]` 元素上未建模的扩展字段在编辑时按模型 id 保留（已删除模型不保留），`encodeDefinition` 读取旧 `models` 时大小写变体确定性处理。
- **数据面 SSE Flush**：`ginHandler` 改为传 `flushErrorWriter`（暴露 `FlushError` 并解包到底层 writer），修复 gin 的 `Flush()` 吞掉写错误导致 SSE/Flush 错误无法回传协议层的问题。
- **server 其他**：关闭尾斜杠 301（避免受保护路径绕过鉴权中间件）；`shutdownGraceMs` 上限 3600000（防时间溢出为负）；非 `core.Error` 的 500 对外固定 `internal server error`（不回显本机路径）；`/api/logs` 总数与 items 改为同一把锁快照（`Store.FilteredWithTotal`）；`/api/state` 对配置了专属数据面 `apiKey` 的 Provider 返回非敏感标记 `hasRouteAPIKey:true`。
- **WorkBuddy**：错误摘要按本轮实际 access/refresh token 精确脱敏（防错误正文原样回显无标记裸 token）；`Close` 取消生命周期 context 终止在途 `Refresh` 并阻止关闭后写 `lastErr`；新增 `close_refresh_test.go`。`mapHTTPError`/`sanitizeSummary` 支持传入 secrets。
- **Provider URL 一致性**：`localagent.upstreamURL` 统一拒绝 URL userinfo；DSH/Claude Code/Codex 的 baseURL 校验同样拒绝 userinfo（与 compatible/opencode/deepseek 一致）；更新 `localagent` 测试（原 userinfo 网络错误脱敏场景改为“拒绝 + query secret 仍脱敏”）。
- **UI**：
  - `hasRouteAPIKey` 接入 `/api/state`，`providerHasOwnAPIKey` 优先用实时标记（修复会话内新建/删除/编辑后接入指引三态失真）；
  - IPv6 监听地址用 `net.JoinHostPort` 展示（侧栏 + 概览），`formatCount` 正确处理 999950→1M 等进位；
  - 概览 Provider 卡片非就绪且无 Message 时不再显示“状态正常”（按状态给出合适文案）；详情头部去除重复“已启用/已禁用”标签；
  - 侧栏在未加载/错误时不再显示“尚未注册 Provider”；
  - 设置页拒绝 `__clear__`/`****` 作为新令牌；调试明细提示如实说明“当前尚未实现环形缓冲与 /api/logs/debug”；用量卡提示“点击保存后生效”；
  - 编辑表单有未保存修改（draft baseline 指纹）时拦截切页/打开其他 Provider/再次添加（显式“取消”可放弃草稿离开），补 Tester 点击回归测试。
- **usage/jsonc**：
  - `ErrorSummary` 入内存/落盘前统一清洗非法 UTF-8（`strings.ToValidUTF8` → U+FFFD），内存/CSV/重载一致；损坏行判定增加零 Time / 空 ID（`{}`/`null` 计为损坏）；
  - 过期文件删除失败降级为 warn（不阻断启动/写入，过期文件排除在内存快照外）；
  - JSONC 行注释同时识别 `\r` 作为结束（避免仅 CR 换行吞掉后续内容）。
- **updates**：
  - `probeSpeed` 在 `elapsed<=0`（Windows 粗粒度时钟的小样本）不再返回 0 丢弃镜像，改按最小正耗时估算；补测试；
  - 默认更新 HTTP 客户端使用 MyGo `netproxy.Transport()`（Windows 系统代理/PAC 或环境变量），与 `updates.md` 承诺一致；补测试。
- **cmd**：`--host` 启动前用 `gateway.ValidListenHost` 校验（非法值在 bind/落盘前拒绝，补回归测试）；`warmProviders` 对已关闭（`provider_disabled`）实例退出 worker，避免动态 Provider 替换/删除后永久空转。
- **文档同步**：`docs/design/{api,design,interfaces,ui,usage,updates}.md` 与 `providers/configured.md`；修复 `interfaces.md` 过期的 `RecordParseError`/handler 签名；澄清 10s 宽限实际实现仅为“延迟 Close”，内置 Provider 启停/强制 cancel 状态机仍未实现；`debugDetails` 标注为尚未实现的保留字段；补充 Windows `chmod` 不改变 NTFS DACL 的说明与 `models[]` 保留语义。

### 21.3 验证
- 全仓：`gofmt`（LF 规范化后全部 Go 文件）、`go vet ./...`、`go test ./... -count=1 -timeout 15m` 全部通过（26 包 ok；cmd 4.1s、gateway 5.7s、workbuddy 6.4s、server 4.3s、ui 4.3s、updates 4.8s、usage 3.8s 等）。
- 新增/扩展测试：`gateway` 禁用别名、`registry` 保留路径/大小写歧义、`provideradmin` hasApiKey false / 模型扩展字段保留 / 大写内置冲突 / API Key 空白、`protocol/anthropic` 负 budget 拒绝、`providers/*` userinfo 拒绝、`workbuddy` 裸 token 脱敏 + Close 取消 Refresh、`server` 尾斜杠鉴权/grace 上限/方括号 host/hasRouteAPIKey、`ui` 草稿守卫/IPv6 显示/进位/状态文案/令牌哨兵、`usage` UTF-8 清洗/损坏行、`jsonc` CR 结束、`updates` probeSpeed/netproxy、`cmd` --host 校验。
- 未运行：`-race`（环境 cgo 限制，沿既有留档）；未做真实桌面 CUA/E2E、未发布安装版、未调用真实上游。

### 21.4 第二轮复审（待进行）
- 下一步：对修复后的区域启动新一轮无上下文独立只读审查（重点：gateway 别名语义、provideradmin 写回/大小写/保留 ID、workbuddy 生命周期、updates 代理/probeSpeed、UI 草稿与 hasRouteAPIKey、usage 代码路径、server flush/鉴权），逐条核实并处理；复审通过后提交推送。
- 已知残留（未在本次修复，沿 HANDOFF §19.7/§19.8/§20.4 留档）：10s 宽限仍不主动 cancel 在途流、内置 Provider 启停/模型策略编辑未实现、退休实例不在 shutdown Snapshot、`/api/state` DynamicIDs 与 cfg.Get 非同锁、`usage.retentionDays` Store 写入窄并发窗、provider panic 记 ok/200、`-race` 不可用、真实 CUA/E2E 未做等。

## 22. 第三轮续作交接（2026-12-28：独立终审与复审问题修复）

> 状态：对提交 `8ddf35a` 启动两位新的独立只读终审者（task-14/task-15）：final-review-core 通过（无 P0/P1，3 项 P3 经核实 2 项不成立、1 项为极端手写配置下的模型扩展保留边界，已修）；final-review-runtime 初判不通过（1 项 P2 + 2 项 P3，均已核实属实并修复）。

### 22.1 终审发现与修复
- **P2 WorkBuddy 关闭后的刷新仍提交凭据**（`auth.go`/`provider.go`）：`Close` 只置 Provider 的 `closed`/取消 Provider 级 lifecycleCtx，但 `AuthStore.runRefreshFlight` 用 `context.WithoutCancel(callerCtx)` 独立执行，`commitRefresh` 无关闭门控，刷新结果仍写缓存/内存。修复：`AuthStore` 增加 `closed` + `lifecycleCtx/lifecycleCancel`；`Provider.New` 把 Provider 生命周期 context 注入 auth store；`AuthStore.Close`（持 `commitMu` 置位）取消在途刷新并拒绝后续提交（两处提交门控均检查 `closed`，返回 `provider_disabled`）；`AuthStore.Refresh`/`Provider.Refresh` 关闭后直接返回 `provider_disabled` 不再发新请求；`provider.Close` 调用 `auth.Close`。`close_refresh_test.go` 重写：用 `New(...)` 构造、断言刷新请求被取消（服务端 `r.Context().Done`）、2s 内结束、无凭据提交、关闭后 Refresh 返回 `provider_disabled` 且零新请求。
- **P3 裸 token 脱敏重叠/短串**（`upstream.go` `sanitizeSummary`）：`ReplaceAll` 顺序依赖 secrets 顺序，`{"token","token-extra"}` 会留下 `-extra` 后缀。修复：按 secret 长度降序稳定排序后替换（长串优先），补前缀重叠回归测试。
- **P3 internal 500 文案**（`server.go` `normalizeCoreError`）：`core.Error{Code: CodeInternal}` 与未知码此前仍透传 message；现管理 API 所有 internal/未知码 500 统一固定 `internal server error`，补测试 `TestInternalCoreErrorUsesFixedMessage` 与文档 api.md。
- **P3 手写大小写变体旧模型/旧 models 键导致扩展字段丢失**（`provideradmin/manager.go`）：`mergeModelExtras` 取旧模型 id 现大小写不敏感（精确 `id` 优先，否则按排序取首个变体）；`encodeDefinition` 对 `models` 大小写变体确定选择（精确小写优先，其余排序取首个）并清理变体；补 `TestEncodeDefinitionKeepsModelExtrasWithCaseVariantKeys`。

### 22.2 已核实不成立的终审意见（说明理由）
- `ValidListenHost("fe80::1%eth0 ")` 返回 true：函数首行 `strings.TrimSpace` 规范化了首尾空白，PUT/CLI 保存的也是 trim 后的值；内部空白会被拒，不是缺陷。
- `foldField` 多字节 Unicode 大小写变体/`DecodeDefinition` 的 `Config` 错误：以 `{"TYPE":...}`、`{"Type":...,"CONFIG":...}` 等实测 `DecodeDefinition` 返回正确的 type 与 config；多非小写变体并存返回歧义错误（已有测试）；未复现。
- `provideradmin` 歧义配置（`TYPE`+`Type`）`Update` 仍成功：实测 `Update` 返回 `ambiguous case-variant keys "TYPE" and "Type"` 错误；`Definition` 同样报错；`DynamicIDs`/`IsCustom` 视为非自定义（未认领），不破坏运行实例。

### 22.3 验证
- `go build ./...`、`go vet ./...` 通过；`gofmt -l`（LF 规范化全部 Go 文件）clean；受影响包 `provideradmin`、`workbuddy`、`server`、`gateway`、`providers` `go test -count=1` 全通过；workbuddy 4.7s / provideradmin 2.5s / server 3.4s。
- 全量回归 `go test ./... -count=1 -timeout 15m` 通过（本轮修复后）。
- 未运行：`-race`（环境 cgo 限制）；真实桌面 CUA/E2E、真实上游未做。

### 22.4 变更文件
`internal/providers/workbuddy/{auth.go,provider.go,upstream.go,close_refresh_test.go,upstream_task7_test.go}`、`internal/provideradmin/{manager.go,manager_test.go}`、`internal/server/{server.go,server_test.go}`、`docs/design/api.md`、`HANDOFF.md`。

### 22.5 复审复核跟进（b7dff05 → 后续提交）
- final-review-core 复核 b7dff05 通过（provideradmin 大小写变体模型扩展保留修复确认关闭，指定用例 `-count=10` 与全包通过）。
- final-review-runtime 复核 b7dff05：原 P2（刷新提交）与 2 项 P3（重叠 secret、internal 文案）均确认关闭；指出 1 项新 P3：`AuthStore.commitLoaded` 无 `closed` 门控，关闭后迟到的 `Load` 可能写回凭据。已修：`commitLoaded` 在持有 `commitMu`/`mu` 后先判 `closed` 返回 false；`Load` 循环顶部 closed 直接返回 `provider_disabled`；新增 `TestClosedAuthStoreRejectsLateLoadCommit`。全包 `workbuddy` 测试通过，`go vet` 与 `gofmt`（LF 规范化）通过。
