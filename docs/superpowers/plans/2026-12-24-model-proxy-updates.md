# model-proxy 软件更新功能实现计划

> **面向 AI 代理的工作者：** 必需子技能：使用 superpowers:subagent-driven-development（推荐）或 superpowers:executing-plans 逐任务实现此计划。步骤使用复选框（`- [ ]`）语法来跟踪进度。

**目标：** 为 `model-proxy` 桌面端接入 MyGo 内置签名更新（`mygo.Updater` + `plugins/updater`），通过国内 GitHub 加速镜像竞速读取更新清单与归档/增量包，在管理 API 与设置页提供「应用更新」状态/检查更新入口，并由 GitHub Actions 在 Release 发布时自动构建、签名、上传三平台安装包与更新产物，使用户能从旧版本安全升级到新版本。

**架构：** `mygo.json`（公钥、身份、GitHub 源）与 CI Secret `MYGO_UPDATER_PRIVATE_KEY` 构成签名信任链；`internal/updates.Source` 实现 `mygo.UpdateSource`，清单取「首个返回合法 JSON 的镜像」，归档/增量按 256 KiB 采样吞吐排名，用 `stalledBody` 空闲看门狗与 `mirrorReader` 按 `Range` 续传；`cmd/model-proxy/updater_desktop.go` 在 `mygo.App.Run()` 前注册 `SetSource` 与 `updater.New`；`internal/server` 暴露 `GET /api/updates` / `POST /api/updates/check`；`internal/ui` 设置页经 `/api/*` 或插件状态渲染卡片；`.github/workflows/release.yml` 用 `mygo build`（不传 `-upload`）与 `gh release upload` 上传，最终由 `checksums` 作业生成唯一 `SHA256SUMS`。

**技术栈：** Go 1.27.3、MyGo `v1.0.0-beta.13`、`mygo-antdesign/v2@v2.0.0-rc.2`（原定 `v2.0.0` 的模块 zip 因 `samples/testdata` 全角文件名不可下载，见上游 issue [#16](https://github.com/lishuangquan1987/mygo-antdesign/issues/16)；2026-12-25 经用户确认改锁 rc.2）、`github.com/egoist/mygo/plugins/updater`、纯 Go 无 cgo、Ed25519 签名、GitHub Actions。实现蓝本：TOL 自动更新实践（`E:\Project2026\tol\docs\update.md` 及已实测的 `internal/updates/source.go`、`ui/settings_desktop.go`、`cmd/tol/updater_desktop.go`、`.github/workflows/release.yml`）。

**规格依据：** `docs/design/updates.md`、`docs/design/api.md`（`/api/updates`、`/api/updates/check`）、`docs/design/ui.md`（设置页软件更新）、`docs/design/design.md`（版本锁定与打包矩阵）、`agents.md`、`docs/clarifications.md` A2/A31。

**范围边界：** MVP 打包矩阵 `windows/amd64, darwin/universal, linux/amd64`；本计划首次启用镜像竞速更新源（同步修订 `docs/design/updates.md:31` 原「M4+ 可选」口径）。M1–M3 的数据面与桌面 UI 主体由各自计划实现；本计划中任务 5 的 `setupUpdater()` 与任务 6 的 `UpdatesCard()` 以可编译接入点给出，在 `cmd/model-proxy/main.go` 引入 `mygo.App.Run()` 时调用。M1–M3 开发构建 `Updater.Enabled()==false` 属预期，M4 用安装版验证签名与更新。

---

## 文件结构

| 文件 | 职责 |
| --- | --- |
| `mygo.json` | MyGo 应用身份、更新公钥、GitHub 源、默认版本、Linux 包配置 |
| `CHANGELOG.md` | 按 `## <version>` 记录版本说明（mygo build 读取为 Release notes） |
| `internal/updates/mirrors.go` | 16 个 GitHub 加速镜像前缀清单（与 TOL 同源清单，维护时同步复测） |
| `internal/updates/source.go` | `mygo.UpdateSource`：清单竞速、吞吐排名、requestStream、stalledBody、mirrorReader 续传 |
| `internal/updates/source_test.go` | 清单竞速、HTML 过滤、吞吐排名、206/200 续传、空闲超时、URL 限制、取消 |
| `internal/updates/source_real_test.go` | 真实镜像下载验证（默认 Skip，`MODEL_PROXY_UPDATE_REAL_TEST=1` 开启） |
| `internal/updates/config_test.go` | 断言 `mygo.json` 身份与公钥 |
| `cmd/model-proxy/updater_desktop.go` | `setupUpdater()`（`!js` 构建）注册镜像源与 `updater.New` |
| `cmd/model-proxy/updater_desktop_test.go` | 测试 `setupUpdater` 依赖与 `TargetForRuntime` |
| `internal/server/updates.go` | `GET /api/updates` 与 `POST /api/updates/check` 处理函数 |
| `internal/server/updates_test.go` | 更新 API 契约测试 |
| `internal/ui/update_check_desktop.go` | `checkForUpdates()` 薄封装（`!js`，测试可替换） |
| `internal/ui/settings_updates.go` | 设置页「应用更新」卡片（mygo-antdesign v2 真实 API） |
| `.github/workflows/release.yml` | Release 发布触发，三平台 `mygo build` + `gh release upload` + `checksums` |
| `docs/design/updates.md` | 修改：同步 TOL 实践落地、镜像源口径与发布验证步骤 |
| `docs/design/design.md` | 修改：同步更新与打包落地说明 |

---

## 任务 1：`mygo.json`、`CHANGELOG.md` 与 CI Secret 前置

**文件：**
- 创建：`mygo.json`
- 创建：`CHANGELOG.md`
- 创建：`internal/updates/config_test.go`

- [ ] **步骤 1：前置配置 GitHub Actions Secret**

在项目 GitHub 仓库 Settings → Secrets and variables → Actions 新增 Secret `MYGO_UPDATER_PRIVATE_KEY`，值为本机 `%APPDATA%\mygo\update-keys\mygo-update.key` 的完整一行 base64（与 TOL 同一把 Ed25519 密钥，公钥 `c1lMYx3tBdBcYWHdlQdiVuOvJ6tFm2SygohMJt3AgL4=`）：

```sh
gh secret set MYGO_UPDATER_PRIVATE_KEY < "$APPDATA/mygo/update-keys/mygo-update.key"
```

私钥绝不提交仓库、写进文档或发到公共频道；丢失后已安装用户无法再验证更新，只能重装带新公钥的新版本。CI 构建前会检查该 Secret 非空，缺失即失败，避免发布一个安装后无法更新的版本。

- [ ] **步骤 2：编写失败测试 `internal/updates/config_test.go`**

```go
package updates

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestMygoJSONUpdatesIdentity(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "mygo.json"))
	if err != nil { t.Fatal(err) }
	var cfg struct {
		Name       string `json:"name"`
		Slug       string `json:"slug"`
		Identifier string `json:"identifier"`
		Version    string `json:"version"`
		Updates    struct {
			PublicKey string `json:"publicKey"`
			Github    string `json:"github"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil { t.Fatal(err) }
	if cfg.Name != "Model Proxy" || cfg.Slug != "model-proxy" || cfg.Identifier != "com.lishuangquan.model-proxy" {
		t.Fatalf("unexpected identity: %+v", cfg)
	}
	if cfg.Updates.Github != "lishuangquan1987/model-proxy" || cfg.Updates.PublicKey != "c1lMYx3tBdBcYWHdlQdiVuOvJ6tFm2SygohMJt3AgL4=" {
		t.Fatalf("unexpected updates config: %+v", cfg.Updates)
	}
	if cfg.Version == "" { t.Fatal("missing version") }
}
```

- [ ] **步骤 3：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/updates -run TestMygoJSONUpdatesIdentity -v`
预期：FAIL，`open ../../mygo.json: no such file or directory`（仅 `_test.go` 的目录 Go 可运行测试）。

