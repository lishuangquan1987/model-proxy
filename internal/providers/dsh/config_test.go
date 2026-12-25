package dsh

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

func writeDSHConfig(t *testing.T, content string) (home string) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(home, "profiles", "desktop")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cordis.patch.yml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSH_HOME", home)
	t.Setenv("DSH_PROFILE", "")
	return home
}

func writeDSHCredentials(t *testing.T, home, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, ".credentials.yaml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

const dshSuccessConfig = `
- id: llm-pi-ai
  name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      yofc:
        displayName: YOFC
        apiKeyEnv: YOFC_API_KEY
        api: openai-completions
        baseURL: https://router.example/v1
        models:
          - id: deepseek-v4.1-flash-1214
            name: DeepSeek V4.1 Flash
            contextWindow: 1000000
            maxTokens: 384000
            input: [text, image]
            reasoningEfforts:
              low: low
              high: high
              off:
          - id: glm-5.3
            name: GLM 5.3
            contextWindow: 500000
            maxTokens: 64000
            input: [text]
`

func TestSourceLoadsDSHCatalogCredentialsAndMetadata(t *testing.T) {
	home := writeDSHConfig(t, dshSuccessConfig)
	writeDSHCredentials(t, home, "version: 1\nrefs:\n  YOFC_API_KEY: ref-token\nrecords: {}\n")
	t.Setenv("YOFC_API_KEY", "env-token")
	s := &source{}
	snap, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 {
		t.Fatalf("models = %#v", snap.Models)
	}
	m := snap.Models[0]
	if m.ID != "deepseek-v4.1-flash-1214" || m.Name != "DeepSeek V4.1 Flash" ||
		m.ContextWindow != 1000000 || m.MaxOutput != 384000 ||
		!m.Capabilities.Tools || !m.Capabilities.Images || !m.Capabilities.Reasoning {
		t.Fatalf("model = %#v", m)
	}
	if got := strings.Join(m.Capabilities.Efforts, ","); got != "high,low" {
		t.Fatalf("efforts = %q", got)
	}
	if snap.Endpoint.Protocol != localagent.ProtocolOpenAIChat ||
		snap.Endpoint.BaseURL != "https://router.example/v1" ||
		snap.Endpoint.APIKey != "ref-token" {
		t.Fatalf("endpoint = %#v", snap.Endpoint)
	}
	if snap.Account != "yofc" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		if strings.Contains(d.Value, "ref-token") || strings.Contains(d.Value, "env-token") {
			t.Fatalf("status detail leaked token: %#v", snap.Details)
		}
	}
	if !strings.Contains(details, "router.example") || !strings.Contains(details, "模型数=2") {
		t.Fatalf("details = %q", details)
	}
}

func TestSourceFallbackEnvAndMissingCredential(t *testing.T) {
	writeDSHConfig(t, dshSuccessConfig)
	t.Setenv("YOFC_API_KEY", "env-token")
	s := &source{}
	snap, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Endpoint.APIKey != "env-token" {
		t.Fatalf("environment token not used: %q", snap.Endpoint.APIKey)
	}
	t.Setenv("YOFC_API_KEY", "")
	_, err = s.Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin ||
		!strings.Contains(le.Message, "YOFC_API_KEY") {
		t.Fatalf("missing credential error = %#v", err)
	}
	for _, d := range le.Details {
		if strings.Contains(d.Value, "env-token") || strings.Contains(d.Value, "ref-token") {
			t.Fatalf("missing credential details leaked token: %#v", le.Details)
		}
	}
}

func TestSourceMissingBadAndUnsupportedConfig(t *testing.T) {
	t.Run("missing config", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("DSH_HOME", home)
		t.Setenv("DSH_PROFILE", "")
		s := &source{}
		_, err := s.Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateNeedsLogin {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("bad yaml", func(t *testing.T) {
		writeDSHConfig(t, "not: [valid: yaml")
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("unsupported api", func(t *testing.T) {
		writeDSHConfig(t, strings.Replace(dshSuccessConfig, "openai-completions", "anthropic-messages", 1))
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded || !strings.Contains(le.Message, "api") {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("invalid base url", func(t *testing.T) {
		writeDSHConfig(t, strings.Replace(dshSuccessConfig, "https://router.example/v1", "not a url", 1))
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("no routes", func(t *testing.T) {
		writeDSHConfig(t, "[]\n")
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateNeedsLogin {
			t.Fatalf("error = %#v", err)
		}
	})
	t.Run("multiple endpoints", func(t *testing.T) {
		extra := dshSuccessConfig + `
- name: "@deepseek-ai/dsh-llm-pi-ai/provider"
  config:
    provider: other
    apiKeyEnv: OTHER_KEY
    api: openai-completions
    baseURL: https://other.example/v1
    models:
      - id: other-model
`
		home := writeDSHConfig(t, extra)
		writeDSHCredentials(t, home, "refs:\n  YOFC_API_KEY: a\n  OTHER_KEY: b\n")
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded || !strings.Contains(le.Message, "多个") {
			t.Fatalf("error = %#v", err)
		}
	})
}

func TestParseDSHRoutesSupportsInsertAndProviderRows(t *testing.T) {
	content := dshSuccessConfig + `
- insert:
    - id: custom
      name: "@deepseek-ai/dsh-llm-pi-ai/provider"
      config:
        provider: custom-route
        apiKeyEnv: CUSTOM_KEY
        api: openai-completions
        baseURL: https://custom.example/v1
        models:
          - id: custom-model
`
	routes, err := parseDSHRoutes([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 2 || routes["custom-route"].APIKeyEnv != "CUSTOM_KEY" ||
		len(routes["custom-route"].Models) != 1 {
		t.Fatalf("routes = %#v", routes)
	}
}

func TestSourcePathPrecedenceAndProfileValidation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("DSH_HOME", filepath.Join(tmp, "env-home"))
	t.Setenv("DSH_PROFILE", "env-profile")
	s := &source{}
	configPath, credPath, err := s.paths()
	if err != nil {
		t.Fatal(err)
	}
	if configPath != filepath.Join(tmp, "env-home", "profiles", "env-profile", "cordis.patch.yml") ||
		credPath != filepath.Join(tmp, "env-home", ".credentials.yaml") {
		t.Fatalf("env paths = %q %q", configPath, credPath)
	}
	s = &source{home: filepath.Join(tmp, "cfg-home"), profile: "cfg-profile"}
	configPath, _, err = s.paths()
	if err != nil {
		t.Fatal(err)
	}
	if configPath != filepath.Join(tmp, "cfg-home", "profiles", "cfg-profile", "cordis.patch.yml") {
		t.Fatalf("override path = %q", configPath)
	}
	s = &source{profile: "../escape"}
	if _, _, err := s.paths(); err == nil {
		t.Fatal("profile traversal accepted")
	}
}

func TestSourceLoadsExplicitProviderRow(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "profiles", "desktop")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	content := `
- insert:
    - id: team
      name: "@deepseek-ai/dsh-llm-pi-ai/provider"
      config:
        provider: team-route
        apiKeyEnv: TEAM_KEY
        api: openai-completions
        baseURL: https://team.example/v1
        models:
          - id: team-model
`
	if err := os.WriteFile(filepath.Join(dir, "cordis.patch.yml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	writeDSHCredentials(t, home, "refs:\n  TEAM_KEY: team-token\n")
	t.Setenv("DSH_HOME", home)
	t.Setenv("DSH_PROFILE", "")
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 1 || snap.Models[0].ID != "team-model" || snap.Endpoint.APIKey != "team-token" {
		t.Fatalf("snapshot = %#v", snap)
	}
}
