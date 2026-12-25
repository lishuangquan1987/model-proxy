# 软件更新

基于 MyGo 的应用使用其内置的签名更新（`mygo.Updater`），不需要自己写下载、校验和替换逻辑。官方说明见 MyGo 仓库的 `docs/updates.md`、`docs/plugins/updater.md`、`docs/distribution.md`。

## 1. 工作方式

- 构建时 `mygo build` 为每个平台生成更新归档、差量包（delta）和清单 `update-<os>-<arch>.json`，并用更新私钥签名。
- 应用内置更新公钥；`mygo.Updater.Check` 读取最新 Release 的清单并比较版本。
- `Install` 下载差量（没有则完整包），验证 Ed25519 签名后替换应用；下次启动生效，或调用 `mygo.App.Relaunch()` 立即重启。
- 上一版本会保留到新版本正常启动；新版本首次启动失败会自动回滚，`RolledBack` 返回被回滚的版本。

## 2. 配置与密钥

先执行 `mygo keygen` 生成密钥对：公钥写入 `mygo.json` 的 `updates.publicKey`；私钥只放 CI Secret（`MYGO_UPDATER_PRIVATE_KEY`），不要提交仓库。私钥丢失后，已安装用户将无法再收到更新。

mygo.json 身份字段已定稿（A31）：`name: "Model Proxy"`、`slug: "model-proxy"`、`identifier: "com.lishuangquan.model-proxy"`、`version: "0.1.0"`，发布仓库 `lishuangquan1987/model-proxy`。注意 MyGo 配置没有 `appName` 字段。

```json
{
  "name": "Model Proxy",
  "slug": "model-proxy",
  "identifier": "com.lishuangquan.model-proxy",
  "version": "0.1.0",
  "updates": {
    "publicKey": "<mygo-update.pub 的内容>",
    "github": "lishuangquan1987/model-proxy"
  }
}
```

- 首版更新源使用 GitHub Releases + `v<version>` tag（同仓库暂不发 CLI Release，不使用 `tagPrefix`）；M4 采用 `mygo.Updater.SetSource` 镜像竞速（复用 TOL 实践），同步启用签名与发布流水线。
- `mygo keygen` 由项目负责人在本机执行，公钥写入 `mygo.json`，私钥托管于个人密码管理器与 GitHub Actions Secrets `MYGO_UPDATER_PRIVATE_KEY`；私钥丢失即永久断更。
- `CHANGELOG.md` 在首次发布前创建并维护 `## <version>` 章节；CI 校验 tag 去前缀后与 `mygo.json.version` 一致。
- 首版跳过 macOS 公证 / Windows 安装包代码签名，安装时需说明系统安全提示；M1–M3 关闭自动更新，M4 启用更新签名。

- 若仓库同时发布 CLI 等其他 Release，设置 `tagPrefix`（如 `desktop-v`），避免混淆。
- 不用 GitHub 时改为 `updates.url` 指向 HTTPS 目录（或配置 `updates.s3`）；上传时把清单放在最后。

## 3. 构建与发布

```sh
MYGO_UPDATER_PRIVATE_KEY="$(cat mygo-update.key)" go tool mygo build -upload
```

MVP 打包矩阵（A2、A31）：`windows/amd64, darwin/universal, linux/amd64`；Windows arm64 与 Linux arm64 作为 M4+ 附加目标；macOS 签名/公证只能在 macOS runner 执行。

- `-upload` 会把安装包、归档、差量包和清单一起上传，并在 GitHub 创建草稿 Release；发布 Release 后成为 latest，应用即可看到更新。
- 带 `tagPrefix` 的 Release 发布时不要设为 latest（`gh release edit ... --latest=false`）。
- `CHANGELOG.md` 中需要有对应版本的章节（如 `## 1.2.0`），构建时作为 Release notes 写入清单。
- 在 GitHub Actions 中，tag 触发构建，`MYGO_UPDATER_PRIVATE_KEY` 从 Secrets 注入；多平台用 `-platform darwin/universal,windows/amd64,windows/arm64,linux/amd64,linux/arm64`。