- [ ] **步骤 4：创建 `mygo.json`**

```json
{
  "name": "Model Proxy",
  "slug": "model-proxy",
  "identifier": "com.lishuangquan.model-proxy",
  "version": "0.1.0",
  "copyright": "© 2026 lishuangquan1987",
  "publisher": "lishuangquan1987",
  "license": "MIT",
  "main": "./cmd/model-proxy",
  "linux": {
    "webview": false,
    "maintainer": "lishuangquan1987 <lishuangquan1987@users.noreply.github.com>"
  },
  "updates": {
    "publicKey": "c1lMYx3tBdBcYWHdlQdiVuOvJ6tFm2SygohMJt3AgL4=",
    "github": "lishuangquan1987/model-proxy"
  }
}
```

- [ ] **步骤 5：创建 `CHANGELOG.md`**

```markdown
# 更新日志

## 0.1.0

- 首个版本：MyGo 签名更新、国内镜像加速更新源与 Release 发布流水线。
```

- [ ] **步骤 6：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/updates -run TestMygoJSONUpdatesIdentity -v`
预期：PASS。

- [ ] **步骤 7：Commit**

```bash
git add mygo.json CHANGELOG.md internal/updates/config_test.go
git commit -m "docs: add mygo.json update identity and changelog"
```

---

## 任务 2：镜像清单与运行时目标名

**文件：**
- 创建：`internal/updates/mirrors.go`
- 创建：`internal/updates/mirrors_test.go`

- [ ] **步骤 1：编写失败测试 `internal/updates/mirrors_test.go`**

```go
package updates

import (
	"strings"
	"testing"
)

func TestMirrorsAndTargetForRuntime(t *testing.T) {
	m := Mirrors()
	if len(m) != 16 { t.Fatalf("mirrors: %d", len(m)) }
	for _, p := range m {
		if !strings.HasPrefix(p, "https://") || !strings.HasSuffix(p, "/") {
			t.Fatalf("bad mirror prefix: %q", p)
		}
	}
	if got := TargetForRuntime(); !strings.Contains(got, "-") {
		t.Fatalf("bad target: %q", got)
	}
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/updates -run TestMirrorsAndTargetForRuntime -v`
预期：FAIL，`undefined: Mirrors`。

- [ ] **步骤 3：编写 `internal/updates/mirrors.go`**

```go
package updates

import "runtime"

// Mirrors 返回 GitHub 发布附件加速镜像前缀（前缀代理型，形如
// https://<host>/https://github.com/...）。清单与 TOL ghx.Mirrors() 同源，
// 维护时同步复测更新，不另建更新专用镜像列表。
func Mirrors() []string {
	return []string{
		"https://gh-proxy.com/",
		"https://github.chenc.dev/",
		"https://rapidgit.jjda.de5.net/",
		"https://jiashu.1win.eu.org/",
		"https://fastgit.cc/",
		"https://github.tbap.top/",
		"https://github.dpik.top/",
		"https://ghproxy.net/",
		"https://v6.gh-proxy.org/",
		"https://gh.monlor.com/",
		"https://gh-proxy.org/",
		"https://gh.dpik.top/",
		"https://gh.sixyin.com/",
		"https://git.669966.xyz/",
		"https://cdn.gh-proxy.com/",
		"https://pull.bhop.si/",
	}
}

// TargetForRuntime 返回 mygo build 生成的更新目标名。
// macOS 统一构建为 darwin/universal，其余平台为 GOOS-GOARCH。
func TargetForRuntime() string {
	if runtime.GOOS == "darwin" {
		return "darwin-universal"
	}
	return runtime.GOOS + "-" + runtime.GOARCH
}
```

- [ ] **步骤 4：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/updates -run TestMirrorsAndTargetForRuntime -v`
预期：PASS。

- [ ] **步骤 5：Commit**

```bash
git add internal/updates/mirrors.go internal/updates/mirrors_test.go
git commit -m "feat(updates): GitHub mirror prefixes and runtime target"
```

---

## 任务 3：`mygo.UpdateSource` 镜像更新源（移植 TOL 实测引擎）

**文件：**
- 创建：`internal/updates/source.go`
- 创建：`internal/updates/source_test.go`
- 创建：`internal/updates/source_real_test.go`

- [ ] **步骤 1：编写失败测试 `internal/updates/source_test.go`**

```go
package updates

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testClient(t *testing.T, servers ...*httptest.Server) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	for _, s := range servers {
		pool.AddCert(s.Certificate())
	}
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
	}}
}

func TestManifestChoosesFirstValidMirror(t *testing.T) {
	bad := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<html>portal</html>")
	}))
	defer bad.Close()
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"version":"0.2.0","url":"https://github.com/lishuangquan1987/model-proxy/releases/download/v0.2.0/model-proxy-0.2.0-windows-amd64.tar.gz","size":64}`)
	}))
	defer good.Close()
	s := NewSource("lishuangquan1987/model-proxy", "windows-amd64", testClient(t, bad, good))
	s.Mirrors = []string{bad.URL, good.URL}
	rc, err := s.Manifest(context.Background(), false)
	if err != nil { t.Fatal(err) }
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	if !bytes.Contains(b, []byte(`"version":"0.2.0"`)) { t.Fatalf("manifest=%s", b) }
}

func TestOpenRejectsBadURL(t *testing.T) {
	s := NewSource("lishuangquan1987/model-proxy", "windows-amd64", nil)
	for _, u := range []string{
		"http://evil.example/a.tar.gz",
		"https://example.com/a.tar.gz",
		"https://github.com/o/r/releases/download/v1/a.exe",
		"https://user@github.com/o/r/releases/download/v1/a.tar.gz",
	} {
		if _, err := s.Open(context.Background(), u); err == nil { t.Fatalf("should reject %s", u) }
	}
}

