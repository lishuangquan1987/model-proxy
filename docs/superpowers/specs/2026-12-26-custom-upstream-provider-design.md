# 自定义上游 provider（阶段一：配置驱动与标准数据面）设计

日期：2026-12-26

## 目标

在本机已安装 agent 的自动模型来源之外，允许用户手动填写上游站点的 URL、API Key、协议与模型，
由 model-proxy 用既有的 OpenAI / Anthropic 标准入口暴露给下游 Agent / SDK 调用。

本阶段交付：新增内置 `custom` provider，从主配置 `providers.custom.sites` 读取站点；对外注册
`/custom/v1/*`；复用 `localagent` 的 OpenAI Chat / Anthropic Messages / Responses 上游编解码、
多站点按模型路由、凭据内存隔离与脱敏。下一阶段再提供管理 API / 桌面表单实现“在应用内填写”。

## 配置 schema

`config.json` 的 `providers.custom`（`enabled` 为既有公共字段；`apiKey` 是该 provider 的数据面网关访问
令牌，不是上游 Key）：

```json
{
  "custom": {
    "enabled": true,
    "sites": [
      {
        "id": "my-site",
        "protocol": "openai-completions",
        "baseURL": "https://api.example.com/v1",
        "apiKey": "sk-upstream",
        "auth": "bearer",
        "models": [
          {
            "id": "example-model",
            "name": "Example Model",
            "contextWindow": 128000,
            "maxOutput": 8192,
            "images": true,
            "tools": true,
            "reasoning": true,
            "efforts": ["low", "medium", "high"]
          }
        ]
      }
    ]
  }
}
```

- `sites` 非空；每个站点 `id` 必填且唯一，`baseURL` 必填且为 http(s) 绝对地址，`models` 至少一项。
- `protocol` 可选，缺省为 `openai-completions`；也支持 `anthropic-messages`、`responses`。
- `baseURL` 按上游 SDK base URL 语义填写：`openai-completions` 后追加 `/chat/completions`（填到 `/v1`），
  `anthropic-messages` 后追加 `/v1/messages`（若已以 `/v1` 结尾则只追加 `/messages`），`responses` 后追加
  `/responses`。不自动猜测插入 `/v1`，在设置提示与文档中说明。
- `apiKey` 允许为空（本机无鉴权上游如 Ollama）；非空时放 `Authorization: Bearer`；`auth` 可选
  `bearer` / `x-api-key`，缺省按协议：Anthropic → `x-api-key`，其余 → `bearer`。
- 模型元数据：`id` 必填；`name` 缺省为 `id`；`contextWindow`/`maxOutput` 未填时不伪造，保持 0；
  `tools` 缺省 `true`（可用 `false` 关闭）；`images` 缺省 `false`；`reasoning` 缺省 `false`，`efforts`
  给出即视为支持推理并暴露对应 effort 字符串。
- 纯手动模型目录，本阶段不请求上游 `/models` 自动发现；不支持的额外字段忽略。

## 对外模型命名与路由

与 DSH 多站点规则一致：

- 仅一个站点：对外模型 ID/名称 = 配置值（裸 ID），`Snapshot.Endpoint` 为单端点，兼容简单用法。
- 多个站点：对外模型 ID 与显示名加 `<站点 id>-` 前缀（如站点 `my-site` 的模型 `m` 对外为
  `my-site-m`），`Snapshot.Routes[对外 ID] = {Endpoint{站点协议/URL/key/auth}, UpstreamModel=原始 id}`。
  前缀后冲突、同站点重复模型等情况 `degraded` 并给出可读消息，不跳过站点。
- 下游：`GET /custom/v1/models`、`POST /custom/v1/chat/completions`、`POST /custom/v1/messages`、
  `POST /custom/v1/messages/count_tokens`（`/custom/v1/models` 同时支持 OpenAI/Anthropic 列表形状，
  由现有协议层决定）。鉴权仍走既有中间件：显式回环且无网关令牌时可免鉴权；设置了 `server.apiKey`
  或 `providers.custom.apiKey` 时按既有 Bearer/x-api-key 规则。用量、能力校验、别名/禁用策略自动继承。

## 存储、刷新与脱敏

- 上游配置保存在主配置 `providers.custom.sites`（与 `server.apiKey` 一样由 0600 原子写落盘）；
  不复制到 provider 私有缓存、不写入用量/日志。
- 新增 `providers.Deps.CurrentConfig func() json.RawMessage`（可选）。`setupRuntime` 为每个 provider 提供
  读取当前 `cfg.Get().Providers[id]`（去掉 `enabled`）的回调；`custom` source 每次 `Load` 读取最新配置。
  因此运行中修改配置文件仍需重启，而后续管理 API 原子更新 `ConfigStore` 后只需触发 `Refresh`
  即可热生效，无需重建 provider。
- `GET /api/config` 的脱敏扩展：`providers.custom.sites[].apiKey` 也统一替换为 `"****"`（空/缺省保持
  原样）；仅修改响应副本，不改变内存/磁盘真实值。其他 provider 顶层 `apiKey` 脱敏保持既有行为。
- 错误/状态/诊断不包含上游 Key、完整 baseURL path 或请求头；`localagent` 的全部站点密钥脱敏沿用
  （包括上游错误正文混入其他站点密钥的情况）。Details 只显示站点 id、协议与 `scheme://host`。

## 状态

- 没有站点：`needs_login`，消息提示尚未配置自定义上游站点。
- 配置 JSON 非法、站点缺 id/重复、协议未知、URL 非法、缺模型、模型前缀冲突：`degraded`，消息可读。
- 可用：`ready`；Account 为站点 id 列表（按 id 排序后拼接），Details 含每站点上游 host/协议与模型数。
- 上游 HTTP 错误码映射、流式/非流式、工具调用、思考内容、能力校验复用 `localagent`。

## 测试与验证

- `custom` 包单测：单站点裸 ID/多站点 `<site>-` 前后缀映射、每站点协议/URL/Key/Auth/上游原始 ID、
  tools 默认 true 与显式 false、推理/efforts、缺失配置→needs_login、非法配置/冲突→degraded、
  `CurrentConfig` 动态读取变化后刷新。
- `httptest` 上游集成：经 `custom.Provider.Chat` 用 OpenAI Chat 与 Anthropic Messages 协议各发一次，
  断言目标 URL、鉴权头、上游请求模型为原始 ID，客户端对外看到的模型为对外 ID；错误映射沿用。
- server：`GET /api/config` 对 `providers.custom.sites[].apiKey` 脱敏且不泄漏；原内存配置保留真实 key。
- gateway/cmd：默认配置包含启用的 `custom`；`setupRuntime` 注册 `/custom/v1` 路由；真实隔离实例
  用本地假/真实上游验证 `/custom/v1/models` 与 `/custom/v1/chat/completions` 返回 200。
- `gofmt -l .`、`go vet ./...`、`go test ./... -count=1 -timeout 10m`；独立子智能体审查后提交并推送。

## 非目标（本阶段）

- 应用内管理 API / 桌面表单（下一增量；本阶段先支持编辑 `config.json` 后重启）。
- 上游自动模型发现、自定义请求头、OAuth、mTLS、代理设置、余额查询。
- 不修改用户 DSH/profile、凭据文件或既有本地 provider 行为。
- 不改 UI 页面代码；`/api/state` 与 `/api/providers/custom/models` 自动出现，模型页签按需读取即可。