## 4. 应用内接入

### 方式 A：内置更新窗口（推荐先做）

```go
import "github.com/egoist/mygo/plugins/updater"

mygo.Use(updater.Plugin)
```

- 启动 10 秒后后台检查一次，之后每天一次；发现新版本时弹出原生的更新窗口，提供 Install Update / Remind Me Later / Skip This Version。
- 安装时显示下载进度，完成后提示重启；用户也可开启自动下载安装。
- `updater.MenuItem()` 提供“Check for Updates…”菜单项；`updater.CheckForUpdates()` 可供设置页按钮调用。
- `updater.New(updater.Options{...})` 可调检查间隔、关闭自动检查、是否提示重启、图标和文案。
- 用户偏好与状态存在 `PathUserData/updater.json`，可通过 `AutomaticChecks`、`AutomaticDownloads`、`AvailableVersion`、`OnChange` 读取或订阅。
- 原生 UI 应用同样可用，不依赖 WebView。

### 方式 B：自定义更新界面

```go
if mygo.Updater.Enabled() {
	up, err := mygo.Updater.Check(ctx)
	if err == nil && up != nil {
		// 显示 up.Version、up.Notes（Markdown）
		_ = up.Install(ctx, func(downloaded, total int64) { /* 进度条 */ })
		_ = mygo.App.Relaunch()
	}
}
```

- `Enabled()` 为 false 表示当前构建不能自更新（开发构建、或无安装目录写权限）。
- `Check` 在已是最新或离线时返回 nil；`Install` 内部完成下载、验签、替换与失败回退完整包。
- `mygo.Updater.SetPrereleases(true)` 可接收预发布版本；`mygo.App.Relaunch()` 重启进入新版本。

## 5. model-proxy 的约定

- **首选方式 A**（M4 启用）：用 `updater.Plugin` 获得原生的检查/更新窗口；设置页另放“当前版本 + 检查更新 + 自动检查开关 + 可用版本提示”，通过 updater 的状态 API 读取，不重复实现下载与验签。M1–M3 关闭自动更新。
- **更新前收尾**：停接新请求 → 等最多 10s → cancel 在途流 → 刷盘消耗记录 → 关 HTTP 并释放 5678 端口与锁；安装完成后 `Relaunch`。
- **数据与安装目录分离**：配置、凭据缓存、消耗记录均在用户目录（默认 `~/.local-model-proxy`），不放在安装目录；更新只替换程序文件，不影响数据。
- **版本与发布**：版本号遵循 SemVer，`CHANGELOG.md` 每个版本一节；发布流程为改版本与 changelog → 打 tag → CI 执行 `go tool mygo build -upload` → 发布 Release → 用旧版本安装包验证一次更新。
- **系统签名**：macOS 公证/签名、Windows 安装包签名与 MyGo 更新签名是两件事；前者影响用户安装时的系统信任，后者保证更新包来源。

## 6. 限制与注意

- 开发构建和包管理器安装的版本不会后台自动更新（`Enabled()` 为 false）。
- 更新密钥丢失后已安装用户无法再更新；私钥只能放在密码管理器和 CI Secrets。
- 检查 GitHub Releases 受 API 限流（每地址每小时 60 次），默认每天一次足够；频繁手动检查时给界面提示。
- 支持系统代理或 `HTTPS_PROXY`；更新请求只走 HTTPS。
- 可选加固：用 `mygo keygen -algorithm ml-dsa-65` 追加后量子公钥，并在配置里写 `publicKeys`，与 Ed25519 同时验签。

## 7. 镜像与多地址

MyGo 的 `updates` 只接受**一个**更新源，且 `github` 与 `url` 二选一（同时配置或都不配会报错 `updates needs either github (owner/name) or url`），没有 `mirrors` 列表或自动故障转移字段；`s3` 还需要同时配置 `url`。

