# Token 消耗统计

## 1. 目标与原则

- 每次推理请求记录一条消耗记录：输入/输出 token、provider、模型、协议、状态与耗时。
- **不新增 Provider 接口**：统计由 gateway 在事件流上采集；provider 只要在 `finish` 事件里带上 `Usage`。
- **上游优先，估算兜底**：上游返回 `usage` 就直接采用；缺失时按文本估算并标记 `estimated`，不把估算值当成精确值。
- **口径明确**：`count_tokens`、模型列表、健康检查、管理接口不算消耗；只统计数据面的推理请求（包括失败和中断的请求）。
- **本地存储、无内容**：只存计数和元数据，不存 prompt 或响应内容，不上报到任何地方。
- 与请求日志共用同一份记录：一条请求只记一次，避免两套数据不一致。
- 按**本地时区**切日（“今日”指本机自然日）；存储时间统一用 UTC。

## 2. 数据模型

```go
// internal/usage
type UsageRecord struct {
	ID             string
	Time           time.Time // UTC
	Provider       string
	Protocol       string // openai | anthropic
	RequestedModel string // 客户端请求的模型名（含别名）
	Model          string // 解析后的上游模型 id

	InputTokens  int
	OutputTokens int
	Estimated    bool // true 表示至少一侧为估算值

	Stream     bool
	Status     string // ok | error | cancelled
	HTTPStatus int
	ErrorCode  string // core.Error.Code，成功为空

	DurationMs   int
	FirstTokenMs int // 首个输出事件时间；非流式可为 0
}
```

- 只存 `InputTokens` 和 `OutputTokens`，总量由两者相加，不单独存总量避免不一致。
- `RequestedModel` 与 `Model` 都记录：统计按实际上游模型汇总，同时保留客户端的原始请求名。
- 未到达上游的失败（provider 不存在、模型被禁用、参数错误）也记录，token 记 0，计入请求数与错误数。
- 上游中途报错或客户端中断：若已收到 usage 或已产生部分输出，按实际/估算值记录，`Status` 标 `error` / `cancelled`。

## 3. 计数规则

- **优先上游**：`finish` 事件的 `Usage` 非空就采用。OpenAI 方言的 `prompt_tokens` / `completion_tokens` 等字段由 wire 层归一成 `Usage{InputTokens, OutputTokens}`。
- **缺失时估算**：`Usage` 为空时按内容估算，`Estimated = true`：
  - 输入：CJK 字符按 1 token/字，其他字符按约 4 字符/token，加上每条消息少量固定开销；system、工具定义一并计入。
  - 输出：对已发出的 text/reasoning/tool args 增量分别累计估算。
  - 公式只是量级参考，前端和导出中带“估算”标记，不与真实值混为一谈。
- **中断与部分输出**：网关一边转发一边累计增量；客户端断开时用已收到的 usage（若有）或已有增量估算，状态记 `cancelled`。
- **一次请求一条记录**：在 `Service.Chat` 的收尾统一写，使用一次性保护避免重试/分支造成重复；协议适配器不写统计。
- **非流式同样覆盖**：非流式只是协议层聚合事件，事件仍经过网关，统计逻辑完全一致。
- **Provider 不感知统计**：接入新 provider 只要遵守 `finish` 带 `Usage` 的约定，就自动获得统计。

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

聚合维度：本地日期、provider、模型、协议。指标：请求数、成功/错误/取消数、输入 token、输出 token、合计、估算请求数、平均耗时、平均首字耗时。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/api/usage?range=today\|7d\|30d` | 概览与趋势；返回按日汇总、按 provider 汇总、按模型汇总 |
| `GET` | `/api/usage?from=YYYY-MM-DD&to=YYYY-MM-DD&groupBy=day\|provider\|model\|protocol` | 自定义范围与分组 |
| `GET` | `/api/usage/export?from=&to=` | 导出 CSV 明细（可选参数 `groupBy`） |

- 响应里的 token 都是整数；界面展示可缩写成 `1.2M`，悬停显示精确值。
- “今日”与日期范围按本机时区计算；存储记录保持 UTC。
- 统计接口只读内存聚合，不扫描磁盘；需要重新加载时通过重启或管理接口触发。
- 不计算金额：上游没有稳定价格表，v1 只统计 token，不臆造费用。

## 6. 界面

- **概览**：今日输入 / 输出 / 合计 token、今日请求数、错误数、估算占比；与昨日对比可选。
- **统计页**：时间范围（今日 / 近 7 天 / 近 30 天 / 自定义）；按日趋势图（输入、输出堆叠）；按 provider 和按模型的排行表（请求数、输入、输出、合计、占比、估算标记）；导出 CSV。
- **请求日志**：每行显示输入 / 输出 token 与估算图标；可按 provider、模型、状态、协议筛选；点击查看单条详情。
- 估算值统一带标识（例如 `~` 或“估”标签），图例和表头说明口径。
- 无数据时显示空状态，不显示虚假的 0 趋势图。

## 7. 边界与测试

- 重复计数由“一次请求一次性写记录”保证；重试（如 401 后刷新令牌重试）算同一次请求、一条记录。
- 上游 usage 偶尔缺失或只给一侧时：缺的一侧估算，`Estimated = true`。
- 客户端中断、上游中途报错、非流式请求都要有记录。
- 跨日：文件按本地日期轮转，聚合也按本地日期切分；记录时间保持 UTC。
- 隐私：不保存消息、工具参数内容、响应文本；仅保留长度/计数相关结果与元数据。
- 测试：估算函数、上游 usage 优先、缺失估算、中断部分计数、去重、损坏 JSONL 跳过、保留期清理、按日/模型聚合、CSV 导出。
