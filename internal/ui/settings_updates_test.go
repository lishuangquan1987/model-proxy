//go:build !js

package ui

import (
	"sync"
	"testing"
)

func TestCheckForUpdatesHook(t *testing.T) {
	called := false
	old := checkUpdatesFn
	checkUpdatesFn = func() { called = true }
	defer func() { checkUpdatesFn = old }()
	checkForUpdates()
	if !called {
		t.Fatal("checkForUpdates did not call hook")
	}
}

// 订阅只注册一次、订阅后立即读取初值、OnChange 回调能刷新信号；主题重建复用同一组信号。
func TestUpdatesStateReadsInitialValuesAndSyncsOnChange(t *testing.T) {
	oldOnChange, oldAuto, oldAvailable := updaterOnChange, updaterAutoChecks, updaterAvailableVersion
	oldOnce, oldAutoSig, oldAvailSig := updatesStateOnce, updatesAuto, updatesAvailable
	defer func() {
		updaterOnChange, updaterAutoChecks, updaterAvailableVersion = oldOnChange, oldAuto, oldAvailable
		updatesStateOnce, updatesAuto, updatesAvailable = oldOnce, oldAutoSig, oldAvailSig
	}()

	updatesStateOnce = new(sync.Once)
	updatesAuto, updatesAvailable = nil, nil
	var callbacks []func()
	subscribes := 0
	updaterOnChange = func(fn func()) func() {
		subscribes++
		callbacks = append(callbacks, fn)
		return func() {}
	}
	updaterAutoChecks = func() bool { return true }
	updaterAvailableVersion = func() string { return "1.2.3" }

	auto, available := updatesState()
	if subscribes != 1 {
		t.Fatalf("OnChange subscriptions = %d, want 1", subscribes)
	}
	if !auto.Get() || available.Get() != "1.2.3" {
		t.Fatalf("initial signals = auto:%v available:%q, want true/1.2.3", auto.Get(), available.Get())
	}

	// 再次调用（模拟主题切换重建）不得新增订阅，只返回同一组信号。
	auto2, available2 := updatesState()
	if subscribes != 1 {
		t.Fatalf("OnChange subscriptions after rebuild = %d, want 1", subscribes)
	}
	if auto2 != auto || available2 != available {
		t.Fatal("rebuild must reuse the same signals")
	}

	updaterAutoChecks = func() bool { return false }
	updaterAvailableVersion = func() string { return "2.0.0" }
	for _, fn := range callbacks {
		fn()
	}
	if auto.Get() || available.Get() != "2.0.0" {
		t.Fatalf("signals after OnChange = auto:%v available:%q, want false/2.0.0", auto.Get(), available.Get())
	}
}
