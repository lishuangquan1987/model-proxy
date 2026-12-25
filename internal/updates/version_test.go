package updates

import "testing"

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.2.1", "0.2.0", 1},
		{"0.2.0", "0.2.1", -1},
		{"0.2.1", "0.2.1", 0},
		{"v0.2.1", "0.2.1", 0},
		{"0.10.0", "0.9.0", 1},
		{"1.0.0", "0.99.99", 1},
		{"0.2.1+meta", "0.2.1", 0},
		{"0.2.1-rc.1", "0.2.1", -1},
		{"0.2.1", "0.2.1-rc.1", 1},
		{"0.2.1-rc.2", "0.2.1-rc.1", 1},
		{"0.2.1-alpha", "0.2.1-beta", -1},
		{"0.02.0", "0.2.0", 0},
		{"0.2.1-1", "0.2.1-alpha", -1},
		{"0.2.99999999999999999999", "0.2.1", 1},
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := compareVersions(c.b, c.a); got != -c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}
