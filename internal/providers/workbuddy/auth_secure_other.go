//go:build !windows

package workbuddy

import "os"

// secureCacheDirectory 在 POSIX 上由 0700 目录权限保护，无需额外 DACL 处理。
func secureCacheDirectory(path string) error { return nil }

// secureCacheFile 在 POSIX 上由 0600 临时文件权限保护，无需额外 DACL 处理。
func secureCacheFile(path string) error { return nil }

// hardenExistingCache 在信任旧缓存前收紧目录与文件权限。
func hardenExistingCache(cacheDir, cachePath string) error {
	if err := os.Chmod(cacheDir, 0700); err != nil {
		return err
	}
	return os.Chmod(cachePath, 0600)
}
