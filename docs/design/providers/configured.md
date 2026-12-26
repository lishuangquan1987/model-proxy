# 配置声明型上游 provider

日期：2026-12-26

用户除了使用本机已安装 agent 的模型来源，还可以在 `config.json` 中声明自己的上游 provider：
填写 URL、API Key、协议与模型，model-proxy 用标准 OpenAI / Anthropic 接口对外提供调用。

**这不是一个固定的 `custom` provider。** `core.Provider` 是模型来源实现接口；本能力让 provider
实例由配置声明，并由可插拔的 `providers.Driver` 接口实现构造。固定内置来源（WorkBuddy / DSH /
Claude Code / Codex）继续按 `providers.Plugin` 静态注册；用户声明的每个上游是独立 provider 实例，
有自己的 ID 与 `/<实例ID>/v1/*` 标准入口。应用内管理 API / 桌面表单为下一阶段。

## 架构

```
config.json providers.<id>.type ──► providers.Driver（Type() 匹配）
providers.<id>.config          ──► Driver.New(id, deps, config)（core.Provider）
                                            │
                                  localagent.Provider（状态/目录/路由/脱敏/错误映射）
                                            │
                         localagent.Source（配置 → Snapshot，每次 Load 读取最新 config）
```

- `providers.Driver` 接口：`Type() string` + `New(id string, deps Deps, config json.RawMessage)
  (core.Provider, error)`；`internal/providers/compatible` 提供三个实现（见下表），每个是独立的
  driver 类型，不是按 provider 名称硬编码。
- `providers.ResolveDynamic(providersConfig, builtinIDs, drivers)` 解析非内置、带 `type` 的配置声明，
  按实例 ID 排序返回 `DynamicInstance{ID, Driver, Config}`。非内置但没有 `type` 的旧未知配置块被
  忽略；非法实例 ID、未知 type 或类型字段非法会让启动返回可读错误（fail-fast）。
- 实例 ID 来自 `providers` 的键（`[A-Za-z0-9][A-Za-z0-9._-]{0,62}`）；`setupRuntime` 将内置 ID 与
  动态 ID 一起传给路由/服务，`/api/state`、`/api/providers/<id>/models`、鉴权、数据面路由与用量
  统计自动覆盖，无需改协议层、网关或 UI 页面代码。
- `providers.Deps.CurrentConfig` 是可选回调：动态实例注入读取当前 `providers.<id>.config` 的回调，
  每次 `Load` 读取最新配置；阶段一尚不监听手工改文件，编辑 `config.json` 后需要重启；后续管理 API
  原子更新配置后可调用刷新热生效。

## 协议实现（internal/providers/compatible）

| `type` | 上游协议 | 默认鉴权 | 路径追加规则（不自动插入 `/v1`） |
| --- | --- | --- | --- |
| `openai-completions` | OpenAI Chat Completions | `Authorization: Bearer` | `baseURL + /chat/completions`（OpenAI SDK base_url 通常填到 `/v1`） |
| `anthropic-messages` | Anthropic Messages | `x-api-key` | baseURL 以 `/v1` 结尾则 `+ /messages`，否则 `+ /v1/messages`；自动带 `anthropic-version: 2023-06-01` |
| `responses` | OpenAI Responses | `Authorization: Bearer` | `baseURL + /responses` |

三者共享单站点 `source`（实现 `localagent.Source`，只读取当前实例的 config 块）；协议编解码、
流式/非流式、思考内容、工具调用、能力校验、错误映射与全部密钥脱敏复用 `localagent` 和既有数据面。

## 配置

