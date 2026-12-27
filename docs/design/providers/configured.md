# 配置声明型上游 provider

日期：2026-12-26

用户除了使用本机已安装 agent 的模型来源，还可以在桌面界面的“添加 Provider”表单中声明自己的上游 provider：
填写 URL、API Key、协议与模型，model-proxy 用标准 OpenAI / Anthropic 接口对外提供调用。也仍可直接编辑
`config.json`（两种方式读写同一份持久化配置）。

**这不是一个固定的 `custom` provider。** `core.Provider` 是模型来源实现接口；本能力让 provider
实例由配置声明，并由可插拔的 `providers.Driver` 接口实现构造。固定内置来源（WorkBuddy / DSH /
Claude Code / Codex）继续按 `providers.Plugin` 静态注册；用户声明的每个上游是独立 provider 实例，
有自己的 ID 与 `/<实例ID>/v1/*` 标准入口。应用内管理 API 与桌面表单均已接通（见下文“应用内管理”）。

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
- 实例 ID 来自 `providers` 的键（`[A-Za-z0-9][A-Za-z0-9._-]{0,62}`，保留内置 ID 与 `api`/`healthz`/
  `assets`/`static`/`v1` 等保留路径）；启动解析、`POST /api/providers` 与 `PUT` 统一拒绝保留路径 ID，
  也拒绝与内置 Provider 仅大小写不同的 ID（如 `WorkBuddy`）；配置里已知字段的大小写变体在读取时精确小写
  优先、多个非小写变体并存时报歧义错误，写回前清理同名大小写变体。`setupRuntime` 装配管理器和通用参数路由
  `/api/providers/:id/models`、`/:provider/v1/*`，`/api/state`、模型管理 API、鉴权、数据面路由与用量
  统计自动覆盖新增/删除的实例，无需改协议层、网关或 UI 页面代码。
- `providers.Deps.CurrentConfig` 是可选回调：动态实例注入读取当前 `providers.<id>.config` 的回调，
  每次 `Load` 读取最新配置。通过桌面/管理 API 保存时 `provideradmin.Manager` 会先校验新配置并重构
  实例、原子写盘、整体替换 `gateway.Service` 的实例表；旧实例退出路由表后保留 10s 宽限期再关闭，
  因此新增/编辑/删除立即生效，已在途的请求仍可完成；
  不监听手工改 `config.json`，手工编辑仍需重启。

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

## 应用内管理（2026-12-27）

- **桌面 UI**：概览工具栏与左栏“Providers”下方有“添加 Provider”；表单包含 Provider ID、上游协议
  （OpenAI Chat Completions / OpenAI Responses / Anthropic Messages）、启用开关、上游 URL、API Key、
   鉴权方式（跟随协议默认 / Bearer / x-api-key），以及可增删的模型列表（模型 ID 必填，可选显示名、
   上下文窗口、最大输出、图片/工具/推理能力、逗号分隔的推理档位）。模型 ID 必须是上游真实 ID；
   0 的容量视为未知；工具默认开启；填了推理档位就必须勾选“支持推理”，手工配置只有 `efforts`
   时编辑表单会自动显示为支持推理（与 `compatible` 的生效语义一致）。保存后立即生效、持久化，重启仍保留。自定义 Provider 的详情页
  右上角有“编辑配置”，编辑页可“删除 Provider”（需确认）。内置 Provider 仍为只读展示。
- **管理 API**（受 `/api/*` 鉴权）：
  - `providers.<id>.config.apiKey` 为非空时，`/api/state` 的 Provider 项额外返回非敏感布尔标记 `hasRouteAPIKey:true`
  （不返回密钥），界面接入片段据此选择占位符，随每次轮询反映会话内的新增/编辑/删除。
- `GET /api/providers/{id}/definition`：返回脱敏定义 `{id,type,enabled,config,hasApiKey}`（`hasApiKey` 始终输出 true/false）；
    `config.apiKey` 非空固定为 `"****"`，只对配置声明型实例可用，内置返回 `unsupported`。
  - `POST /api/providers`：请求体为 `{id,type,enabled,config:{baseURL,apiKey,auth,models}}`；成功 201
    `{"id":...}`。ID 必须合法且不与内置/已有 Provider 冲突。
  - `PUT /api/providers/{id}`：同样请求体，路径 ID 为准且不可改名；成功 200 `{"id":...}`。
    `apiKey` 省略/`""`/`"****"` 保留原值，`"__clear__"` 清空；创建时没有旧值，`"****"` 与 `"__clear__"` 均按空 Key 处理（不会把哨兵字符串保存成 Key）。
  - `DELETE /api/providers/{id}`：成功 200 `{"id":...,"deleted":true}`；同时删除 `models.<id>` 策略。
    删除后该 ID 的数据面与管理模型 API 立即 404，`/api/state` 不再列出。
  - 错误沿用统一错误体与 `core.ErrorCode`（非法定义 `invalid_request`，内置保护 `unsupported`，
    不存在 `not_found`）；不返回上游 API Key。
