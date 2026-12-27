package workbuddy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Close 取消并等待后台刷新：退休/关闭后的实例不再发起 token 轮换或写状态。
func TestTask7CloseCancelsInFlightRefresh(t *testing.T) {
	isolateAuthEnv(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			refreshCalls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
			_, _ = w.Write([]byte(`{"data":{"accessToken":"closed-access","expiresIn":3600}}`))
			return
		}
		_, _ = w.Write(wbTask7LiveModelJSON("closed-live"))
	}))
	defer srv.Close()
	defer close(release)

	auth := &AuthStore{
		client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir(),
		cache: wbTask7FreshAuth("closed-old", "closed-refresh"),
	}
	p := &Provider{
		client: srv.Client(), baseURL: srv.URL, auth: auth,
		catalog: &CatalogStore{client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir()},
		logger:  wbTask7DiscardLogger(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Refresh(ctx) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh did not start")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh did not finish after Close")
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("refreshCalls = %d, want 1", refreshCalls.Load())
	}
	if _, _, lastErr := p.statusSnapshot(); lastErr != "" {
		t.Fatalf("lastErr written after Close: %q", lastErr)
	}
}
