# model-proxy

把本机已登录应用的模型，以及手动配置声明的上游，暴露成 **OpenAI / Anthropic 兼容**接口，供其他 Agent 使用。

> 当前处于**实现阶段**：M1+M2 数据面（OpenAI/Anthropic 协议、WorkBuddy provider、Gin 服务与消耗统计）和软件更新基础设施（签名更新源、更新 API、发布流水线）已实现；M3 桌面主窗口/设置页/应用内更新接线已落地并经两轮独立审查合并（Provider 启停等其余管理端点待后续增量）。已发布 `v0.1.0`、`v0.2.0`、`v0.2.1`、`v0.2.2`、`v0.2.3`、`v0.2.4`；Windows 安装版已完成 v0.2.2→v0.2.3 的自动检查→镜像下载→Ed25519 验签→替换→重启与失败回滚 E2E，以及 v0.2.2→v0.2.4 的真实更新窗口按钮链路和托盘/设置/主题交互验证（开源 Pillow+Win32 系统输入，非 CUA；详见 [软件更新](docs/design/updates.md) §12/§13）。真实 Claude Code 多轮工具调用通过；默认 adaptive thinking 未映射、非空 thinking signature 往返未验证（见 [核心接口](docs/design/interfaces.md) §8），协议兼容问题本轮按要求未继续验证。**本地智能体 provider 现有 `dsh`、`claude-code`、`codex`、`deepseek`、`qwen`、`opencode` 六个；新增三者读取各自显式 API 配置并通过合成配置到 `httptest` 的 Chat/Responses/Anthropic 路由 E2E，前三者通过当前本机配置的真实模型列表、流式/非流式与工具调用 E2E；该分支功能尚未发布为安装版**，见 [本地智能体 provider](docs/design/providers/local-agents.md)。2026-12-26 增量：新配置默认监听 `0.0.0.0`，全新配置首次以非回环地址启动自动生成访问令牌（设置页可复制）；Provider 详情新增按需“模型”只读列表。这两项也未发布为安装版。`dsh` provider 已支持多站点，配置多个站点时模型以 `<站点>-<模型>` 显示和调用（单站点保持原名）；WorkBuddy provider 已为上游 `400 / code 11128` 渠道校验加上正文护栏（指令搬移 + 单次重试）；新增配置声明型上游能力：`providers.<实例ID>.type` 通过 `providers.Driver` 接口选择 `openai-completions` / `anthropic-messages` / `responses` 实现，`config` 可填 URL、API Key 与模型，并经 `/<实例ID>/v1/*` 标准入口调用。2026-12-27 增量：可在桌面 UI 的“添加 Provider”表单与 `/api/providers` 管理 API 中新增、编辑、删除自定义上游 Provider（立即生效并持久化，无需手改 `config.json`）；监听 `0.0.0.0` 时 Provider 接入页列出本机所有可用局域网 IP 而不是只显示 `127.0.0.1`。该增量同样未发布为安装版。

## 它解决什么问题

很多本地客户端（WorkBuddy、DeepSeek Harness、Claude Code、Codex、DeepSeek TUI、Qwen Code、OpenCode 等）已经在本机登录或配置了可用模型，但没有对外提供标准的模型 API。`model-proxy` 做五件事：

1. **读取本机登录态**：直接复用本机客户端的登录凭据，不需要另外申请 API Key；
2. **协议兼容**：对 Agent 同时提供 OpenAI 与 Anthropic 两种协议；
3. **可视化管理**：用 Go + Gin + MyGo（`mygo-antdesign v2.0.0-rc.2`）做一个桌面客户端，布局参考 JetBrains Toolbox App；每个 provider 可单独启用/禁用，点开就能看到状态、模型、接入方式和日志；
4. **本地与配置声明模型来源**：除了 WorkBuddy 登录态，还可读取 DeepSeek Harness、Claude Code、Codex、DeepSeek TUI、Qwen Code、OpenCode 当前显式配置的模型与端点；也可在桌面界面中添加/编辑自定义上游 provider 实例，填写上游 URL、API Key、协议与模型列表，按统一接口与标准入口对外提供（等价配置写在 `config.json` 的 `providers.<id>`）；
5. **消耗统计**：按请求内容和实际输出本地统计输入/输出 token（不读取上游 usage，但对客户端按本地口径合成标准 `usage` 字段），支持按日、provider、模型、协议汇总。

