# 本地应用发现

桌面客户端除了读取已配置的 provider，还应该能发现本机安装了哪些模型来源，例如 WorkBuddy 等。用户不需要手填凭据路径；界面上直接展示“已安装且可用”“已安装未登录”“已安装但暂未支持”。（当前 `dsh` / `claude-code` / `codex` / `deepseek` / `qwen` / `opencode` 是按显式配置直接接入的 provider，不参与本页的自动发现；见 [本地智能体 provider](providers/local-agents.md)。）

> 本文已按 [澄清结论](../clarifications.md) 定稿：A17、A24、A25 等结论已体现在探测与状态规则中。v1 仅接入 WorkBuddy 国内版，国际版后续再支持。

## 1. 原则

- **只读探测**：只检查已知的标准安装路径、凭据文件和版本信息，不修改任何文件。
- **发现不等于启用**：发现只把候选列出来，由用户决定是否启用；代理不会替用户登录。
- **探测阶段不做重操作**：不启动 Electron、不解密凭据、不发网络请求。这些留到启用 provider 或点击“刷新/诊断”时执行。
- **只扫描已知位置**：每个 provider 声明自己的探测点，不做全盘搜索，不枚举无关文件。
- **无结果不是错误**：未安装、未登录、暂未支持都用状态表达，不弹错误。
- **不泄露秘密**：候选只包含路径、版本、脱敏标签和状态，不包含 token。
- **可扩展**：新增一种本地 Agent 只需增加一个 Detector 和一行注册；还没接入完成的类型也可以“只发现”。

## 2. 发现结果

一个 Kind 可以有多个候选（例如 WorkBuddy 国内版、国际版），每个 Detector 返回 0 到多个候选：

```go
// internal/discovery
type Kind struct {
	ID          string // 与 provider id 一致：workbuddy / coder / codex
	Name        string
	Description string
}

type AuthState string

const (
	AuthReady      AuthState = "ready"       // 明文凭据存在且未过期或有 refreshToken
	AuthNeedsLogin AuthState = "needs_login" // 已安装，但无文件或明确过期且无 refreshToken
	AuthUnknown    AuthState = "unknown"     // $wbEncrypted 加密格式，需启用后验证
)

type Candidate struct {
	Kind    string   // Kind.ID
	ID      string   // 同 Kind 内唯一：cn / default ...（v1 仅 cn）
	Label   string   // 展示名，如 WorkBuddy（国内版）
	Version string   // 可选
	Auth    AuthState
	Hint    string   // 一句话说明，如 凭据已加密，启用后验证
	Paths   []string // 只读探测到的安装或凭据路径
}
```

- 没有候选表示本机未发现该 Kind。
- 重复路径只报一次；多个候选**按凭据文件 mtime 排序**；默认按 `Auth` 优先（`ready > unknown > needs_login`）、再按最近修改时间选择。
- v1 每个 Kind 只对应一个 URL 前缀；有多个候选时，由用户选一个启用，其余仅展示。将来需要多实例时再引入 `/{provider}-{instance}/v1/...`。
- 状态映射：已启用项以 `Provider.Status` 为准，未启用项以 Discovery `AuthState` 为准；`AuthUnknown` 映射为 UI 的 `degraded`（提示启用后验证）。

## 3. Detector 接口

```go
// internal/discovery
type Detector interface {
	Kind() Kind
	Detect(ctx context.Context) ([]Candidate, error)
}
```

- 每个 Detector 独立超时（2 秒），并行执行；某个 Detector 出错只影响该 Kind，不影响其他 Kind。
- 启动时扫一次；概览和设置页提供“重新扫描”按钮；不做文件系统实时监听。
- 结果只放内存，不持久化，避免把本机路径长期写盘。
- 新 Kind 只声明探测点与状态判断；不要在探测阶段刷新令牌、请求上游或启动 Electron。

## 4. 探测点示例

| Kind | 探测信号 | 说明 |
| --- | --- | --- |
| `workbuddy` | 凭据文件（国内版）+ 已安装的桌面端程序与版本 | 详见 [WorkBuddy Provider](providers/workbuddy.md)；v1 仅国内版 |
| `coder` | 安装目录、配置与凭据位置 | 待接入时定义；先支持“只发现” |
| `codex` | 本地 Codex 的安装目录和登录/配置目录（如 `CODEX_HOME` 或默认目录） | 具体布局以实现时核实为准，不凭猜测写死 |

- WorkBuddy 的加密凭据只能判断“文件存在且为加密格式”，探测阶段无法确认是否有效，标为 `AuthUnknown`；启用后首次请求或刷新时再验证。
- 每个 Kind 的探测路径写在各自 provider 包里，公共层只负责调度和汇总。

## 5. 界面与启用流程

- **本地发现**卡片：按 Kind 分组列出候选。每项显示名称、版本、状态、探测路径；状态为 `ready` 时给“启用”，`needs_login` 时提示“请先打开应用登录”。
- **暂未支持**的 Kind（只有 Detector、没有 `New`）：显示“已发现，接入开发中”，不提供启用按钮。
- **候选选择**：v1 仅国内版（唯一候选 `cn`），左栏每 Kind 一行显示当前候选标签；选中候选 ID 持久化到 `providers.<id>.candidate`（取值同 `Candidate.ID`，v1 仅 `cn`），为空时按 `Auth` 优先 + mtime 自动选择。多候选下拉切换逻辑待国际版启用后再实现（A17/A24）。
- **启用动作**：显式写入该 provider 配置并启动；手填 `authFile` 或设置 `WORKBUDDY_AUTH_FILE` 视为有效候选、允许启用（支持 Linux 手填明文凭据场景）；之后出现在“概览/模型”中。发现本身不改变运行状态，避免静默消耗额度。
- **刷新/诊断**：探测只给初步状态；用户点“刷新”时由 `Refresher` 读取凭据、启动 Electron 解密并强制重拉目录（超时 15s、防重入）；点“诊断”时由 `Diagnoser` 只读展示已缓存的凭据路径、格式与目录来源，不启动 Electron、不请求上游、不含 token，并把结果回填到 Provider 卡片。
- `＋` 按钮打开「发现的应用」抽屉/页（含重新扫描），无候选时仍可打开显示空状态（A30）。

## 6. 扩展成本

新增一个可发现的本地 Agent：

1. 在它的 provider 包内实现 `Detector`（声明探测路径与状态映射）；
2. 在 `Plugins()` 的对应 `Plugin` 上填 `Detect`；如果暂未支持调用，`New` 留空即可只发现。

不涉及协议层、路由、UI 卡片实现；界面按通用字段渲染。发现结果变化（例如用户刚登录）通过“重新扫描”刷新，不需要重启代理。
