package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func gwWriteConfigFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(content), 0600); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
}

func TestGatewayDefaultConfig(t *testing.T) {
	def := DefaultConfig()
	if def.SchemaVersion != 1 {
		t.Fatalf("schemaVersion = %d, want 1", def.SchemaVersion)
	}
	if def.Server.Host != "0.0.0.0" || def.Server.Port != 5678 || def.Server.ShutdownGraceMs != 10000 || def.Server.APIKey != "" {
		t.Fatalf("bad default server: %+v", def.Server)
	}
	if !def.Usage.Enabled || def.Usage.RetentionDays != 90 || def.Usage.DebugDetails {
		t.Fatalf("bad default usage: %+v", def.Usage)
	}
	if def.UI.Theme != "system" || !def.UI.AutoCheckUpdates {
		t.Fatalf("bad default ui: %+v", def.UI)
	}
	raw, ok := def.Providers["workbuddy"]
	if !ok {
		t.Fatal("default config missing workbuddy provider")
	}
	if !CommonOf(raw).Enabled {
		t.Fatalf("default workbuddy not enabled: %s", raw)
	}
	for _, id := range []string{"dsh", "claude-code", "codex", "deepseek", "qwen", "opencode"} {
		raw, ok := def.Providers[id]
		if !ok || !CommonOf(raw).Enabled {
			t.Fatalf("default config missing enabled local-agent provider %s: %s", id, raw)
		}
	}
	if _, ok := def.Providers["ghost"]; ok {
		t.Fatal("default config has unknown provider ghost")
	}
	if def.Models == nil || len(def.Models) != 0 {
		t.Fatalf("bad default models: %+v", def.Models)
	}

	def.Providers["extra"] = json.RawMessage(`{"enabled":true}`)
	def.Models["extra"] = ModelPolicy{Aliases: map[string]string{"a": "b"}}
	def.Providers["workbuddy"][0] = 'X'
	fresh := DefaultConfig()
	if _, ok := fresh.Providers["extra"]; ok {
		t.Fatal("DefaultConfig shares provider map across calls")
	}
	if _, ok := fresh.Models["extra"]; ok {
		t.Fatal("DefaultConfig shares model map across calls")
	}
	if !CommonOf(fresh.Providers["workbuddy"]).Enabled {
		t.Fatalf("DefaultConfig shares provider raw bytes across calls: %s", fresh.Providers["workbuddy"])
	}

	dir := t.TempDir()
	store, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig without file: %v", err)
	}
	cfg := store.Get()
	if !CommonOf(cfg.Providers["workbuddy"]).Enabled {
		t.Fatalf("loaded default workbuddy not enabled: %s", cfg.Providers["workbuddy"])
	}
	if _, ok := cfg.Providers["ghost"]; ok {
		t.Fatal("loaded default config has unknown provider ghost")
	}
	if cfg.Server.Host != "0.0.0.0" || cfg.Server.Port != 5678 || cfg.Usage.RetentionDays != 90 {
		t.Fatalf("bad defaults from LoadConfig: %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("LoadConfig should not create config.json, stat err = %v", err)
	}

	missingDir := filepath.Join(t.TempDir(), "not-created-yet")
	if store, err := LoadConfig(missingDir); err != nil || store == nil {
		t.Fatalf("LoadConfig with missing directory/file = %v, %v; want defaults", store, err)
	}
}

