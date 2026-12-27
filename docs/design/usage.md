# Token 消耗统计

## 1. 目标与原则

- 每次推理请求写一条记录：输入/输出 token、provider、模型、协议、状态、耗时。
- **完全自己统计，不读取上游 `usage`**：上游返回的 usage 字段一律忽略，不入库、不展示。
- **统计对象是网关看到的请求与响应**：输入来自 `core.ChatRequest`，输出来自本次请求实际发出的 `StreamEvent` 增量。
- **对外响应合成 usage**：为满足 OpenAI / Anthropic SDK 的协议契约，协议层用本地 `heuristic-v1` 计数合成对客户端的 `usage` 字段（OpenAI `chat.completion.usage` / `stream_options.include_usage=true` 末尾 chunk；Anthropic `message_start.message.usage`、`message_delta.usage`）。数据流见 `interfaces.md` 第 2.1 节：`message_start` 填 `input_tokens`，协议层边编码边暂存事件文本，`EventFinish` 时计算 `output_tokens` 并清空暂存；合成仅用于对外协议，不重复写 UsageRecord、不落盘。内部仍完全忽略上游 usage，不入库、不展示，UI 明确标注本地口径（A6）。
- **口径统一、可追溯**：默认使用统一本地计数器 `heuristic-v1`，每条记录用 `Counter` 字段标注算法版本；将来可替换模型专属 tokenizer，历史数据仍可解释。
- **范围**：`count_tokens`、模型列表、健康检查、管理接口不算消耗；只统计数据面的推理请求（含 UI「测试连通」发出的测试消息，会明确告知用户产生消耗）。
- **本地存储、无内容**：只存计数和元数据，不存 prompt 或响应内容，不上报。
- 与请求日志共用同一份记录：一条请求只记一次。
- 按**本地时区**切日（“今日”指本机自然日）；存储时间统一用 UTC RFC3339。

## 2. 数据模型

```go
// internal/usage
type UsageRecord struct {
	ID             string
	Time           time.Time // UTC (RFC3339)
	Provider       string
	Protocol       string // openai | anthropic
	RequestedModel string // 客户端请求的原始模型名（可为别名）
	Model          string // resolved upstream model id

	InputTokens  int
	OutputTokens int
	Counter      string // counting method, e.g. heuristic-v1

	Stream     bool
	Status     string // ok | error | cancelled
	HTTPStatus int
	ErrorCode  string // core.Error.Code; empty on success
	ErrorSummary string // 脱敏摘要，≤200 字节

	DurationMs   int
	FirstTokenMs int // 首个 text_delta / reasoning_delta / redacted_thinking / tool_call_* 事件耗时；非流式同样记录
}
```

- 只存 `InputTokens` 和 `OutputTokens`，总量由两者相加。
- 不再有 `Estimated` 字段：所有值都来自本地计数器，统一由 `Counter` 标明口径。
- `RequestedModel` 与 `Model` 都记录：统计按实际上游模型汇总，同时保留客户端原始请求名。
- 未到达上游的失败（provider 不存在、模型被禁用、参数错误）也记录，token 记 0，计入请求数与错误数。协议层 JSON 解析失败通过 `core.Service.RecordParseError` 入账，保证「一次请求一条记录」、不重复。
- 客户端中断或上游中途报错：按已计输入与已产生的输出记录，`Status` 标 `cancelled` / `error`；禁用超时取消记 `cancelled` / `code=provider_disabled`。

## 3. 自统计规则（`heuristic-v1` 精确公式，A28）

- **忽略上游 usage**：wire 层忽略上游 SSE/JSON 中的 usage 字段（不解析、不传递）；`core.StreamEvent` 不再有 `Usage` 字段。
- **文本切分**：所有文本先按 rune 分类：
  - CJK 范围 `U+4E00–U+9FFF`、`U+3400–U+4DBF`、`U+F900–U+FAFF`、`U+3000–U+303F`、`U+FF00–U+FFEF`、`U+20000–U+2FA1F`：1 token/字；
  - 其余所有字符（含空白、标点）合并后 `ceil(非CJK字符数 / 4)`；不剔除空白/标点；
  - 每段独立向上取整。
