# 默认监听 0.0.0.0 与 Provider 模型列表设计

日期：2026-12-26

## 背景与用户反馈

用户打开桌面端后尝试把监听地址设为 `0.0.0.0`，设置页显示
`保存失败：invalid_request: non-loopback host requires server.apiKey`；同时询问哪里可以查看
WorkBuddy 等 provider 的模型列表。当前实现：

- `gateway.DefaultConfig()` 默认监听 `127.0.0.1`，空访问令牌；
- 非回环监听且 `server.apiKey` 为空时，保存和启动都被拒绝（既有安全约束）；
- 桌面 provider 详情只有“概览 / 接入”两个页签，模型目录只有标准
  `/{provider}/v1/models` 和内部 `Service.Catalog`，没有通用 UI。

用户已确认采用推荐方案：**新配置默认监听 `0.0.0.0`；首次启动自动生成随机访问令牌，
设置页可复制（`/api/config` 仍只返回掩码）；已有配置不强制改写；每个 provider 详情页新增
“模型”页签。**

## 目标与范围

1. 新配置默认对全部本机地址监听（`host = "0.0.0.0"`），同时保持“非回环监听必须设置
   `server.apiKey`”的 fail-closed 校验。
2. 新配置首次启动自动生成高熵随机访问令牌，并原子持久化；后续启动复用同一令牌。
3. 设置页提供一个“复制访问令牌”按钮，让用户不必查看 `config.json` 即可配置客户端。
4. provider 详情页增加“模型”页签，按需显示该 provider 当前可调用模型；四家 provider
   （WorkBuddy、DSH、Claude Code、Codex）使用同一套通用实现。
5. 不新增对外入站协议；不改变模型别名、黑名单或对话语义；本增量只读展示模型目录，不提供
   启停/别名编辑/测试连通。

## 默认监听与首次访问令牌

### 默认值

- `gateway.DefaultConfig()` 的 `server.host` 改为 `0.0.0.0`；`port` 仍为 `5678`，
  `apiKey` 在纯结构体模板里仍为空（令牌由运行时在首次启动生成），其余默认不变。
- `normalizeConfig` 的空 host 兜底与新默认一致，使用 `0.0.0.0`。
- 已有配置中**显式保存的** `server.host` 不自动改写；比如旧配置保存了
  `127.0.0.1` 就继续监听回环。若已有配置文件没有写 host 字段，则沿用新默认 `0.0.0.0`。
- `--host` 仍是显式覆盖，`--headless` 与桌面共用同一监听和访问令牌逻辑。

### 首次启动自动生成令牌

`setupRuntime` 在 `gateway.LoadConfig` 后先记下一次性的 `freshConfig`（启动前
`config.json` 不存在），并在算出最终监听 host 后调用一个小 helper：

- 只在满足全部条件时生成：**启动前不存在 `config.json`**（全新数据目录）、最终生效的
  监听 host 不是回环、当前 `server.apiKey` 为空。
- 生成：`crypto/rand` 读 32 字节，`base64.RawURLEncoding` 编码（43 个 URL 安全字符）。
  使用可注入的 `io.Reader` 以便单测失败路径；生成失败中止启动，不继续绑定。令牌先只放在
  局部变量，尚未进入 `ConfigStore`，也没有监听或对外服务。
- `net.Listen` 成功后才通过既有 `ConfigStore.Update` 写入 `server.apiKey`
  （临时文件 + fsync + rename，0600），再继续 CLI override 的保存与后续启动步骤。这样首次
  启动即可正常监听 `0.0.0.0`，后续每次启动读到同一令牌；端口占用等 bind 失败不会留下配置。
  若 `ConfigStore.Update` 失败，共用 defer 关闭 listener 并返回错误。
- 若 `config.json` 已存在而 host 非回环、令牌为空（例如用户手工删了令牌/旧错误配置），
  仍按原逻辑报 `non-loopback host requires server.apiKey`，不偷偷生成或绕过校验。
- 若全新数据目录用 `--host 127.0.0.1` 启动，最终生效 host 是回环，不生成令牌；之后的
  行为仍与原回环免鉴权相同。若之后用 `--host 0.0.0.0` 重启用，因为配置已存在且无令牌，
  仍要求用户先在设置页设置访问令牌。
- 首次启动设置页中的“监听地址”默认值显示新默认 `0.0.0.0`，提示文案说明“首次启动
  自动生成访问令牌；非回环必须有访问令牌”。

### 访问令牌的查看/复制与安全边界

- `GET /api/config` 继续把非空 `server.apiKey` 脱敏为 `****`；新生成的令牌不通过
  管理 API 明文返回，也不写入日志、错误消息、用量记录或 provider 状态。
- `Options.Token` 回调本来就会把当前令牌放入 UI 客户端的请求头；设置页仅在
  `server.apiKey` 非空时显示“复制访问令牌”按钮，点击后调用该内存回调并将当前令牌写入
  系统剪贴板（提示“已复制访问令牌”，不回显明文）。不新增显示/导出令牌的接口。
