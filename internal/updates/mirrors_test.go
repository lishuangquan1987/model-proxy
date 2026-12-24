package updates

import (
	"runtime"
	"strings"
	"testing"
)

func TestMirrorsAndTargetForRuntime(t *testing.T) {
	// 清单与 TOL ghx.Mirrors() 同源（2026-12-24 实测，按平均耗时排序）。
	// 顺序或内容变化应来自重新复测，而不是无意漂移。
	want := []string{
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
	m := Mirrors()
	if len(m) != 16 {
		t.Fatalf("mirrors: %d", len(m))
	}
	for i, p := range m {
		if !strings.HasPrefix(p, "https://") || !strings.HasSuffix(p, "/") {
			t.Fatalf("bad mirror prefix: %q", p)
		}
		if p != want[i] {
			t.Fatalf("mirror %d: got %q, want %q", i, p, want[i])
		}
	}
	wantTarget := runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "darwin" {
		wantTarget = "darwin-universal"
	}
	if got := TargetForRuntime(); got != wantTarget {
		t.Fatalf("target: got %q, want %q", got, wantTarget)
	}
}
