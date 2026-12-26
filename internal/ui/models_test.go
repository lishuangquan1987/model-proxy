//go:build !js

package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mgo "github.com/egoist/mygo/ui"
)

const testProviderModelsJSON = `{
  "models": [{
    "id": "hy3", "name": "HY3", "contextWindow": 131072, "maxOutput": 8192,
    "capabilities": {"images": true, "tools": true, "reasoning": true, "efforts": ["low", "high"]}
  }],
  "disabled": [], "aliases": {}, "source": "live", "fetchedAt": "2026-12-26T03:00:00Z"
}`

func TestViewProviderModelsTabLoadsOnDemandAndRefreshes(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/providers/workbuddy/models" {
			t.Errorf("path = %q", r.URL.Path)
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testProviderModelsJSON))
	}))
	defer srv.Close()

	a := newTestUI(t)
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.postUIHook = func(fn func()) { fn() }
	a.ctx = context.Background()
	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("查看详情"); err != nil {
		t.Fatalf("click provider detail: %v", err)
	}
	tt.Frame()
	if err := tt.Click("模型"); err != nil {
		t.Fatalf("click models tab: %v", err)
	}
	waitFor(t, "provider models loaded", func() bool {
		return a.modelsLoaded && !a.modelsLoading
	})
	tt.Frame()
	containsAll(t, tt.Texts(),
		"模型列表（1）", "目录来源：live", "刷新模型",
		"hy3", "HY3", "131,072", "8,192", "工具 / 图片 / 推理 / 档位：low, high")
	if got := hits.Load(); got != 1 {
		t.Fatalf("model requests = %d, want 1 on first tab open", got)
	}
	tt.Frame()
	if got := hits.Load(); got != 1 {
		t.Fatalf("model requests = %d, want no polling", got)
	}
	if err := tt.Click("刷新模型"); err != nil {
		t.Fatalf("click refresh models: %v", err)
	}
	waitFor(t, "provider models refreshed", func() bool {
		return hits.Load() == 2 && !a.modelsLoading
	})
}

func TestProviderModelsErrorRetryAndEmptyState(t *testing.T) {
	var hits atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"upstream_unavailable","message":"目录暂不可用"}}`))
			return
		}
		if hits.Load() == 2 {
			_, _ = w.Write([]byte(`{"models":[],"source":"cache","fetchedAt":"2026-12-26T03:00:00Z"}`))
			return
		}
		_, _ = w.Write([]byte(testProviderModelsJSON))
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.postUIHook = func(fn func()) { fn() }
	a.ctx = context.Background()
	a.requestProviderModels("workbuddy")
	waitFor(t, "models error", func() bool { return !a.modelsLoading && a.modelsErr != "" })
	if !strings.Contains(a.modelsErr, "目录暂不可用") {
		t.Fatalf("modelsErr = %q", a.modelsErr)
	}

	fail.Store(false)
	a.requestProviderModels("workbuddy")
	waitFor(t, "models retry loaded", func() bool { return a.modelsLoaded && !a.modelsLoading })
	if len(a.modelsData.Models) != 0 || a.modelsErr != "" || a.modelsData.Source != "cache" {
		t.Fatalf("empty models = %+v err=%q", a.modelsData, a.modelsErr)
	}

	a.requestProviderModels("workbuddy")
	waitFor(t, "models refreshed", func() bool { return a.modelsLoaded && !a.modelsLoading && hits.Load() == 3 })
	if len(a.modelsData.Models) != 1 || a.modelsData.Models[0].ID != "hy3" {
		t.Fatalf("models after refresh = %+v", a.modelsData)
	}
}

func TestProviderModelsStaleProviderResponseIgnored(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		_, _ = w.Write([]byte(testProviderModelsJSON))
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.postUIHook = func(fn func()) { fn() }
	a.ctx = context.Background()
	a.requestProviderModels("workbuddy")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("workbuddy models request did not start")
	}
	a.openProvider("dsh")
	close(release)
	// postUIHook 是同步执行；等响应 goroutine 完成回写后再断言。
	time.Sleep(50 * time.Millisecond)
	if a.modelsFor != "" || a.modelsLoaded || a.modelsData.Models != nil {
		t.Fatalf("stale workbuddy models leaked into dsh: for=%q loaded=%v data=%+v",
			a.modelsFor, a.modelsLoaded, a.modelsData)
	}
}

func TestViewProviderModelsEmptyState(t *testing.T) {
	a := newTestUI(t)
	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("查看详情"); err != nil {
		t.Fatalf("click provider detail: %v", err)
	}
	tt.Frame()
	a.modelsFor = "workbuddy"
	a.modelsLoaded = true
	a.modelsData = providerModelsView{Source: "cache", Models: []providerModel{}}
	a.modelsRev.Set(a.modelsRev.Peek() + 1)
	if err := tt.Click("模型"); err != nil {
		t.Fatalf("click models tab: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(), "模型列表（0）", "目录来源：cache", "该 Provider 当前没有可用模型")
}
