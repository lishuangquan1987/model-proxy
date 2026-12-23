# 软件更新

基于 MyGo 的应用使用其内置的签名更新（`mygo.Updater`），不需要自己写下载、校验和替换逻辑。官方说明见 MyGo 仓库的 `docs/updates.md`、`docs/plugins/updater.md`、`docs/distribution.md`。

## 1. 工作方式

- 构建时 `mygo build` 为每个平台生成更新归档、差量包（delta）和清单 `update-<os>-<arch>.json`，并用更新私钥签名。
- 应用内置更新公钥；`mygo.Updater.Check` 读取最新 Release 的清单并比较版本。
- `Install` 下载差量（没有则完整包），验证 Ed25519 签名后替换应用；下次启动生效，或调用 `mygo.App.Relaunch()` 立即重启。
- 上一版本会保留到新版本正常启动；新版本首次启动失败会自动回滚，`RolledBack` 返回被回滚的版本。

## 2. 配置与密钥

先执行 `mygo keygen` 生成密钥对：公钥写入 `mygo.json` 的 `updates.publicKey`；私钥只放 CI Secret（`MYGO_UPDATER_PRIVATE_KEY`），不要提交仓库。私钥丢失后，已安装用户将无法再收到更新。

```json
{
  "name": "model-proxy",
  "identifier": "com.lishuangquan.model-proxy",
  "version": "0.1.0",
  "updates": {
    "publicKey": "<mygo-update.pub 的内容>",
    "github": "lishuangquan1987/model-proxy"
  }
}
```

- 若仓库同时发布 CLI 等其他 Release，设置 `tagPrefix`（如 `desktop-v`），避免混淆。
- 不用 GitHub 时改为 `updates.url` 指向 HTTPS 目录（或配置 `updates.s3`）；上传时把清单放在最后。

## 3. 构建与发布

```sh
MYGO_UPDATER_PRIVATE_KEY="$(cat mygo-update.key)" go tool mygo build -upload
```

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

- **首选方式 A**：用 `updater.Plugin` 获得原生的检查/更新窗口；设置页另放“当前版本 + 检查更新 + 自动检查开关 + 可用版本提示”，通过 updater 的状态 API 读取，不重复实现下载与验签。
- **更新前收尾**：重启或安装前停止 Gin 接受新请求、取消进行中的流、刷盘消耗记录、释放 5678 端口；安装完成后 `Relaunch`。
- **数据与安装目录分离**：配置、凭据缓存、消耗记录均在用户目录（默认 `~/.local-model-proxy`），不放在安装目录；更新只替换程序文件，不影响数据。
- **版本与发布**：版本号遵循 SemVer，`CHANGELOG.md` 每个版本一节；发布流程为改版本与 changelog → 打 tag → CI 执行 `go tool mygo build -upload` → 发布 Release → 用旧版本安装包验证一次更新。
- **系统签名**：macOS 公证/签名、Windows 安装包签名与 MyGo 更新签名是两件事；前者影响用户安装时的系统信任，后者保证更新包来源。

## 6. 限制与注意

- 开发构建和包管理器安装的版本不会后台自动更新（`Enabled()` 为 false）。
- 更新密钥丢失后已安装用户无法再更新；私钥只能放在密码管理器和 CI Secrets。
- 检查 GitHub Releases 受 API 限流（每地址每小时 60 次），默认每天一次足够；频繁手动检查时给界面提示。
- 支持系统代理或 `HTTPS_PROXY`；更新请求只走 HTTPS。
- 可选加固：用 `mygo keygen -algorithm ml-dsa-65` 追加后量子公钥，并在配置里写 `publicKeys`，与 Ed25519 同时验签。