- **即时路由**：数据面与管理模型入口用参数路由，新增 ID 无需重启即可访问；鉴权按 Provider 路径
  识别当前配置的 `providers.<id>.apiKey`（数据面网关覆盖令牌仍生效）。`POST/PUT /api/providers`
  请求体上限 1 MiB。
- **校验与持久化**：UI 做即时表单校验（ID 格式、URL http(s) 且无 userinfo、至少一个非空且不重复
  模型 ID、非负整数容量、推理档位与“支持推理”的一致性、API Key 清除/替换冲突）；管理器再用真实
  `providers.Driver` 构造实例并 `Models(ctx)` 验证完整配置后才原子写 `config.json`。写盘失败会关闭
  新实例并保留旧配置/旧实例。写盘成功后整体替换实例表；旧实例退出路由后保留 10s 宽限期再关闭
  （在途请求可继续，保存/删除后的新请求立即使用新实例或 404）；未知的上游配置字段在编辑时尽量保留
  （顶层/配置 map 合并，`models[]` 元素上未建模的扩展字段按模型 id 保留；已删除模型不保留；已知字段
  写回前清理同名大小写变体）。管理器还校验上游 API Key 不含空白或控制字符（与 `server.apiKey` 一致）。
- **退出**：`appRuntime` 通过管理器的当前实例快照关闭 Provider，启动后新建的实例也会被回收。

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

- 手填上游 Key 保存在 `config.json` 的 `providers.<id>.config.apiKey`（本应用原子写 chmod 0600；Windows 上
  继承数据目录 ACL，`chmod` 不改变 NTFS DACL，建议数据目录位于仅当前用户可访问的位置），
  属于用户主动管理的上游配置。既有本地 agent 的登录态/凭据仍只留在各自文件与进程内存。
- `GET /api/config` 返回副本时，对 `providers.<id>` 内任意嵌套对象/数组中的 `apiKey`（大小写不敏感）
  的非空字符串统一替换为 `"****"`；空字符串保持 `""`，缺省保持缺省；真实内存/磁盘值不变。这覆盖顶层
  网关 `apiKey` 与 `config.apiKey`。
- 状态/诊断 Details 只显示上游 `scheme://host`（不含 URL path/查询串/用户信息）、协议与模型数；
  `Account` 展示该 host（不含凭据）。`GetConfig` 返回脱敏副本；`localagent` 对所有站点密钥脱敏，
  包括上游错误正文混入其他实例 Key 的场景。
- `compatible` 的 `core.Configurable.SetConfig` 仍返回 `unsupported`（该接口面向单字段原生
  provider）；配置声明型实例的统一编辑走 `provideradmin.Manager` 与 `/api/providers` API/桌面表单，
  沿用上述脱敏语义并即时重建实例。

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
- `internal/provideradmin`：管理器创建/更新/删除、API Key 保留/清空/脱敏、无效类型/URL/模型/保留 ID
  拒绝、内置保护、写盘后重启可读、`Service.Catalog` 即时可见；`internal/server` 覆盖管理 API
  生命周期、动态参数路由、状态 `custom` 标记、鉴权、删除立即 404；`internal/ui` 覆盖表单校验、
  API Key 语义、创建/编辑交互、通配监听地址多 IP 列表；`cmd/model-proxy` 覆盖真实 `setupRuntime`
  创建动态 Provider 后目录/聊天与退出快照关闭。
- `cmd/model-proxy`：临时配置声明 `alpha`（openai-completions）与 `beta`（anthropic-messages）两个
  实例，`setupRuntime` 后 `/api/state` 自动出现两者；`/alpha/v1/models`、`/alpha/v1/chat/completions`、
  `/beta/v1/models`、`/beta/v1/messages` 正确路由；`/custom/v1/models` 为 404；未知 type/非法 ID 启动
  报错。
- 隔离真实 E2E（无真实外部密钥）与全量测试记录见 `HANDOFF.md`。

## 非目标（当前版本）

- 上游自动模型发现、自定义请求头、OAuth、mTLS、代理设置、余额查询。
- 不新增固定命名 `custom` provider；不改变 DSH 既有行为与 UI 页面代码。
- 内置 Provider 的启用/禁用、模型别名/禁用编辑与其它管理端点仍未实现；桌面表单只管理配置声明型
  上游实例（新增/编辑/删除/启用状态随表单保存）。
