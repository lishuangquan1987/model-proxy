package codex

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

const codexCatalog = `{"models":[
  {"slug":"deepseek-v4-flash","display_name":"DeepSeek V4 Flash","context_window":1048576,
   "input_modalities":["text"],"visibility":"list","supported_in_api":true,
   "supported_reasoning_levels":[{"effort":"high","description":"high"},{"effort":"low","description":"low"}]},
  {"slug":"deepseek-v4-pro","display_name":"DeepSeek V4 Pro","context_window":1048576,
   "max_output_tokens":128000,"input_modalities":["text","image"],"visibility":"list",
   "supported_reasoning_levels":[{"effort":"medium"}]},
  {"slug":"hidden-model","display_name":"Hidden","visibility":"hide","supported_in_api":true},
  {"slug":"not-api","display_name":"Not in API","visibility":"list","supported_in_api":false}
]}`

const codexConfigText = `model = "deepseek-v4-flash"
model_provider = "deepseek"
model_catalog_json = "models.json"
model_reasoning_effort = "low"

[model_providers.deepseek]
name = "deepseek"
base_url = "https://api.deepseek.com/"
wire_api = "responses"
experimental_bearer_token = "codex-token-123"
`

func writeCodexFixture(t *testing.T, configText, catalogText string) (home string) {
	t.Helper()
	home = t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(configText), 0600); err != nil {
		t.Fatal(err)
	}
	if catalogText != "" {
		if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(catalogText), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", home)
	return home
}

func TestSourceLoadsCodexConfigAndCatalog(t *testing.T) {
	writeCodexFixture(t, codexConfigText, codexCatalog)
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 {
		t.Fatalf("models = %#v", snap.Models)
	}
	flash, pro := snap.Models[0], snap.Models[1]
	if flash.ID != "deepseek-v4-flash" || flash.Name != "DeepSeek V4 Flash" ||
		flash.ContextWindow != 1048576 || !flash.Capabilities.Tools ||
		!flash.Capabilities.Reasoning || flash.Capabilities.Images ||
		strings.Join(flash.Capabilities.Efforts, ",") != "high,low" {
		t.Fatalf("flash = %#v", flash)
	}
	if pro.ID != "deepseek-v4-pro" || pro.MaxOutput != 128000 ||
		!pro.Capabilities.Images || !pro.Capabilities.Reasoning ||
		strings.Join(pro.Capabilities.Efforts, ",") != "medium" {
		t.Fatalf("pro = %#v", pro)
	}
	if snap.Endpoint.Protocol != localagent.ProtocolResponses ||
		snap.Endpoint.BaseURL != "https://api.deepseek.com/" ||
		snap.Endpoint.Auth != localagent.AuthBearer ||
		snap.Endpoint.APIKey != "codex-token-123" {
		t.Fatalf("endpoint = %#v", snap.Endpoint)
	}
	if snap.Account != "deepseek" {
		t.Fatalf("account = %q", snap.Account)
	}
	joined := ""
	for _, d := range snap.Details {
		joined += d.Label + "=" + d.Value + ";"
	}
	if strings.Contains(joined, "codex-token-123") || !strings.Contains(joined, "api.deepseek.com") ||
		!strings.Contains(joined, "模型目录") {
		t.Fatalf("details = %s", joined)
	}
}

func TestSourceCodexEnvKeyAndMissingCredential(t *testing.T) {
	configText := strings.Replace(codexConfigText, `experimental_bearer_token = "codex-token-123"`, `env_key = "CODEX_TEST_KEY"`, 1)
	writeCodexFixture(t, configText, codexCatalog)
	t.Setenv("CODEX_TEST_KEY", "env-token-789")
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Endpoint.APIKey != "env-token-789" {
		t.Fatalf("endpoint key = %q", snap.Endpoint.APIKey)
	}
	t.Setenv("CODEX_TEST_KEY", "")
	_, err = (&source{}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin {
		t.Fatalf("missing env error = %#v", err)
	}
}

func TestSourceCodexFallbackModelWithoutCatalog(t *testing.T) {
	home := writeCodexFixture(t, codexConfigText, "")
	// The configured catalog path is relative and absent; the configured model remains usable.
	if _, err := os.Stat(filepath.Join(home, "models.json")); !os.IsNotExist(err) {
		t.Fatalf("tests expected no catalog: %v", err)
	}
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 1 || snap.Models[0].ID != "deepseek-v4-flash" ||
		!snap.Models[0].Capabilities.Reasoning ||
		strings.Join(snap.Models[0].Capabilities.Efforts, ",") != "low,medium,high,xhigh,max" {
		t.Fatalf("fallback models = %#v", snap.Models)
	}
}

func TestSourceCodexMissingAndInvalidConfig(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		t.Setenv("CODEX_HOME", t.TempDir())
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateNeedsLogin {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("bad toml", func(t *testing.T) {
		writeCodexFixture(t, "model = [unterminated", codexCatalog)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("missing provider", func(t *testing.T) {
		writeCodexFixture(t, strings.Replace(codexConfigText, `model_provider = "deepseek"`, `model_provider = "missing"`, 1), codexCatalog)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded || !strings.Contains(le.Message, "missing") {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("unsupported wire api", func(t *testing.T) {
		writeCodexFixture(t, strings.Replace(codexConfigText, `wire_api = "responses"`, `wire_api = "chat"`, 1), codexCatalog)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded || !strings.Contains(le.Message, "wire_api") {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("invalid catalog", func(t *testing.T) {
		writeCodexFixture(t, codexConfigText, `{"models":[`)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
}

func TestSourceCodexHomeOverrideAndConfigFields(t *testing.T) {
	home := writeCodexFixture(t, codexConfigText, codexCatalog)
	t.Setenv("CODEX_HOME", "")
	s := &source{home: home}
	snap, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 {
		t.Fatalf("models = %#v", snap.Models)
	}
	fields := s.ConfigFields()
	if len(fields) != 1 || fields[0].Name != "home" || !strings.Contains(string(s.GetConfig()), `"home"`) {
		t.Fatalf("fields/config = %#v %s", fields, s.GetConfig())
	}
}
