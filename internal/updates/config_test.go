package updates

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestMygoJSONUpdatesIdentity(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "mygo.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Name       string `json:"name"`
		Slug       string `json:"slug"`
		Identifier string `json:"identifier"`
		Version    string `json:"version"`
		Main       string `json:"main"`
		Icon       string `json:"icon"`
		Linux      struct {
			// MyGo 的 linux.webview 是 *bool：缺省（nil）等价 true，必须显式写 false
			// 才能让 Linux 包不依赖 WebKitGTK，所以这里也按指针判断是否显式关闭。
			Webview    *bool  `json:"webview"`
			Maintainer string `json:"maintainer"`
		} `json:"linux"`
		Updates struct {
			PublicKey string `json:"publicKey"`
			Github    string `json:"github"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "Model Proxy" || cfg.Slug != "model-proxy" || cfg.Identifier != "com.lishuangquan.model-proxy" {
		t.Fatalf("unexpected identity: %+v", cfg)
	}
	if cfg.Updates.Github != "lishuangquan1987/model-proxy" || cfg.Updates.PublicKey != "c1lMYx3tBdBcYWHdlQdiVuOvJ6tFm2SygohMJt3AgL4=" {
		t.Fatalf("unexpected updates config: %+v", cfg.Updates)
	}
	if cfg.Version == "" {
		t.Fatal("missing version")
	}
	if cfg.Main != "./cmd/model-proxy" {
		t.Fatalf("unexpected main: %q", cfg.Main)
	}
	// 更新说明由 mygo build 从 CHANGELOG.md 读取，必须存在对应 version 的章节。
	changelog, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	// 与 mygo 的解析规则保持一致：只认 `## ` 二级标题，版本可写成 `## 0.1.0` 或
	// `## [0.1.0]`，版本后必须是行尾或空白；避免 `### 0.1.0`、`## 0.1.0-rc.1`
	// 这类子串误通过。
	heading := regexp.MustCompile(`(?m)^##\s+\[?` + regexp.QuoteMeta(cfg.Version) + `\]?(?:\s|$)`)
	if !heading.MatchString(string(changelog)) {
		t.Fatalf("CHANGELOG.md missing section for version %q", cfg.Version)
	}
	// 桌面 UI 是原生 MyGo 控件而非 WebView；Linux 打包必须显式关闭 webview。
	if cfg.Linux.Webview == nil || *cfg.Linux.Webview {
		t.Fatal("linux.webview must be explicitly false")
	}
	if cfg.Linux.Maintainer != "lishuangquan1987 <lishuangquan1987@users.noreply.github.com>" {
		t.Fatalf("unexpected linux.maintainer: %q", cfg.Linux.Maintainer)
	}
	// 仓库当前没有 assets/icon.png：允许未来补图标，但配置了 icon 就必须指向真实文件。
	if cfg.Icon != "" {
		if _, err := os.Stat(filepath.Join("..", "..", cfg.Icon)); err != nil {
			t.Fatalf("icon %q does not exist: %v", cfg.Icon, err)
		}
	}
}
