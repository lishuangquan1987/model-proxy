package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/server"
)

func TestMain(m *testing.M) {
	// run() 现在对 headless/桌面统一取单实例锁；同进程多组测试共用锁会互相拒绝，
	// 在本测试进程里用可替换钩子绕过系统锁，真实锁由 runDesktop 之外的生产路径持有。
	acquireSingleInstance = func() bool { return true }
	os.Exit(m.Run())
}

func TestRunVersionAndHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--version"}, &stdout, &stderr); err != nil {
		t.Fatalf("--version: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "model-proxy "+server.Version {
		t.Fatalf("--version stdout = %q", got)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatalf("--help: %v", err)
	}
	for _, flag := range []string{"-data-dir", "-host", "-port", "-headless", "-version"} {
		if !strings.Contains(stderr.String(), flag) {
			t.Fatalf("--help output missing %s: %s", flag, stderr.String())
		}
	}
}

func TestRunRejectsInvalidPortBeforeWritingConfig(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := run([]string{"--data-dir", dir, "--port", "70000", "--headless"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "invalid port") {
		t.Fatalf("run(--port 70000) error = %v, want invalid port", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("config.json must not be written on invalid port (stat err = %v)", statErr)
	}
}

func TestRunRejectsInvalidHostBeforeWritingConfig(t *testing.T) {
	for _, host := range []string{"localhost.", "999.999.999.999", "127.0.0.1:6000", "bad host"} {
		dir := t.TempDir()
		var stdout, stderr bytes.Buffer
		err := run([]string{"--data-dir", dir, "--host", host, "--headless"}, &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), "invalid --host") {
			t.Fatalf("run(--host %q) error = %v, want invalid --host", host, err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(statErr) {
			t.Fatalf("config.json must not be written on invalid host %q (stat err = %v)", host, statErr)
		}
	}
}

// 监听失败（端口被占用）时不得把 CLI 的 --port 写入 config.json，否则后续无参数启动会继续失败。
func TestRunListenFailureDoesNotPersistOverride(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port

	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	err = run([]string{"--data-dir", dir, "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--headless"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("run with occupied port error = %v, want listen failure", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("config.json must not be written when listen fails (stat err = %v)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "usage")); !os.IsNotExist(statErr) {
		t.Fatalf("usage store must not be opened when listen fails (stat err = %v)", statErr)
	}
}

// headless 也要先拿单实例锁：拿不到时必须在创建 data-dir/load config/bind 之前退出，
// 不能与已有实例共享 dataDir 或占用另一端口。
func TestRunStopsWhenSingleInstanceLockNotAcquired(t *testing.T) {
	old := acquireSingleInstance
	defer func() { acquireSingleInstance = old }()
	calls := 0
	acquireSingleInstance = func() bool {
		calls++
		return false
	}
	dir := filepath.Join(t.TempDir(), "never-created")
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--data-dir", dir, "--headless"}, &stdout, &stderr); err != nil {
		t.Fatalf("run with lock denied returned error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("acquireSingleInstance calls = %d, want 1", calls)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("data dir must not be created when lock is denied (stat err = %v)", err)
	}
}

// 启动时只轮询后台状态，不能因为尚未调用 /models 就一直显示 needs_login。
func TestSetupRuntimeWarmsWorkBuddyCredentialStatus(t *testing.T) {
	isolateLocalAgentConfig(t)
	authPath := filepath.Join(t.TempDir(), "workbuddy-desktop.info")
	expires := time.Now().Add(time.Hour).UnixMilli()
	doc := fmt.Sprintf(`{"auth":{"accessToken":"synthetic-access","refreshToken":"synthetic-refresh","expiresAt":%d,"domain":"www.workbuddy.cn"},"account":{"uid":"synthetic-user-123456"}}`, expires)
	if err := os.WriteFile(authPath, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKBUDDY_AUTH_FILE", authPath)
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: t.TempDir(), host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		st, err := rt.svc.Status(context.Background(), "workbuddy")
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if st.State == core.StateReady {
			if st.Account == "" {
				t.Fatalf("ready status has no masked account: %+v", st)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("startup did not warm WorkBuddy credential status without a model request: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSetupRuntimeRetriesWarmAndPollsSuccessfulCredentialState(t *testing.T) {
	isolateLocalAgentConfig(t)
	oldInitial, oldPoll := providerWarmInitialRetry, providerWarmPollInterval
	providerWarmInitialRetry = 10 * time.Millisecond
	providerWarmPollInterval = 25 * time.Millisecond
	defer func() {
		providerWarmInitialRetry = oldInitial
		providerWarmPollInterval = oldPoll
	}()

	authPath := filepath.Join(t.TempDir(), "workbuddy-desktop.info")
	t.Setenv("WORKBUDDY_AUTH_FILE", authPath)
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")
	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: t.TempDir(), host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	// 先缺少凭据：首次预热失败后的后台退避不能就此停在 needs_login。
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, err := rt.svc.Status(context.Background(), "workbuddy")
		if err != nil {
			t.Fatal(err)
		}
		if st.State == core.StateNeedsLogin && st.Message != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing credential did not produce a checked needs_login state: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	writeMainTestAuth(t, authPath, "synthetic-user-123456")
	waitMainTestStatus(t, rt, "workbuddy", core.StateReady, "synthetic-user first login")

	// 成功也不停止轮询：桌面端换号后，仅 /api/state 轮询也要反映新账号。
	writeMainTestAuth(t, authPath, "synthetic-user-654321")
	deadline = time.Now().Add(2 * time.Second)
	for {
		st, err := rt.svc.Status(context.Background(), "workbuddy")
		if err != nil {
			t.Fatal(err)
		}
		if st.State == core.StateReady && st.Account == "syn****321" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("successful credential polling did not observe the new account: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func isolateLocalAgentConfig(t *testing.T) {
	t.Helper()
	t.Setenv("DSH_HOME", filepath.Join(t.TempDir(), "missing-dsh"))
	t.Setenv("DSH_PROFILE", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "missing-claude"))
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "missing-codex"))
	t.Setenv("DEEPSEEK_CONFIG_PATH", filepath.Join(t.TempDir(), "missing-deepseek", "config.toml"))
	t.Setenv("QWEN_HOME", filepath.Join(t.TempDir(), "missing-qwen"))
	t.Setenv("OPENCODE_CONFIG", filepath.Join(t.TempDir(), "missing-opencode", "opencode.json"))
}

func writeMainTestAuth(t *testing.T, path, uid string) {
	t.Helper()
	expires := time.Now().Add(time.Hour).UnixMilli()
	doc := fmt.Sprintf(`{"auth":{"accessToken":"synthetic-access","refreshToken":"synthetic-refresh","expiresAt":%d,"domain":"www.workbuddy.cn"},"account":{"uid":%q}}`, expires, uid)
	if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	// 状态缓存按文件身份/mtime 决定是否重读，显式推进修改时间避免测试时钟粒度造成歧义。
	future := time.Now().Add(time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}

func waitMainTestStatus(t *testing.T, rt *appRuntime, providerID string, want core.State, label string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, err := rt.svc.Status(context.Background(), providerID)
		if err != nil {
			t.Fatal(err)
		}
		if st.State == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: status = %+v, want %q", label, st, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
