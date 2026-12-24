package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRunVersionAndHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--version"}, &stdout, &stderr); err != nil {
		t.Fatalf("--version: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "model-proxy 0.1.0" {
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
