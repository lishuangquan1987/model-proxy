package updates

import "strings"

// compareVersions 与 MyGo 判定更新时的版本比较语义一致（其 internal/update
// 无法从本模块导入）：数字段按数值比较，预发布版本小于同号正式版，构建元数据
// 忽略。清单竞速用它从多个镜像响应中选最高版本，避免旧缓存盖过新版本。
func compareVersions(a, b string) int {
	a, b = strings.TrimPrefix(a, "v"), strings.TrimPrefix(b, "v")
	a, _, _ = strings.Cut(a, "+")
	b, _, _ = strings.Cut(b, "+")
	ar, apre, _ := strings.Cut(a, "-")
	br, bpre, _ := strings.Cut(b, "-")
	if c := compareVersionFields(ar, br); c != 0 {
		return c
	}
	switch {
	case apre == bpre:
		return 0
	case apre == "":
		return 1
	case bpre == "":
		return -1
	}
	return compareVersionFields(apre, bpre)
}

func compareVersionFields(a, b string) int {
	af, bf := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(af) || i < len(bf); i++ {
		var x, y string
		if i < len(af) {
			x = af[i]
		}
		if i < len(bf) {
			y = bf[i]
		}
		switch {
		case x == y:
			continue
		case x == "":
			return -1
		case y == "":
			return 1
		}
		xnum, ynum := versionDecimal(x), versionDecimal(y)
		switch {
		case xnum && ynum:
			if c := compareVersionDecimal(x, y); c != 0 {
				return c
			}
			continue
		case xnum:
			return -1
		case ynum:
			return 1
		}
		return strings.Compare(x, y)
	}
	return 0
}

func versionDecimal(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareVersionDecimal(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if a == "" {
		a = "0"
	}
	if b == "" {
		b = "0"
	}
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}
