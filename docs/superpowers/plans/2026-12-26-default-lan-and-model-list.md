# 默认监听 0.0.0.0 与 Provider 模型列表实现计划

> **面向 AI 代理的工作者：** 必需子技能：使用 superpowers:subagent-driven-development（推荐）或
> superpowers:executing-plans 逐任务实现此计划。步骤使用复选框（`- [ ]`）语法来跟踪进度。

**目标：** 新配置默认监听 `0.0.0.0` 且首次启动自动生成加密随机访问令牌；每个 provider 的桌面详情页按需展示模型列表。

**架构：** `gateway` 只改新配置默认主机；`cmd/model-proxy` 在 `setupRuntime` 中判定全新配置并生成令牌，
经既有原子 `ConfigStore.Update` 保存。`internal/server` 新增受既有鉴权中间件保护的只读模型目录路由，
委托 `core.Service.Catalog`；`internal/ui` 新增一个独立模型状态/generation guard 与“模型”页签。
设置页通过已有内存 `Options.Token` 回调复制访问令牌，`/api/config` 掩码规则不变。

**技术栈：** Go 1.27.3、纯 Go、`crypto/rand` + `encoding/base64`、Gin、MyGo 原生 UI、现有 `httptest`/`mgo.NewTester`。

**设计规格：** `docs/superpowers/specs/2026-12-26-default-lan-and-model-list-design.md`。

---

### 任务 1：默认 host 与全新配置的访问令牌

**文件：**
- 修改：`internal/gateway/config.go`（`DefaultConfig`、`normalizeConfig` 的 host 兜底）
- 修改：`internal/gateway/config_test.go`（默认 host 断言）
- 新建：`cmd/model-proxy/runtime_token.go`
- 修改：`cmd/model-proxy/main.go`（`setupRuntime`：确定 listen host 后为全新配置生成令牌，成功 bind 后再持久化）
- 新建：`cmd/model-proxy/runtime_token_test.go`
- 修改：`cmd/model-proxy/main_test.go`（把旧的“`0.0.0.0` 无令牌必须失败”改成新语义测试）

- [x] **步骤 1：写失败的默认值/令牌测试。**

`internal/gateway/config_test.go` 的 `TestGatewayDefaultConfig` 改为断言 `Host == "0.0.0.0"`；
host 为空时的归一化测试断言 `0.0.0.0`。在 `runtime_token_test.go` 写：

```go
func TestGenerateAccessTokenUsesRandomBytes(t *testing.T) {
	tok, err := generateAccessToken(strings.NewReader("0123456789abcdef0123456789abcdef"))
	if err != nil || len(tok) != 43 { t.Fatalf("token = %q err=%v", tok, err) }
	if _, err := generateAccessToken(strings.NewReader("short")); err == nil {
		t.Fatal("short randomness accepted")
	}
}

func TestInitialAccessTokenRules(t *testing.T) {
	oldRead := randomAccessTokenReader
	randomAccessTokenReader = bytes.NewReader(bytes.Repeat([]byte{7}, 32))
	t.Cleanup(func() { randomAccessTokenReader = oldRead })
	tok, err := initialAccessToken(true, "0.0.0.0", "")
	if err != nil || len(tok) != 43 { t.Fatalf("generated token length = %d err=%v", len(tok), err) }
	if _, err := initialAccessToken(false, "0.0.0.0", ""); err == nil { t.Fatal("existing config without key accepted") }
	if tok, err := initialAccessToken(true, "127.0.0.1", ""); err != nil || tok != "" { t.Fatal("loopback generated token") }
}
```

另用 `setupRuntime`（全新临时目录）验证生成的 43 字符令牌已持久化、重启复用、无令牌 401/带令牌 200；
`fresh=false` 且非回环无令牌返回错误、`listenHost=127.0.0.1` 不生成令牌、已有 token 不重生成。

- [x] **步骤 2：运行失败测试。** `go test ./internal/gateway ./cmd/model-proxy -count=1`；预期旧的 host 断言失败、新符号未定义。

- [x] **步骤 3：实现。**

`internal/gateway/config.go`：