- **输入计数**（统计交给 provider 的 `core.ChatRequest`）：
  ```
  InputTokens =
      Σ per message (
          4  // 每条消息固定结构开销
          + CountText(text)
          + CountText(thinking)
          + Σ per tool_call (4 + CountText(Name) + CountText(string(Arguments)))
          + CountText(tool_result.Content)
          + Σ per image 256
      )
      + Σ per tool (CountText(Name) + CountText(Description) + CountText(string(Schema)))
  ```
  - 角色名（system/user/assistant/tool）不另计；tools 定义条目无额外固定开销；图片仅输入 `PartImage` 计 256 token/张，data URI 与 http URL 同价，多轮重复出现每张都计。
  - 多轮对话按「每次请求完整 messages」计数（历史每轮重复计入；文档口径为「按请求累积」）。
- **输出计数**（统计本次请求实际发出的 `StreamEvent`）：
  ```
  OutputTokens =
      CountText(累积 text_delta)
      + CountText(累积 reasoning_delta)
      + Σ per tool_call (CountText(ToolName) + CountText(累积 ArgsDelta))
  ```
  - reasoning 与 text 分别累积后各自取整再相加；`signature_delta` 不计；不统计协议封装字段。
- **整体取整与丢弃**：输出先按字段累积文本，请求结束时统一计数；计数后丢弃文本，不落盘。
- **接口与可替换性**：

```go
// internal/tokens
type Counter interface {
	Name() string
	CountText(text string) int
	CountImage(img core.Image) int
}
```

- **一次请求一条记录**：在 `Service.Chat` 入口创建 UsageRecord 并 `defer` + `sync.Once` 一次性落盘；usage 采集与下游协议写结果解耦（客户端断开时仍入账）；协议适配器不写统计。
- **禁用 10s 宽限期**：禁用瞬间进入 `stopping`，在途流继续透传与计数，不主动 cancel；仅 10s 到期或退出收尾 cancel 上游时，由 `defer + sync.Once` 以 `cancelled` / `code=provider_disabled` 落一条记录；新请求立即 404 且不进入 `Service.Chat`。
- **入账时机**：进入 `provider.Chat` 即计输入；预检失败（provider 不存在、模型被禁用、参数错误）token 记 0；客户端中断或上游报错时按已计输入与已有输出入账；401 刷新重试算同一次请求、一条记录。
- **非流式**：与流式同路径，协议层聚合事件不影响统计；`FirstTokenMs` 同样以首个内容事件为准。
- **Provider 不感知统计**：新 provider 只要正常 emit text / reasoning / tool_call 事件，就自动获得统计。

## 4. 存储与保留

- 追加式 JSONL，按**写入时刻的本地日期**分文件：`<dataDir>/usage/YYYY-MM-DD.jsonl`，每行一条 `UsageRecord`（`Time` 存 UTC RFC3339）。
- 不引入数据库（保持纯 Go、无 cgo、零额外依赖）；启动时加载保留期内的文件到内存聚合。
- 损坏或截断的行跳过并计数，不影响其他记录；文件按日轮转。追加使用 `O_RDWR` 并 `Seek` 到末尾（Store 内已串行化）：若原文件末尾缺少换行，先补一个换行隔离残行；短写/写失败时截断回滚到原长度并返回错误。不使用 `O_APPEND` 是因为 Windows 上该标志的句柄没有 `FILE_WRITE_DATA`，`Truncate` 回滚会 Access denied。
- 保留期可配，默认 90 天，最大 3650 天（配置加载与运行时统一 clamp）；启动时和跨日时清理过期文件并刷新内存聚合。过期文件删除失败（例如 Windows 上被其他进程占用）只记 warn、不阻断启动或新记录写入，并排除在内存快照外。
- 容量假设：按 90 天 × 1000 请求/天（约 9 万条 ≈ 45MB 内存）设计；超过 20 万条时告警并降级为「最近 30 天明细 + 90 天按日聚合」（A29）仍是**尚未实现的设计目标**，当前为全量内存聚合与导出。
- 导出 CSV 直接由记录生成（UTF-8，带表头）。文本单元格若以 `=`、`+`、`-`、`@`（含前导空白变体）或制表符/回车开头，前置单引号中和公式，避免被表格软件执行；数值列不受影响。`ErrorSummary` 在入内存/落盘前统一清洗非法 UTF-8 字节（替换为 U+FFFD），使内存与重载后一致、CSV 始终为合法 UTF-8。
- 配置块：

```json
{
  "usage": {
    "enabled": true,
    "retentionDays": 90,
    "debugDetails": false
  }
}
```

- `debugDetails` 默认 false；开启后仅在内存环形缓冲保留最近 100 条脱敏请求/响应摘要，不落 JSONL、不进持久化 API、重启清空，通过 `GET /api/logs/debug` 读取，UI 显示黄色警告（A30）——**当前版本尚未实现该环形缓冲与端点，仅为保留字段**。

