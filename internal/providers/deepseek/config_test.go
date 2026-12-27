package deepseek

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

func writeDeepSeekConfig(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSourceLoadsSelectedProviderTableAndModels(t *testing.T) {
	path := writeDeepSeekConfig(t, t.TempDir(), "config.toml", `
api_key = "top-secret-1"
base_url = "https://top.example/v1"
default_text_model = "top-model"
provider = "openai"

[providers.openai]
api_key = "table-secret-2"
base_url = "https://table.example/v1"
model = "table-model"

[providers.other]
api_key = "other-secret-3"
base_url = "https://other.example/v1"
model = "other-model"
`)
	snap, err := (&source{configPath: path}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 || snap.Models[0].ID != "table-model" || snap.Models[1].ID != "top-model" {
		t.Fatalf("models = %#v", snap.Models)
	}
	for _, m := range snap.Models {
		if m.Name != m.ID || !m.Capabilities.Tools || m.Capabilities.Reasoning || m.Capabilities.Images {
			t.Fatalf("model metadata = %#v", m)
		}
	}
	if snap.Routes != nil {
		t.Fatalf("single endpoint should not use routes")
	}
	ep := snap.Endpoint
	if ep.Protocol != localagent.ProtocolOpenAIChat || ep.BaseURL != "https://table.example/v1" || ep.APIKey != "table-secret-2" || ep.Auth != localagent.AuthBearer {
		t.Fatalf("endpoint = %#v", ep)
	}
	if snap.Account != "https://table.example" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		for _, secret := range []string{"top-secret-1", "table-secret-2", "other-secret-3"} {
			if strings.Contains(d.Value, secret) {
				t.Fatalf("details leaked secret: %#v", d)
			}
		}
	}
	for _, want := range []string{"DeepSeek 配置=" + path, "上游=https://table.example", "上游协议=openai-completions", "provider=openai", "模型数=2"} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q: %s", want, details)
		}
	}
}