```go
Server: ServerConfig{Host: "0.0.0.0", Port: 5678, ShutdownGraceMs: 10000},
// normalizeConfig
if cfg.Server.Host == "" {
	cfg.Server.Host = "0.0.0.0"
}
```

`runtime_token.go`（包 `main`）：

```go
var randomAccessTokenReader io.Reader = cryptorand.Reader

func generateAccessToken(random io.Reader) (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(random, b); err != nil {
		return "", fmt.Errorf("generate access token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
```

生成 helper 保持纯函数：`initialAccessToken(fresh bool, listenHost, currentKey string) (string, error)`。
仅当 `fresh && !server.IsLoopback(listenHost) && currentKey == ""` 时调用
`generateAccessToken(randomAccessTokenReader)`；已有非回环空 key 返回原错误，loopback 或已有 key 返回空。

`setupRuntime` 在 `LoadConfig` 后先用 `os.Stat(filepath.Join(opts.dataDir,"config.json"))`
（`errors.Is(err, os.ErrNotExist)` → `fresh=true`），算出最终 `listenHost` 后调用
`initialAccessToken`；此时不要提前落盘。保留原 non-loopback 校验。为了不把首次令牌
写进一个随后 bind 失败的配置，把生成后的持久化放在 `net.Listen` 成功之后、CLI override
持久化之前；在没有 `--host/--port` 时再次 `cfg.Update` 写令牌后 `cfgNow = cfg.Get()`。
closing listener defer 已保证后续失败会释放端口。生成失败直接返回，不得 bind 或继续。

更新 `cmd/model-proxy/main_test.go`：
- `TestRunRejectsNonLoopbackWithoutKeyBeforeWritingConfig` 改名/改成“fresh `--host 0.0.0.0`
  自动生成令牌并能够启动/健康检查”；更直接调用 `initialAccessToken` 和 `setupRuntime` 后的
  `cfg.Get().Server.APIKey`、`/healthz` 断言。
- 保留 `TestRunListenFailureDoesNotPersistOverride` 的“无 config 写盘”断言，验证持久化放到 bind 后；
  再加一个已存在无令牌配置（先 `cfg.Update` 写 host `0.0.0.0` 但无 key 或直接写 config JSON）必须拒绝启动。
- 把原“no config on non-loopback validation failure”的旧期望删除（现在全新配置合法）。

- [x] **步骤 4：运行测试。** `go test ./internal/gateway ./cmd/model-proxy -count=1 -timeout 5m` 通过。
- [x] **步骤 5：提交。** `git add internal/gateway/config.go internal/gateway/config_test.go cmd/model-proxy/runtime_token.go cmd/model-proxy/runtime_token_test.go cmd/model-proxy/main.go cmd/model-proxy/main_test.go && git commit -m "feat: default to LAN listen with generated access token"`。

---

### 任务 2：只读 provider 模型目录 API

**文件：**
- 新建：`internal/server/provider_models.go`
- 修改：`internal/server/server.go`（在每个 provider 注册循环中挂 GET 管理路由）
- 新建：`internal/server/provider_models_test.go`

- [x] **步骤 1：写失败测试。** 用既有 `newTestEnv` 和 `serve`：

```go
func TestProviderModelsEndpointReturnsCatalog(t *testing.T) {
	env := newTestEnv(t, "workbuddy", "dsh")
	env.svc.catalog = core.Catalog{
		Models: []core.Model{{ID: "hy3", Name: "HY3", ContextWindow: 131072, MaxOutput: 8192,
			Capabilities: core.ModelCapabilities{Tools: true, Reasoning: true, Efforts: []string{"low", "high"}}}},
		Source: core.SourceLive, FetchedAt: time.Unix(1700000000, 0).UTC(),
	}
	updateConfig(t, env.cfg, func(c *gateway.Config) {
		c.Models["workbuddy"] = gateway.ModelPolicy{Disabled: []string{"old"}, Aliases: map[string]string{"a": "hy3"}}
	})
	w := serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "", "", nil)
	if w.Code != http.StatusOK { t.Fatalf("status=%d body=%s", w.Code, w.Body.String()) }
	var got providerModelsView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil { t.Fatal(err) }
	if len(got.Models) != 1 || got.Models[0].ContextWindow != 131072 ||
		!got.Models[0].Capabilities.Tools || got.Models[0].Capabilities.Efforts[1] != "high" ||
		got.Source != core.SourceLive || got.Aliases["a"] != "hy3" || got.Disabled[0] != "old" {
		t.Fatalf("view = %#v", got)
	}
}
```