func TestOpenRanksByThroughputAndResumes(t *testing.T) {
	payload := append([]byte{0x1f, 0x8b}, []byte("model-proxy update archive content for ranking test")...)
	fast := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 5-%d/%d", len(payload)-1, len(payload)))
			w.Header().Set("Content-Length", fmt.Sprint(len(payload)-5))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[5:])
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		_, _ = w.Write(payload[:5])
	}))
	defer fast.Close()
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(payload)
	}))
	defer slow.Close()
	s := NewSource("lishuangquan1987/model-proxy", "windows-amd64", testClient(t, fast, slow))
	s.Mirrors = []string{fast.URL, slow.URL}
	s.ProbeTimeout, s.RankGrace, s.IdleTimeout = 2*time.Second, 200*time.Millisecond, 2*time.Second
	raw := "https://github.com/lishuangquan1987/model-proxy/releases/download/v0.2.0/model-proxy-0.2.0-windows-amd64.tar.gz"
	s.rememberAssets([]byte(fmt.Sprintf(`{"version":"0.2.0","url":%q,"size":%d}`, raw, len(payload))))
	rc, err := s.Open(context.Background(), raw)
	if err != nil { t.Fatal(err) }
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil { t.Fatal(err) }
	if !bytes.Equal(b, payload) { t.Fatalf("payload mismatch") }
}

func TestOpenResumesAfterIdleBodyStall(t *testing.T) {
	payload := append([]byte{0x1f, 0x8b}, []byte("resume after idle stall")...)
	stop := make(chan struct{})
	stall := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=5-" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 5-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[5:])
			return
		}
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		_, _ = w.Write(payload[:5])
		if f, ok := w.(http.Flusher); ok { f.Flush() }
		select { case <-r.Context().Done(): case <-stop: }
	}))
	defer stall.Close()
	defer close(stop)
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=5-" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 5-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[5:])
			return
		}
		if r.Header.Get("Range") != "" {
			time.Sleep(80 * time.Millisecond) // 让 stall 在吞吐探测中排第一
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer good.Close()
	s := NewSource("lishuangquan1987/model-proxy", "windows-amd64", testClient(t, stall, good))
	s.Mirrors = []string{stall.URL, good.URL}
	s.ProbeTimeout, s.RankGrace, s.IdleTimeout, s.HeaderTimeout = 2*time.Second, 100*time.Millisecond, 300*time.Millisecond, 2*time.Second
	raw := "https://github.com/lishuangquan1987/model-proxy/releases/download/v0.2.0/model-proxy-0.2.0-windows-amd64.tar.gz"
	rc, err := s.Open(context.Background(), raw)
	if err != nil { t.Fatal(err) }
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil { t.Fatal(err) }
	if string(b) != string(payload) { t.Fatalf("got %q", b) }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/updates -v`
预期：FAIL，`undefined: NewSource`。

- [ ] **步骤 3：编写 `internal/updates/source.go`（直接移植 TOL 已实测实现，替换 i18n 为本地错误）**

```go
// Package updates 实现 model-proxy 的自定义 MyGo 更新源。
// 清单与更新归档都经 Mirrors() 竞速下载；内容可信由 MyGo 用编译进应用的
// Ed25519 公钥验证，本包只决定从哪里下载，不自行信任任何镜像。
package updates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultHeaderTimeout = 20 * time.Second
	defaultSampleBytes   = 256 << 10
	defaultProbeTimeout  = 8 * time.Second
	defaultRankGrace     = 2 * time.Second
	defaultIdleTimeout   = 30 * time.Second
	maxManifestBytes     = 1 << 20
	deltaMagic           = "mygo delta 1\n"
)

var (
	errManifest = errors.New("updates: all mirrors failed to return a valid manifest")
	errDownload = errors.New("updates: all mirrors failed to download the update")
	errBadURL   = errors.New("updates: unsupported file URL")
)

// Source 实现 mygo.UpdateSource。
type Source struct {
	Repo          string
	Target        string
	Client        *http.Client
	Mirrors       []string
	HeaderTimeout time.Duration
	SampleBytes   int64
	ProbeTimeout  time.Duration
	RankGrace     time.Duration
	IdleTimeout   time.Duration

	mu    sync.Mutex
	sizes map[string]int64 // 清单中的归档/增量预期总字节数
}

// NewSource 返回使用共享镜像清单的更新源。
func NewSource(repo, target string, client *http.Client) *Source {
	return &Source{Repo: repo, Target: target, Client: client}
}

func (s *Source) headerTimeout() time.Duration { if s.HeaderTimeout > 0 { return s.HeaderTimeout }; return defaultHeaderTimeout }
func (s *Source) sampleBytes() int64           { if s.SampleBytes > 0 { return s.SampleBytes }; return defaultSampleBytes }
func (s *Source) probeTimeout() time.Duration  { if s.ProbeTimeout > 0 { return s.ProbeTimeout }; return defaultProbeTimeout }
func (s *Source) rankGrace() time.Duration     { if s.RankGrace > 0 { return s.RankGrace }; return defaultRankGrace }
func (s *Source) idleTimeout() time.Duration   { if s.IdleTimeout > 0 { return s.IdleTimeout }; return defaultIdleTimeout }

func (s *Source) mirrorBases() []string {
	bases := s.Mirrors
	if bases == nil { bases = Mirrors() }
	out, seen := make([]string, 0, len(bases)), make(map[string]bool, len(bases))
	for _, base := range bases {
		base = strings.TrimRight(strings.TrimSpace(base), "/")
		if base == "" || seen[base] { continue }
		seen[base], out = true, append(out, base+"/")
	}
	return out
}

// wrapURL 把 GitHub 原始地址套到镜像前缀后面（形如
// https://gh-proxy.com/https://github.com/...），与 TOL ghx 镜像协议一致。
func wrapURL(base, raw string) string { return base + raw }

func validRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") { return false }
	for _, r := range repo {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '/' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func validTarget(target string) bool {
	if target == "" { return false }
	for _, r := range target {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') { return false }
	}
	return true
}

func (s *Source) manifestURL() (string, error) {
	if !validRepo(s.Repo) || !validTarget(s.Target) { return "", errManifest }
	return "https://github.com/" + s.Repo + "/releases/latest/download/update-" + s.Target + ".json", nil
}

func (s *Source) httpClient() *http.Client {
	base := s.Client
	if base == nil { base = http.DefaultClient }
	c := *base
	if c.CheckRedirect == nil {
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 { return errors.New("updates: too many redirects") }
			if req.URL.Scheme != "https" { return errors.New("updates: refusing non-HTTPS redirect") }
			return nil
		}
	}
	return &c
}