想优先走镜像时，有三种做法：

1. **自建镜像 / CDN（推荐）**：构建时把 `updates.url` 设成镜像的 HTTPS 目录（如 `https://dl.example.com/model-proxy`），应用完全不访问 GitHub API；用 `updates.s3` 让 `mygo build -upload` 直接传对象存储，或用 CI 同步发布产物。更新签名不绑定 URL，镜像原样提供清单和文件即可。
2. **保留 `updates.github` + 运行时自定义回退**：用 `mygo.Updater.SetSource` 提供自定义 `UpdateSource`——`Manifest` 先拉镜像的 `update-<target>.json`，失败再回退 GitHub；`Open` 把清单里的 URL 重写到镜像主机，失败再回退原地址。清单的 `signature2`、`signatures`、大小等字段必须保持原样，只改文件 URL 是允许的。
3. **CDN/负载均衡多回源**：把多来源藏在同一个 HTTPS 域名后，应用仍只看到 `updates.url` 一个地址。

注意：只镜像安装包、但清单仍从 GitHub 拉取是不够的，因为清单里的下载 URL 指向构建时配置的源；要么构建时就设 `updates.url`，要么在 `SetSource.Open` 中重写 URL。

## 8. 版本号从哪里来

- **默认来源**：`mygo.json` 或 `mygo.config.ts` 的 `version` 字段；两者都没写时默认为 `0.1.0`。`mygo build` 不会自动读取 git tag。
- **`mygo.config.ts` 可以计算版本**：例如从 `package.json` 读取或使用 CI 环境变量，导出普通对象或返回配置的函数都可以。
- **`-version` 覆盖**：`mygo build -version <v>` 用传入值替换配置里的版本；会去掉前缀（配置了 `updates.tagPrefix` 去掉它，否则去掉开头的 `v`）。例如 tag `v1.2.0` → `1.2.0`，`desktop-v1.2.0`（`tagPrefix: "desktop-v"`）→ `1.2.0`。
- **版本号的用途**：
  - 通过 `-ldflags -X` 注入二进制，`mygo.App.Version()` 返回它，自更新比较版本也用它；
  - 决定安装包、归档、差量包、manifest 的文件名；
  - 写入 macOS 的 `CFBundleShortVersionString` / `CFBundleVersion`、Windows 安装器版本、Linux 包版本；
  - 写入更新清单的 `version`，并用于匹配 `CHANGELOG.md` 的 `## <version>` 章节；
  - 发布 GitHub Release 时，tag 为 `updates.tagPrefix + version`（默认前缀 `v`，即 `v1.2.0`）。

**发布注意**：`mygo build -upload` 按**配置里的 version** 查找或创建 Release，而不是按触发 CI 的 tag。如果 tag 是 `v1.3.0` 而配置仍是 `1.2.0`，产物会被传到 `v1.2.0` 的 Release。

推荐做法二选一：

```sh
# A. 先改配置里的 version 并写 CHANGELOG，再提交、打 tag
# B. 不改配置版本，CI 里用 tag 覆盖：
go tool mygo build -upload -version "$GITHUB_REF_NAME"
```

也可以在 CI 里增加一步，校验 tag 去掉前缀后与配置的 `version` 一致，不一致就让流水线失败。

## 9. TOL 实践落地（镜像更新源）

本项目沿用已实测的 TOL 自动更新方案：

