# Token 消耗统计

## 1. 目标与原则

- 每次推理请求写一条记录：输入/输出 token、provider、模型、协议、状态、耗时。
- **完全自己统计，不读取上游 `usage`**：上游返回的 usage 字段一律忽略，不入库、不展示。
- **统计对象是网关看到的请求与响应**：输入来自 `core.ChatRequest`，输出来自本次请求实际发出的 `StreamEvent` 增量。
- **口径统一、可追溯**：默认使用统一本地计数器 `heuristic-v1`，每条记录用 `Counter` 字段标注算法版本；将来可替换模型专属 tokenizer，历史数据仍可解释。
- **范围**：`count_tokens`、模型列表、健康检查、管理接口不算消耗；只统计数据面的推理请求。
- **本地存储、无内容**：只存计数和元数据，不存 prompt 或响应内容，不上报。
- 与请求日志共用同一份记录：一条请求只记一次。
- 按**本地时区**切日（“今日”指本机自然日）；存储时间统一用 UTC。

## 2. 数据模型

```go
// internal/usage
type UsageRecord struct {
	ID             string
	Time           time.Time // UTC
	Provider       string
	Protocol       string // openai | anthropic
	RequestedModel string // requested model (alias allowed)
	Model          string // resolved upstream model id

	InputTokens  int
	OutputTokens int
	Counter      string // counting method, e.g. heuristic-v1

	Stream     bool
	Status     string // ok | error | cancelled
	HTTPStatus int
	ErrorCode  string // core.Error.Code; empty on success

	DurationMs   int
	FirstTokenMs int // first output event; may be 0 for non-stream
}
```

- 只存 `InputTokens` 和 `OutputTokens`，总量由两者相加。
- 不再有 `Estimated` 字段：所有值都来自本地计数器，统一由 `Counter` 标明口径。
- `RequestedModel` 与 `Model` 都记录：统计按实际上游模型汇总，同时保留客户端原始请求名。
- 未到达上游的失败（provider 不存在、模型被禁用、参数错误）也记录，token 记 0，计入请求数与错误数。
- 客户端中断或上游中途报错：按已计输入与已产生的输出记录，`Status` 标 `cancelled` / `error`。

## 3. 自统计规则

- **忽略上游 usage**：wire 层不再从上游 SSE/JSON 解析 usage；`core.StreamEvent` 不再有 `Usage` 字段。
- **输入计数**：统计交给 provider 的 `core.ChatRequest`：
  - messages 中的 text、thinking 历史、tool_call（名称 + 参数 JSON）、tool_result 内容；
  - tools 定义的名称、描述和 JSON Schema；
  - 每条消息和一个工具调用的固定结构开销；
  - 图片按固定占位 token（`heuristic-v1` 为 256 token/张）。
- **输出计数**：统计本次请求实际发出的 `StreamEvent`：text、reasoning、tool_call 名称与参数增量；不统计协议封装字段。
- **整体取整**：输出先按字段累积文本，请求结束时统一计数，不逐 delta 取整；计数后丢弃文本，不落盘。
- **`heuristic-v1`**：CJK 字符 1 token/字，其他字符约 4 字符/token，向上取整；结构开销用固定常数。
- **可替换**：计数器是独立组件；调整公式时换名（如 `heuristic-v2`），记录中的 `Counter` 保证历史可解释。

```go
// internal/tokens
type Counter interface {
	Name() string
	CountText(text string) int
	CountImage(img core.Image) int
}
```

- **一次请求一条记录**：在 `Service.Chat` 收尾统一写，加一次性保护；协议适配器不写统计。
- **入账时机**：进入 `provider.Chat` 即计输入；预检失败（provider 不存在、模型被禁用）token 记 0；客户端中断或上游报错时，按已计输入与已有输出入账。
- **非流式**：与流式同路径，协议层聚合事件不影响统计。
- **Provider 不感知统计**：新 provider 只要正常 emit text / reasoning / tool_call 事件，就自动获得统计。

## 4. 存储与保留

- 追加式 JSONL，按本地日期分文件：`<dataDir>/usage/YYYY-MM-DD.jsonl`，每行一条 `UsageRecord`。
- 不引入数据库（保持纯 Go、无 cgo、零额外依赖）；启动时加载保留期内的文件到内存聚合。
- 损坏或截断的行跳过并计数，不影响其他记录；文件按日轮转。
- 保留期可配，默认 90 天；启动时和跨日时清理过期文件。
- 导出 CSV 直接由记录生成（UTF-8，带表头）。
- 配置块：

```json
{
  "usage": {
    "enabled": true,
    "retentionDays": 90
  }
}
```

## 5. 聚合与查询接口

聚合维度：本地日期、provider、模型、协议、`Counter`。指标：请求数、成功/错误/取消数、输入 token、输出 token、合计、平均耗时、平均首字耗时。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/api/usage?range=today\|7d\|30d` | 概览与趋势；返回按日、provider、模型的汇总 |
| `GET` | `/api/usage?from=YYYY-MM-DD&to=YYYY-MM-DD&groupBy=day\|provider\|model\|protocol` | 自定义范围与分组 |
| `GET` | `/api/usage/export?from=&to=` | 导出 CSV 明细（可选参数 `groupBy`） |

- 响应里的 token 都是整数；界面展示可缩写成 `1.2M`，悬停显示精确值。
- “今日”与日期范围按本机时区计算；记录时间保持 UTC。
- 统计接口只读内存聚合，不扫描磁盘；重新加载通过重启或管理接口触发。
- 不计算金额：v1 只统计 token，不臆造费用。

## 6. 界面

- **概览**：今日输入 / 输出 / 合计 token、今日请求数、错误数；与昨日对比可选。
- **统计页**：时间范围（今日 / 近 7 天 / 近 30 天 / 自定义）；按日趋势图（输入、输出堆叠）；按 provider 和按模型的排行表（请求数、输入、输出、合计、占比）；导出 CSV。
- **请求日志**：每行显示输入 / 输出 token；可按 provider、模型、状态、协议筛选；点击查看单条详情。
- 统一标注“本地统计 · `heuristic-v1`”（悬停说明口径），不出现逐条“估算”图标；帮助文案说明它不等同于各厂商 tokenizer 的精确值。
- 无数据时显示空状态，不显示虚假的 0 趋势图。

## 7. 边界与测试

- **不读取上游 usage**：即使上游返回了 usage，也不解析、不入库、不出现在 API 与 UI 中。
- 重复计数由“一次请求一次性写记录”保证；重试（如 401 后刷新令牌重试）算同一次请求、一条记录。
- 客户端中断、上游中途报错、非流式请求都要有记录；中断时只计已产生的输出。
- 跨日：文件按本地日期轮转，聚合也按本地日期切分；记录时间保持 UTC。
- 隐私：响应文本只在内存中临时累积用于计数，随后丢弃；不保存消息、工具参数内容、响应文本。
- 测试：`heuristic-v1` 计数（CJK、英文、工具、图片占位）、上游 usage 被忽略、中断部分计数、去重、损坏 JSONL 跳过、保留期清理、按日/模型聚合、CSV 导出。