// Manifest 并发请求所有镜像上的最新清单，首个返回 200、≤1MiB、含 version/url
// 的合法 JSON 获胜。
func (s *Source) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	raw, err := s.manifestURL()
	if err != nil { return nil, errManifest }
	bases := s.mirrorBases()
	if len(bases) == 0 { return nil, errManifest }
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct{ body []byte; err error }
	ch := make(chan result, len(bases))
	for _, base := range bases {
		go func(u string) { body, err := s.fetchManifest(runCtx, u); ch <- result{body, err} }(wrapURL(base, raw))
	}
	for range bases {
		select {
		case <-ctx.Done(): return nil, ctx.Err()
		case r := <-ch:
			if r.err == nil {
				cancel()
				s.rememberAssets(r.body)
				return io.NopCloser(bytes.NewReader(r.body)), nil
			}
		}
	}
	if ctx.Err() != nil { return nil, ctx.Err() }
	return nil, errManifest
}

func (s *Source) fetchManifest(ctx context.Context, u string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, s.headerTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil { return nil, err }
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "model-proxy-updater")
	resp, err := s.httpClient().Do(req)
	if err != nil { return nil, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { return nil, fmt.Errorf("updates: manifest HTTP %d", resp.StatusCode) }
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil { return nil, err }
	if len(data) > maxManifestBytes { return nil, errors.New("updates: manifest too large") }
	var header struct{ Version, URL string }
	if err := json.Unmarshal(data, &header); err != nil { return nil, err }
	if header.Version == "" || header.URL == "" { return nil, errors.New("updates: invalid manifest") }
	return data, nil
}

func (s *Source) rememberAssets(data []byte) {
	var m struct {
		URL    string `json:"url"`
		Size   int64  `json:"size"`
		Deltas []struct {
			URL  string `json:"url"`
			Size int64  `json:"size"`
		} `json:"deltas"`
	}
	if err := json.Unmarshal(data, &m); err != nil { return }
	record := map[string]int64{}
	if m.URL != "" && m.Size > 0 { record[m.URL] = m.Size }
	for _, d := range m.Deltas { if d.URL != "" && d.Size > 0 { record[d.URL] = d.Size } }
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sizes == nil { s.sizes = make(map[string]int64, len(record)) }
	for u, size := range record { s.sizes[u] = size }
}

func (s *Source) expectedSize(raw string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sizes[raw]
}

func assetKind(raw string) string {
	u, err := url.Parse(raw)
	if err != nil { return "" }
	p := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(p, ".tar.gz"): return "gzip"
	case strings.HasSuffix(p, ".delta"): return "delta"
	}
	return ""
}

func assetMagicLen(kind string) int {
	switch kind { case "gzip": return 2; case "delta": return len(deltaMagic) }
	return 0
}

func assetMagicMatches(kind string, p []byte) bool {
	switch kind {
	case "gzip": return len(p) >= 2 && p[0] == 0x1f && p[1] == 0x8b
	case "delta": return len(p) >= len(deltaMagic) && string(p[:len(deltaMagic)]) == deltaMagic
	}
	return false
}

func validAssetURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "github.com") &&
		u.User == nil && assetKind(raw) != ""
}

// Open 对归档/增量地址的镜像按采样吞吐排名，返回可按偏移续传的连续流。
func (s *Source) Open(ctx context.Context, raw string) (io.ReadCloser, error) {
	if !validAssetURL(raw) { return nil, errBadURL }
	ranked := s.rankMirrors(ctx, raw)
	if ctx.Err() != nil { return nil, ctx.Err() }
	if len(ranked) == 0 { return nil, errDownload }
	r := &mirrorReader{ctx: ctx, s: s, raw: raw, kind: assetKind(raw), bases: ranked, total: s.expectedSize(raw)}
	if err := r.ensureOpen(); err != nil { return nil, err }
	return r, nil
}

func (s *Source) rankMirrors(ctx context.Context, raw string) []string {
	bases := s.mirrorBases()
	if len(bases) == 0 { return nil }
	type speed struct{ base string; bps float64 }
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan speed, len(bases))
	for _, base := range bases {
		go func(base string) { ch <- speed{base, s.probeSpeed(runCtx, wrapURL(base, raw))} }(base)
	}
	ranked := make([]speed, 0, len(bases))
	remaining := len(bases)
	var grace <-chan time.Time
	var timer *time.Timer
	defer func() { if timer != nil { timer.Stop() } }()
	for remaining > 0 {
		select {
		case <-ctx.Done(): return nil
		case sp := <-ch:
			remaining--
			if sp.bps <= 0 { continue }
			ranked = append(ranked, sp)
			if grace == nil { timer = time.NewTimer(s.rankGrace()); grace = timer.C }
		case <-grace: remaining = 0
		}
	}
	cancel()
	for {
		select {
		case sp := <-ch: if sp.bps > 0 { ranked = append(ranked, sp) }
		default: goto sortResults
		}
	}
sortResults:
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].bps > ranked[j].bps })
	out := make([]string, len(ranked))
	for i, sp := range ranked { out[i] = sp.base }
	return out
}

func (s *Source) probeSpeed(ctx context.Context, u string) float64 {
	limit := s.sampleBytes()
	kind := assetKind(u)
	need := assetMagicLen(kind)
	if need == 0 || int64(need) > limit { return 0 }
	probeCtx, cancel := context.WithTimeout(ctx, s.probeTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u, nil)
	if err != nil { return 0 }
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "model-proxy-updater")
	started := time.Now()
	resp, err := s.httpClient().Do(req)
	if err != nil { return 0 }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent { return 0 }
	prefix := make([]byte, need)
	if _, err := io.ReadFull(resp.Body, prefix); err != nil || !assetMagicMatches(kind, prefix) { return 0 }
	rest, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, limit-int64(need)))
	n := int64(need) + rest
	elapsed := time.Since(started).Seconds()
	if n <= 0 || elapsed <= 0 { return 0 }
	return float64(n) / elapsed
}

type updatingStream struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (st *updatingStream) Close() error {
	var err error
	st.once.Do(func() { err = st.ReadCloser.Close(); if st.cancel != nil { st.cancel() } })
	return err
}

// stalledBody 是空闲读看门狗：持续收到字节就允许慢速下载，整整 idleTimeout
// 无数据则取消请求，让 mirrorReader 按已交付偏移换下一个镜像续传。
type stalledBody struct {
	body    io.ReadCloser
	cancel  context.CancelFunc
	d       time.Duration
	last    atomic.Int64
	stalled atomic.Bool
	done    atomic.Bool
	timer   *time.Timer
}

