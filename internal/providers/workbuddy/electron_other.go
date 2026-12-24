//go:build !windows

package workbuddy

// registryElectronRoots 在非 Windows 平台不存在卸载登记。
func registryElectronRoots() []string { return nil }

// runningElectronRoots 在非 Windows 平台不扫描进程（v1 也没有官方 Linux 桌面端）。
func runningElectronRoots() []string { return nil }