- `internal/updates.Source` 实现 `mygo.UpdateSource`：清单并发 GET 全部镜像，在合法响应（200、≤1MiB、可解析 JSON 且 `version`/`url` 非空）中取 **版本号最高者**——首个合法响应后最多再等 `RankGrace`（默认 2s），全部镜像都已作答则立即决定；版本比较与 MyGo 一致（数字段按数值比较，预发布版本小于同号正式版，构建元数据忽略）。不能直接用第一个合法响应：镜像可能缓存旧清单，实测 `rapidgit.jjda.de5.net` 的 `latest` 清单带 `s-maxage=86400`、最快返回却仍是旧版本，会盖过其它镜像的新版本导致更新被漏掉（v0.2.0 安装版因此未能发现 v0.2.1；v0.2.2 修复）。归档/增量按 256 KiB 采样吞吐排名（首个成功后最多再等 2s），`wrapURL(base, raw) = base + raw` 与 ghx 镜像协议一致；`requestStream` 单独限制响应头超时 20s，`stalledBody` 空闲 30s 取消当前请求，`mirrorReader` 按 `Range: bytes=<offset>-` 续传（忽略 Range 返回 200 时丢弃已读前缀），按清单 `size` 识别提前 EOF。另保留 TOL 对门户 HTML、截断响应、`Content-Range` 校验与上下文取消的处理。
- 镜像列表与 TOL `ghx.Mirrors()` 同源 16 个前缀，维护时同步复测；`url` 仅允许 `https://github.com/` 下 `.tar.gz`/`.delta`，信任来自 MyGo 的 Ed25519 签名验证。错误使用包内英文 error，由 updater 窗口的 `ErrorDetail` 直接展示。
- `mygo.Updater.SetSource` 必须在 `mygo.App.Run()` 之前调用；`go run`/`go test` 开发构建 `Updater.Enabled()==false` 是预期行为。桌面默认入口（`cmd/model-proxy/desktop.go` 的 `runDesktop()`）先调用 `setupUpdater()` 再 `mygo.App.Run()`；`--headless` 路径不调用 `setupUpdater()`，也不创建窗口。
- macOS 更新目标固定 `darwin-universal`；MVP 打包矩阵 `windows/amd64, darwin/universal, linux/amd64`。发布流水线各平台用 `mygo build`（不传 `-upload`）生成签名清单与归档，`gh release upload` 上传，`checksums` 作业生成唯一 `SHA256SUMS`。
- 发布流水线（`.github/workflows/release.yml`）以 `release: published` 或 `workflow_dispatch` 触发：`meta` 校验 tag 与 Release 并算出 `version`；`build` 在 ubuntu-latest 交叉构建 linux/amd64、windows/amd64（apt `nsis`）并在 **macos-15-intel**（Intel x64）构建 darwin/universal（darwin/universal 在 Intel runner 上交叉编译两架构、CGO 关闭；2026-12-25 首次发布时 `macos-latest` 指向 macOS 26 arm64，因 arm64 runner 容量受限排队 15 分钟后被取消，故改用 Intel runner 规避，见 workflow 注释）；每个构建作业先上传安装包/归档/脚本，再单独上传 `update-*.json`（`gh release upload` 单条命令内部并发上传，不能靠 glob 参数顺序保证清单最后到达）。`install.sh` 由 linux 作业统一上传（darwin 构建也会生成同内容脚本，darwin 作业排除它，避免两个作业并发 `--clobber` 同名附件的竞态）。`checksums` 仅在 `build` 成功时按版本限定 pattern 下载本次产物（deb/rpm 按 mygo 的 `debVersion`/`rpmVersion` 规则改写预发布版本；`update-*.json` 自带签名、不进入校验和；按 gh 2.x 当前行为，某个 pattern 无匹配不会报错，首次发布无 delta 仍可成功——以首次 Release 实际日志为准），排序后生成唯一 `SHA256SUMS`。与 TOL 的 `always()` best-effort 不同，build 失败时不发布不完整校验和；同一 tag 重跑且部分失败时可能残留上一轮 `SHA256SUMS`，重跑前不要将残缺 Release 当完整发布，修复后 `workflow_dispatch` 重跑并以 `--clobber` 覆盖。
- 版本以 Release tag 去掉 `v` 为准。tag 白名单形如 `^v[0-9][0-9A-Za-z._+-]*$`：无 `v` 前缀时清单内归档/安装脚本地址拼出的 `v<version>` 会 404（且 `releases/download/v<version>/...` 不存在），因此拒绝；白名单同时防参数/路径/字符注入，但不校验严格 SemVer（发布前人工保证 SemVer 且 `CHANGELOG.md` 有对应章节）。CI 用 `-version "$VERSION"` 覆盖 `mygo.json.version`；`CHANGELOG.md` 的 `## <version>` 章节由 `mygo build` 作为 Release notes 读取，每次发布（含预发布）都要先补对应章节。`--version` 与 `/healthz` 使用 `server.Version`（`var`），构建作业经 `MYGO_LDFLAGS="-X .../internal/server.Version=$VERSION"` 注入；`/api/updates` 优先读 `mygo.App.Version()`（由 `-version` 注入），开发构建回退 `server.Version`。
- 应用内入口：`internal/server` 的 `GET /api/updates`（当前版本/可用版本/自动检查开关）与 `POST /api/updates/check`（启用时触发检查）；`Enabled()==false`（开发构建）或 updater 插件未注册（headless 不注册）时只返回 `currentVersion` 与 `autoCheck:false`、省略 `availableVersion`，不调用 `updater.*`（未注册时其 `used()` 会 panic）。`setupUpdater()` 成功 `mygo.Use(updater...)` 后调用 `server.MarkUpdaterPluginRegistered()`，端点才读取/触发更新状态。`internal/ui` 的 `UpdatesCard()` 与 `checkForUpdates()` 已接入设置页（设置页构建处直接调用 `UpdatesCard()`）；`updater.Enabled()==false` 时卡片禁用自动检查/检查更新并显示原因，避免开发构建展示与 `/api/updates` 不一致的可操作开关。自动检查偏好只由 updater 插件的 `updater.json` 管理；主配置的 `ui.autoCheckUpdates` 为保留字段，`PUT /api/config` 不应用它（`/api/updates.autoCheck` 读插件值）。`internal/ui` 依赖锁定 `mygo-antdesign/v2@v2.0.0-rc.2`：原定 `v2.0.0` 的模块 zip 因 `samples/testdata` 全角文件名（含 `、`）被 Go 拒绝、goproxy 与本地均无法下载（上游 issue #16），`v2.0.0-rc.2` 是上游修复后的已发布 tag，`go.mod` 同样要求 `mygo v1.0.0-beta.13`，2026-12-25 经用户确认改锁。
- 前置与验证边界：仓库 Secret `MYGO_UPDATER_PRIVATE_KEY` 已配置（值为本机 `mygo-update.key`，不写入仓库/文档）；本地 `mygo build` 可生成签名清单（含 `version`/`url`/`signature`/`signature2`）与 `SHA256SUMS`、归档哈希校验一致。**2026-12-25 首次正式发布 `v0.1.0` 已完成**：Actions 三平台构建、上传与 `SHA256SUMS` 全部成功，并用 `mygo.json` 公钥对三平台清单做了独立 Ed25519 验签（`signature`/`signature2` 均通过）、真实镜像源下载测试通过，详见 §10。预发布 tag（如 `v0.2.0-rc.1`）发布时必须把 GitHub Release 标为 pre-release，否则默认 `releases/latest` 清单会指向它。真实安装版「下载 → 验签 → 替换 → 重启」端到端验证仍属 M4：M3 桌面接线已完成（见 §11），但本轮尚未用安装版执行下载→验签→替换→重启；v0.1.0 安装版为纯 headless，不会自我更新。

