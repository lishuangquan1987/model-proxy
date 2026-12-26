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

	"github.com/lishuangquan/model-proxy/internal/core"
)

const testProviderModelsJSON = `{
  "models": [{
    "id": "hy3", "name": "HY3", "contextWindow": 131072, "maxOutput": 8192,
    "capabilities": {"images": true, "tools": true, "reasoning": true, "efforts": ["low", "high"]}
  }],
  "disabled": [], "aliases": {}, "source": "live", "fetchedAt": "2026-12-26T03:00:00Z"
}`

// newModelsTester 把 postUI 回调排入 channel，再由 Tester 主线程中的快捷键事件消费。
// 这样测试与真实窗口 Update 一样只在 UI 线程修改状态，避免测试夹具自己制造数据竞争。
func newModelsTester(t *testing.T, a *App) (*mgo.Tester, chan func()) {
	t.Helper()
	pending := make(chan func(), 32)
	a.postUIHook = func(fn func()) { pending <- fn }
	tt := mgo.NewTester(func() {
		a.View()
		mgo.Shortcut(mgo.Cmd, mgo.KeyF12, func() {
			for {
				select {
				case fn := <-pending:
					fn()
				default:
					return
				}
			}
		})
	}, 1240, 1400)
	t.Cleanup(tt.Close)
	tt.Frame()
	return tt, pending
}

func drainQueuedUI(t *testing.T, tt *mgo.Tester, pending chan func()) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for len(pending) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for queued UI update")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Key(mgo.Cmd, mgo.KeyF12)
	tt.Frame()
}

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestViewProviderModelsTabLoadsOnDemandAndRefreshes(t *testing.T) {
	firstRelease := make(chan struct{})
	var hits atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/providers/workbuddy/models" {
			return
		}
		n := hits.Add(1)
		if n == 1 {
			<-firstRelease
		}
		w.Header().Set("Content-Type", "application/json")
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"upstream_unavailable","message":"刷新失败"}}`))
			return
		}
		_, _ = w.Write([]byte(testProviderModelsJSON))
	}))
	defer srv.Close()

	a := newTestUI(t)
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	tt.Frame()
	if err := tt.Click("查看详情"); err != nil {
		t.Fatalf("click provider detail: %v", err)
	}
	tt.Frame()
	if err := tt.Click("模型"); err != nil {
		t.Fatalf("click models tab: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(), "正在读取模型列表…")

	close(firstRelease)
	drainQueuedUI(t, tt, pending)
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
	drainQueuedUI(t, tt, pending)
	if got := hits.Load(); got != 2 {
		t.Fatalf("model requests after refresh = %d, want 2", got)
	}

	fail.Store(true)
	if err := tt.Click("刷新模型"); err != nil {
		t.Fatalf("click failing refresh models: %v", err)
	}
	drainQueuedUI(t, tt, pending)
	containsAll(t, tt.Texts(), "模型刷新失败，当前显示上次结果", "刷新失败", "hy3")

	fail.Store(false)
	if err := tt.Click("刷新模型"); err != nil {
		t.Fatalf("click recovery refresh models: %v", err)
	}
	drainQueuedUI(t, tt, pending)
	if joined := strings.Join(tt.Texts(), " | "); strings.Contains(joined, "模型刷新失败") {
		t.Fatalf("warning persisted after successful refresh: %s", joined)
	}
}

func TestProviderModelsErrorRetryAndEmptyState(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/providers/workbuddy/models" {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch hits.Add(1) {
		case 1:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"upstream_unavailable","message":"目录暂不可用"}}`))
		case 2:
			_, _ = w.Write([]byte(`{"models":[],"source":"cache","fetchedAt":"2026-12-26T03:00:00Z"}`))
		default:
			_, _ = w.Write([]byte(testProviderModelsJSON))
		}
	}))
	defer srv.Close()

	a := newTestUI(t)
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	tt.Frame()
	if err := tt.Click("查看详情"); err != nil {
		t.Fatalf("click provider detail: %v", err)
	}
	tt.Frame()
	if err := tt.Click("模型"); err != nil {
		t.Fatalf("click models tab: %v", err)
	}
	drainQueuedUI(t, tt, pending)
	containsAll(t, tt.Texts(), "无法加载模型列表", "目录暂不可用", "重试模型")

	if err := tt.Click("重试模型"); err != nil {
		t.Fatalf("click retry models: %v", err)
	}
	drainQueuedUI(t, tt, pending)
	containsAll(t, tt.Texts(), "模型列表（0）", "目录来源：cache", "该 Provider 当前没有可用模型")

	if err := tt.Click("刷新模型"); err != nil {
		t.Fatalf("click refresh after empty: %v", err)
	}
	drainQueuedUI(t, tt, pending)
	containsAll(t, tt.Texts(), "模型列表（1）", "hy3")
	if got := hits.Load(); got != 3 {
		t.Fatalf("model requests = %d, want 3", got)
	}
}