func TestSourceFallsBackToTopLevelFields(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"no provider table", `
api_key = "top-secret"
base_url = "https://top.example/v1"
default_text_model = "top-model"
provider = "deepseek"
`},
		{"table only sets model", `
api_key = "top-secret"
base_url = "https://top.example/v1"
default_text_model = "top-model"
provider = "openai"
[providers.openai]
model = "table-model"
`},
		{"provider omitted", `
api_key = "top-secret"
base_url = "https://top.example/v1"
default_text_model = "top-model"
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeDeepSeekConfig(t, t.TempDir(), "config.toml", tc.content)
			snap, err := (&source{configPath: path}).Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if snap.Endpoint.APIKey != "top-secret" || snap.Endpoint.BaseURL != "https://top.example/v1" {
				t.Fatalf("endpoint fallback = %#v", snap.Endpoint)
			}
			if len(snap.Models) == 0 {
				t.Fatalf("no models: %#v", snap.Models)
			}
			foundTop := false
			for _, m := range snap.Models {
				if m.ID == "top-model" {
					foundTop = true
				}
			}
			if !foundTop {
				t.Fatalf("top-model missing: %#v", snap.Models)
			}
		})
	}
}

func TestSourceDoesNotReadOtherProviderTables(t *testing.T) {
	path := writeDeepSeekConfig(t, t.TempDir(), "config.toml", `
api_key = "top-secret"
base_url = "https://top.example/v1"
default_text_model = "active-model"
provider = "deepseek"
[providers.other]
api_key = "other-secret"
base_url = "https://other.example/v1"
model = "other-model"
`)
	snap, err := (&source{configPath: path}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 1 || snap.Models[0].ID != "active-model" || snap.Endpoint.APIKey != "top-secret" || snap.Endpoint.BaseURL != "https://top.example/v1" {
		t.Fatalf("inactive provider table leaked into snapshot: %#v / %#v", snap.Models, snap.Endpoint)
	}
}

func TestSourceRejectsMissingAndMalformedConfig(t *testing.T) {
	cases := []struct {
		name    string
		content string
		state   core.State
		want    string
	}{
		{"missing api key", "base_url = \"https://api.example/v1\"\ndefault_text_model = \"m\"\n", core.StateNeedsLogin, "api_key"},
		{"missing base url", "api_key = \"k\"\ndefault_text_model = \"m\"\n", core.StateDegraded, "base_url"},
		{"invalid base url", "api_key = \"k\"\nbase_url = \"not-a-url\"\ndefault_text_model = \"m\"\n", core.StateDegraded, "base_url"},
		{"userinfo url", "api_key = \"k\"\nbase_url = \"https://user:pass@api.example/v1\"\ndefault_text_model = \"m\"\n", core.StateDegraded, "base_url"},
		{"missing model", "api_key = \"k\"\nbase_url = \"https://api.example/v1\"\n", core.StateDegraded, "模型"},
		{"malformed toml", "api_key = [\n", core.StateDegraded, "无效"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeDeepSeekConfig(t, t.TempDir(), "config.toml", tc.content)
			_, err := (&source{configPath: path}).Load(context.Background())
			var le *localagent.LoadError
			if !errors.As(err, &le) || le.State != tc.state || !strings.Contains(le.Message, tc.want) {
				t.Fatalf("error = %#v, want state=%s containing %q", err, tc.state, tc.want)
			}
		})
	}

	missing := filepath.Join(t.TempDir(), "absent", "config.toml")
	_, err := (&source{configPath: missing}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin || !strings.Contains(le.Message, "config.toml") {
		t.Fatalf("missing config error = %#v", err)
	}
}

func TestSourcePathPrecedence(t *testing.T) {
	home := t.TempDir()
	writeDeepSeekConfig(t, home, "config.toml", "api_key = \"home-secret\"\nbase_url = \"https://home.example/v1\"\ndefault_text_model = \"home-model\"\n")
	envDir := t.TempDir()
	envPath := writeDeepSeekConfig(t, envDir, "env.toml", "api_key = \"env-secret\"\nbase_url = \"https://env.example/v1\"\ndefault_text_model = \"env-model\"\n")
	explicitPath := writeDeepSeekConfig(t, t.TempDir(), "explicit.toml", "api_key = \"explicit-secret\"\nbase_url = \"https://explicit.example/v1\"\ndefault_text_model = \"explicit-model\"\n")

	t.Run("home", func(t *testing.T) {
		t.Setenv("DEEPSEEK_CONFIG_PATH", "")
		snap, err := (&source{home: home}).Load(context.Background())
		if err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "home-model" {
			t.Fatalf("home snapshot = %#v, err=%v", snap.Models, err)
		}
	})
	t.Run("env", func(t *testing.T) {
		t.Setenv("DEEPSEEK_CONFIG_PATH", envPath)
		snap, err := (&source{home: home}).Load(context.Background())
		if err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "env-model" {
			t.Fatalf("env snapshot = %#v, err=%v", snap.Models, err)
		}
	})
	t.Run("configPath beats env", func(t *testing.T) {
		t.Setenv("DEEPSEEK_CONFIG_PATH", envPath)
		snap, err := (&source{configPath: explicitPath, home: home}).Load(context.Background())
		if err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "explicit-model" {
			t.Fatalf("explicit snapshot = %#v, err=%v", snap.Models, err)
		}
	})
}

func TestSourceConfigurableOnlyExposesPaths(t *testing.T) {
	src := &source{}
	if err := src.SetConfig(context.Background(), []byte(`{"home":"H","configPath":"P"}`)); err != nil {
		t.Fatalf("SetConfig unexpectedly errored: %v", err)
	}
	got := string(src.GetConfig())
	if got != `{"home":"H","configPath":"P"}` {
		t.Fatalf("GetConfig = %s", got)
	}
	if fields := src.ConfigFields(); len(fields) != 2 || fields[0].Name != "home" || fields[1].Name != "configPath" {
		t.Fatalf("ConfigFields = %#v", fields)
	}
}
