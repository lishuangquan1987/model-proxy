package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

// Close 取消并等待后台刷新：退休/关闭后的实例不再发起 token 轮换、不提交凭据、不写状态。
func TestTask7CloseCancelsInFlightRefresh(t *testing.T) {
	isolateAuthEnv(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	var refreshCalls atomic.Int32
	var catalogCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			refreshCalls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				select {
				case canceled <- struct{}{}:
				default:
				}
				return
			case <-release:
			}
			_, _ = w.Write([]byte(`{"data":{"accessToken":"closed-access","expiresIn":3600}}`))
			return
		}
		catalogCalls.Add(1)
		_, _ = w.Write(wbTask7LiveModelJSON("closed-live"))
	}))
	defer srv.Close()
	defer close(release)

	dir := t.TempDir()
	authPath := filepath.Join(dir, "desktop-auth.json")
	expires := time.Now().Add(time.Hour).UnixMilli()
	authDoc := map[string]any{
		"auth": map[string]any{
			"accessToken": "closed-old", "refreshToken": "closed-refresh",
			"expiresAt": expires, "domain": "www.workbuddy.cn",
		},
		"account": map[string]any{"uid": "uid-closed-synthetic"},
	}
	raw, err := json.Marshal(authDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKBUDDY_AUTH_FILE", authPath)
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	cfgRaw, err := json.Marshal(map[string]string{"authFile": authPath})
	if err != nil {
		t.Fatal(err)
	}
	v, err := New(providers.Deps{Logger: wbTask7DiscardLogger(), HTTPClient: srv.Client(), DataDir: t.TempDir()}, cfgRaw)
	if err != nil {
		t.Fatal(err)
	}
	p := v.(*Provider)
	p.baseURL = srv.URL
	p.auth.baseURL = srv.URL
	if p.catalog != nil {
		p.catalog.baseURL = srv.URL
	}
	if _, err := p.auth.Load(context.Background()); err != nil {
		t.Fatalf("load auth: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Refresh(ctx) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh did not start")
	}
	start := time.Now()
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Refresh did not finish promptly after Close")
	}
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight refresh request was not canceled by Close")
	}
	cancel()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close/Refresh took %v, want canceled promptly", elapsed)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("refreshCalls = %d, want 1", refreshCalls.Load())
	}
	// 关闭后在途刷新不得把新凭据提交到内存（也不得写缓存）；不依赖响应迟到。
	p.auth.mu.Lock()
	cached := p.auth.cache
	p.auth.mu.Unlock()
	if cached != nil && cached.AccessToken == "closed-access" {
		t.Fatal("in-flight refresh committed credentials after Close")
	}
	// 关闭后再次 Refresh 必须直接拒绝、不再发起新请求。
	callsBefore := refreshCalls.Load() + catalogCalls.Load()
	err = p.Refresh(context.Background())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeProviderDisabled {
		t.Fatalf("Refresh after Close = %v, want provider_disabled", err)
	}
	if got := refreshCalls.Load() + catalogCalls.Load(); got != callsBefore {
		t.Fatalf("Refresh after Close issued new upstream calls: %d -> %d", callsBefore, got)
	}
	if _, _, lastErr := p.statusSnapshot(); lastErr != "" {
		t.Fatalf("lastErr written after Close: %q", lastErr)
	}
}