func newStalledBody(body io.ReadCloser, cancel context.CancelFunc, d time.Duration) *stalledBody {
	b := &stalledBody{body: body, cancel: cancel, d: d}
	b.last.Store(time.Now().UnixNano())
	b.timer = time.AfterFunc(1<<63-1, b.check)
	b.timer.Stop()
	b.timer.Reset(d / 4)
	return b
}

func (b *stalledBody) check() {
	if b.done.Load() { return }
	if time.Since(time.Unix(0, b.last.Load())) >= b.d { b.stalled.Store(true); b.cancel(); return }
	b.timer.Reset(b.d / 4)
}

func (b *stalledBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 { b.last.Store(time.Now().UnixNano()) }
	if err != nil && b.stalled.Load() { return n, errors.New("updates: download stalled") }
	return n, err
}

func (b *stalledBody) Close() error {
	b.done.Store(true)
	b.timer.Stop()
	b.cancel()
	return b.body.Close()
}

type mirrorResponse struct {
	stream        *updatingStream
	status        int
	contentLength int64
	contentRange  string
}

// requestStream 向一个镜像发起 GET；响应头最多等 headerTimeout，响应体只受外层
// ctx 与 stalledBody 空闲超时控制。
func (s *Source) requestStream(ctx context.Context, u string, rangeStart int64) (*mirrorResponse, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil { cancel(); return nil, err }
	if rangeStart > 0 { req.Header.Set("Range", fmt.Sprintf("bytes=%d-", rangeStart)) }
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "model-proxy-updater")
	type head struct{ resp *http.Response; err error }
	ch := make(chan head, 1)
	go func() { resp, err := s.httpClient().Do(req); ch <- head{resp, err} }()
	timer := time.NewTimer(s.headerTimeout())
	defer timer.Stop()
	select {
	case <-ctx.Done():
		cancel(); h := <-ch; closeResponse(h.resp); return nil, ctx.Err()
	case <-timer.C:
		cancel(); h := <-ch; closeResponse(h.resp); return nil, errDownload
	case h := <-ch:
		if h.err != nil { cancel(); return nil, h.err }
		if h.resp.StatusCode != http.StatusOK && h.resp.StatusCode != http.StatusPartialContent {
			closeResponse(h.resp); cancel(); return nil, fmt.Errorf("updates: download HTTP %d", h.resp.StatusCode)
		}
		return &mirrorResponse{
			stream: &updatingStream{ReadCloser: newStalledBody(h.resp.Body, cancel, s.idleTimeout()), cancel: cancel},
			status: h.resp.StatusCode, contentLength: h.resp.ContentLength, contentRange: h.resp.Header.Get("Content-Range"),
		}, nil
	}
}

func closeResponse(resp *http.Response) {
	if resp != nil && resp.Body != nil { _ = resp.Body.Close() }
}

func parseContentRange(v string) (start, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.ToLower(strings.TrimSpace(v)), "bytes ")
	if !found { return 0, 0, false }
	rangePart, totalPart, found := strings.Cut(rest, "/")
	if !found { return 0, 0, false }
	first, _, found := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !found { return 0, 0, false }
	start, err := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	if err != nil || start < 0 { return 0, 0, false }
	if strings.TrimSpace(totalPart) == "*" { return start, 0, true }
	total, err = strconv.ParseInt(strings.TrimSpace(totalPart), 10, 64)
	if err != nil || total < 0 { return 0, 0, false }
	return start, total, true
}

type mirrorReader struct {
	ctx    context.Context
	s      *Source
	raw    string
	kind   string
	bases  []string
	next   int
	total  int64
	offset int64
	reader io.Reader
	closer io.Closer
	done   bool
	closed bool
}

func (r *mirrorReader) Close() error {
	if r.closed { return nil }
	r.closed = true
	r.closeCurrent()
	return nil
}

func (r *mirrorReader) closeCurrent() {
	if r.closer != nil { _ = r.closer.Close(); r.closer = nil }
	r.reader = nil
}

func (r *mirrorReader) ensureOpen() error {
	for r.reader == nil {
		if r.next >= len(r.bases) { return errDownload }
		base := r.bases[r.next]
		r.next++
		if err := r.openCandidate(base); err != nil {
			if r.ctx.Err() != nil { return r.ctx.Err() }
			continue
		}
		return nil
	}
	return nil
}

func (r *mirrorReader) openCandidate(base string) error {
	resp, err := r.s.requestStream(r.ctx, wrapURL(base, r.raw), r.offset)
	if err != nil { return err }
	ok := false
	defer func() { if !ok { _ = resp.stream.Close() } }()
	if r.offset == 0 {
		if resp.status != http.StatusOK { return fmt.Errorf("updates: initial download HTTP %d", resp.status) }
		if r.total > 0 && resp.contentLength >= 0 && resp.contentLength != r.total {
			return errors.New("updates: archive size does not match the manifest")
		}
		need := assetMagicLen(r.kind)
		if need == 0 { return errors.New("updates: unsupported asset kind") }
		prefix := make([]byte, need)
		if _, err := io.ReadFull(resp.stream, prefix); err != nil { return err }
		if !assetMagicMatches(r.kind, prefix) { return errors.New("updates: response is not an update archive") }
		if r.total <= 0 && resp.contentLength > 0 { r.total = resp.contentLength }
		r.reader, r.closer = io.MultiReader(bytes.NewReader(prefix), resp.stream), resp.stream
		ok = true
		return nil
	}
	switch resp.status {
	case http.StatusPartialContent:
		start, total, valid := parseContentRange(resp.contentRange)
		if !valid || start != r.offset { return errors.New("updates: range response starts at the wrong offset") }
		if r.total > 0 && total > 0 && total != r.total { return errors.New("updates: resumed archive size mismatch") }
		if r.total <= 0 && total > 0 { r.total = total }
		if r.total > 0 && resp.contentLength >= 0 && r.offset+resp.contentLength != r.total {
			return errors.New("updates: range length mismatch")
		}
		r.reader, r.closer = resp.stream, resp.stream
	case http.StatusOK:
		if r.total > 0 && resp.contentLength >= 0 && resp.contentLength != r.total {
			return errors.New("updates: archive size does not match the manifest")
		}
		if r.total <= 0 && resp.contentLength > 0 { r.total = resp.contentLength }
		if _, err := io.CopyN(io.Discard, resp.stream, r.offset); err != nil { return err }
		r.reader, r.closer = resp.stream, resp.stream
	default:
		return fmt.Errorf("updates: resume HTTP %d", resp.status)
	}
	ok = true
	return nil
}