## 5. 聚合与查询接口

聚合维度：本地日期、provider、模型、协议、`Counter`。指标：请求数、成功/错误/取消数、输入 token、输出 token、合计、平均耗时、平均首字耗时。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/api/usage?range=today\|7d\|30d&from=&to=&groupBy=day\|provider\|model\|protocol\|counter` | 概览、趋势与排行；`from/to` 优先于 `range`（默认 `today`），`groupBy` 默认 `day` 且仅决定 `Items` 分组 |
| `GET` | `/api/usage/export?from=&to=&groupBy=` | 无 `groupBy` 导出明细 CSV；有 `groupBy` 导出聚合 CSV |
| `POST` | `/api/usage/reload` | 重新加载保留期内 JSONL 到内存聚合 |

- `7d` / `30d` 为**含今日的 N 个本地自然日**；`from` / `to` 为闭区间；`from/to` 优先于 `range`（默认 `today`）；`groupBy` 默认 `day`（A29）。响应固定结构（小写驼峰，详见 `api.md` 的 `UsageSummaryView`）：`{"total":<聚合汇总>,"byDay":[...],"byProvider":[...],"byModel":[...],"byProtocol":[...],"items":[...]}`，`groupBy` 仅决定 `items` 的分组维度（概览取 `total`/`byDay`/`byProvider`，统计页排行取 `items`）。
- 明细 CSV 列顺序按 `UsageRecord` 字段顺序，`Time` 为 UTC RFC3339；聚合 CSV 列：`date,provider,model,protocol,counter,requests,input_tokens,output_tokens,total_tokens,avg_duration_ms,avg_first_token_ms`，按日期 + 维度升序；未出现在 `groupBy` 中的维度列输出 `*`。
- 响应里的 token 都是整数；界面展示可缩写成 `1.2M`（≥1000 用 K/M/B 保留 1 位小数），悬停显示精确整数值。
- “今日”与日期范围按本机时区计算；记录时间保持 UTC。
- 统计接口只读内存聚合，不扫描磁盘；重新加载通过重启或 `POST /api/usage/reload` 触发。
- 不计算金额：v1 只统计 token，不臆造费用。

## 6. 界面

- **概览**：今日输入 / 输出 / 合计 token、今日请求数、错误数；与昨日对比放到 M4。
- **统计页**：时间范围（今日 / 近 7 天 / 近 30 天 / 自定义）；按日趋势图（`ant.ChartPlot` 自绘输入、输出双色堆叠柱状图）；按 provider 和按模型的排行表（请求数、输入、输出、合计、占比）；导出 CSV。
- **请求日志**：每行显示输入 / 输出 token；SSE `GET /api/logs/stream` 实时推送 + 首屏 `GET /api/logs?limit=200&...`；可按 provider、模型、状态、协议筛选；点击打开详情抽屉展示 `UsageRecord` 全字段 + Counter 口径提示。
- 统一标注“本地统计 · `heuristic-v1`”（悬停说明口径），不出现逐条“估算”图标；帮助文案说明它不等同于各厂商 tokenizer 的精确值。
- 无数据时显示空状态，不显示虚假的 0 趋势图。

## 7. 边界与测试

- **不读取上游 usage**：即使上游返回了 usage，也不解析、不入库、不出现在 API 与 UI 中；但协议层用本地 `heuristic-v1` 合成对外 `usage` 字段。`redacted_thinking` 的 opaque `data`（通常 base64）按文本口径计入输出 token 与首个内容事件耗时，这是本地估算而非精确计费值。
- 重复计数由“一次请求一次性写记录”保证；重试（如 401 后刷新令牌重试）算同一次请求、一条记录。
- 客户端中断、上游中途报错、非流式请求都要有记录；中断时只计已产生的输出。
- 跨日：文件按写入时刻本地日期轮转，聚合也按本地日期切分；记录时间保持 UTC RFC3339。
- 隐私：响应文本只在内存中临时累积用于计数，随后丢弃；不保存消息、工具参数内容、响应文本。
- 测试：`heuristic-v1` 计数（CJK、英文、工具、图片占位、reasoning/text 分别取整）、上游 usage 被忽略、对外 usage 本地合成、中断部分计数、去重、损坏 JSONL 跳过、保留期清理、按日/模型聚合、CSV 明细/聚合导出。
