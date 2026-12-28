package provideradmin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/compatible"
)

func testManager(t *testing.T) (*Manager, *gateway.ConfigStore, *gateway.Service, string) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := gateway.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	drivers, err := providers.DriverMap(compatible.Drivers()...)
	if err != nil {
		t.Fatal(err)
	}
	svc := gateway.NewService(cfg, nil, nil)
	m := NewManager(cfg, svc, &http.Client{}, dir,
		map[string]struct{}{"workbuddy": {}}, drivers, nil)
	return m, cfg, svc, dir
}

func validDefinition(id string) Definition {
	tools := true
	return Definition{
		ID: id, Type: "openai-completions", Enabled: true,
		Config: Config{
			BaseURL: "https://api.example.test/v1", APIKey: "secret-one",
			Models: []ModelSpec{{
				ID: "m1", Name: "Model One", ContextWindow: 128000, MaxOutput: 4096,
				Tools: &tools,
			}},
		},
	}
}

func requireCode(t *testing.T, err error, want core.ErrorCode) {
	t.Helper()
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != want {
		t.Fatalf("error = %v, want core code %q", err, want)
	}
}

func TestManagerCreatesPersistsAndListsProvider(t *testing.T) {
	m, cfg, svc, dir := testManager(t)
	ctx := context.Background()
	id, err := m.Create(ctx, validDefinition("myapi"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if id != "myapi" {
		t.Fatalf("id = %q", id)
	}
	if ids := m.DynamicIDs(); len(ids) != 1 || ids[0] != "myapi" || !m.IsCustom("myapi") {
		t.Fatalf("dynamic ids = %v custom=%v", ids, m.IsCustom("myapi"))
	}
	def, err := m.Definition("myapi")
	if err != nil {
		t.Fatal(err)
	}
	if def.Type != "openai-completions" || !def.Enabled || !def.HasAPIKey ||
		def.Config.APIKey != "****" || def.Config.BaseURL != "https://api.example.test/v1" ||
		len(def.Config.Models) != 1 || def.Config.Models[0].ID != "m1" || def.Config.Models[0].Name != "Model One" {
		t.Fatalf("definition = %+v", def)
	}
	cat, err := svc.Catalog(ctx, "myapi")
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(cat.Models) != 1 || cat.Models[0].ID != "m1" || cat.Models[0].Name != "Model One" {
		t.Fatalf("catalog = %+v", cat)
	}
	raw, _ := json.Marshal(cfg.Get().Providers["myapi"])
	if !strings.Contains(string(raw), `"apiKey":"secret-one"`) {
		t.Fatalf("config did not persist the real API key: %s", raw)
	}
	// 文件同样已持久化，重启后仍能读取。
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
	reloaded, err := gateway.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Get().Providers["myapi"]; !ok {
		t.Fatal("created provider was not persisted to config.json")
	}
}

func TestManagerUpdatesProviderKeepsOrClearsAPIKey(t *testing.T) {
	m, cfg, svc, _ := testManager(t)
	ctx := context.Background()
	if _, err := m.Create(ctx, validDefinition("myapi")); err != nil {
		t.Fatal(err)
	}
	def, err := m.Definition("myapi")
	if err != nil {
		t.Fatal(err)
	}
	tools := false
	def.Config.APIKey = "" // 编辑表单留空表示保留原 Key
	def.Config.BaseURL = "https://new.example.test/v1"
	def.Config.Models = append(def.Config.Models, ModelSpec{
		ID: "m2", Name: "Model Two", Images: true, Tools: &tools, Reasoning: true, Efforts: []string{"low", "high"},
	})
	if err := m.Update(ctx, "myapi", def); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err := m.Definition("myapi")
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasAPIKey || got.Config.APIKey != "****" || got.Config.BaseURL != "https://new.example.test/v1" ||
		len(got.Config.Models) != 2 {
		t.Fatalf("updated definition = %+v", got)
	}
	raw, _ := json.Marshal(cfg.Get().Providers["myapi"])
	if !strings.Contains(string(raw), `"apiKey":"secret-one"`) {
		t.Fatalf("blank apiKey on update lost the saved key: %s", raw)
	}
	cat, err := svc.Catalog(ctx, "myapi")
	if err != nil {
		t.Fatalf("Catalog after update: %v", err)
	}
	if len(cat.Models) != 2 || cat.Models[1].ID != "m2" || cat.Models[1].Capabilities.Efforts[0] != "high" {
		t.Fatalf("updated catalog = %+v", cat.Models)
	}
	// 清空也需要显式哨兵，空字符串表示“不修改”。
	got.Config.APIKey = "__clear__"
	if err := m.Update(ctx, "myapi", got); err != nil {
		t.Fatalf("clear key update: %v", err)
	}
	cleared, err := m.Definition("myapi")
	if err != nil {
		t.Fatal(err)
	}
	if cleared.HasAPIKey || cleared.Config.APIKey != "" {
		t.Fatalf("clear key did not clear: %+v", cleared)
	}
	raw, _ = json.Marshal(cfg.Get().Providers["myapi"])
	if strings.Contains(string(raw), "secret-one") || strings.Contains(string(raw), "__clear__") {
		t.Fatalf("cleared key leaked into stored config: %s", raw)
	}
}

func TestManagerDeletesProviderAndModelPolicy(t *testing.T) {
	m, cfg, svc, _ := testManager(t)
	ctx := context.Background()
	if _, err := m.Create(ctx, validDefinition("myapi")); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *gateway.Config) error {
		c.Models["myapi"] = gateway.ModelPolicy{Aliases: map[string]string{"alias": "m1"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete("myapi"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if m.IsCustom("myapi") || len(m.DynamicIDs()) != 0 {
		t.Fatalf("deleted provider still listed: %v", m.DynamicIDs())
	}
	if _, ok := cfg.Get().Providers["myapi"]; ok {
		t.Fatal("provider still in config after delete")
	}
	if _, ok := cfg.Get().Models["myapi"]; ok {
		t.Fatal("model policy still in config after delete")
	}
	if _, err := svc.Catalog(ctx, "myapi"); err == nil {
		t.Fatal("deleted provider still callable")
	} else {
		requireCode(t, err, core.CodeNotFound)
	}
	if _, err := m.Definition("myapi"); err == nil {
		t.Fatal("deleted provider definition still readable")
	} else {
		requireCode(t, err, core.CodeNotFound)
	}
}

func TestManagerRejectsInvalidDefinitionsAndBuiltinEdits(t *testing.T) {
	m, _, _, _ := testManager(t)
	ctx := context.Background()
	tests := []struct {
		name string
		def  Definition
	}{
		{"builtin collision", validDefinition("workbuddy")},
		{"builtin case variant collision", validDefinition("WorkBuddy")},
		{"invalid id", validDefinition("bad/id")},
		{"reserved id", validDefinition("api")},
		{"unknown protocol", func() Definition { d := validDefinition("x1"); d.Type = "gemini"; return d }()},
		{"empty base URL", func() Definition { d := validDefinition("x2"); d.Config.BaseURL = ""; return d }()},
		{"bad base URL", func() Definition { d := validDefinition("x3"); d.Config.BaseURL = "ftp://x"; return d }()},
		{"api key with newline", func() Definition { d := validDefinition("x6"); d.Config.APIKey = "sk-bad\nvalue"; return d }()},
		{"api key with inner space", func() Definition { d := validDefinition("x7"); d.Config.APIKey = "sk bad"; return d }()},
		{"no models", func() Definition { d := validDefinition("x4"); d.Config.Models = nil; return d }()},
		{"duplicate model id", func() Definition {
			d := validDefinition("x5")
			d.Config.Models = append(d.Config.Models, d.Config.Models[0])
			return d
		}()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.Create(ctx, tc.def)
			requireCode(t, err, core.CodeInvalidRequest)
			if m.IsCustom(tc.def.ID) {
				t.Fatal("rejected provider was added to config")
			}
		})
	}
	if _, err := m.Create(ctx, validDefinition("custom")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(ctx, validDefinition("custom")); err == nil {
		t.Fatal("duplicate custom ID was accepted")
	} else {
		requireCode(t, err, core.CodeInvalidRequest)
	}
	if err := m.Update(ctx, "workbuddy", validDefinition("workbuddy")); err == nil {
		t.Fatal("builtin provider was editable")
	} else {
		requireCode(t, err, core.CodeUnsupported)
	}
	if err := m.Delete("workbuddy"); err == nil {
		t.Fatal("builtin provider was deletable")
	} else {
		requireCode(t, err, core.CodeUnsupported)
	}
	if _, err := m.Definition("workbuddy"); err == nil {
		t.Fatal("builtin definition was readable for editing")
	} else {
		requireCode(t, err, core.CodeUnsupported)
	}
	if err := m.Update(ctx, "missing", validDefinition("missing")); err == nil {
		t.Fatal("missing provider was updated")
	} else {
		requireCode(t, err, core.CodeNotFound)
	}
}

func TestEncodeDefinitionReplacesCaseVariantKnownFields(t *testing.T) {
	def := validDefinition("manual")
	def.Type = "responses"
	def.Enabled = false
	def.Config.BaseURL = "https://new.example.test/v1"
	def.Config.APIKey = ""
	def.Config.Auth = ""
	existing := json.RawMessage(`{
		"Enabled": true, "TYPE": "openai-completions",
		"Config": {
			"BASEURL": "https://old.example.test/v1", "APIKEY": "old-secret",
			"AUTH": "bearer", "MODELS": [{"id": "old"}], "extra": "keep"
		},
		"Custom": "kept"
	}`)
	raw, err := encodeDefinition(def, existing)
	if err != nil {
		t.Fatalf("encodeDefinition: %v", err)
	}
	if strings.Contains(string(raw), "old-secret") || strings.Contains(string(raw), "old.example") {
		t.Fatalf("stale known fields survived canonicalization: %s", raw)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"type", "config", "enabled"} {
		count := 0
		for existingKey := range top {
			if strings.EqualFold(existingKey, key) {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("top-level field %s occurs %d times, want 1: %s", key, count, raw)
		}
	}
	if string(top["type"]) != `"responses"` || string(top["enabled"]) != "false" || string(top["Custom"]) != `"kept"` {
		t.Fatalf("top-level fields not updated/kept: %s", raw)
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(top["config"], &cfg); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"baseURL", "apiKey", "auth", "models"} {
		count := 0
		for existingKey := range cfg {
			if strings.EqualFold(existingKey, key) {
				count++
			}
		}
		want := 0
		if key == "baseURL" || key == "models" {
			want = 1
		}
		if count != want {
			t.Fatalf("config field %s occurs %d times, want %d: %s", key, count, want, raw)
		}
	}
	if string(cfg["baseURL"]) != `"https://new.example.test/v1"` || string(cfg["extra"]) != `"keep"` {
		t.Fatalf("config fields not updated/kept: %s", raw)
	}
}

func TestManagerReadsAndUpdatesCaseVariantDefinition(t *testing.T) {
	m, cfg, _, _ := testManager(t)
	if err := cfg.Update(func(c *gateway.Config) error {
		c.Providers["legacy"] = json.RawMessage(`{
			"ENABLED": true, "TYPE": "openai-completions",
			"CONFIG": {
				"BASEURL": "https://old.example.test/v1", "APIKEY": "old-secret",
				"MODELS": [{"id": "m1", "name": "Legacy"}]
			}
		}`)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !m.IsCustom("legacy") {
		t.Fatal("uppercase type/config declaration was not recognized as custom")
	}
	def, err := m.Definition("legacy")
	if err != nil {
		t.Fatalf("Definition uppercase declaration: %v", err)
	}
	if def.Type != "openai-completions" || !def.Enabled || def.Config.BaseURL != "https://old.example.test/v1" ||
		def.Config.APIKey != "****" || !def.HasAPIKey || len(def.Config.Models) != 1 || def.Config.Models[0].ID != "m1" {
		t.Fatalf("Definition uppercase declaration = %+v", def)
	}
	updated := validDefinition("legacy")
	updated.Type = "responses"
	updated.Enabled = false
	updated.Config.BaseURL = "https://new.example.test/v1"
	updated.Config.APIKey = ""
	if err := m.Update(context.Background(), "legacy", updated); err != nil {
		t.Fatalf("Update uppercase declaration: %v", err)
	}
	got, err := m.Definition("legacy")
	if err != nil {
		t.Fatalf("Definition after update: %v", err)
	}
	if got.Type != "responses" || got.Enabled || got.Config.BaseURL != "https://new.example.test/v1" ||
		got.Config.APIKey != "****" || !got.HasAPIKey {
		t.Fatalf("Definition after update = %+v", got)
	}
	raw := string(cfg.Get().Providers["legacy"])
	for _, stale := range []string{`"TYPE"`, `"CONFIG"`, `"ENABLED"`, `"APIKEY"`, `"BASEURL"`, `"MODELS"`, "old.example"} {
		if strings.Contains(raw, stale) {
			t.Fatalf("updated config retained stale case variant/old value %s: %s", stale, raw)
		}
	}
	if !strings.Contains(raw, `"apiKey":"old-secret"`) {
		t.Fatalf("blank update key did not preserve original key in canonical field: %s", raw)
	}
}

func TestEncodeDefinitionKeepsModelExtrasWithCaseVariantKeys(t *testing.T) {
	def := validDefinition("manual")
	def.Config.APIKey = ""
	existing := json.RawMessage(`{
		"type": "openai-completions", "enabled": true,
		"config": {
			"baseURL": "https://old.example.test/v1",
			"MODELS": [{"ID": "m1", "vendorExtra": "keep-me"}]
		}
	}`)
	raw, err := encodeDefinition(def, existing)
	if err != nil {
		t.Fatalf("encodeDefinition: %v", err)
	}
	if !strings.Contains(string(raw), `"vendorExtra":"keep-me"`) {
		t.Fatalf("extras lost for uppercase legacy model key: %s", raw)
	}
	if strings.Contains(string(raw), `"MODELS"`) || strings.Contains(string(raw), `"ID":"m1"`) {
		t.Fatalf("case-variant known keys leaked into written config: %s", raw)
	}
}

func TestDefinitionAlwaysIncludesHasAPIKeyFalse(t *testing.T) {
	m, _, _, _ := testManager(t)
	def := validDefinition("nokey")
	def.Config.APIKey = ""
	if _, err := m.Create(context.Background(), def); err != nil {
		t.Fatal(err)
	}
	got, err := m.Definition("nokey")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"hasApiKey":false`) {
		t.Fatalf("definition without key must still carry hasApiKey:false: %s", raw)
	}
}

func TestEncodeDefinitionKeepsUnknownModelFields(t *testing.T) {
	def := validDefinition("manual")
	def.Config.APIKey = ""
	existing := json.RawMessage(`{
		"type": "openai-completions", "enabled": true,
		"config": {
			"baseURL": "https://old.example.test/v1",
			"models": [{"id": "m1", "name": "Old", "vendorExtra": {"keep": 1}, "vendorFlag": "keep-me"}],
			"extra": "keep"
		}
	}`)
	raw, err := encodeDefinition(def, existing)
	if err != nil {
		t.Fatalf("encodeDefinition: %v", err)
	}
	if !strings.Contains(string(raw), `"vendorExtra"`) || !strings.Contains(string(raw), `"vendorFlag":"keep-me"`) {
		t.Fatalf("unknown model fields were dropped: %s", raw)
	}
	if !strings.Contains(string(raw), `"extra":"keep"`) {
		t.Fatalf("config-level unknown field was dropped: %s", raw)
	}
	// 模型 ID 删除后，其扩展字段不再保留。
	def.Config.Models = []ModelSpec{{ID: "m2", Name: "New"}}
	raw, err = encodeDefinition(def, existing)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "vendorExtra") || strings.Contains(string(raw), "Old") {
		t.Fatalf("deleted/replaced model extras survived: %s", raw)
	}
}

func TestManagerRetiresReplacedAndDeletedProvidersAfterGrace(t *testing.T) {
	oldGrace := providerRetireGrace
	providerRetireGrace = time.Second
	t.Cleanup(func() { providerRetireGrace = oldGrace })
	m, _, _, _ := testManager(t)
	ctx := context.Background()
	if _, err := m.Create(ctx, validDefinition("drain")); err != nil {
		t.Fatal(err)
	}
	old := m.Snapshot()["drain"]
	if old == nil || old.Status(ctx).State != core.StateReady {
		t.Fatalf("initial provider = %v state=%v", old, old.Status(ctx).State)
	}
	if err := m.Update(ctx, "drain", validDefinition("drain")); err != nil {
		t.Fatal(err)
	}
	current := m.Snapshot()["drain"]
	if current == nil || current == old || current.Status(ctx).State != core.StateReady {
		t.Fatal("update did not replace the runtime instance")
	}
	// Update 后的旧实例不应在宽限期内被关闭；同一时刻取得的请求仍可继续使用其已加载目录/快照。
	if state := old.Status(ctx).State; state != core.StateReady {
		t.Fatalf("replaced provider closed before grace period: state=%v", state)
	}
	if err := m.Delete("drain"); err != nil {
		t.Fatal(err)
	}
	if _, exists := m.Snapshot()["drain"]; exists {
		t.Fatal("deleted provider remained in runtime snapshot")
	}
	if state := current.Status(ctx).State; state != core.StateReady {
		t.Fatalf("deleted provider closed before grace period: state=%v", state)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		oldClosed := old.Status(ctx).State == core.StateUnavailable
		currentClosed := current.Status(ctx).State == core.StateUnavailable
		if oldClosed && currentClosed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retired providers not closed after grace: replaced=%v deleted=%v",
				old.Status(ctx).State, current.Status(ctx).State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