对 Agent 来说就是**免上游 Key**：OpenAI / Anthropic SDK 里必填的 `api_key` 在回环免鉴权时随便填一个占位符即可，真正的登录凭据只留在本机代理里，不会暴露给客户端。默认监听 `0.0.0.0` 时请使用自动生成或你自行设置的网关访问令牌。

## 核心决策

| 主题 | 决策 |
| --- | --- |
| 技术栈 | Go 1.27.3；Gin（内嵌 HTTP 服务）；MyGo `v1.0.0-beta.13` + `mygo-antdesign/v2@v2.0.0-rc.2`（原生桌面 UI；原 `v2.0.0` 模块 zip 因全角文件名不可下载，见设计文档 issue #16）；纯 Go、无 cgo、核心单二进制 |
| 部署形态 | 一个桌面进程 = 桌面窗口 + 内嵌 Gin 服务，MyGo 窗口启动时同时监听 `0.0.0.0:5678`（新配置默认）；`mygo build` 产出各平台安装包 |
| 传输协议 | **只用 HTTP**，不做 HTTPS / 证书 |
| 路由策略 | **单端口 + 路径前缀**：`/{provider}/v1/...`；保留“单个 provider 独占端口”的可选逃生口 |
| 代理类型 | 反向代理 + 协议转换网关（不是 HTTP 正向代理） |
| 访问控制 | 默认监听 `0.0.0.0` 并自动生成访问令牌；回环监听且令牌为空时免鉴权；非回环监听必须有访问令牌 |
| 内部抽象 | `protocol`（协议层）与 `provider`（模型来源层）通过中立的 `core` 类型解耦，新增 provider 只增加实现 |
| 本地发现 | 只读探测已知安装/凭据路径；**发现 ≠ 启用**；未接入完成的 Kind 也可“只发现” |
| 消耗统计 | 网关按请求/响应内容本地统计 token，不使用上游 usage；计数口径版本化（`heuristic-v1`）；本地 JSONL 保留 90 天 |
| 界面布局 | 参考 JetBrains Toolbox：左侧导航 + Provider 列表（逐个启用/禁用），右侧为选中项详情；UI 经 `/api/*` 调用；关窗隐藏到托盘，Gin 继续服务 |
| 软件更新 | MyGo 内置签名更新（`mygo.Updater`）：GitHub Releases 发布、差量更新、验签与失败回滚；M3 已接入桌面设置页；v0.2.2→v0.2.3 自动更新/回滚 E2E、v0.2.2→v0.2.4 更新窗口按钮与 `App.Relaunch` 真实交互已完成（2026-12-25，v0.2.4） |
| 首个 provider | `workbuddy`（WorkBuddy 桌面端，**v1 仅国内版**） |
| 本地智能体 provider | `dsh`（DeepSeek Harness）、`claude-code`（Claude Code）、`codex`（Codex）、`deepseek`（DeepSeek TUI）、`qwen`（Qwen Code）、`opencode`（OpenCode）：只做模型调用，读取当前显式 API 配置，不借用 CLI 工具或 OAuth 登录态，见 [本地智能体 provider](docs/design/providers/local-agents.md) |
| 配置声明型上游 provider | 非固定的 `custom` provider：`providers.<实例ID>.type` 通过 `providers.Driver` 接口选择实现（`openai-completions` / `anthropic-messages` / `responses`），`config` 填 `baseURL`、`apiKey`、`models`；每个实例有自己的 `/<实例ID>/v1/*` 入口，桌面“添加 Provider”表单与 `/api/providers` 管理 API 可直接新增/编辑/删除，见 [配置声明型上游 provider](docs/design/providers/configured.md) |

## 入口一览

```
http://127.0.0.1:5678/                        控制台（桌面客户端界面）
http://127.0.0.1:5678/api/*                   管理接口
http://127.0.0.1:5678/healthz                 健康检查

# OpenAI 兼容（base_url 填到 /v1）
http://127.0.0.1:5678/workbuddy/v1/models
http://127.0.0.1:5678/workbuddy/v1/chat/completions

# Anthropic 兼容（base_url 填到 provider 这一层）
http://127.0.0.1:5678/workbuddy/v1/messages
http://127.0.0.1:5678/workbuddy/v1/messages/count_tokens
http://127.0.0.1:5678/workbuddy/v1/models

# 本地智能体 provider（同样的标准协议，前缀换成 dsh / claude-code / codex / deepseek / qwen / opencode）
http://127.0.0.1:5678/dsh/v1/models
http://127.0.0.1:5678/claude-code/v1/messages
http://127.0.0.1:5678/codex/v1/chat/completions

# 配置声明型上游 provider（示例实例 ID 为 manual；每个声明实例有独立的 URL 前缀）
http://127.0.0.1:5678/manual/v1/models
http://127.0.0.1:5678/manual/v1/chat/completions
http://127.0.0.1:5678/manual/v1/messages
```

