//go:build !js

package main

import (
	"bytes"
	"encoding/json"
	"image/png"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/gateway"
)

func TestAPIBaseURL(t *testing.T) {
	for _, tc := range []struct {
		host string
		port int
		want string
	}{
		{"127.0.0.1", 5678, "http://127.0.0.1:5678"},
		{"0.0.0.0", 6001, "http://127.0.0.1:6001"},
		{"", 6001, "http://127.0.0.1:6001"},
		{"::", 6001, "http://[::1]:6001"},
		{"[::1]", 6001, "http://[::1]:6001"},
		{"localhost", 6001, "http://localhost:6001"},
		{"192.168.1.10", 6001, "http://192.168.1.10:6001"},
	} {
		if got := apiBaseURL(tc.host, tc.port); got != tc.want {
			t.Fatalf("apiBaseURL(%q,%d) = %q, want %q", tc.host, tc.port, got, tc.want)
		}
	}
}

func TestShouldHideToTray(t *testing.T) {
	if shouldHideToTray(false, false) {
		t.Fatal("without a tray, closing must exit")
	}
	if shouldHideToTray(true, true) {
		t.Fatal("quitting must close the window instead of hiding")
	}
	if !shouldHideToTray(true, false) {
		t.Fatal("closing with a tray and not quitting should hide")
	}
}

func TestConfigForUIRedactsSecrets(t *testing.T) {
	cfg := gateway.DefaultConfig()
	cfg.Server.APIKey = "server-secret"
	cfg.Providers["workbuddy"] = json.RawMessage(`{"enabled":true,"apiKey":"provider-secret"}`)
	cfg.Models["workbuddy"] = gateway.ModelPolicy{Aliases: map[string]string{"a": "b"}}

	view := configForUI(cfg)
	if view.Server.APIKey != "****" {
		t.Fatalf("server.apiKey = %q, want masked", view.Server.APIKey)
	}
	if view.Providers != nil || view.Models != nil {
		t.Fatalf("UI snapshot must not carry provider/model config: %+v / %+v", view.Providers, view.Models)
	}
	b, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"server-secret", "provider-secret"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("UI config snapshot leaked %q: %s", secret, b)
		}
	}
	if !strings.Contains(string(b), "****") {
		t.Fatalf("masked sentinel missing: %s", b)
	}
}

func TestProviderAPIKeyPresence(t *testing.T) {
	cfg := gateway.DefaultConfig()
	cfg.Providers["workbuddy"] = json.RawMessage(`{"enabled":true,"apiKey":"provider-secret"}`)
	cfg.Providers["plain"] = json.RawMessage(`{"enabled":true}`)
	presence := providerAPIKeyPresence(cfg)
	if !presence["workbuddy"] || presence["plain"] {
		t.Fatalf("presence = %#v", presence)
	}
	b, err := json.Marshal(presence)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "provider-secret") {
		t.Fatalf("presence leaked the provider key: %s", b)
	}
}

func TestTrayIconPNG(t *testing.T) {
	raw := trayIconPNG()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("tray icon is not valid PNG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 32 {
		t.Fatalf("tray icon size = %dx%d, want 32x32", b.Dx(), b.Dy())
	}
	if len(raw) == 0 {
		t.Fatal("empty tray icon")
	}
}