另写：`catalogErr` 经 `writeAPIError` 变成对应 HTTP 状态；空目录 200 且 `models` 是空数组（非 null）；
设置 `server.apiKey` 后无令牌 GET 为 401、带令牌 200（使用现有 `updateConfig`/`bearer` helper）。

- [x] **步骤 2：运行失败测试。** `go test ./internal/server -run TestProviderModels -count=1`。
- [x] **步骤 3：实现。**

`provider_models.go` 中定义可 `json.Unmarshal` 的视图（UI 用同一 JSON shape）：
`providerModelsView{Models []providerModelView, Disabled []string, Aliases map[string]string, Source core.Source, FetchedAt time.Time}`，
以及 model/capabilities 的 `id,name,contextWindow,maxOutput,capabilities.images/tools/reasoning/efforts` 小写 JSON 字段。
handler 调 `svc.Catalog(c.Request.Context(), id)`；出错时 `writeAPIError(c, err)`；从
`cfg.Get().Models[id]` 取 disabled/aliases；nil 数组/映射返回 `[]`/`{}`。

`server.go` 在 `for _, id := range available` 循环内加：
`r.GET("/api/providers/"+id+"/models", providerModelsHandler(cfg, svc, id))`。
不更改任何标准 `/{provider}/v1/models` 响应。

- [x] **步骤 4：运行测试并提交。**
`go test ./internal/server -count=1 -timeout 5m`；`git add internal/server/provider_models.go internal/server/provider_models_test.go internal/server/server.go && git commit -m "feat(server): expose provider catalog for desktop UI"`。

---

### 任务 3：桌面“模型”页签

**文件：**
- 修改：`internal/ui/app.go`（新增模型状态字段、`NewApp` 初始化、`openProvider` 清理）
- 新建：`internal/ui/models.go`（DTO、按需请求、generation guard、渲染）
- 修改：`internal/ui/pages.go`（Tabs 加“模型”、接入移动为第 3 项、接入 `TabsOnChange`、删除旧“模型尚未接入”提示）
- 新建：`internal/ui/models_test.go` / 或写入 `view_test.go`（交互与请求测试）

- [x] **步骤 1：写失败 UI 测试。**

在 `internal/ui` 用 `httptest` 提供 `/api/providers/workbuddy/models`，让
`a.client = newAPIClient(server.URL, func() string { return "" })`、`a.ctx = context.Background()`；
新增 `newModelsTester` 用 channel 排队 `postUIHook` 回调，再由 Tester 主线程的 `mgo.Shortcut(Cmd, F12)`
事件消费（不能直接用 `postUIHook = func(fn){ fn() }`，否则测试夹具自己制造跨 goroutine 写竞争）。
用 `mgo.NewTester(a.View, 1240, 1400)` 点击“查看详情”再点“模型”；
`waitFor(t, ..., func() bool { return a.modelsLoaded })` 后 `tt.Frame()` 断言文本包含
“模型列表（1）”、“hy3”、“HY3”、“131,072”、“工具 / 推理 / 档位：low, high”。
断言请求次数为 1；再 `tt.Frame()` 不会重复请求；点击“刷新模型”才再次请求。
另写服务错误显示“错误 + 重试模型”、空模型列表文案、切换 provider 后旧响应被忽略的 flow 测试。

- [x] **步骤 2：运行失败测试。** `go test ./internal/ui -run 'TestViewProviderModels|TestProviderModels' -count=1`。
- [x] **步骤 3：实现 DTO + 状态。**

`app.go` 的 App 增加：