func (r *mirrorReader) Read(p []byte) (int, error) {
	if r.closed { return 0, errors.New("updates: read from a closed download") }
	if len(p) == 0 { return 0, nil }
	if r.done { return 0, io.EOF }
	for {
		if r.reader == nil { if err := r.ensureOpen(); err != nil { return 0, err } }
		if r.total > 0 {
			remaining := r.total - r.offset
			if remaining <= 0 { r.done = true; r.closeCurrent(); return 0, io.EOF }
			if int64(len(p)) > remaining { p = p[:remaining] }
		}
		n, err := r.reader.Read(p)
		r.offset += int64(n)
		if r.total > 0 && r.offset >= r.total {
			r.done = true
			r.closeCurrent()
			if n > 0 { return n, nil }
			return 0, io.EOF
		}
		if err == nil {
			if n == 0 { continue }
			return n, nil
		}
		if err == io.EOF && r.total <= 0 {
			r.done = true
			r.closeCurrent()
			if n > 0 { return n, nil }
			return 0, io.EOF
		}
		r.closeCurrent()
		if n > 0 { return n, nil }
	}
}
```

- [ ] **步骤 4：编写 `internal/updates/source_real_test.go`**

```go
package updates

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"
)

func TestRealOpenViaMirrors(t *testing.T) {
	if os.Getenv("MODEL_PROXY_UPDATE_REAL_TEST") != "1" { t.Skip("set MODEL_PROXY_UPDATE_REAL_TEST=1 to run") }
	s := NewSource("lishuangquan1987/model-proxy", TargetForRuntime(), nil)
	rc, err := s.Manifest(context.Background(), false)
	if err != nil { t.Fatal(err) }
	manifest, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil { t.Fatal(err) }
	var doc struct {
		Version string `json:"version"`
		URL     string `json:"url"`
		Size    int64  `json:"size"`
	}
	if err := json.Unmarshal(manifest, &doc); err != nil { t.Fatal(err) }
	s.rememberAssets(manifest)
	file, err := s.Open(context.Background(), doc.URL)
	if err != nil { t.Fatal(err) }
	defer file.Close()
	b, err := io.ReadAll(file)
	if err != nil { t.Fatal(err) }
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b { t.Fatal("not a gzip archive") }
	if doc.Size > 0 && int64(len(b)) != doc.Size { t.Fatalf("size mismatch: %d vs %d", len(b), doc.Size) }
}
```

- [ ] **步骤 5：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/updates -v`
预期：PASS（5 个单测通过，真实镜像测试 Skip）。

- [ ] **步骤 6：Commit**

```bash
git add internal/updates/source.go internal/updates/source_test.go internal/updates/source_real_test.go
git commit -m "feat(updates): mirror racing UpdateSource with throughput ranking and resume"
```

---

## 任务 4：桌面端注册 `mygo.Updater`

**文件：**
- 创建：`cmd/model-proxy/updater_desktop.go`
- 创建：`cmd/model-proxy/updater_desktop_test.go`

- [ ] **步骤 1：编写失败测试 `cmd/model-proxy/updater_desktop_test.go`**

```go
//go:build !js

package main

import (
	"testing"

	"github.com/lishuangquan/model-proxy/internal/updates"
)

func TestUpdateRepoAndTarget(t *testing.T) {
	if updateRepo != "lishuangquan1987/model-proxy" { t.Fatalf("repo=%s", updateRepo) }
	if got := updates.TargetForRuntime(); got == "" { t.Fatal("empty target") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./cmd/model-proxy -run TestUpdateRepoAndTarget -v`
预期：FAIL，`undefined: updateRepo`。

- [ ] **步骤 3：编写 `cmd/model-proxy/updater_desktop.go`**

```go
//go:build !js

package main

import (
	mygo "github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"

	"github.com/lishuangquan/model-proxy/internal/updates"
)

const updateRepo = "lishuangquan1987/model-proxy"

// setupUpdater 注册 MyGo 官方更新窗口与镜像更新源。必须在 mygo.App.Run()
// 之前调用：插件首次自动检查在启动 10 秒后发生，晚于 App.Run 会退回默认源。
func setupUpdater() {
	mygo.Updater.SetSource(updates.NewSource(updateRepo, updates.TargetForRuntime(), nil))
	mygo.Use(updater.New(updater.Options{
		ErrorDetail: func(err error) string { return err.Error() },
	}))
}
```

- [ ] **步骤 4：在引入 `mygo.App.Run()` 的 `cmd/model-proxy/main.go` 中调用 `setupUpdater()`**

在窗口与 Gin 组装完成后、`mygo.App.Run()` 之前加入 `setupUpdater()`。M1+M2 的纯 headless `main.go` 不调用它，此时 `setupUpdater()` 仅参与编译，功能在 M3 桌面窗口接入时生效。

- [ ] **步骤 5：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./cmd/model-proxy -run TestUpdateRepoAndTarget -v`
预期：PASS。

- [ ] **步骤 6：Commit**

```bash
git add cmd/model-proxy/updater_desktop.go cmd/model-proxy/updater_desktop_test.go
git commit -m "feat(updates): register mirrored UpdateSource and updater plugin"
```

---

## 任务 5：`/api/updates` 与 `/api/updates/check` 管理端点

**文件：**
- 创建：`internal/server/updates.go`
- 创建：`internal/server/updates_test.go`
- 修改：`internal/server/server.go`（在 `NewRouter` 中注册两条路由）

- [ ] **步骤 1：编写失败测试 `internal/server/updates_test.go`**

```go
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func TestUpdatesAPI(t *testing.T) {
	dir := t.TempDir()
	cfg, _ := gateway.LoadConfig(dir)
	st, _ := usage.Open(dir, 90)
	router := NewRouter(cfg, st, nil, []string{})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/updates", nil))
	if w.Code != http.StatusOK { t.Fatalf("status=%d", w.Code) }
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil { t.Fatal(err) }
	if body["currentVersion"] == "" { t.Fatalf("body=%v", body) }
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/updates/check", nil))
	if w.Code != http.StatusOK { t.Fatalf("check status=%d", w.Code) }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/server -run TestUpdatesAPI -v`
预期：FAIL，路由返回 404（`/api/updates` 未注册）。

- [ ] **步骤 3：编写 `internal/server/updates.go`**

```go
//go:build !js

package server

import (
	"net/http"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/gin-gonic/gin"
)

type UpdatesView struct {
	CurrentVersion   string `json:"currentVersion"`
	AvailableVersion string `json:"availableVersion,omitempty"`
	AutoCheck        bool   `json:"autoCheck"`
}

func updatesHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		view := UpdatesView{CurrentVersion: mygo.App.Version()}
		if mygo.Updater.Enabled() {
			view.AvailableVersion = updater.AvailableVersion()
			view.AutoCheck = updater.AutomaticChecks()
		}
		c.JSON(http.StatusOK, view)
	}
}

func updatesCheckHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !mygo.Updater.Enabled() {
			c.JSON(http.StatusOK, UpdatesView{CurrentVersion: mygo.App.Version()})
			return
		}
		updater.CheckForUpdates()
		c.JSON(http.StatusOK, UpdatesView{
			CurrentVersion:   mygo.App.Version(),
			AvailableVersion: updater.AvailableVersion(),
			AutoCheck:        updater.AutomaticChecks(),
		})
	}
}
```

- [ ] **步骤 4：在 `internal/server/server.go` 的 `NewRouter` 中注册**

在 `/api/usage/export` 之后加入：

```go
r.GET("/api/updates", updatesHandler())
r.POST("/api/updates/check", updatesCheckHandler())
```

- [ ] **步骤 5：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/server -run TestUpdatesAPI -v`
预期：PASS。

- [ ] **步骤 6：Commit**

```bash
git add internal/server/updates.go internal/server/updates_test.go internal/server/server.go
git commit -m "feat(updates): add /api/updates status and check endpoints"
```

---

## 任务 6：设置页「应用更新」卡片（mygo-antdesign v2 真实 API）

**文件：**
- 创建：`internal/ui/update_check_desktop.go`
- 创建：`internal/ui/settings_updates.go`
- 创建：`internal/ui/settings_updates_test.go`

- [ ] **步骤 1：编写失败测试 `internal/ui/settings_updates_test.go`**

```go
//go:build !js

package ui

import "testing"

func TestCheckForUpdatesHook(t *testing.T) {
	called := false
	old := checkUpdatesFn
	checkUpdatesFn = func() { called = true }
	defer func() { checkUpdatesFn = old }()
	checkForUpdates()
	if !called { t.Fatal("checkForUpdates did not call hook") }
}
```

- [ ] **步骤 2：运行测试验证失败**

运行：`GOTOOLCHAIN=local go test ./internal/ui -run TestCheckForUpdatesHook -v`
预期：FAIL，`undefined: checkUpdatesFn`。

- [ ] **步骤 3：编写 `internal/ui/update_check_desktop.go`**

```go
//go:build !js

package ui

import "github.com/egoist/mygo/plugins/updater"

// checkUpdatesFn 可被测试替换，避免在没有注册 updater 插件的单测中调用全局状态。
var checkUpdatesFn = updater.CheckForUpdates

// checkForUpdates 打开 MyGo 更新窗口并立即检查更新。
func checkForUpdates() { checkUpdatesFn() }
```

- [ ] **步骤 4：编写 `internal/ui/settings_updates.go`**

```go
//go:build !js

package ui

import (
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/plugins/updater"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"
)

var (
	mygoApp                   = mygo.App
	updaterOnChange           = updater.OnChange
	updaterAutoChecks         = updater.AutomaticChecks
	updaterAvailableVersion   = updater.AvailableVersion
	updaterSetAutomaticChecks = updater.SetAutomaticChecks
)

// UpdatesCard 构建设置页「应用更新」卡片（在设置页视图构建函数内调用）。
func UpdatesCard() {
	t := mgo.Untrack(mgo.Current().Theme)
	auto := mgo.NewSignal(false)
	available := mgo.NewSignal("")
	// OnChange 返回取消订阅函数；卡片随窗口常驻，无需手动取消。
	_ = updaterOnChange(func() {
		auto.Set(updaterAutoChecks())
		available.Set(updaterAvailableVersion())
	})
	ant.Card("应用更新", func() {
		mgo.Column().Style(s.Width(s.Fill), s.Gap(t.Space(2))).Children(func() {
			ant.Paragraph("使用 MyGo 签名更新与国内 GitHub 加速镜像；开发构建不支持就地更新。", ant.TextSecondary())
			mgo.Dynamic(func() {
				ant.Descriptions([]ant.DescriptionItem{
					{Label: "当前版本", Value: mygoApp.Version()},
					{Label: "可用版本", Value: available.Get()},
				})
			})
			ant.Switch(auto, ant.OnChange(func() { updaterSetAutomaticChecks(auto.Peek()) }))
			mgo.Row().Style(s.Width(s.Fill), s.Gap(t.Space(2)), s.Wrap(true), s.Align(s.Center)).Children(func() {
				ant.Button("检查更新", ant.OnClick(func() { checkForUpdates() }))
			})
		})
	})
}
```

- [ ] **步骤 5：运行测试验证通过**

运行：`GOTOOLCHAIN=local go test ./internal/ui -run TestCheckForUpdatesHook -v`
预期：PASS。

- [ ] **步骤 6：在设置页视图构建函数中调用 `UpdatesCard()`**

M3 设置页构建 `ant.Card` 列表处加入 `UpdatesCard()` 一行。

- [ ] **步骤 7：Commit**

```bash
git add internal/ui/update_check_desktop.go internal/ui/settings_updates.go internal/ui/settings_updates_test.go
git commit -m "feat(ui): add application update card in settings"
```

---

## 任务 7：GitHub Actions 发布流水线

**文件：**
- 创建：`.github/workflows/release.yml`

- [ ] **步骤 1：编写流水线配置**

