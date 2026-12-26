# 配置声明型上游 provider 架构调整（阶段一）设计

日期：2026-12-26

## 背景与修正

用户需要在“读取本机已安装 agent 的模型”之外，手动填写上游 URL、API Key、协议与模型，并经标准
OpenAI / Anthropic 入口提供给下游调用。

**不新增一个固定的 `custom` provider。** Provider 是现有 `core.Provider` 接口的实现；本调整让
provider 实例可以由配置声明，并由可插拔的协议实现（`providers.Driver` 接口）构造：

- 固定内置来源（WorkBuddy / DSH / Claude Code / Codex）继续按 `providers.Plugin` 静态注册；
- 用户在 `config.json` 的 `providers` 下声明新的 provider 实例：`providers.<实例ID>.type` 选择一个
  `providers.Driver` 实现，`providers.<实例ID>.config` 是该实现的配置块；
- 每个声明实例拥有自己的 provider ID 与标准数据面 `/ <实例ID>/v1/*`（无空格，实际路径
  `/<实例ID>/v1/models`、`/chat/completions`、`/messages` 等），不需要也不能用固定的 `custom` 名。

DSH 多站点是 DSH 一种 provider 内部的多个路由；在本调整中用户手动填写的每个上游是独立的
provider 实例（例如 `yofc`、`my-openai`）。各实例模型的命名空间由 URL provider 前缀隔离，因此
实例内模型 ID 保持配置原值，不再加站点前缀。

## 接口与注册架构（internal/providers）

```go
// Driver 是可由配置声明实例化的 provider 实现（例如一种上游协议的适配器）。
type Driver interface {
    // Type 对应 providers.<id>.type 的值，用于选择实现。
    Type() string
    // New 用配置中的实例 ID、进程依赖和该实例的 config 块构造一个 core.Provider。
    New(id string, deps Deps, config json.RawMessage) (core.Provider, error)
}

// Definition 是配置声明型 provider 的通用外壳。
type Definition struct {
    Type   string          `json:"type"`
    Config json.RawMessage `json:"config"`
}

// ResolveDynamic 解析 providers 中非内置、带 type 的配置块，返回按 ID 排序的实例。
// 非内置但没有 type 的未知配置块被忽略（兼容旧配置里的未知键）。
func ResolveDynamic(providers map[string]json.RawMessage, builtinIDs map[string]struct{}, drivers map[string]Driver) ([]DynamicInstance, error)
```

- `DynamicInstance{ID, Driver, Config}` 是解析结果；`providers.Deps` 增加可选
  `CurrentConfig func() json.RawMessage`：动态实例由 `setupRuntime` 注入读取当前
  `providers.<id>.config` 的回调，供后续热更新使用；内置实例仍使用原语义。
- 实例 ID 取自 `providers` 的键：必须匹配 `[A-Za-z0-9][A-Za-z0-9._-]{0,62}`，不能与内置 ID 重复
  （内置 ID 在解析时直接跳过动态处理）。非法 ID、未知 `type` 或无法解析的 Definition 使
  `setupRuntime` 返回可读错误（fail-fast，避免配置看似生效但路由不存在）。
- `setupRuntime` 的 provider 列表 = 内置插件（按既有顺序）+ 动态实例（按 ID 排序）；每个实例用
  自己的 `Deps{DataDir: <dataDir>/providers/<id>}` 构造；`server.NewRouterWithAddress` 的
  providerIDs、鉴权、数据面路由、`/api/state` 与 `/api/providers/{id}/models` 自动覆盖动态 ID，
  无需改协议层、网关或 UI 页面代码。

## 协议实现（internal/providers/compatible）

三个类型各自实现 `providers.Driver`（共享一个单站点 source 实现，仅协议与默认鉴权不同）：

| `type` | Driver 实现 | 上游协议 | 默认鉴权 |
| --- | --- | --- | --- |
| `openai-completions` | OpenAI Chat 实现 | `localagent.ProtocolOpenAIChat` | `Authorization: Bearer` |
| `anthropic-messages` | Anthropic Messages 实现 | `localagent.ProtocolAnthropic` | `x-api-key` |
| `responses` | OpenAI Responses 实现 | `localagent.ProtocolResponses` | `Authorization: Bearer` |

- 每个 Driver 的 `New(id, deps, config)` 构造 `core.Meta{ID: id, Name: id, Description: ...}` 的
  `localagent.Provider`；`source` 实现 `localagent.Source`，每次 `Load` 通过 `Deps.CurrentConfig`
  （若提供）读取最新 config 块并转换为 `localagent.Snapshot`（单 `Endpoint` + 模型列表）。
- 协议编解码/流式/工具调用/思考内容/能力校验/错误映射与密钥脱敏全部复用 `localagent`。

## 配置 schema

```json
{
  "providers": {
    "yofc": {
      "enabled": true,
      "type": "openai-completions",
      "config": {
        "baseURL": "https://ai-router.yofc.com",
        "apiKey": "sk-upstream-key",
        "auth": "bearer",
        "models": [
          {
            "id": "deepseek-v4.1-flash-1217",
            "name": "deepseek-v4.1-flash-1217",
            "contextWindow": 1000000,
            "maxOutput": 128000,
            "images": true,
            "tools": true,
            "reasoning": false,
            "efforts": []
          }
        ]
      }
    },
    "my-anthropic": {
      "enabled": true,
      "type": "anthropic-messages",
      "config": {
        "baseURL": "https://api.anthropic.com",
        "apiKey": "sk-ant-...",
        "models": [{ "id": "claude-sonnet-4-5", "contextWindow": 200000, "maxOutput": 8192 }]
      }
    }
  }
}
```