## 10. 首次真实发布验证记录（2026-12-25）

- **Release/tag**：`v0.1.0` 于 2026-12-24T20:16Z 创建（非 draft、非 pre-release、`releases/latest`），tag 指向 `70e8ca3`（含数据面与更新计划全部提交；`tag..main` 仅 CI runner 与文档差异，产品代码相同）。首次 `release` 事件 run `51659947578`：**attempt 1**（20:16:36Z）`meta`、`windows/amd64`、`linux/amd64` 成功，`darwin/universal` 在 `macos-latest`（arm64 runner；actions/runner-images 文档中该标签对应当前 macOS 26 arm64）排队 15m02s 后 job 被取消——annotation `The job was not acquired by Runner of type hosted even after multiple attempts` + “macOS arm64 runner 容量受限” notice，`checksums` 跳过，attempt 1 结论 failure；随后对旧 run 的 rerun（**attempt 2**，20:33:39–20:38:04）仍沿用 tag 内旧 workflow（`macos-latest`、runner 未分配），20:38 被取消，run 最终 conclusion `cancelled`。
- **runner 修正与重跑**：main `3b3dd28` 将 darwin 作业改为 `macos-15-intel`（Intel x64；`darwin/universal` 在 Intel runner 上以 `CGO_ENABLED=0` 交叉编译两架构，并用 `hdiutil` 生成 dmg，不依赖 arm64 runner；Intel runner 属逐步退役平台，后续若标签/容量变化需再评估），然后**新触发** `gh workflow run release.yml -f tag=v0.1.0 --ref main` → run `51663229330`：`meta` 3s、`linux/amd64` 1m36s、`windows/amd64` 1m27s、`darwin/universal` 5m34s、`SHA256SUMS` 5s，全部成功。**重跑注意**：`v0.1.0` tag 内的 `release.yml` 仍是旧 `macos-latest`；重跑旧 run `51659947578`（UI Re-run 或 `gh run rerun`）会沿用旧 workflow（attempt 2 已证实），必须新触发 `gh workflow run ... --ref main`（或 rerun 已用新配置的 `51663229330`）；`release: published` 事件本身使用默认分支 workflow，不受 tag 内旧配置影响；后续版本 tag 自带 Intel 配置。
- **产物（13 个）**：`model-proxy-0.1.0-{linux-amd64,windows-amd64,darwin-universal}.tar.gz`、`model-proxy-setup-0.1.0-amd64.exe`、`model-proxy_0.1.0_amd64.deb`、`model-proxy-0.1.0-1.x86_64.rpm`、`model-proxy-0.1.0.dmg`、`install.sh`、`install.ps1`、`update-{linux-amd64,windows-amd64,darwin-universal}.json`、`SHA256SUMS`；首次发布无 delta/previous/pkg（预期；`install.sh` 只有一份，darwin 上传已被排除）。
- **校验和**：下载全部附件后 `sha256sum -c SHA256SUMS` 对 9 个载荷（3 归档、3 安装包、dmg、两脚本）全部 `OK`；`SHA256SUMS` 不含 `update-*.json`；清单 `size`/`url` 与 Release 附件一致。Linux 归档内二进制 `--version` 输出 `model-proxy 0.1.0`；deb 元数据 `Version: 0.1.0`；darwin 归档含 `Model Proxy.app` 与 `_CodeSignature`。
- **独立公钥验签**：用 `mygo.json` 公钥（`c1lMYx...`）对三平台清单做 Ed25519 验证：`signature`（归档 SHA-256 digest）与 `signature2`（`mygo-update-file-2\napp <identifier>\nkind archive\ntarget <target>\nversion 0.1.0\nfrom \nsha256 <hex>\n` 语句）全部 `valid`；归档 SHA-256 与 `SHA256SUMS` 对应行一致。
- **真实镜像源**：`MODEL_PROXY_UPDATE_REAL_TEST=1 go test ./internal/updates -run TestRealOpenViaMirrors -count=1 -v` 通过（`real manifest version=0.1.0`，清单读取 + 镜像下载归档 + 长度/ gzip 完整性校验，9.2s）。
- **同 tag 重跑与缓存备注**：首次构建（20:17Z）与重跑构建（20:41Z）产物字节不同（如 windows 归档 6912908→6912906）；Release 上当前清单与 `SHA256SUMS` 对应第二次构建（6912906）。约 04:40 与 04:58（+08）两次真实镜像测试均命中首次构建缓存（6912908 的清单+归档）；约 04:57 逐镜像探测显示部分镜像仍缓存旧清单（如 `rapidgit.jjda.de5.net` 6912908），部分已回源（`fastgit.cc`、`github.tbap.top`、`gh.dpik.top`、`gh.sixyin.com`、`pull.bhop.si` 返回 6912906）。旧缓存对（6912908 清单+归档）也已独立公钥验签通过（`signature`/`signature2` valid，归档 sha256 `c01338b0…`），与当前 Release 的 6912906 对（sha256 `7d944898…`）均为同一私钥签名、各自自洽；差异只在于当前 `SHA256SUMS` 对应第二次构建，旧归档不在其中。因此**生产发布应把 tag 视为不可变**：修复 CI 后优先 bump 版本重建；必须重跑同 tag 时需等待各镜像/CDN 回源并人工核对；每次发布前确认 `CHANGELOG.md` 有对应章节。
- **Windows 安装包冒烟**：`model-proxy-setup-0.1.0-amd64.exe /S` 静默安装到 `%LOCALAPPDATA%\Programs\Model Proxy`（per-user，无需管理员）；安装版 `Model Proxy.exe --version` → `model-proxy 0.1.0`，`/healthz` 返回 `version:"0.1.0"`；`GET /api/updates` 与 `POST /api/updates/check` 均 200 且返回 `{"currentVersion":"0.1.0","autoCheck":false}`（安装版为打包构建、`Updater.Enabled()==true` 但插件未注册，守卫使其不调用 `updater.*`、不 panic）；`Uninstall.exe /S` 后安装目录与 HKCU 卸载项已清理。安装版是纯 headless（没有 M3 的 `App.Run`/`setupUpdater`），因此不执行下载→验签→替换→重启；该步仍属 M4。
- **环境说明（v0.1.0 发布当时）**：安装包冒烟时本机 WorkBuddy 检测为 `needs_login`（当时 WorkBuddy 未运行/未登录；03:13 的 headless 真实上游 chat/SSE E2E 曾为 ready），属宿主机登录态变化，不是本次发布改动引入；真实上游 E2E 见数据面验收记录/最终报告。**当时** M3 设置页与 updater 窗口运行时（`UpdatesCard()`/`setupUpdater()`）尚未接线，应用内自动检查与更新窗口的真实交互仍未验证；M3 接线与后续验证见 §11 及之后。发布后 `gh` 的 OAuth token scopes 为 `gist`/`read:org`/`repo`、**无 `workflow` scope**：修改 `.github/workflows/*` 的推送需用带 `workflow` scope 的凭据（`gh auth refresh -s workflow`，或本机 wincred 助手等其他凭据），不影响 Actions 内 `github.token`；纯文档推送可用 WSL gh 凭据。

