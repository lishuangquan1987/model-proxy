//go:build !js

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/server"
	"github.com/lishuangquan/model-proxy/internal/updates"
)

func TestUpdateRepoAndTarget(t *testing.T) {
	if updateRepo != "lishuangquan1987/model-proxy" {
		t.Fatalf("repo = %s", updateRepo)
	}
	if got := updates.TargetForRuntime(); got == "" {
		t.Fatal("empty target")
	}
}

// 更新源读取的仓库必须与 mygo.json 的 updates.github 一致，否则镜像会去拉
// 另一个仓库的 Release 清单。
func TestUpdateRepoMatchesMygoJSON(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "mygo.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Updates struct {
			Github string `json:"github"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Updates.Github != updateRepo {
		t.Fatalf("mygo.json updates.github = %q, updateRepo = %q", cfg.Updates.Github, updateRepo)
	}
}

// setupUpdater 成功注册 updater 插件后才允许 /api/updates* 调用 updater.*；
// 本测试验证注册动作与 server 的就绪标记联动。`-count=2` 时第二次跳过 Use（mygo 不允许重复注册）。
func TestSetupUpdaterRegistersPlugin(t *testing.T) {
	if !server.UpdaterPluginRegistered() {
		setupUpdater()
	}
	if !server.UpdaterPluginRegistered() {
		t.Fatal("setupUpdater did not mark the updater plugin ready")
	}
}
