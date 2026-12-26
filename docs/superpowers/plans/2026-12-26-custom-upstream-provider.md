# 自定义上游 provider（阶段一）实现计划

参考设计：`docs/superpowers/specs/2026-12-26-custom-upstream-provider-design.md`

## 任务 1：配置读取与路由（TDD）

1. 新增 `internal/providers/custom/config_test.go`，先写失败用例：
   - 单站点 `openai-completions`：裸模型 ID/名称、Ednpoint 字段、tools 默认 true/显式 false、images/
     reasoning/efforts、contextWindow/maxOutput 缺省为 0、空 apiKey 允许、空 protocol 默认 openai-completions。
   - 多站点（OpenAI + Anthropic + Responses）：对外 `<site>-` ID/名称、Routes 每项原始 UpstreamModel、
     各自 protocol/baseURL/key/auth、Account 与 Details、无密钥/无 URL path 泄漏。
   - 冲突：重复 site id、前缀后模型名冲突、缺 id/缺 baseURL/非法 URL/缺 models/未知 protocol → degraded；
     无 sites → needs_login；bad JSON → degraded。
   - 动态 `CurrentConfig`：回调返回新配置后再次 Load/Refresh 得到新目录，无需重建 provider。
2. 新增 `internal/providers/custom/config.go` + `provider.go`：
   - `Kind`：id `custom`、中文名称/说明。
   - `New` 使用 `providers.Deps.CurrentConfig`（nil 时用传入 raw）构造 `localagent.Source`。
   - `Load` 解析 sites、校验、映射模型能力、构造单 Endpoint 或多 Routes，复用 `localagent` 全部
     脱敏/校验/错误映射；`GetConfig` 返回脱敏副本，`SetConfig` 返回 unsupported（管理 API 下一阶段）。

## 任务 2：注册与默认配置

1. `internal/providers/registry.go` 的 `Deps` 增加可选 `CurrentConfig func() json.RawMessage` 并注明语义。
2. `cmd/model-proxy/main.go` 的 plugins 注册 `custom`（放最后），并为每个插件注入
   `CurrentConfig`（返回当前 `cfg.Get().Providers[id]` 去 enabled 的副本）。
3. `internal/gateway/config.go` `DefaultConfig().Providers` 增加 `"custom": {"enabled":true}`；
   更新 `internal/gateway/config_test.go` 默认 provider 断言。

## 任务 3：嵌套密钥脱敏

1. `internal/server/server_test.go` 新增 custom 配置脱敏用例：`providers.custom.apiKey` 与
   `providers.custom.sites[].apiKey` 都变 `"****"`，空值保持空、无值不补，真实值保留在 store。
2. 修改 `internal/server/server.go` 的 `maskedConfig`/`maskProviderAPIKey`：对任意 provider 的
   `sites[]` 中 apiKey 深度脱敏（仅响应副本）。保持其他既有测试不变绿。

## 任务 4：路由/端到端验证

1. 新增 `internal/providers/custom/provider_test.go`（或 config_test 内）用 `httptest` 上游验证
   OpenAI Chat 与 Anthropic Messages 的 URL/鉴权头/上游原始模型 ID、下游目录/路由 ID。
2. `cmd/model-proxy` 新增（或扩展）runtime 测试：临时 data-dir 写 `providers.custom.sites` 指向
   httptest 上游，`setupRuntime` 后 `/custom/v1/models`、`/custom/v1/chat/completions` 返回 200。
3. 真实隔离 E2E：临时 data-dir + 新构建 exe，`providers.custom.sites` 将本机隔离网关的
   `/workbuddy/v1` 作为 OpenAI 兼容上游（无需真实外部密钥），验证 `/custom/v1/models` 与
   `/custom/v1/chat/completions` 返回 200/`OK`。
4. 文档：新增 `docs/design/providers/custom.md`，更新 `README.md` 入口与状态、`docs/design/design.md`
   schema/目录/增量、`HANDOFF.md` 新章节；`/api/config` 脱敏说明同步到 `docs/design/api.md`（如涉及）。

## 任务 5：收尾

- `gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`。
- 自审 → 未参与实现子智能体只读审查 → 修复复核 → 提交并推送 `main`。
- 目标尚未全部完成（管理 API / 表单未做）：保持 goal active，在报告中说明本阶段进展与下一增量。