func TestProviderModelsLateResponseAcrossProviders(t *testing.T) {
	workStarted := make(chan struct{}, 1)
	dshStarted := make(chan struct{}, 1)
	workRelease := make(chan struct{})
	dshRelease := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/providers/workbuddy/models":
			workStarted <- struct{}{}
			<-workRelease
			_, _ = w.Write([]byte(testProviderModelsJSON))
		case "/api/providers/dsh/models":
			dshStarted <- struct{}{}
			<-dshRelease
			_, _ = w.Write([]byte(`{"models":[{"id":"dsh-model","name":"DSH Model"}],"source":"live","fetchedAt":"2026-12-26T03:00:00Z"}`))
		}
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	_ = tt
	a.requestProviderModels("workbuddy")
	waitForSignal(t, workStarted, "workbuddy models request")
	a.openProvider("dsh")
	a.requestProviderModels("dsh")
	waitForSignal(t, dshStarted, "dsh models request")

	close(workRelease)
	drainQueuedUI(t, tt, pending)
	if a.modelsFor != "dsh" || !a.modelsLoading || a.modelsLoaded || len(a.modelsData.Models) != 0 {
		t.Fatalf("late workbuddy response polluted dsh: for=%q loading=%v loaded=%v models=%+v",
			a.modelsFor, a.modelsLoading, a.modelsLoaded, a.modelsData.Models)
	}
	close(dshRelease)
	drainQueuedUI(t, tt, pending)
	if !a.modelsLoaded || len(a.modelsData.Models) != 1 || a.modelsData.Models[0].ID != "dsh-model" {
		t.Fatalf("dsh models = loaded:%v %+v", a.modelsLoaded, a.modelsData.Models)
	}
}

func TestProviderModelsSameProviderReopenUsesGenerationGuard(t *testing.T) {
	releases := []chan struct{}{make(chan struct{}), make(chan struct{})}
	started := make(chan struct{}, 2)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := int(hits.Add(1)) - 1
		started <- struct{}{}
		<-releases[idx]
		w.Header().Set("Content-Type", "application/json")
		if idx == 0 {
			_, _ = w.Write([]byte(`{"models":[{"id":"old-model","name":"Old"}],"source":"live","fetchedAt":"2026-12-26T03:00:00Z"}`))
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"id":"new-model","name":"New"}],"source":"live","fetchedAt":"2026-12-26T03:00:00Z"}`))
	}))
	defer srv.Close()

	a := newBareTestUI()
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	a.requestProviderModels("workbuddy")
	waitForSignal(t, started, "first models request")
	a.openProvider("workbuddy")
	a.requestProviderModels("workbuddy")
	waitForSignal(t, started, "second models request")

	close(releases[0])
	drainQueuedUI(t, tt, pending)
	if a.modelsFor != "workbuddy" || !a.modelsLoading || a.modelsLoaded || len(a.modelsData.Models) != 0 {
		t.Fatalf("old same-provider response was applied: for=%q loading=%v loaded=%v models=%+v",
			a.modelsFor, a.modelsLoading, a.modelsLoaded, a.modelsData.Models)
	}
	close(releases[1])
	drainQueuedUI(t, tt, pending)
	if !a.modelsLoaded || len(a.modelsData.Models) != 1 || a.modelsData.Models[0].ID != "new-model" {
		t.Fatalf("new models = loaded:%v %+v", a.modelsLoaded, a.modelsData.Models)
	}
}

func TestProviderModelsLeavingPageInvalidatesInFlight(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testProviderModelsJSON))
	}))
	defer srv.Close()

	a := newTestUI(t)
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	a.openProvider("workbuddy")
	tt.Frame()
	a.requestProviderModels("workbuddy")
	waitForSignal(t, started, "models request before backing out")
	a.navigate(pageOverview)
	tt.Frame()
	close(release)
	drainQueuedUI(t, tt, pending)
	if a.modelsFor != "" || a.modelsLoaded || a.modelsLoading || len(a.modelsData.Models) != 0 {
		t.Fatalf("late response survived leaving provider page: for=%q loaded=%v loading=%v models=%+v",
			a.modelsFor, a.modelsLoaded, a.modelsLoading, a.modelsData.Models)
	}
}

func TestProviderModelsTabUsesCurrentProviderAfterSwitch(t *testing.T) {
	requested := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/providers/workbuddy/models":
			requested <- "workbuddy"
			_, _ = w.Write([]byte(testProviderModelsJSON))
		case "/api/providers/dsh/models":
			requested <- "dsh"
			_, _ = w.Write([]byte(`{"models":[{"id":"dsh-model","name":"DSH Model"}],"source":"live","fetchedAt":"2026-12-26T03:00:00Z"}`))
		}
	}))
	defer srv.Close()

	a := newTestUI(t)
	a.state.Providers = append(a.state.Providers, providerState{
		ID: "dsh", Enabled: true, Status: core.Status{State: core.StateReady},
	})
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	a.openProvider("workbuddy")
	tt.Frame()
	a.openProvider("dsh")
	tt.Frame()
	if err := tt.Click("模型"); err != nil {
		t.Fatalf("click models tab after provider switch: %v", err)
	}
	drainQueuedUI(t, tt, pending)
	if len(requested) == 0 {
		t.Fatal("model tab did not request any provider")
	}
	if got := <-requested; got != "dsh" {
		t.Fatalf("model tab requested %q after switch, want dsh", got)
	}
	containsAll(t, tt.Texts(), "模型列表（1）", "dsh-model", "DSH Model")
}