- 实例级公共字段仍是 `enabled`、`port`、`apiKey`（该实例可选的数据面网关访问令牌，覆盖
  `server.apiKey`）、`candidate`；`type` 与 `config` 为新增的声明包装。`apiKey` 是网关入口令牌，
  **不是**上游 Key；上游 Key 在 `config.apiKey`。
- `enabled` 与其他 provider 一样需显式写出；缺省视为禁用（与现有 `CommonOf` 语义一致）。
- `config` 字段（三个内置 Driver 共用）：
  - `baseURL`：必填、绝对 http(s) URL，不得含 URL 用户信息；按上游 SDK base URL 语义填写。
  - `apiKey`：可选；空表示无鉴权上游（如本机 Ollama）；只用于请求该 provider 的上游。
  - `auth`：可选，`bearer` 或 `x-api-key`；缺省按上表协议默认。
  - `models`：必填且至少一项；`id` 必填，`name` 缺省=id，`contextWindow`/`maxOutput` 缺省 0
    （负数无效），`images` 缺省 false，`tools` 缺省 true（可显式 false），`reasoning` 缺省 false，
    `efforts` 给出即视为支持推理并原样作为 effort 字符串（去空、去重、排序）。
- `type` 三种路径语义（复用 localagent，不自动插入 `/v1`）：`openai-completions` 在 baseURL 后
  追加 `/chat/completions`（OpenAI SDK base_url 通常填到 `/v1`）；`anthropic-messages` 对以
  `/v1` 结尾的 baseURL 追加 `/messages`，否则追加 `/v1/messages`；`responses` 追加 `/responses`。

## 凭据、脱敏与存储

- 手填上游 `apiKey` 保存在 `config.json` 的 `providers.<id>.config.apiKey`（本应用原子写 chmod 0600）。
  这是用户主动管理的上游配置；既有本地 agent 的登录态/凭据仍只留在其自身文件与进程内存。
- `GET /api/config` 返回副本时：`providers.<id>.apiKey` 与 `providers.<id>` 内任意嵌套对象的
  `apiKey`（如 `config.apiKey`）非空字符串都替换为 `"****"`；空字符串保持 `""`、缺省保持缺省；
  真实值只在内存/磁盘。该递归脱敏取代仅顶层的行为，兼容既有测试并覆盖新嵌套。
- 状态/诊断 Details 只显示上游 `scheme://host`（不含 URL path/查询/用户信息）、协议与模型数；
  `localagent` 对全部密钥脱敏（含上游错误正文混入密钥的场景）；`GetConfig` 返回脱敏副本。
- 阶段一 `SetConfig` 返回 unsupported；应用内管理 API/桌面表单为下一阶段，通过更新
  `ConfigStore` 的对应实例配置并触发刷新实现热生效；编辑 `config.json` 仍需要重启。

## 状态与错误

- 动态实例 `config` 为空/null：`needs_login`，提示尚未配置上游 URL、API Key 与模型。
- 配置解析失败/缺 baseURL/非法 URL/未知 auth/缺 models/模型为空或重复/容量为负：`degraded`，
  可读错误且不含密钥。
- 可用：`ready`；Details 含上游 host、协议、模型数。
- 上游 HTTP 错误映射、流式/非流式、能力校验与用量记录继承 `localagent`/gateway；`/api/providers/<id>/models` 对动态实例返回其模型目录。

## 测试与验证

- `providers`：`Definition` 解析、`ResolveDynamic` 选择 Driver、忽略未知无 type 配置、未知 type/
  非法 ID 报错、按 ID 排序、内置 ID 不被当作动态实例。
- `compatible`：OpenAI Chat / Anthropic Messages / Responses 三种 Driver 各经 `httptest` 上游验证：
  路径、鉴权头（含默认与显式 auth）、上游原始模型 ID、`/models` 元数据与工具/推理能力、单实例
  模型保持裸 ID、动态 `CurrentConfig` 更改后刷新、非法配置状态/无密钥泄漏。
- `server`：`/api/config` 对 `providers.<id>.config.apiKey`、`providers.<id>.apiKey`、任意嵌套
  `apiKey` 脱敏；空/缺省保持；真实存储不改。
- `cmd/model-proxy`：临时数据目录声明两个不同 `type` 的动态 provider（如 `alpha` 用
  openai-completions、`beta` 用 anthropic-messages），`setupRuntime` 注册 `/alpha/v1` 与
  `/beta/v1`，`/api/state` 自动出现两者，`/alpha/v1/models` 与 `/alpha/v1/chat/completions`
  走来源正确上游并返回 200；未知 type / 非法实例 ID 启动报错。
- 隔离真实 E2E（无外部密钥）：新构建 exe 读取临时 data-dir，把本机隔离网关 `/workbuddy/v1`
  作为 `type=openai-completions` 的 `manual` provider 上游，验证 `/manual/v1/models` 与
  `/manual/v1/chat/completions` 200/`OK`；不再存在 `/custom` 入口。
- `gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`；独立子智能体审查后提交并推送。

## 非目标（本阶段）

- 应用内管理 API、桌面表单（下一阶段；当前编辑 `config.json` 后重启）。
- 上游自动模型发现、自定义请求头、OAuth、mTLS、代理设置、余额查询。
- 固定命名 `custom` 或 `<站点>-` 前缀的聚合 provider 不再新增；不改变 DSH 既有行为。