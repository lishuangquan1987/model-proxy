//go:build windows

package workbuddy

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func currentUserSIDString() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("get current Windows user SID: %w", err)
	}
	if user == nil || user.User.Sid == nil {
		return "", errors.New("current Windows token has no user SID")
	}
	return user.User.Sid.String(), nil
}

func setProtectedCacheDACL(path string, directory bool) error {
	sid, err := currentUserSIDString()
	if err != nil {
		return err
	}
	inherit := ""
	if directory {
		inherit = "OICI"
	}
	// 仅当前用户与 SYSTEM 完全访问；P 位表示保护 DACL，不继承父目录中可能存在的 Everyone 等 ACE。
	sddl := fmt.Sprintf("D:P(A;%s;FA;;;SY)(A;%s;FA;;;%s)", inherit, inherit, sid)
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("build WorkBuddy cache DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("get WorkBuddy cache DACL: %w", err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set WorkBuddy cache DACL on %s: %w", path, err)
	}
	return nil
}

// secureCacheDirectory 在写入缓存前把缓存目录设置为仅当前用户与 SYSTEM 完全访问的 protected DACL。
func secureCacheDirectory(path string) error {
	return setProtectedCacheDACL(path, true)
}

// secureCacheFile 在写入 token 前收紧临时缓存文件；原子替换后该文件的 DACL 会保留。
func secureCacheFile(path string) error {
	return setProtectedCacheDACL(path, false)
}

// hardenExistingCache 在信任旧版或其它进程写入的自有缓存前，重新应用受保护 DACL。
func hardenExistingCache(cacheDir, cachePath string) error {
	if err := secureCacheDirectory(cacheDir); err != nil {
		return err
	}
	return secureCacheFile(cachePath)
}