## 11. M3 桌面接线与主窗口验证记录（2026-12-25）

- **代码范围**：`cmd/model-proxy/main.go`（headless/桌面公共装配，**单实例锁覆盖 headless 与桌面**）、`cmd/model-proxy/desktop.go`（窗口/托盘、`setupUpdater()` 在 `App.Run()` 前、Run 返回后优雅关闭）、`internal/ui`（主窗口壳、概览、统计数字表、日志、设置页、Provider 只读概览/接入片段、`UpdatesCard()` 接入）、`internal/server` 的 `PUT /api/config` 增加 `ui.theme` 部分更新与 theme 校验（`ui.autoCheckUpdates` 为保留字段，PUT 不应用；自动检查偏好由 updater 插件 `updater.json` 维护）。
- **自动化**：`gofmt -l .` 无输出、`go vet ./...` 通过、`mygo vet .` 通过。全量 `go test ./... -count=1` 首次运行只有既有 `internal/updates` 的镜像时序用例 `TestOpenSkipsHTMLReturnedForFullDownload` 失败（`fast mirror full GET attempts = 0, want 1`）；单测重跑 `-count=3` 3/3 通过，与本轮改动无关，属已知时序波动。`internal/ui` 用 MyGo `ui.NewTester` 覆盖主窗口/设置页渲染、导航、Provider 接入片段、统计/日志，以及主题重建/离页回页后 `updater.OnChange` 订阅仍为 1 次；临时截图测试（1240×820 浅色/暗色概览、1240×1500 浅色/暗色设置页）用于人工目检，测试代码与截图均未入库。
- **主题与设置**：`ui.theme` 经 `PUT /api/config` 写入并回读；`selectTheme` 成功后才 `ant.Apply` + `themeRev` 重建根视图；`system` 模式监听 `mygo.Theme.OnUpdated` 且只订阅一次。`PUT /api/config` 的测试覆盖 `ui` 字段合法部分更新、非法 theme（`neon`/空/`DARK`）400 且内存与磁盘均不变、回读默认值。
- **真实进程冒烟**：开发二进制以 `--data-dir <tmp> --port 5689` 启动成功，`/healthz` 200；stderr 显示 `gateway listening ... headless=false`，未见 panic（MyGo 开发期 signal 提示不计为失败；其中 `settings_updates.go` 的写入提示仅在 updater 变更回调触发时出现，未影响功能测试）。**桌面控制（CUA）申请 Model Proxy 应用授权超时**，因此未通过鼠标键盘/原生截图验证真实窗口的托盘隐藏/恢复、主题分段点击；此项明确列为未验证，离线 `ui.NewTester` 渲染不冒充真实窗口交互。
- **打包构建冒烟**：`go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.13 build -platform windows/amd64` 成功（未提供签名私钥，输出提示不签名更新，仅用于 M3 冒烟，产物不入库）。运行 `dist/windows-amd64/Model Proxy.exe --data-dir <tmp> --port 5690`：`/healthz` 200 `version:"0.1.0"`；`GET /api/updates` 与 `POST /api/updates/check` 均为 `{"currentVersion":"0.1.0","autoCheck":true}`（当前 latest 即 v0.1.0，故无 `availableVersion`）。这证明打包构建的 `setupUpdater()` 已注册 updater 插件、`MarkUpdaterPluginRegistered()` 生效，`/api/updates` 开始读取真实插件状态。
- **开发构建降级**：同一开发二进制 `--headless --port 5691` 的 `GET /api/updates` 与 `POST /api/updates/check` 均为 `{"currentVersion":"0.1.0","autoCheck":false}`；`--headless` 未注册 updater/窗口。
- **独立审查后的修订（2026-12-25）**：审查指出 `--headless` 未参与单实例锁（P1）、状态显示未生效的新 host/port、失败后侧栏仍绿色、配置写入并发乱序、`ui.autoCheckUpdates` 双事实源及 host/port 文档不一致等。已修：单实例锁在 `run()` 分派前获取（headless 持锁不聚焦；`cmd/model-proxy` 测试用可替换钩子，实测 headless A 占用时第二实例不创建 data-dir/不监听即退出）；`/api/state` 改报实际绑定地址（新增 `NewRouterWithAddress`，主程序传入监听地址）；侧栏优先显示控制面连接失败/旧状态提示；配置写入串行队列且主题失败只回退“仍是该选择”的分段值（Tester 用慢 dark + 快 light 验证最终为 light）；`ui.autoCheckUpdates` 保留但不经 PUT 应用，开发构建 `UpdatesCard` 禁用自动检查/检查按钮；UI 文档明确当前 host/port 只持久化、重启生效。
- **未完成/后续**：M4 安装版更新全链路 E2E（§10 的 v0.1.0 安装版是纯 headless，不能自我更新）；M3 其余管理端点/Provider 启停等见 `ui.md` §8；CUA 授权问题若持续存在，需用户重新授予桌面控制权限后再补托盘/主题的真实交互实测。
