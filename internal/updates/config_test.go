package updates

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
			Webview    bool   `json:"webview"`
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
	if !strings.Contains(string(changelog), "## "+cfg.Version) {
		t.Fatalf("CHANGELOG.md missing section for version %q", cfg.Version)
	}
	// 桌面 UI 是原生 MyGo 控件而非 WebView；Linux 打包必须显式关闭 webview。
	if cfg.Linux.Webview {
		t.Fatal("linux.webview must be false")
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
