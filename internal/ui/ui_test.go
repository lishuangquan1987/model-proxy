//go:build !js

package ui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func TestBuildGatewayPatch(t *testing.T) {
	patch, err := buildGatewayPatch(" 127.0.0.1 ", 5678, "")
	if err != nil {
		t.Fatal(err)
	}
	server := patch["server"].(map[string]any)
	if server["host"] != "127.0.0.1" || server["port"] != 5678 {
		t.Fatalf("server patch = %#v", server)
	}
	if _, ok := server["apiKey"]; ok {
		t.Fatalf("empty new key must be omitted: %#v", server)
	}
	if _, ok := server["port"].(int); !ok {
		t.Fatalf("port must be int, got %T", server["port"])
	}

	patch, err = buildGatewayPatch("127.0.0.1", 6001, "sk-new")
	if err != nil {
		t.Fatal(err)
	}
	if got := patch["server"].(map[string]any)["apiKey"]; got != "sk-new" {
		t.Fatalf("new key = %#v", got)
	}

	for _, tc := range []struct {
		name string
		host string
		port float64
	}{
		{"empty host", "  ", 5678},
		{"zero port", "127.0.0.1", 0},
		{"too large port", "127.0.0.1", 65536},
		{"fractional port", "127.0.0.1", 5678.5},
	} {
		if _, err := buildGatewayPatch(tc.host, tc.port, ""); err == nil {
			t.Fatalf("%s: expected validation error", tc.name)
		}
	}
}

func TestBuildUsagePatch(t *testing.T) {
	patch, err := buildUsagePatch(false, 30, true)
	if err != nil {
		t.Fatal(err)
	}
	usagePatch := patch["usage"].(map[string]any)
	want := map[string]any{"enabled": false, "retentionDays": 30, "debugDetails": true}
	if !reflect.DeepEqual(usagePatch, want) {
		t.Fatalf("usage patch = %#v, want %#v", usagePatch, want)
	}
	for _, days := range []float64{0, -1, 3651, 90.5} {
		if _, err := buildUsagePatch(true, days, false); err == nil {
			t.Fatalf("retention %v: expected validation error", days)
		}
	}
}

func TestFormatIntAndCount(t *testing.T) {
	for in, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -1234: "-1,234"} {
		if got := formatInt(in); got != want {
			t.Fatalf("formatInt(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{
		0: "0", 999: "999", 1000: "1K", 1500: "1.5K", 1000000: "1M",
		2500000000: "2.5B", -1500: "-1.5K",
	} {
		if got := formatCount(in); got != want {
			t.Fatalf("formatCount(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestProviderStatusLabel(t *testing.T) {
	if got := providerStatusLabel(providerState{Enabled: false, Status: core.Status{State: core.StateReady}}); got != "已禁用" {
		t.Fatalf("disabled label = %q", got)
	}
	for state, want := range map[core.State]string{
		core.StateReady:       "就绪",
		core.StateNeedsLogin:  "未登录",
		core.StateDegraded:    "降级",
		core.StateUnavailable: "不可用",
	} {
		if got := providerStatusLabel(providerState{Enabled: true, Status: core.Status{State: state}}); got != want {
			t.Fatalf("state %q label = %q, want %q", state, got, want)
		}
	}
	if got := providerStatusLabel(providerState{Enabled: true}); got != "未知" {
		t.Fatalf("empty state label = %q", got)
	}
}

func TestThemeIndex(t *testing.T) {
	if themeIndex("system") != 0 || themeIndex("light") != 1 || themeIndex("dark") != 2 || themeIndex("unknown") != 0 {
		t.Fatal("unexpected theme index mapping")
	}
}

func TestAPIResponseError(t *testing.T) {
	err := apiResponseError(400, []byte(`{"error":{"code":"invalid_request","message":"bad theme"}}`))
	if err == nil || err.Error() != "invalid_request: bad theme" {
		t.Fatalf("error = %v", err)
	}
	err = apiResponseError(500, []byte(`{"error":{"message":"boom"}}`))
	if err == nil || err.Error() != "boom" {
		t.Fatalf("error = %v", err)
	}
	err = apiResponseError(502, []byte("<html>bad gateway</html>"))
	if err == nil || err.Error() != "HTTP 502" || strings.Contains(err.Error(), "html") {
		t.Fatalf("error = %v", err)
	}
}

func TestLogModel(t *testing.T) {
	if got := logModel(usage.UsageRecord{RequestedModel: "claude-sonnet-4-5", Model: "hy3"}); got != "claude-sonnet-4-5 → hy3" {
		t.Fatalf("alias model = %q", got)
	}
	if got := logModel(usage.UsageRecord{RequestedModel: "hy3", Model: "hy3"}); got != "hy3" {
		t.Fatalf("same model = %q", got)
	}
	if got := logModel(usage.UsageRecord{}); got != "—" {
		t.Fatalf("empty model = %q", got)
	}
}