新增 provider 只需注册 `/{provider}/v1/...` 前缀，协议转换、日志与 UI 无需改动；六个本地智能体 provider 的配置、模型来源与范围限制见 [本地智能体 provider](docs/design/providers/local-agents.md)；通过配置声明实例并选择 `providers.Driver` 协议实现的方式见 [配置声明型上游 provider](docs/design/providers/configured.md)（支持桌面“添加 Provider”表单/管理 API 与手工配置文件两种方式，变更立即生效并持久化；内置 provider 的启停与模型别名编辑仍未实现）。

访问入口使用当前 `server.host:server.port`，新配置默认是 `0.0.0.0:5678`（本机所有 IP）。本机也可用 `127.0.0.1:5678`；从其他主机访问时使用本机局域网 IP 并带上网关访问令牌。全新配置首次以非回环地址启动时，会自动生成 32 字节随机访问令牌并持久化到配置；在「设置 → 网关」点“复制访问令牌”即可配置客户端，`GET /api/config` 仍只返回 `****`。已有配置中显式保存的 host 不会改写，已有非回环空令牌配置仍拒绝启动；`--host 127.0.0.1` 等回环无令牌配置仍免鉴权。

模型列表可在桌面端打开任一 Provider 的详情 →「模型」页签按需查看（模型 ID、名称、上下文、最大输出、能力），也可直接调用标准入口的 `/{provider}/v1/models`。管理面的只读 `GET /api/providers/{id}/models` 只在打开该页签或点击刷新时调用，不参与状态轮询。
监听 `0.0.0.0` 时，Provider 详情与接入页按本机当前可用 IPv4 单播地址逐条列出 OpenAI/Anthropic base URL 与 Claude Code 环境变量片段（排除回环与链路本地地址）；监听 `::` 时还包含本机 IPv6 单播地址。仅当没有任何可用非回环地址时才回退显示 `127.0.0.1` / `::1`。

## 文档索引

- [待澄清问题与定稿结论](docs/clarifications.md)：A1–A32 / C1–C6 全部已答复并回写至各文档

设计文档位于 [`docs/design/`](docs/design/)：

- [架构设计](docs/design/design.md)：形态、端口与路由、协议范围、请求链路、配置、UI 信息架构、里程碑
- [核心接口](docs/design/interfaces.md)：`core` 的 Go 接口、统一请求/事件模型、SSE 状态机、错误码映射表
- [管理 API 契约](docs/design/api.md)：`/api/*` 完整端点与 JSON 结构
- [本地应用发现](docs/design/discovery.md)：探测原则、候选模型、Detector 接口、界面与启用流程
- [Token 消耗统计](docs/design/usage.md)：`heuristic-v1` 精确公式、数据模型、存储与保留、聚合查询、界面
- [界面与交互](docs/design/ui.md)：Toolbox 式布局、Provider 启用/禁用、详情页、状态同步与验收
- [软件更新](docs/design/updates.md)：MyGo 签名更新机制、密钥与发布流程、应用内接入与回滚
- [WorkBuddy Provider](docs/design/providers/workbuddy.md)：登录凭据、AAD 逐字节定义与测试向量、上游协议与差异隔离
- [本地智能体 provider](docs/design/providers/local-agents.md)：DSH / Claude Code / Codex / DeepSeek TUI / Qwen Code / OpenCode 的配置读取、上游协议、能力与限制

## 参考与致谢

- [ddGuo/dsh-workbuddy-switcher](https://github.com/ddGuo/dsh-workbuddy-switcher)（MIT）：WorkBuddy 凭据读取、加密字段解密、模型目录与上游协议细节的实测来源
- [Ianzhyh/workbuddy-to-dsh](https://github.com/Ianzhyh/workbuddy-to-dsh)（MIT）：WorkBuddy AtRest AAD 与上游 SSE 字段的公开实测来源
- [lishuangquan1987/mygo-antdesign](https://github.com/lishuangquan1987/mygo-antdesign)：MyGo 原生 UI 的 Ant Design 风格控件库
- [egoist/mygo](https://github.com/egoist/mygo)：Go 原生桌面 UI 框架