```go
modelsRev     *mgo.Signal[int]
modelsFor     string
modelsData    providerModelsView
modelsLoaded  bool
modelsLoading bool
modelsErr     string
modelsGen     int
```

`NewApp` 初始化 `modelsRev: mgo.NewSignal(0)`。`openProvider(id)` 开头递增 `modelsGen`、清空
`modelsFor/modelsData/modelsLoaded/modelsLoading/modelsErr` 并 bump `modelsRev`，再切换页面，避免
上一个 provider 的数据或已发出的迟到响应落到新 provider。

`models.go` 定义与任务 2 一致的 JSON DTO。`requestProviderModels(id string)`：若无 `a.ctx` 则返回；
递增 `modelsGen` 取 `gen`；设置 `modelsFor=id`、`modelsLoading=true`、`modelsErr=""`、bump `modelsRev`；
goroutine 用 `context.WithTimeout(a.ctx, 8*time.Second)` GET `/api/providers/{id}/models`，经
`a.client.doJSON` 解码；`a.postUI` 中只有 `gen == a.modelsGen` 才写回 `modelsLoading=false`；
成功写 `modelsData/modelsLoaded=true/modelsErr=""`，失败写 `modelsErr=err.Error()`（保留旧 loaded 数据也
可用于刷新失败提示）；每次 bump `modelsRev`。

`loadProviderModels(id)`（供 TabsOnChange）：`if id == "" || a.modelsLoading { return }`；
若 `modelsFor == id && modelsLoaded && modelsErr == ""` 直接返回，否则 `requestProviderModels(id)`。

- [x] **步骤 4：实现页签。**

`pages.go` 的 `providerPage`：Tabs 改为 `ant.Tab("概览"), ant.Tab("模型"), ant.Tab("接入")`，加
`ant.TabsOnChange(func(tab int) { if tab == 1 { a.loadProviderModels(a.providerID.Peek()) } })`。
`providerPage` 的 Dynamic 同时订阅 `providerID.Get()` 以在切换后立即重建；`DynamicOn(providerTab.Get)`：
`tab == 1` 走 `a.providerModelsTab(p,t)`，`tab == 2` 走原 `providerAccess(p)`，0 保持概览。

`providerModelsTab` 用 `mgo.Dynamic(func(){ _ = a.modelsRev.Get(); ... })`：
- `modelsLoading && !modelsLoaded` 显示 spinner；
- `modelsErr != "" && !modelsLoaded` 显示错误 Alert 与“重试模型”按钮（点击 `requestProviderModels(p.ID)`）；
- `modelsLoading` 显示 spinner（刷新中）；
- 已加载且有错误显示 warning“模型刷新失败，当前显示上次结果”并继续下表；
- 成功头部：标题“模型列表（N）”、来源 `modelsData.Source`（空显示 `—`）、“刷新模型”按钮；
- 表格列：`模型 ID`、`名称`、`上下文`、`最大输出`、`能力`；容量 0 显示 `—`；能力用
  `modelCapabilityText`（工具/图片/推理/`档位：...` 以 ` / ` 连接，全无显示 `—`）；
- 空列表使用 `ant.TableEmpty("该 Provider 当前没有可用模型")`，不伪造数据。

删除 `providerOverview` 末尾旧段落，改为“当前只读展示 Provider 状态与模型目录；启停与
Provider 配置管理尚未接入本桌面版本。”

- [x] **步骤 5：运行 UI 测试并提交。** `go test ./internal/ui -count=1 -timeout 5m`；`git add internal/ui && git commit -m "feat(ui): show provider model lists on demand"`。

---

### 任务 4：设置页“复制访问令牌”与提示

**文件：**
- 修改：`internal/ui/app.go`（`copyAccessToken`，小抽取 clipboard writer 便于单测）
- 修改：`internal/ui/settings.go`（默认 placeholder `0.0.0.0`、说明文案、复制按钮）
- 修改：`internal/ui/view_test.go` / `flow_test.go`

