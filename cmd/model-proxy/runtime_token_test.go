package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/gateway"
)

func TestGenerateAccessTokenUsesRandomBytes(t *testing.T) {
	tok, err := generateAccessToken(strings.NewReader("0123456789abcdef0123456789abcdef"))
	if err != nil || len(tok) != 43 {
		t.Fatalf("token length=%d err=%v", len(tok), err)
	}
	other, err := generateAccessToken(strings.NewReader("fedcba9876543210fedcba9876543210"))
	if err != nil || other == tok {
		t.Fatalf("tokens were not different: %q %q, err=%v", tok, other, err)
	}
	if _, err := generateAccessToken(strings.NewReader("short")); err == nil {
		t.Fatal("short randomness accepted")
	}
}

func TestInitialAccessTokenRules(t *testing.T) {
	old := randomAccessTokenReader
	randomAccessTokenReader = bytes.NewReader(bytes.Repeat([]byte{7}, 32))
	t.Cleanup(func() { randomAccessTokenReader = old })

	tok, err := initialAccessToken(true, "0.0.0.0", "")
	if err != nil || len(tok) != 43 {
		t.Fatalf("fresh non-loopback token length=%d err=%v", len(tok), err)
	}
	if _, err := initialAccessToken(false, "0.0.0.0", ""); err == nil ||
		!strings.Contains(err.Error(), "non-loopback") {
		t.Fatalf("existing non-loopback without key error = %v", err)
	}
	if tok, err := initialAccessToken(true, "127.0.0.1", ""); err != nil || tok != "" {
		t.Fatalf("loopback token=%q err=%v", tok, err)
	}
	if tok, err := initialAccessToken(true, "0.0.0.0", "already-set"); err != nil || tok != "" {
		t.Fatalf("existing key token=%q err=%v", tok, err)
	}
}

func TestSetupRuntimeDefaultLANGeneratesAndPersistsToken(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.info"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")
	old := randomAccessTokenReader
	randomAccessTokenReader = bytes.NewReader(bytes.Repeat([]byte{42}, 32))
	t.Cleanup(func() { randomAccessTokenReader = old })

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	rt, err := setupRuntime(cliOptions{dataDir: dataDir, port: port, headless: true})
	if err != nil {
		t.Fatalf("setupRuntime default LAN: %v", err)
	}
	stop := func(rt *appRuntime) {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			stop(rt)
		}
	})

	cfg := rt.cfg.Get()
	if cfg.Server.Host != "0.0.0.0" || len(cfg.Server.APIKey) != 43 {
		t.Fatalf("default server host=%q token length=%d", cfg.Server.Host, len(cfg.Server.APIKey))
	}
	if got := rt.addr; got != net.JoinHostPort("0.0.0.0", strconv.Itoa(port)) {
		t.Fatalf("configured listen address = %q", got)
	}
	persisted, err := gateway.LoadConfig(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Get().Server.APIKey != cfg.Server.APIKey {
		t.Fatal("generated access token was not persisted")
	}
	if persisted.Get().Server.APIKey == "" {
		t.Fatal("persisted access token is empty")
	}
	handler := rt.srv.Handler
	unauthorized := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	handler.ServeHTTP(unauthorized, req)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated health status=%d", unauthorized.Code)
	}
	authorized := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Server.APIKey)
	handler.ServeHTTP(authorized, req)
	if authorized.Code != http.StatusOK {
		t.Fatalf("authenticated health status=%d", authorized.Code)
	}
	configRecord := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Server.APIKey)
	handler.ServeHTTP(configRecord, req)
	var view struct {
		Server struct {
			APIKey string `json:"apiKey"`
		} `json:"server"`
	}
	if configRecord.Code != http.StatusOK || json.Unmarshal(configRecord.Body.Bytes(), &view) != nil ||
		view.Server.APIKey != "****" {
		t.Fatalf("masked config status=%d body=%s", configRecord.Code, configRecord.Body.String())
	}

	stop(rt)
	stopped = true
	again, err := setupRuntime(cliOptions{dataDir: dataDir, headless: true})
	if err != nil {
		t.Fatalf("restart same data dir: %v", err)
	}
	t.Cleanup(func() { stop(again) })
	if again.cfg.Get().Server.APIKey != cfg.Server.APIKey || again.addr != rt.addr {
		t.Fatalf("restart changed token or persisted address: addr=%q token length=%d",
			again.addr, len(again.cfg.Get().Server.APIKey))
	}
}

func TestSetupRuntimeExistingNonLoopbackWithoutKeyStillFails(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.info"))
	dir := t.TempDir()
	cfg, err := gateway.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *gateway.Config) error {
		c.Server.Host = "0.0.0.0"
		c.Server.APIKey = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	_ = portListener.Close()
	rt, err := setupRuntime(cliOptions{dataDir: dir, port: port, headless: true})
	if err == nil || !strings.Contains(err.Error(), "non-loopback") {
		t.Fatalf("existing exposed config without key: rt=%v err=%v", rt, err)
	}
}

func TestSetupRuntimeFreshLoopbackOverrideKeepsNoToken(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.info"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")
	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	rt, err := setupRuntime(cliOptions{dataDir: dataDir, host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatalf("setupRuntime fresh loopback: %v", err)
	}
	rt.warmCancel()
	rt.warmWG.Wait()
	_ = rt.ln.Close()
	closeProviders(rt.prov)
	if got := rt.cfg.Get().Server; got.Host != "127.0.0.1" || got.APIKey != "" {
		t.Fatalf("fresh loopback override server host=%q token length=%d", got.Host, len(got.APIKey))
	}
	persisted, err := gateway.LoadConfig(dataDir)
	if err != nil || persisted.Get().Server.APIKey != "" {
		t.Fatalf("fresh loopback override wrote a token: %v", err)
	}
}

func TestSetupRuntimeFreshNonLoopbackBindFailureWritesNoConfig(t *testing.T) {
	isolateLocalAgentConfig(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.info"))
	occupied, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	dataDir := t.TempDir()
	rt, err := setupRuntime(cliOptions{dataDir: dataDir, port: port, headless: true})
	if err == nil || rt != nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("expected bind failure: rt=%v err=%v", rt, err)
	}
	for _, path := range []string{
		filepath.Join(dataDir, "config.json"),
		filepath.Join(dataDir, "usage"),
	} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("bind failure created %s: stat err=%v", path, statErr)
		}
	}
}
