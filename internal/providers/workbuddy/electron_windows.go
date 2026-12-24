//go:build windows

package workbuddy

import (
	"encoding/binary"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ERROR_NO_MORE_ITEMS 未由 syscall 包导出；枚举注册表子键到末尾时会返回它。
const errorNoMoreItems syscall.Errno = 259

func registryElectronRoots() []string {
	hives := []struct {
		hive syscall.Handle
		path string
	}{
		{syscall.HKEY_LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
		{syscall.HKEY_LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`},
		{syscall.HKEY_CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
	}
	var roots []string
	for _, h := range hives {
		roots = append(roots, uninstallRootsFromHive(h.hive, h.path)...)
	}
	return uniqueInstallRoots(roots)
}

func uninstallRootsFromHive(hive syscall.Handle, path string) []string {
	// RegEnumKeyEx 的连续调用必须在同一 OS 线程上进行。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var key syscall.Handle
	if err := syscall.RegOpenKeyEx(hive, syscall.StringToUTF16Ptr(path), 0, syscall.KEY_READ, &key); err != nil {
		return nil
	}
	defer syscall.RegCloseKey(key)

	var roots []string
	for index := uint32(0); ; index++ {
		nameBuf := make([]uint16, 512)
		nameLen := uint32(len(nameBuf))
		err := syscall.RegEnumKeyEx(key, index, &nameBuf[0], &nameLen, nil, nil, nil, nil)
		if err != nil {
			if errno, ok := err.(syscall.Errno); ok && errno == errorNoMoreItems {
				break
			}
			break
		}
		subName := syscall.UTF16ToString(nameBuf[:nameLen])
		var sub syscall.Handle
		if err := syscall.RegOpenKeyEx(key, syscall.StringToUTF16Ptr(subName), 0, syscall.KEY_READ, &sub); err != nil {
			continue
		}
		displayName := registryStringValue(sub, "DisplayName")
		displayIcon := registryStringValue(sub, "DisplayIcon")
		uninstall := registryStringValue(sub, "UninstallString")
		installLocation := registryStringValue(sub, "InstallLocation")
		syscall.RegCloseKey(sub)

		// 只处理 WorkBuddy 自己的卸载项，避免扫描无关软件。
		haystack := strings.ToLower(displayName + " " + displayIcon + " " + uninstall + " " + installLocation)
		if !strings.Contains(haystack, "workbuddy") {
			continue
		}
		roots = append(roots, installRootsFromRegistryValues(displayIcon, uninstall, installLocation)...)
	}
	return roots
}

func registryStringValue(key syscall.Handle, name string) string {
	namePtr := syscall.StringToUTF16Ptr(name)
	var typ uint32
	var size uint32
	if err := syscall.RegQueryValueEx(key, namePtr, nil, &typ, nil, &size); err != nil {
		return ""
	}
	if typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ {
		return ""
	}
	if size < 2 {
		return ""
	}
	buf := make([]byte, size+2)
	n := uint32(len(buf))
	if err := syscall.RegQueryValueEx(key, namePtr, nil, &typ, &buf[0], &n); err != nil {
		return ""
	}
	if n < 2 {
		return ""
	}
	u := make([]uint16, n/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(buf[2*i:])
	}
	for len(u) > 0 && u[len(u)-1] == 0 {
		u = u[:len(u)-1]
	}
	value := syscall.UTF16ToString(u)
	if typ == syscall.REG_EXPAND_SZ {
		expanded, err := expandRegistryEnvironment(value)
		if err != nil {
			return ""
		}
		return expanded
	}
	return value
}

func expandRegistryEnvironment(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	src, err := syscall.UTF16PtrFromString(value)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 128)
	for {
		n, err := windows.ExpandEnvironmentStrings(src, &buf[0], uint32(len(buf)))
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", syscall.ERROR_FILE_NOT_FOUND
		}
		if n <= uint32(len(buf)) {
			return syscall.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n)
	}
}

const (
	th32csSnapProcess              = 0x00000002
	processQueryLimitedInformation = 0x00001000
)

var queryFullProcessImageNameW = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW")

// runningElectronRoots 从运行中的 WorkBuddy 进程路径补足未登记安装根的探测。
func runningElectronRoots() []string {
	snapshot, err := syscall.CreateToolhelp32Snapshot(th32csSnapProcess, 0)
	if err != nil {
		return nil
	}
	defer syscall.CloseHandle(snapshot)

	var roots []string
	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	err = syscall.Process32First(snapshot, &entry)
	for err == nil {
		name := syscall.UTF16ToString(entry.ExeFile[:])
		if strings.EqualFold(name, "WorkBuddy.exe") || strings.EqualFold(name, "WorkBuddy-app.exe") {
			if p := processImagePath(entry.ProcessID); p != "" {
				if root := installRootFromExecutablePath(p); root != "" {
					roots = append(roots, root)
				}
			}
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		err = syscall.Process32Next(snapshot, &entry)
	}
	return uniqueInstallRoots(roots)
}

func processImagePath(pid uint32) string {
	handle, err := syscall.OpenProcess(processQueryLimitedInformation, false, pid)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(handle)
	if err := queryFullProcessImageNameW.Find(); err != nil {
		return ""
	}
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	ok, _, _ := queryFullProcessImageNameW.Call(
		uintptr(handle),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if ok == 0 || size == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:size])
}

func installRootFromExecutablePath(p string) string {
	p = filepath.Clean(p)
	dir := filepath.Dir(p)
	if strings.EqualFold(filepath.Base(filepath.Dir(dir)), "versions") {
		return filepath.Dir(filepath.Dir(dir))
	}
	return dir
}
