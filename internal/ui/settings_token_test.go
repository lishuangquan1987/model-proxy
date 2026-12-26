//go:build !js

package ui

import (
	"strings"
	"sync/atomic"
	"testing"

	mgo "github.com/egoist/mygo/ui"
)

func TestSettingsCopyAccessTokenUsesMemoryCallback(t *testing.T) {
	stubUpdatesForTest(t)
	old := clipboardWrite
	copied := ""
	clipboardWrite = func(text string) bool {
		copied = text
		return true
	}
	t.Cleanup(func() { clipboardWrite = old })

	a := newTestUI(t)
	a.opts.Token = func() string { return "ui-secret-token" }
	a.config.Server.APIKey = "****"
	a.configRev.Set(a.configRev.Peek() + 1)
	tt := mgo.NewTester(a.View, 1240, 1800)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("click settings nav: %v", err)
	}
	tt.Frame()
	containsAll(t, tt.Texts(), "复制访问令牌")
	if err := tt.Click("复制访问令牌"); err != nil {
		t.Fatalf("click copy token: %v", err)
	}
	tt.Frame()
	if copied != "ui-secret-token" {
		t.Fatalf("clipboard got token %q, want in-memory callback value", copied)
	}
	containsAll(t, tt.Texts(), "监听地址", "已复制访问令牌")
	if a.page.Peek() != pageSettings {
		t.Fatalf("copy access token changed page to %q", a.page.Peek())
	}
	if strings.Contains(strings.Join(tt.Texts(), " | "), "ui-secret-token") {
		t.Fatal("access token was rendered in UI text")
	}
}

func TestSettingsHidesCopyAccessTokenWhenUnset(t *testing.T) {
	stubUpdatesForTest(t)
	a := newTestUI(t)
	var called atomic.Bool
	a.opts.Token = func() string {
		called.Store(true)
		return "unexpected-token"
	}
	tt := mgo.NewTester(a.View, 1240, 1800)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("click settings nav: %v", err)
	}
	tt.Frame()
	if joined := strings.Join(tt.Texts(), " | "); strings.Contains(joined, "复制访问令牌") {
		t.Fatalf("copy access token visible without token: %s", joined)
	}
	if called.Load() {
		t.Fatal("token callback was called while no token was set")
	}
}
