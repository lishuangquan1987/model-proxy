package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

func writeClaudeSettings(t *testing.T, content string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	return dir
}

const claudeSettings = `{
  "env": {
    "ANTHROPIC_BASE_URL": "https://claude.example/api",
    "ANTHROPIC_AUTH_TOKEN": "claude-token-123",
    "ANTHROPIC_API_KEY": "claude-api-key-456",
    "ANTHROPIC_MODEL": "deepseek-v4-pro",
    "ANTHROPIC_DEFAULT_SONNET_MODEL": "deepseek-v4-pro",
    "ANTHROPIC_DEFAULT_OPUS_MODEL": "deepseek-v4-pro",
    "ANTHROPIC_DEFAULT_HAIKU_MODEL": "deepseek-v4-flash",
    "ANTHROPIC_REASONING_MODEL": "deepseek-v4-reasoning"
  },
  "model": "fallback-model"
}`

func TestSourceLoadsClaudeCodeSettings(t *testing.T) {
	writeClaudeSettings(t, claudeSettings)
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 4 {
		t.Fatalf("models = %#v", snap.Models)
	}
	if snap.Models[0].ID != "deepseek-v4-pro" || snap.Models[1].ID != "fallback-model" ||
		snap.Models[2].ID != "deepseek-v4-flash" || snap.Models[3].ID != "deepseek-v4-reasoning" {
		t.Fatalf("model order = %#v", snap.Models)
	}
	if snap.Endpoint.Protocol != localagent.ProtocolAnthropic ||
		snap.Endpoint.BaseURL != "https://claude.example/api" ||
		snap.Endpoint.Auth != localagent.AuthBearer ||
		snap.Endpoint.APIKey != "claude-token-123" {
		t.Fatalf("endpoint = %#v", snap.Endpoint)
	}
	if !snap.Models[0].Capabilities.Tools || snap.Models[0].Capabilities.Images ||
		!snap.Models[0].Capabilities.Reasoning || len(snap.Models[0].Capabilities.Efforts) != 0 {
		t.Fatalf("capabilities = %#v", snap.Models[0].Capabilities)
	}
	if snap.Account != "https://claude.example" {
		t.Fatalf("account = %q", snap.Account)
	}
	joined := ""
	for _, d := range snap.Details {
		joined += d.Label + "=" + d.Value + ";"
	}
	for _, secret := range []string{"claude-token-123", "claude-api-key-456"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("details leaked credential: %s", joined)
		}
	}
	if !strings.Contains(joined, "https://claude.example") ||
		!strings.Contains(joined, "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("details = %s", joined)
	}
}

func TestSourceUsesAPIKeyWhenAuthTokenAbsent(t *testing.T) {
	content := `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:9999","ANTHROPIC_API_KEY":"key-only","ANTHROPIC_MODEL":"model-a"}}`
	writeClaudeSettings(t, content)
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Endpoint.Auth != localagent.AuthXAPIKey || snap.Endpoint.APIKey != "key-only" {
		t.Fatalf("endpoint = %#v", snap.Endpoint)
	}
	if len(snap.Models) != 1 || snap.Models[0].ID != "model-a" {
		t.Fatalf("models = %#v", snap.Models)
	}
}

func TestSourceMissingAndInvalidSettings(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", dir)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateNeedsLogin {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("bad json", func(t *testing.T) {
		writeClaudeSettings(t, `{"env":`)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("missing base URL", func(t *testing.T) {
		writeClaudeSettings(t, `{"env":{"ANTHROPIC_AUTH_TOKEN":"x","ANTHROPIC_MODEL":"m"}}`)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateNeedsLogin || !strings.Contains(le.Message, "ANTHROPIC_BASE_URL") {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("missing models", func(t *testing.T) {
		writeClaudeSettings(t, `{"env":{"ANTHROPIC_BASE_URL":"https://x.example","ANTHROPIC_AUTH_TOKEN":"x"}}`)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("missing credential", func(t *testing.T) {
		writeClaudeSettings(t, `{"env":{"ANTHROPIC_BASE_URL":"https://x.example","ANTHROPIC_MODEL":"m"}}`)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateNeedsLogin ||
			!strings.Contains(le.Message, "ANTHROPIC_AUTH_TOKEN") {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("invalid base URL", func(t *testing.T) {
		writeClaudeSettings(t, `{"env":{"ANTHROPIC_BASE_URL":"not a url","ANTHROPIC_AUTH_TOKEN":"x","ANTHROPIC_MODEL":"m"}}`)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("base URL with userinfo is rejected", func(t *testing.T) {
		writeClaudeSettings(t, `{"env":{"ANTHROPIC_BASE_URL":"https://user:pass@x.example","ANTHROPIC_AUTH_TOKEN":"x","ANTHROPIC_MODEL":"m"}}`)
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
}

func TestSourceConfigDirOverride(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(claudeSettings), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "wrong"))
	raw, _ := json.Marshal(map[string]string{"configDir": dir})
	cfg, err := decodeProviderConfig(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &source{configDir: cfg.ConfigDir}
	snap, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 4 {
		t.Fatalf("models = %#v", snap.Models)
	}
	fields := s.ConfigFields()
	if len(fields) != 1 || fields[0].Name != "configDir" {
		t.Fatalf("fields = %#v", fields)
	}
	if !strings.Contains(string(s.GetConfig()), `"configDir"`) {
		t.Fatalf("GetConfig = %s", s.GetConfig())
	}
}

func TestConfiguredModelsResolvesAliasesAndScansDefaultEnv(t *testing.T) {
	settings := settingsFile{Env: map[string]string{
		"ANTHROPIC_MODEL":                "sonnet",
		"ANTHROPIC_DEFAULT_SONNET_MODEL": "sonnet-resolved",
		"ANTHROPIC_DEFAULT_FABLE_MODEL":  "fable-model",
		"ANTHROPIC_DEFAULT_CUSTOM_MODEL": "custom-model",
		"ANTHROPIC_REASONING_MODEL":      "reasoning-model",
		"CLAUDE_CODE_SUBAGENT_MODEL":     "subagent-model",
	}}
	models := configuredModels(settings)
	got := make([]string, len(models))
	for i, m := range models {
		got[i] = m.ID
	}
	want := []string{"sonnet-resolved", "custom-model", "fable-model", "reasoning-model", "subagent-model"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("models = %q, want %q", got, want)
	}
	settings = settingsFile{Env: map[string]string{"ANTHROPIC_MODEL": "opus"}}
	if models := configuredModels(settings); len(models) != 0 {
		t.Fatalf("unresolved alias was exposed: %#v", models)
	}
}

func TestSourceDefaultConfigPathUsesUserHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	path, err := (&source{}).settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(home, ".claude", "settings.json") {
		t.Fatalf("default settings path = %q", path)
	}
}
