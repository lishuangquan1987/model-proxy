//go:build !windows

package workbuddy

// secureCacheDirectory 在 POSIX 上由 0700 目录权限保护，无需额外 DACL 处理。
func secureCacheDirectory(path string) error { return nil }

// secureCacheFile 在 POSIX 上由 0600 临时文件权限保护，无需额外 DACL 处理。
func secureCacheFile(path string) error { return nil }