func TestGatewayLoadConfigExplicitOverridesDefaults(t *testing.T) {
	t.Run("full override", func(t *testing.T) {
		dir := t.TempDir()
		gwWriteConfigFile(t, dir, `{
			"schemaVersion": 1,
			"server": {"host":"0.0.0.0","port":6001,"apiKey":"secret","shutdownGraceMs":500},
			"usage": {"enabled":false,"retentionDays":7,"debugDetails":true},
			"ui": {"theme":"dark","autoCheckUpdates":false},
			"providers": {"workbuddy": {"enabled":false,"authFile":"custom"}}
		}`)
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		cfg := store.Get()
		if cfg.Server.Host != "0.0.0.0" || cfg.Server.Port != 6001 || cfg.Server.APIKey != "secret" || cfg.Server.ShutdownGraceMs != 500 {
			t.Fatalf("bad server override: %+v", cfg.Server)
		}
		if cfg.Usage.Enabled || cfg.Usage.RetentionDays != 7 || !cfg.Usage.DebugDetails {
			t.Fatalf("bad usage override: %+v", cfg.Usage)
		}
		if cfg.UI.Theme != "dark" || cfg.UI.AutoCheckUpdates {
			t.Fatalf("bad ui override: %+v", cfg.UI)
		}
		if CommonOf(cfg.Providers["workbuddy"]).Enabled {
			t.Fatalf("explicit workbuddy disabled not respected: %s", cfg.Providers["workbuddy"])
		}
	})

	t.Run("partial provider keeps default enabled", func(t *testing.T) {
		dir := t.TempDir()
		gwWriteConfigFile(t, dir, `{"providers":{"workbuddy":{"authFile":"custom-auth.info"}}}`)
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		cfg := store.Get()
		raw := cfg.Providers["workbuddy"]
		if !CommonOf(raw).Enabled {
			t.Fatalf("partial workbuddy config lost default enabled: %s", raw)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("provider raw invalid json: %v", err)
		}
		if fields["authFile"] != "custom-auth.info" {
			t.Fatalf("authFile = %v, want custom-auth.info", fields["authFile"])
		}
	})

	t.Run("explicit provider added and default kept", func(t *testing.T) {
		dir := t.TempDir()
		gwWriteConfigFile(t, dir, `{"providers":{"myplugin":{"enabled":true,"foo":"bar"}}}`)
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		cfg := store.Get()
		if !CommonOf(cfg.Providers["myplugin"]).Enabled {
			t.Fatalf("myplugin not enabled: %s", cfg.Providers["myplugin"])
		}
		if !CommonOf(cfg.Providers["workbuddy"]).Enabled {
			t.Fatalf("default workbuddy lost when another provider added: %s", cfg.Providers["workbuddy"])
		}
	})

	t.Run("zero values normalize", func(t *testing.T) {
		dir := t.TempDir()
		gwWriteConfigFile(t, dir, `{
			"server":{"host":"","port":0,"shutdownGraceMs":0},
			"usage":{"retentionDays":0},
			"providers":null,
			"models":null
		}`)
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		cfg := store.Get()
		if cfg.Server.Host != "0.0.0.0" || cfg.Server.Port != 5678 || cfg.Server.ShutdownGraceMs != 10000 {
			t.Fatalf("server defaults not restored: %+v", cfg.Server)
		}
		if cfg.Usage.RetentionDays != 90 {
			t.Fatalf("retentionDays = %d, want 90", cfg.Usage.RetentionDays)
		}
		if cfg.Providers == nil || cfg.Models == nil {
			t.Fatalf("nil maps not normalized: providers=%v models=%v", cfg.Providers, cfg.Models)
		}
		if !CommonOf(cfg.Providers["workbuddy"]).Enabled {
			t.Fatalf("default workbuddy not restored after null providers: %v", cfg.Providers)
		}
		if len(cfg.Models) != 0 {
			t.Fatalf("explicit null models not cleared: %v", cfg.Models)
		}
	})
}

func TestGatewayLoadConfigInvalidAndUnknownFields(t *testing.T) {
	invalid := []struct {
		name    string
		content string
	}{
		{name: "malformed", content: `{"server":`},
		{name: "empty", content: ``},
		{name: "whitespace only", content: " \n\t"},
		{name: "array", content: `[]`},
		{name: "null", content: `null`},
		{name: "string", content: `"config"`},
		{name: "wrong port type", content: `{"server":{"port":"5678"}}`},
		{name: "wrong providers type", content: `{"providers":[]}`},
		{name: "wrong models type", content: `{"models":[]}`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gwWriteConfigFile(t, dir, tc.content)
			store, err := LoadConfig(dir)
			if err == nil {
				t.Fatalf("LoadConfig(%q) succeeded, want error", tc.content)
			}
			if store != nil {
				t.Fatalf("LoadConfig(%q) returned store on error: %+v", tc.content, store)
			}
		})
	}

	t.Run("unknown fields ignored with warnings", func(t *testing.T) {
		dir := t.TempDir()
		content := `{
			"futureTop": 1,
			"server": {"port": 6123, "futureServer": true},
			"usage": {"enabled": true, "futureUsage": true},
			"ui": {"theme": "dark", "futureUI": true},
			"models": {"p": {"disabled":["a"], "aliases":{"x":"y"}, "futureModel": true}},
			"providers": {"workbuddy": {"enabled": true, "futureProvider": true}}
		}`
		gwWriteConfigFile(t, dir, content)

		var buf bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
		defer slog.SetDefault(old)

		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig with unknown fields: %v", err)
		}
		cfg := store.Get()
		if cfg.Server.Port != 6123 || cfg.UI.Theme != "dark" {
			t.Fatalf("known fields lost: %+v", cfg)
		}
		policy := cfg.Models["p"]
		if len(policy.Disabled) != 1 || policy.Disabled[0] != "a" || policy.Aliases["x"] != "y" {
			t.Fatalf("models policy lost: %+v", policy)
		}
		if !CommonOf(cfg.Providers["workbuddy"]).Enabled {
			t.Fatalf("workbuddy not enabled: %s", cfg.Providers["workbuddy"])
		}
		logs := buf.String()
		for _, field := range []string{"futureTop", "server.futureServer", "usage.futureUsage", "ui.futureUI", "models.p.futureModel"} {
			if !strings.Contains(logs, field) {
				t.Fatalf("missing warning for unknown field %s in logs: %s", field, logs)
			}
		}
	})
}

func TestGatewayLoadConfigReadErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "config.json"), 0700); err != nil {
		t.Fatalf("mkdir config.json directory: %v", err)
	}
	store, err := LoadConfig(dir)
	if err == nil {
		t.Fatalf("LoadConfig with config.json directory = %+v; want read error", store)
	}
	if store != nil {
		t.Fatalf("LoadConfig returned store on read error: %+v", store)
	}
}