- [x] **步骤 1：写失败测试。**
`settings_token_test.go` 的 settings 用例给合成 token 并
设置 `cfg.Server.APIKey = "****"`，点击设置后断言出现“复制访问令牌”；空 token 时无按钮。
在 `settings_token_test.go` 中把 `clipboardWrite` 替换为捕获函数，点击“复制访问令牌”断言捕获到
`Options.Token` 的返回值、成功提示为“已复制访问令牌”、仍停留设置页；仅在当前 `server.apiKey` 非空时显示按钮。
不要打印真实令牌（测试使用明文合成的 `ui-secret-token`）。

- [x] **步骤 2：运行失败测试。**
- [x] **步骤 3：实现。**
`app.go` 把现有 `copyText` 的 `mygo.Clipboard.WriteText` 调用抽成测试可替换的
`clipboardWrite func(string) bool`（保留 recover 兜底和“已复制”提示）；新增
`copyAccessToken()`：若 `a.opts.Token == nil` 或返回空则 return，成功写剪贴板后
`ant.Message("已复制访问令牌", ant.MessageType(ant.StatusSuccess), ant.MessageDuration(1500*time.Millisecond))`。
`settings.go` gatewayCard 在 `a.config.Server.APIKey != ""` 时加按钮“复制访问令牌”
（`ant.ButtonIcon(ant.Copy)`，`OnClick(func(){ a.copyAccessToken() })`），保留清除按钮。
将监听地址 placeholder 与提示改为 `0.0.0.0` 和“首次启动自动生成访问令牌；非回环监听必须有访问令牌；
输入新值保存会覆盖，留空不修改。可使用“复制访问令牌”配置客户端。”；
`tokenStatus` 可保留“已设置”的掩码描述。不要从 `/api/config` 取值或明文打印令牌。

- [x] **步骤 4：运行测试并提交。** `go test ./internal/ui -count=1 -timeout 5m`；`git add internal/ui && git commit -m "feat(ui): copy generated gateway access token"`。

---

### 任务 5：文档、全量验证、真实启动/桌面验收与独立审查

**文件：**
- 修改：`README.md`（默认入口说明、模型列表页签、访问令牌机制）
- 修改：`docs/design/design.md`、`docs/design/api.md`、`docs/design/ui.md`（默认 host、首次令牌、
  GET `/api/providers/{id}/models` 已落地、模型只读页签状态）
- 新建：`HANDOFF.md` §16（本轮最终验证/提交/审查）

- [x] **步骤 1：同步文档。** 把所有“默认 127.0.0.1”的默认描述改为 `0.0.0.0`，保留“显式回环仍免鉴权
  且校验 Host；非回环必须有 `server.apiKey`；已有显式配置不改写”。在 API 表把
  `GET /api/providers/{id}/models` 标成本轮落地，注明响应 shape 及 PATCH 仍未实现。
- [x] **步骤 2：全量验证。**
  `go fmt` 用 `gofmt -l .`；`go vet ./...`；`mygo vet .`；`go mod verify`；`go mod tidy -diff`；
  `go test ./... -count=1 -timeout 10m`；全通过后启动全新临时数据目录的 headless 实例（不用用户数据）
  验证：默认监听 `0.0.0.0`、无令牌访问 `/api/state` 401、用配置中自动生成令牌访问 200、
  `/api/providers/.../models` 返回四家真实模型；`/api/config` 仍为 `****`。
- [x] **步骤 3：真实桌面验收。** 用同一全新临时目录和另行端口启动桌面端；通过 Win32/Pillow 截图（CUA
  可用时优先）看到侧栏四家 ready；打开 provider → 模型页签看到 WorkBuddy/dsh/claude-code/codex
  真实模型表格；设置页可见“复制访问令牌”按钮。若点击复制，验证剪贴板内容等于内存回调令牌（不写输出）。
  记录实际观察、限制、进程清理。
- [x] **步骤 4：独立审查。** 新子智能体只读审所有改动 + 文档 + 验证；核实并修复 P0/P1/P2 直到复核通过。
- [x] **步骤 5：最终提交、合并 main、推送。** 提交剩余文档与修复，fast-forward 合并 main，尝试 push
  origin main 与 feature 分支；确认工作树干净，完成 goal。
