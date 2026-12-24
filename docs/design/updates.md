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

- 首版更新源使用 GitHub Releases + `v<version>` tag（同仓库暂不发 CLI Release，不使用 `tagPrefix`）；国内镜像作为 M4+ 可选项，通过切换 `updates.url` 实现。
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
