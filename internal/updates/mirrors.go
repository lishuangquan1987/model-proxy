package updates

import "runtime"

// Mirrors 返回 GitHub 发布附件加速镜像前缀（前缀代理型，形如
// https://<host>/https://github.com/...）。清单与 TOL ghx.Mirrors() 同源
// （2026-12-24 实测，按平均耗时排序），维护时同步复测更新，不另建更新
// 专用镜像列表。
func Mirrors() []string {
	return []string{
		"https://gh-proxy.com/",
		"https://github.chenc.dev/",
		"https://rapidgit.jjda.de5.net/",
		"https://jiashu.1win.eu.org/",
		"https://fastgit.cc/",
		"https://github.tbap.top/",
		"https://github.dpik.top/",
		"https://ghproxy.net/",
		"https://v6.gh-proxy.org/",
		"https://gh.monlor.com/",
		"https://gh-proxy.org/",
		"https://gh.dpik.top/",
		"https://gh.sixyin.com/",
		"https://git.669966.xyz/",
		"https://cdn.gh-proxy.com/",
		"https://pull.bhop.si/",
	}
}

// TargetForRuntime 返回 mygo build 生成的更新目标名。
// macOS 统一构建为 darwin/universal，其余平台为 GOOS-GOARCH。
func TargetForRuntime() string {
	if runtime.GOOS == "darwin" {
		return "darwin-universal"
	}
	return runtime.GOOS + "-" + runtime.GOARCH
}
