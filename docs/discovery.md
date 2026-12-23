# 本地应用发现

桌面客户端除了读取已配置的 provider，还应该能发现本机安装了哪些模型来源，例如 WorkBuddy、coder、codex 等。用户不需要手填凭据路径；界面上直接展示“已安装且可用”“已安装未登录”“已安装但暂未支持”。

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
	AuthReady      AuthState = "ready"       // 看起来可直接使用
	AuthNeedsLogin AuthState = "needs_login" // 已安装，但未登录或登录过期
	AuthUnknown    AuthState = "unknown"     // 有凭据，需启用后验证（如加密字段）
)

type Candidate struct {
	Kind    string   // Kind.ID
	ID      string   // 同 Kind 内唯一：cn / global / default ...
	Label   string   // 展示名，如 WorkBuddy（国内版）
	Version string   // 可选
	Auth    AuthState
	Hint    string   // 一句话说明，如 凭据已加密，启用后验证
	Paths   []string // 只读探测到的安装或凭据路径
}
```

- 没有候选表示本机未发现该 Kind。
- 重复路径只报一次；多个候选按最近修改时间排序。
- v1 每个 Kind 只对应一个 URL 前缀；有多个候选时，由用户选一个启用，其余仅展示。将来需要多实例时再引入 `/{provider}-{instance}/v1/...`。

## 3. Detector 接口

```go
// internal/discovery
type Detector interface {
	Kind() Kind
	Detect(ctx context.Context) []Candidate
}
```

- 每个 Detector 独立超时（建议 2 秒），并行执行；某个 Detector 出错只影响该 Kind，不影响其他 Kind。
- 启动时扫一次；概览和设置页提供“重新扫描”按钮；不做文件系统实时监听。
- 结果只放内存，不持久化，避免把本机路径长期写盘。
- 新 Kind 只声明探测点与状态判断；不要在探测阶段刷新令牌、请求上游或启动 Electron。

## 4. 探测点示例

| Kind | 探测信号 | 说明 |
| --- | --- | --- |
| `workbuddy` | 凭据文件（国内版、国际版各一份）+ 已安装的桌面端程序与版本 | 详见 [WorkBuddy Provider](workbuddy.md) |
| `coder` | 安装目录、配置与凭据位置 | 待接入时定义；先支持“只发现” |
| `codex` | 本地 Codex 的安装目录和登录/配置目录（如 `CODEX_HOME` 或默认目录） | 具体布局以实现时核实为准，不凭猜测写死 |

- WorkBuddy 的加密凭据只能判断“文件存在且为加密格式”，探测阶段无法确认是否有效，标为 `AuthUnknown`；启用后首次请求或诊断时再验证。
- 每个 Kind 的探测路径写在各自 provider 包里，公共层只负责调度和汇总。

## 5. 界面与启用流程

- **本地发现**卡片：按 Kind 分组列出候选。每项显示名称、版本、状态、探测路径；状态为 `ready` 时给“启用”，`needs_login` 时提示“请先打开应用登录”。
- **暂未支持**的 Kind（只有 Detector、没有 `New`）：显示“已发现，接入开发中”，不提供启用按钮。
- **启用动作**：显式写入该 provider 配置并启动；之后出现在“概览/模型”中。是否默认启用由配置决定，发现本身不改变运行状态，避免静默消耗额度。
- **刷新/诊断**：探测只给初步状态；用户点“诊断”时才读取凭据、启动 Electron 解密或请求上游，并把结果回填到 Provider 卡片。
- 多个候选（如 WorkBuddy 国内版和国际版都安装了）：默认选最近修改的一份；用户可在列表里切换要启用的候选。

## 6. 扩展成本

新增一个可发现的本地 Agent：

1. 在它的 provider 包内实现 `Detector`（声明探测路径与状态映射）；
2. 在 `Plugins()` 的对应 `Plugin` 上填 `Detect`；如果暂未支持调用，`New` 留空即可只发现。

不涉及协议层、路由、UI 卡片实现；界面按通用字段渲染。发现结果变化（例如用户刚登录）通过“重新扫描”刷新，不需要重启代理。
