//go:build windows

package workbuddy

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

func TestRegistryStringValueExpandsEnvironmentVariables(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Work Buddy")
	t.Setenv("MODEL_PROXY_WORKBUDDY_REGISTRY_ROOT", root)

	keyPath := fmt.Sprintf(`Software\model-proxy-tests-workbuddy-%d-%d`, os.Getpid(), time.Now().UnixNano())
	key, existed, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = key.Close()
		_ = registry.DeleteKey(registry.CURRENT_USER, keyPath)
	})
	if existed {
		t.Fatal("temporary registry key unexpectedly already existed")
	}

	iconValue := `%MODEL_PROXY_WORKBUDDY_REGISTRY_ROOT%\WorkBuddy.exe,0`
	uninstallValue := `"%MODEL_PROXY_WORKBUDDY_REGISTRY_ROOT%\Uninstall WorkBuddy.exe" /allusers`
	locationValue := `%MODEL_PROXY_WORKBUDDY_REGISTRY_ROOT%`
	if err := key.SetExpandStringValue("DisplayIcon", iconValue); err != nil {
		t.Fatal(err)
	}
	if err := key.SetExpandStringValue("UninstallString", uninstallValue); err != nil {
		t.Fatal(err)
	}
	if err := key.SetExpandStringValue("InstallLocation", locationValue); err != nil {
		t.Fatal(err)
	}

	handle := syscall.Handle(key)
	icon := registryStringValue(handle, "DisplayIcon")
	uninstall := registryStringValue(handle, "UninstallString")
	location := registryStringValue(handle, "InstallLocation")
	wantIcon := filepath.Join(root, "WorkBuddy.exe") + ",0"
	wantUninstall := `"` + filepath.Join(root, "Uninstall WorkBuddy.exe") + `" /allusers`
	if icon != wantIcon {
		t.Fatalf("expanded DisplayIcon = %q, want %q", icon, wantIcon)
	}
	if uninstall != wantUninstall {
		t.Fatalf("expanded UninstallString = %q, want %q", uninstall, wantUninstall)
	}
	if location != root {
		t.Fatalf("expanded InstallLocation = %q, want %q", location, root)
	}

	roots := installRootsFromRegistryValues(icon, uninstall, location)
	found := false
	for _, got := range roots {
		if filepath.Clean(got) == filepath.Clean(root) {
			found = true
		}
	}
	if !found {
		t.Fatalf("expanded registry values did not produce install root %q: %v", root, roots)
	}
}