- 数据面与控制面鉴权规则不变：`server.apiKey` 非空时，`/api/*`、`/healthz`、
  `/{provider}/v1/*` 均需 Bearer 或 `x-api-key`；非回环监听必须有令牌。

## Provider 模型列表

### 管理 API

对每个已注册 provider 增加：

`GET /api/providers/{id}/models`

- 受既有管理面鉴权中间件保护；只读，不改变配置。
- 调 `core.Service.Catalog(ctx, id)`，因此与标准 `/v1/models` 使用同一套真实目录、
  黑名单/别名过滤和 provider 缓存逻辑；WorkBuddy 可能因此按需访问上游目录，localagent
  则读取本地配置快照。
- 成功返回 200 JSON：

```json
{
  "models": [
    {
      "id": "hy3",
      "name": "HY3",
      "contextWindow": 131072,
      "maxOutput": 8192,
      "capabilities": {
        "images": true,
        "tools": true,
        "reasoning": true,
        "efforts": ["low", "high"]
      }
    }
  ],
  "disabled": [],
  "aliases": {},
  "source": "live",
  "fetchedAt": "2026-12-26T03:00:00Z"
}
```

- `disabled` / `aliases` 回传该 provider 的 `models.<id>` 策略；`models` 是
  `Service.Catalog` 的可见/可用目录（已应用禁用与别名），空目录不是错误。
- `Catalog` 返回的 `core.Error` 复用 `writeAPIError` 的既有 HTTP 映射；未知 provider
  路径仍按路由未注册的 404 处理。不在此端点输出 token、配置原文或上游错误体。

### 桌面 UI

- `providerPage` 的页签改为“概览 / 模型 / 接入”，默认仍是“概览”。
- “模型”页签内容由 `mgo.Dynamic` 监听独立的模型状态信号；在页签切换
  （`ant.TabsOnChange`）到“模型”时，为当前 provider 调用
  `GET /api/providers/{id}/models`，只加载一次当前 provider；点击“刷新模型”强制重新
  请求。不加入 2 秒 `/api/state` 轮询。
- 请求有 8 秒超时和 generation guard；切换 provider 或离开页面时忽略过期响应。每个
  provider 打开时清空旧的模型状态，避免把 A provider 的列表显示在 B 下。
- 状态：首次加载显示 spinner；失败显示明确错误和“重试模型”按钮；刷新失败但已有数据时
  提示“模型刷新失败，当前显示上次结果”并继续显示旧列表；空目录显示空表提示。
- 成功时显示“模型列表（N）”、目录来源（`live`/`cache`/`fallback`）、刷新按钮与表格：
  - 列：模型 ID、名称、上下文、最大输出、能力；
  - 能力用中文文本：工具、图片、推理；存在推理档位时追加“档位：…”。0 容量显示 `—`。
- 模型页签只读；页面原有“模型、启停与配置管理尚未接入”的提示改成明确说明：模型目录
  已只读接入，启停与 Provider 配置管理仍未接入。
- 旧 `/api/providers/{id}/models` 文档中仅 GET 的只读视图本轮落地；PATCH/别名/启停/
  测试连通等仍不在本轮范围。

## 兼容与影响

- `gateway.DefaultConfig`/`normalizeConfig` 的默认 host 改变会影响新配置和未显式写 host
  的配置；已有显式 `127.0.0.1` 配置保持原样。文档/测试需同步所有关于“默认回环”的描述。
- 首次启动新增写盘（生成令牌）；数据目录必须可写才能启动（原本 `MkdirAll` 与配置写入
  已要求可写）。`--headless` 与桌面均生效。
- 不使用新依赖；使用 Go 标准库 `crypto/rand`、`encoding/base64`。

## 验证

- 单元：默认配置 host、首次启动令牌生成/持久化/复用/错误路径；已有非回环无令牌仍拒绝；
  `--host 127.0.0.1` 全新目录不生成；`/api/config` 继续掩码；复制按钮存在性与
  `Options.Token` 回调路径。
- 管理 API：GET 模型列表 shape、别名/禁用/能力字段、错误映射、无鉴权/无令牌访问规则。
- UI：点击“模型”页签触发一次 GET 并显示四类 provider 的模型行（用 stub 服务）；错误
  + 重试；切换 provider 忽略旧响应；空列表；不纳入 2 秒轮询。
- 运行 `gofmt -l .`、`go vet ./...`、`mygo vet .`、`go mod verify`、`go mod tidy -diff`、
  `go test ./... -count=1 -timeout 10m`。在临时数据目录启动全新桌面/headless 实例，验证
  默认 `0.0.0.0`、首次生成令牌、无令牌 401/正确令牌可访问，并实际用 UI 查看四家模型
  列表（真实配置小请求只做只读目录请求）。不能用 `-race` 时如实说明环境原因。

## 非目标 / 已确认边界

- 不把 `0.0.0.0` 的非回环端口设为免鉴权；不给已存在的旧配置暗中注入令牌。
- 不做模型别名/禁用编辑、目录刷新按钮以外的管理动作、Provider 启停开关、日志 SSE、
  模型能力搜索或导出。
- 不改变前一轮 local-agent provider 的协议与已知配置边界。