```yaml
name: Release

on:
  release:
    types: [published]
  workflow_dispatch:
    inputs:
      tag:
        description: "已存在的 Release tag（如 v0.1.0）"
        required: true
        type: string

permissions: {}
concurrency:
  group: release-${{ github.event.release.tag_name || inputs.tag }}
  cancel-in-progress: false

env:
  APP_NAME: model-proxy
  MYGO_VERSION: v1.0.0-beta.13

jobs:
  meta:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    permissions: { contents: read }
    outputs:
      tag: ${{ steps.m.outputs.tag }}
      version: ${{ steps.m.outputs.version }}
    steps:
      - id: m
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          set -euo pipefail
          tag="${{ github.event.release.tag_name || inputs.tag }}"
          gh release view "$tag" --repo "$GITHUB_REPOSITORY" >/dev/null
          version="${tag#v}"
          echo "tag=$tag" >> "$GITHUB_OUTPUT"
          echo "version=$version" >> "$GITHUB_OUTPUT"

  build:
    needs: meta
    timeout-minutes: 60
    strategy:
      fail-fast: false
      matrix:
        include:
          - { os: ubuntu-latest, platform: linux/amd64 }
          - { os: ubuntu-latest, platform: windows/amd64 }
          - { os: macos-latest, platform: darwin/universal }
    runs-on: ${{ matrix.os }}
    permissions: { contents: write }
    env:
      GH_TOKEN: ${{ github.token }}
      CGO_ENABLED: "0"
      GOTOOLCHAIN: local
      MYGO_UPDATER_PRIVATE_KEY: ${{ secrets.MYGO_UPDATER_PRIVATE_KEY }}
    steps:
      - uses: actions/checkout@v4
        with:
          ref: ${{ needs.meta.outputs.tag }}
      - uses: actions/setup-go@v5
        with:
          go-version: "1.27.3"
      - name: 安装 NSIS（Windows 安装器）
        if: matrix.platform == 'windows/amd64'
        run: sudo apt-get update && sudo apt-get install -y nsis
      - run: go install github.com/egoist/mygo/cmd/mygo@${{ env.MYGO_VERSION }}
      - run: echo "$(go env GOPATH)/bin" >> "$GITHUB_PATH"
      - name: 检查签名私钥
        shell: bash
        run: |
          if [ -z "${MYGO_UPDATER_PRIVATE_KEY:-}" ]; then
            echo "::error::缺少仓库 Secret MYGO_UPDATER_PRIVATE_KEY"
            exit 1
          fi
      - name: 构建并签名（不用 -upload，避免并行 SHA256SUMS 冲突）
        shell: bash
        run: |
          set -euo pipefail
          mkdir -p dist/installers dist/release
          mygo build -platform "${{ matrix.platform }}" -version "${{ needs.meta.outputs.version }}" -o dist/installers
          find dist/installers -type f \( -name 'model-proxy-*.tar.gz' -o -name 'update-*.json' -o -name '*.delta' -o -name 'model-proxy-setup-*.exe' -o -name 'model-proxy_*.deb' -o -name 'model-proxy-*.rpm' -o -name 'model-proxy-*.dmg' -o -name 'model-proxy-*.pkg' -o -name 'install.sh' -o -name 'install.ps1' \) ! -name 'SHA256SUMS' -exec cp -n {} dist/release/ \;
          gh release upload "${{ needs.meta.outputs.tag }}" dist/release/* --clobber --repo "$GITHUB_REPOSITORY"

  checksums:
    needs: [meta, build]
    if: always() && needs.meta.outputs.tag != ''
    runs-on: ubuntu-latest
    timeout-minutes: 15
    permissions: { contents: write }
    env:
      GH_TOKEN: ${{ github.token }}
      VERSION: ${{ needs.meta.outputs.version }}
    steps:
      - uses: actions/checkout@v4
      - name: 生成唯一 SHA256SUMS（仅本次版本产物）
        run: |
          set -euo pipefail
          mkdir -p dist
          gh release download "${{ needs.meta.outputs.tag }}" --dir dist --pattern "model-proxy-${VERSION}*" --pattern "model-proxy-setup-${VERSION}*" --pattern "model-proxy_${VERSION}*" --pattern "model-proxy-*-to-${VERSION}-*.delta" --repo "$GITHUB_REPOSITORY"
          cd dist
          find . -maxdepth 1 -type f ! -name 'SHA256SUMS' -printf '%f\0' | sort -z | xargs -0 sha256sum > SHA256SUMS
          gh release upload "${{ needs.meta.outputs.tag }}" SHA256SUMS --clobber --repo "$GITHUB_REPOSITORY"
```

- [ ] **步骤 2：验证 YAML 语法（本地）**

运行：`python -c "import yaml; yaml.safe_load(open('.github/workflows/release.yml',encoding='utf-8')); print('YAML OK')"`
预期：输出 `YAML OK`。

- [ ] **步骤 3：Commit**

```bash
git add .github/workflows/release.yml
git commit -m "feat(ci): release workflow with signed mygo build and checksums"
```

---

## 任务 8：同步设计文档与端到端验证

**文件：**
- 修改：`docs/design/updates.md`
- 修改：`docs/design/design.md`

- [ ] **步骤 1：在 `docs/design/updates.md` 修订口径并追加实践节**

把第 31 行「国内镜像作为 M4+ 可选项，通过切换 `updates.url` 实现」改为「M4 采用 `mygo.Updater.SetSource` 镜像竞速（复用 TOL 实践），同步启用签名与发布流水线」，并追加：

```markdown
## 9. TOL 实践落地（镜像更新源）

本项目沿用已实测的 TOL 自动更新方案：

- `internal/updates.Source` 实现 `mygo.UpdateSource`：清单并发 GET 全部镜像，首个 <1MiB、可解析 JSON 且 `version`/`url` 非空的响应获胜；归档/增量按 256 KiB 采样吞吐排名（首个成功后最多再等 2s），`wrapURL(base, raw) = base + raw` 与 ghx 镜像协议一致；`requestStream` 单独限制响应头超时 20s，`stalledBody` 空闲 30s 取消当前请求，`mirrorReader` 按 `Range: bytes=<offset>-` 续传（忽略 Range 返回 200 时丢弃已读前缀），按清单 `size` 识别提前 EOF。
- 镜像列表与 TOL `ghx.Mirrors()` 同源 16 个前缀，维护时同步复测；`url` 仅允许 `https://github.com/` 下 `.tar.gz`/`.delta`，信任来自 MyGo 的 Ed25519 签名验证。
- `mygo.Updater.SetSource` 必须在 `mygo.App.Run()` 之前调用；`go run`/`go test` 开发构建 `Updater.Enabled()==false` 是预期行为。
- macOS 更新目标固定 `darwin-universal`；MVP 打包矩阵 `windows/amd64, darwin/universal, linux/amd64`。发布流水线各平台用 `mygo build`（不传 `-upload`）生成签名清单与归档，`gh release upload` 上传，`checksums` 作业生成唯一 `SHA256SUMS`。
- 版本以 Release tag 去掉 `v` 为准，CI 用 `-version "$VERSION"` 覆盖 `mygo.json.version`。
```

- [ ] **步骤 2：在 `docs/design/design.md` §2/§11 同步更新落地说明**

补充 `mygo.json` 与 `MYGO_UPDATER_PRIVATE_KEY` 已落地、M4 用安装版完成「下载 → 验签 → 替换 → 重启」端到端验证的说明。

- [ ] **步骤 3：运行全量验证**

```sh
GOTOOLCHAIN=local CGO_ENABLED=0 gofmt -l .
GOTOOLCHAIN=local CGO_ENABLED=0 go vet ./...
GOTOOLCHAIN=local CGO_ENABLED=0 go test ./... -count=1
GOTOOLCHAIN=local CGO_ENABLED=0 go test ./internal/updates -count=1 -v
GOTOOLCHAIN=local go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.13 vet .
```

预期：全部通过；真实镜像测试默认 Skip，设 `MODEL_PROXY_UPDATE_REAL_TEST=1` 才访问外网。

- [ ] **步骤 4：本地构建并验证签名清单**

```sh
MYGO_UPDATER_PRIVATE_KEY="$(cat "$APPDATA/mygo/update-keys/mygo-update.key")" \
  GOTOOLCHAIN=local CGO_ENABLED=0 \
  go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.13 build \
  -platform windows/amd64 -version 0.1.0 -o "$TEMP/model-proxy-update-build"
```

预期：`update-windows-amd64.json` 含 `version`、`url`、`signature`、`signature2`。

- [ ] **步骤 5：Commit**

```bash
git add docs/design/updates.md docs/design/design.md
git commit -m "docs: record TOL-based mirrored updater implementation"
```
