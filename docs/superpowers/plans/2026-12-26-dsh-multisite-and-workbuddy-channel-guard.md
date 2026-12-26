# DSH 多站点与 WorkBuddy 渠道校验实现计划

参考设计：`docs/superpowers/specs/2026-12-26-dsh-multisite-and-workbuddy-channel-guard-design.md`

## 任务 1：localagent 支持按模型路由（先写失败测试）

1. 在 `provider_test.go` 增加双站点用例：`Routes` 指向两个 `httptest` 服务器，验证
   - `site-a-shared-model` 只命中 A、上游 `model=="shared-model"`、携带 A 的 Bearer key；
   - `site-b-shared-model` 只命中 B、携带 B 的 key；
   - 未知模型不触发任何上游请求；
   - 任一路由密钥都不出现在 status/error 文本中。
2. 在 `Snapshot` 增加 `Routes map[string]Route` 与 `Route{Endpoint, UpstreamModel}`；
   实现 `resolveRoute` 并在 `Chat` 中恢复上游模型 ID；`validateSnapshot` 校验多路由快照；
   收集全部端点密钥用于脱敏。
3. 跑 `go test ./internal/providers/localagent` 通过。

## 任务 2：DSH 多站点模型目录

1. 修改 `dsh/config_test.go`：原 `multiple endpoints` 由“拒绝”改为“允许”；新增多站点
   合格模型名、站点路由、跨站点同名模型、前缀冲突、缺失凭据与诊断脱敏用例。
2. 重写 `dsh/config.go` 的 `Load`：逐站点解析凭据与校验，单站点保持裸 ID + Endpoint；
   多站点生成 `<site>-<model>` ID/名称并填充 Routes；Details 按站点标注上游/凭据引用名。
3. 跑 `go test ./internal/providers/dsh ./internal/gateway ./internal/server ./cmd/model-proxy`
   定向测试；构建隔离二进制验证真实 `/api/providers/dsh/models` 与 `/dsh/v1/chat/completions`。
4. 更新 `docs/design/providers/local-agents.md`、README 状态与 `docs/design/design.md`
   增量记录。
5. 自审 → 独立子智能体审查 → 修复复核 → 提交并尝试推送。

## 任务 3：WorkBuddy 渠道校验护栏（测试先行）

1. 新增 `internal/providers/workbuddy/channel_test.go`：搬移、占位句、原文保字节、
   框架重复 no-op、第二层可见分隔、渠道拒绝判定。
2. 新增 `channel_retry_test.go`：
   - 正常请求首次发出即为搬移后的 system+user 结构（更新既有
     `TestTask7ChatRequestRulesAndHeaders` 的断言）；
   - 第一次 400/11128，第二次 200，仅重试一次；第二次正文带 ` · `，assistant 文本被
     分隔，普通 user/tools/tool_calls 参数不变；
   - 非渠道 400 不重试；两次均 11128 最终返回 invalid_request；
   - assistant-only 触发可走重试；
   - 401 既有刷新测试回归。
3. 新增 `internal/providers/workbuddy/channel.go`；修改 `upstream.go` 在编码前搬移，
   在 400 渠道拒绝时按第二层改写重试一次。
4. 跑 `go test ./internal/providers/workbuddy -run 'Test.*(Channel|Task7Chat|Refresh|401)'`
   后跑整包。
5. 更新 `docs/design/providers/workbuddy.md` 渠道校验、`docs/design/interfaces.md` §8
   遗留说明、README/HANDOFF。
6. 自审 → 独立子智能体审查 → 修复复核 → 提交并尝试推送。

## 任务 4：整体验证与收尾

- `gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`。
- 隔离实例真实 E2E：真实 DSH 配置模型列表；真实失败 system payload 经更新后的
  `/workbuddy/v1/chat/completions` 返回 200；`/dsh/v1` 走 `yofc-*` 返回文本。
- 检查用户运行中的 5678 实例未被停止/改写；临时诊断实例停止；工作树仅包含本次提交。
- 中文报告交付：改动、验证证据、独立审查结论、未完成边界。