# 配置声明型上游 provider（阶段一）实现计划

参考设计：`docs/superpowers/specs/2026-12-26-configurable-upstream-providers-design.md`

## 任务 1：接口与动态实例解析（internal/providers）

1. 新增 `internal/providers/registry_test.go`：
   - `DecodeDefinition`：`type` + `config` 解析，无 `type` 视为非动态，非法 type 类型报错。
   - `ResolveDynamic`：选择 Driver、按 ID 排序、跳过内置 ID 与未知无 type 配置；未知 type、非法实例
     ID 返回可读错误；多个实例同一 driver 可复用；空 config 保留。
2. `internal/providers/registry.go` 增加 `Driver` 接口、`Definition`、`DynamicInstance`、
   `DecodeDefinition`、`ResolveDynamic`，保留既有 `Plugin`/`Deps`（`Deps` 增加可选
   `CurrentConfig func() json.RawMessage`）。

## 任务 2：协议实现（internal/providers/compatible，测试先行）

1. 新增 `config_test.go` / `provider_test.go`：三个 Driver 的 `Type()`；单站点 config 读取（裸模型 ID、
   默认/显式字段、失败状态）；`httptest` 上游验证 OpenAI Chat、Anthropic Messages、Responses
   三条 Chat 路径的 URL、鉴权头（默认/显式 auth）、上游 model 原始 ID、模式能力与动态刷新；
   `GetConfig` 脱敏。
2. 新增 `compatible` 包：
   - `Drivers() []providers.Driver` 返回三个独立实现（openai-completions、anthropic-messages、
     responses），各自实现 `Type()` 与 `New(id, deps, config)`。
   - 共享单站点 `source`（实现 `localagent.Source`），读取 config 块
     `{baseURL, apiKey, auth, models}` 到 `localagent.Snapshot`；每次 Load 读
     `deps.CurrentConfig`（若提供），无则用构造时 config。
   - 单实例裸模型 ID；缺失/非法配置按要求返回 needs_login/degraded；Details 只含 host/协议/模型数。

## 任务 3：组装与路由（cmd/model-proxy）

1. 更新 `setupRuntime`：内置插件按原逻辑；调用 `providers.ResolveDynamic(cfgNow.Providers, builtinIDs,
   driverMap)`，校验失败返回错误；为动态实例注入 `Deps.CurrentConfig` 读取最新
   `providers.<id>.config`；把动态 ID 按 ID 排序追加到 providerIDs 与 prov；注册
   `compatible.Drivers()`。
2. 新增 runtime 测试：两个不同 type 的动态 provider（`alpha` openai-completions、`beta`
   anthropic-messages）指向各自 httptest 上游；`/api/state` 包含两者、`/alpha/v1/models` 裸模型 ID、
   `/alpha/v1/chat/completions` 正确路由；`/custom/v1/models` 为 404（无固定 custom provider）；
   未知 type、非法 ID 的 setup 失败测试。
3. 删除临时被否定的 `internal/providers/custom` 代码与旧 spec/plan（已在本次文档修订中删除旧文档）。

## 任务 4：嵌套脱敏（server）

1. 修改 `internal/server/server.go` `maskProviderAPIKey`：递归脱敏 `providers.<id>` 内任意嵌套对象
   的 `apiKey`（含 `config.apiKey`），保留空串/缺省；顶层 provider key 行为不变。
2. 新增 server 测试：`providers.manual.config.apiKey` 脱敏、空/缺省保持、真实 store 未变；既有测试全绿。

## 任务 5：文档与验证

- 新增 `docs/design/providers/configured.md`（配置声明型上游、Driver 接口、配置与使用示例）；
  更新 README 入口/状态/决策，`docs/design/design.md`（schema、目录、增量、凭据例外）、
  `docs/design/api.md` 脱敏、`docs/design/ui.md` 只读说明、`HANDOFF.md` 新章节。
- `gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`。
- 隔离真实 E2E：临时 data-dir 中声明动态 provider（如 `manual`）指向本机隔离网关的
  `/workbuddy/v1`（或本地假上游），验证 `/manual/v1/models` 与 `/manual/v1/chat/completions`
  200；确认无 `/custom` 路由。
- 自审 → 未参与实现子智能体只读审查 → 修复复核 → 提交并推送 `main`。
- 目标未全部完成（应用内管理 API/表单为下一阶段）：保持 goal active，本轮报告阶段进展与下一增量。