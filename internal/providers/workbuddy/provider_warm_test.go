package workbuddy

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

func TestWarmLoadsCredentialStatusWithoutCatalogRequest(t *testing.T) {
	env := isolateAuthEnv(t)
	authPath := filepath.Join(env.LocalAppData, "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info")
	writeAuthFile(t, authPath, map[string]any{
		"auth": map[string]any{
			"accessToken":      "synthetic-access",
			"refreshToken":     "synthetic-refresh",
			"expiresAt":        time.Now().Add(time.Hour).UnixMilli(),
			"refreshExpiresAt": time.Now().Add(2 * time.Hour).UnixMilli(),
			"domain":           "www.workbuddy.cn",
		},
		"account": map[string]any{"uid": "synthetic-user-123456"},
	}, time.Time{})
	t.Setenv("WORKBUDDY_AUTH_FILE", authPath)

	var networkCalls atomic.Int32
	client := &http.Client{Transport: wbTask7RoundTripFunc(func(*http.Request) (*http.Response, error) {
		networkCalls.Add(1)
		return nil, errors.New("unexpected catalog request")
	})}
	v, err := New(providers.Deps{Logger: wbTask7DiscardLogger(), HTTPClient: client, DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := v.(*Provider)

	if before := p.Status(context.Background()); before.State != core.StateNeedsLogin {
		t.Fatalf("uninitialized status = %+v, want needs_login before Warm", before)
	}
	if err := p.Warm(context.Background()); err != nil {
		t.Fatalf("Warm: %v", err)
	}
	after := p.Status(context.Background())
	if after.State != core.StateReady {
		t.Fatalf("status after Warm = %+v, want ready", after)
	}
	if after.Account == "" || after.Message != "" {
		t.Fatalf("status after Warm account=%q message=%q", after.Account, after.Message)
	}
	if details := wbTask7Details(after.Details); details["凭据文件"] != authPath {
		t.Fatalf("observed credential path = %q, want %q", details["凭据文件"], authPath)
	}
	if networkCalls.Load() != 0 {
		t.Fatalf("Warm issued %d catalog/network requests, want 0", networkCalls.Load())
	}
}

func TestWarmRecordsCredentialLoadFailure(t *testing.T) {
	isolateAuthEnv(t)
	missing := filepath.Join(t.TempDir(), "missing-workbuddy.info")
	t.Setenv("WORKBUDDY_AUTH_FILE", missing)
	v, err := New(providers.Deps{Logger: wbTask7DiscardLogger()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := v.(*Provider)
	if err := p.Warm(context.Background()); err == nil {
		t.Fatal("Warm succeeded for a missing explicit credential file")
	}
	st := p.Status(context.Background())
	if st.State != core.StateNeedsLogin || st.Message == "" {
		t.Fatalf("status after failed Warm = %+v, want needs_login with an explanatory message", st)
	}
}

func TestWarmCancellationThenCloseStopsElectronLookup(t *testing.T) {
	env := isolateAuthEnv(t)
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hexDecodeForTest("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(env.Root, "encrypted-warm.info")
	writeAuthFile(t, authPath, map[string]any{
		"accessToken": encryptedValue(t, float64(1), sealSyntheticEnvelope(t, key, 1, nonce, "synthetic-encrypted-access")),
		"expiresAt":   time.Now().Add(time.Hour).UnixMilli(),
		"domain":      "www.workbuddy.cn",
		"uid":         "synthetic-user-123456",
	}, time.Time{})

	started := make(chan struct{})
	stopped := make(chan struct{})
	locator := &ElectronLocator{
		locate: func(context.Context) (string, error) { return "synthetic-electron", nil },
		run: func(ctx context.Context, _ string) ([]byte, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		},
	}
	p := &Provider{
		auth:    &AuthStore{authFile: authPath, locator: locator},
		locator: locator,
		logger:  wbTask7DiscardLogger(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- p.Warm(ctx) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("Warm did not start the Electron key lookup")
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Warm succeeded after its caller context was canceled")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Warm did not return after its caller context was canceled")
	}
	select {
	case <-stopped:
		t.Fatal("caller cancellation canceled the shared Electron lookup before Close")
	case <-time.After(20 * time.Millisecond):
	}

	closed := make(chan struct{})
	go func() {
		_ = p.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Provider.Close did not cancel and wait for the Electron lookup")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("Provider.Close returned before the Electron lookup stopped")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Provider.Close: %v", err)
	}
}

func TestWarmDoesNotReplaceOtherOperationError(t *testing.T) {
	t.Run("success keeps other error", func(t *testing.T) {
		env := isolateAuthEnv(t)
		authPath := filepath.Join(env.Root, "warm.info")
		writeAuthFile(t, authPath, map[string]any{
			"auth":    map[string]any{"accessToken": "synthetic-access", "expiresAt": time.Now().Add(time.Hour).UnixMilli(), "domain": "www.workbuddy.cn"},
			"account": map[string]any{"uid": "synthetic-user-123456"},
		}, time.Time{})
		t.Setenv("WORKBUDDY_AUTH_FILE", authPath)
		v, err := New(providers.Deps{Logger: wbTask7DiscardLogger()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		p := v.(*Provider)
		p.setLastErr("catalog request failed")
		if err := p.Warm(context.Background()); err != nil {
			t.Fatalf("Warm: %v", err)
		}
		st := p.Status(context.Background())
		if st.State != core.StateReady || st.Message != "catalog request failed" {
			t.Fatalf("warm success replaced another operation's error: %+v", st)
		}
	})

	t.Run("failure keeps other error", func(t *testing.T) {
		isolateAuthEnv(t)
		t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing.info"))
		v, err := New(providers.Deps{Logger: wbTask7DiscardLogger()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		p := v.(*Provider)
		p.setLastErr("catalog request failed")
		if err := p.Warm(context.Background()); err == nil {
			t.Fatal("Warm succeeded for a missing credential file")
		}
		st := p.Status(context.Background())
		if st.Message != "catalog request failed" {
			t.Fatalf("warm failure replaced another operation's error: %+v", st)
		}
	})
}