每个声明实例的公共字段仍是 `enabled`、`port`、`apiKey`（该 provider 的数据面网关访问令牌，可选，
覆盖 `server.apiKey`）、`candidate`；新增 `type` 与 `config`：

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
            "reasoning": false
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
        "models": [
          { "id": "claude-sonnet-4-5", "contextWindow": 200000, "maxOutput": 8192 }
        ]
      }
    }
  }
}
```

注意事项：

- `providers.<id>.apiKey` 是**网关入口令牌**（不可与上游 Key 混用）；上游 Key 写在
  `providers.<id>.config.apiKey`。
- `enabled` 需显式写出；缺省按现有 `ProviderCommon` 语义视为禁用。
- `config.apiKey` 可为空（无鉴权上游，如本机 Ollama）；`auth` 可选 `bearer` / `x-api-key`，缺省按协议。
- `config.baseURL` 必须是绝对 http(s) URL，不得在 URL 中放用户名/密码（用 `apiKey`）。
- `config.models` 至少一项：`id` 必填；`name` 缺省=id；`contextWindow`/`maxOutput` 未填为 0
  （不伪造容量，负数无效）；`images` 默认 false；`tools` 默认 true（可显式 false）；`reasoning`
  默认 false；`efforts` 给出即视为支持推理并原样作为 effort 字符串（去空、去重、排序）。
- 每个实例只描述一个上游端点；需要多个手动上游时声明多个实例（各自有独立 URL 前缀），不是把多个
  站点塞入一个固定 `custom` provider。DSH 多站点仍属于 DSH 一个 provider 内的路由。

## 调用

以 `yofc` 为例（provider 路径前缀取代了固定 provider 名）：

```
OpenAI SDK base_url:                 http://127.0.0.1:5678/yofc/v1
OpenAI models:                       GET  /yofc/v1/models
OpenAI chat completions:             POST /yofc/v1/chat/completions
Anthropic base_url:                  http://127.0.0.1:5678/yofc
Anthropic messages:                  POST /yofc/v1/messages
Anthropic count_tokens:              POST /yofc/v1/messages/count_tokens
```

模型 ID 就是该实例 `config.models[].id` 配置原值（裸 ID；不同实例由 URL 前缀隔离，不添加
`<站点>-` 前缀）。鉴权规则同其他 provider：显式回环、无 `server.apiKey` 时可免鉴权；设置了
`server.apiKey` 或 `providers.<id>.apiKey` 时按既有 Bearer / x-api-key 校验。模型别名/禁用策略在
`models.<实例 id>` 下生效。

## 凭据、脱敏与存储

- 手填上游 Key 保存在 `config.json` 的 `providers.<id>.config.apiKey`（本应用原子写 chmod 0600），
  属于用户主动管理的上游配置。既有本地 agent 的登录态/凭据仍只留在各自文件与进程内存。
- `GET /api/config` 返回副本时，对 `providers.<id>` 内任意嵌套对象/数组中的 `apiKey`（大小写不敏感）
  的非空字符串统一替换为 `"****"`；空字符串保持 `""`，缺省保持缺省；真实内存/磁盘值不变。这覆盖顶层
  网关 `apiKey` 与 `config.apiKey`。
- 状态/诊断 Details 只显示上游 `scheme://host`（不含 URL path/查询串/用户信息）、协议与模型数；
  `Account` 展示该 host（不含凭据）。`GetConfig` 返回脱敏副本；`localagent` 对所有站点密钥脱敏，
  包括上游错误正文混入其他实例 Key 的场景。
- `Configurable.SetConfig` 阶段一返回 `unsupported`（提示修改配置后重启）；管理 API/表单在下一阶段，
  沿用上述脱敏语义与 `CurrentConfig` 热刷新接缝。

## 状态与错误

- 动态实例 `config` 为空/null：`needs_login`，提示尚未配置上游 baseURL、API Key 与模型。
- config JSON 非法、baseURL 为空/非法、无模型、模型 id 为空/重复、容量为负、未知 auth：`degraded`，
  可读错误且不含密钥。
- 可用：`ready`；详情含上游 host、协议、模型数。未知模型（经标准入口）由 gateway 目录预检返回
  `not_found`；上游 HTTP 错误按既有错误码映射，流式/非流式、工具调用与思考内容复用 `localagent`。

## 验证

- `internal/providers`：`Definition` 解析、`ResolveDynamic` 选择 Driver、排序、跳过无 `type` 的未知
  配置、未知 type/非法 ID/非字符串 type 报错、`DriverMap` 重复/空类型报错。
- `internal/providers/compatible`：三种 Driver 的 `Type()`；单实例配置解析、默认与显式鉴权、模型
  元数据/能力默认值、非法配置状态、`CurrentConfig` 刷新、`GetConfig` 脱敏；`httptest` 上游验证
  OpenAI Chat / Anthropic Messages / Responses 三条路径的 URL、鉴权头、上游模型 ID 与流式文本。
- `internal/server`：嵌套 `config.apiKey` 脱敏、空/缺省保持、真实存储不改。
- `cmd/model-proxy`：临时配置声明 `alpha`（openai-completions）与 `beta`（anthropic-messages）两个
  实例，`setupRuntime` 后 `/api/state` 自动出现两者；`/alpha/v1/models`、`/alpha/v1/chat/completions`、
  `/beta/v1/models`、`/beta/v1/messages` 正确路由；`/custom/v1/models` 为 404；未知 type/非法 ID 启动
  报错。
- 隔离真实 E2E（无真实外部密钥）与全量测试记录见 `HANDOFF.md`。

## 非目标（阶段一）

- 应用内管理 API 与桌面表单（下一阶段；当前编辑 `config.json` 后重启）。
- 上游自动模型发现、自定义请求头、OAuth、mTLS、代理设置、余额查询。
- 不新增固定命名 `custom` provider；不改变 DSH 既有行为与 UI 页面代码。