func TestGatewayConfigStoreUpdateAtomicAndRollback(t *testing.T) {
	t.Run("success persists and Get is isolated", func(t *testing.T) {
		dir := t.TempDir()
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		snap := store.Get()
		snap.Server.Port = 7777
		snap.Providers["injected"] = json.RawMessage(`{"enabled":true}`)
		snap.Models["injected"] = ModelPolicy{Aliases: map[string]string{"a": "b"}}
		if snap.Models["injected"].Aliases != nil {
			snap.Models["injected"].Aliases["a"] = "c"
		}
		cur := store.Get()
		if cur.Server.Port != 5678 {
			t.Fatalf("mutating Get snapshot changed store port: %d", cur.Server.Port)
		}
		if _, ok := cur.Providers["injected"]; ok {
			t.Fatal("mutating Get snapshot changed store providers")
		}
		if _, ok := cur.Models["injected"]; ok {
			t.Fatal("mutating Get snapshot changed store models")
		}

		err = store.Update(func(c *Config) error {
			c.Server.Port = 6100
			c.Usage.Enabled = false
			c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
			c.Models["p"] = ModelPolicy{Disabled: []string{"bad"}, Aliases: map[string]string{"claude": "hy3"}}
			return nil
		})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if cur.Server.Port != 5678 { // snapshot remains usable and independent
			t.Fatalf("previously returned snapshot changed: %+v", cur.Server)
		}
		path := filepath.Join(dir, "config.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read written config: %v", err)
		}
		if !json.Valid(data) {
			t.Fatalf("written config is not valid JSON: %s", data)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat written config: %v", err)
			}
			if info.Mode().Perm() != 0600 {
				t.Fatalf("config mode = %o, want 0600", info.Mode().Perm())
			}
		}
		reloaded, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("reload config: %v", err)
		}
		got := reloaded.Get()
		if got.Server.Port != 6100 || got.Usage.Enabled {
			t.Fatalf("reloaded config lost update: %+v", got)
		}
		if !CommonOf(got.Providers["p"]).Enabled {
			t.Fatalf("reloaded provider p not enabled: %s", got.Providers["p"])
		}
		if !CommonOf(got.Providers["workbuddy"]).Enabled {
			t.Fatalf("reloaded config lost default workbuddy: %s", got.Providers["workbuddy"])
		}
		policy := got.Models["p"]
		if len(policy.Disabled) != 1 || policy.Disabled[0] != "bad" || policy.Aliases["claude"] != "hy3" {
			t.Fatalf("reloaded model policy bad: %+v", policy)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".config-") {
				t.Fatalf("leftover temp config file: %s", e.Name())
			}
		}
	})

	t.Run("callback error rolls back", func(t *testing.T) {
		dir := t.TempDir()
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		boom := errors.New("boom")
		err = store.Update(func(c *Config) error {
			c.Server.Port = 7000
			c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("Update error = %v, want boom", err)
		}
		cur := store.Get()
		if cur.Server.Port != 5678 {
			t.Fatalf("memory changed after callback error: %+v", cur.Server)
		}
		if _, ok := cur.Providers["p"]; ok {
			t.Fatal("memory gained provider after callback error")
		}
		if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
			t.Fatalf("config file written despite callback error: %v", err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".config-") {
				t.Fatalf("leftover temp config file: %s", e.Name())
			}
		}
	})

	t.Run("rename failure preserves old memory", func(t *testing.T) {
		dir := t.TempDir()
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if err := os.Mkdir(filepath.Join(dir, "config.json"), 0700); err != nil {
			t.Fatalf("mkdir config.json directory: %v", err)
		}
		err = store.Update(func(c *Config) error {
			c.Server.Port = 7000
			c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
			return nil
		})
		if err == nil {
			t.Fatal("Update succeeded despite rename failure")
		}
		cur := store.Get()
		if cur.Server.Port != 5678 {
			t.Fatalf("memory changed after rename failure: %+v", cur.Server)
		}
		if !CommonOf(cur.Providers["workbuddy"]).Enabled {
			t.Fatalf("memory lost default workbuddy after rename failure: %+v", cur.Providers)
		}
		if _, ok := cur.Providers["p"]; ok {
			t.Fatal("memory gained provider after rename failure")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".config-") {
				t.Fatalf("leftover temp config file: %s", e.Name())
			}
		}
	})

	t.Run("marshal failure preserves old memory", func(t *testing.T) {
		dir := t.TempDir()
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		err = store.Update(func(c *Config) error {
			c.Server.Port = 7000
			c.Providers["bad"] = json.RawMessage(`{`)
			return nil
		})
		if err == nil {
			t.Fatal("Update succeeded with invalid raw provider JSON")
		}
		cur := store.Get()
		if cur.Server.Port != 5678 {
			t.Fatalf("memory changed after marshal failure: %+v", cur.Server)
		}
		if _, ok := cur.Providers["bad"]; ok {
			t.Fatal("memory gained bad provider after marshal failure")
		}
		if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
			t.Fatalf("config file written despite marshal failure: %v", err)
		}
	})
}
