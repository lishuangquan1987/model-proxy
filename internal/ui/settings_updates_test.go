//go:build !js

package ui

import "testing"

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
