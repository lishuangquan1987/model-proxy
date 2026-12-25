package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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

func TestRunRejectsNonLoopbackWithoutKeyBeforeWritingConfig(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := run([]string{"--data-dir", dir, "--host", "0.0.0.0", "--headless"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "non-loopback") {
		t.Fatalf("run(--host 0.0.0.0) error = %v, want non-loopback check", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("config.json must not be written on non-loopback validation failure (stat err = %v)", statErr)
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
	err = run([]string{"--data-dir", dir, "--port", strconv.Itoa(port), "--headless"}, &stdout, &stderr)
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
