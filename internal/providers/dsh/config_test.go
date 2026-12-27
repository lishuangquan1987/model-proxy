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
	t.Run("base url with userinfo is rejected", func(t *testing.T) {
		writeDSHConfig(t, strings.Replace(dshSuccessConfig, "https://router.example/v1", "https://user:pass@router.example/v1", 1))
		_, err := (&source{}).Load(context.Background())
		var le *localagent.LoadError
		if !errors.As(err, &le) || le.State != core.StateDegraded || !strings.Contains(le.Message, "baseURL") {
			t.Fatalf("error = %#v", err)
		}
		if strings.Contains(err.Error(), "pass") {
			t.Fatalf("error leaked URL credentials: %v", err)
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
		writeDSHCredentials(t, home, "refs:\n  YOFC_API_KEY: token-a\n  OTHER_KEY: token-b\n")
		snap, err := (&source{}).Load(context.Background())
		if err != nil {
			t.Fatalf("multiple sites should be supported: %#v", err)
		}
		ids := map[string]bool{}
		for _, m := range snap.Models {
			ids[m.ID] = true
		}
		for _, id := range []string{"other-other-model", "yofc-deepseek-v4.1-flash-1214", "yofc-glm-5.3"} {
			if !ids[id] {
				t.Fatalf("missing qualified model %q in %#v", id, snap.Models)
			}
		}
		if snap.Endpoint != (localagent.Endpoint{}) {
			t.Fatalf("multi-site snapshot must not keep a single endpoint: %#v", snap.Endpoint)
		}
		if got := snap.Routes["other-other-model"]; got.UpstreamModel != "other-model" ||
			got.Endpoint.BaseURL != "https://other.example/v1" || got.Endpoint.APIKey != "token-b" {
			t.Fatalf("other route = %#v", got)
		}
		if got := snap.Routes["yofc-glm-5.3"]; got.UpstreamModel != "glm-5.3" ||
			got.Endpoint.BaseURL != "https://router.example/v1" || got.Endpoint.APIKey != "token-a" {
			t.Fatalf("yofc route = %#v", got)
		}
	})
}

func TestSourceMultiSiteQualifiesModelIDsAndUsesPerSiteRoutes(t *testing.T) {
	home := writeDSHConfig(t, `
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      alpha:
        displayName: Alpha Display
        apiKeyEnv: ALPHA_KEY
        api: openai-completions
        baseURL: https://alpha.example
        models:
          - id: shared-model
            name: Shared Model
      beta:
        displayName: Beta Display
        apiKeyEnv: BETA_KEY
        api: openai-completions
        baseURL: https://beta.example/v1
        models:
          - id: shared-model
            name: Shared Model
`)
	writeDSHCredentials(t, home, "refs:\n  ALPHA_KEY: token-alpha\n  BETA_KEY: token-beta\n")
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 {
		t.Fatalf("models = %#v", snap.Models)
	}
	byID := map[string]core.Model{}
	for _, m := range snap.Models {
		byID[m.ID] = m
	}
	alpha, okA := byID["alpha-shared-model"]
	beta, okB := byID["beta-shared-model"]
	if !okA || !okB {
		t.Fatalf("model ids must use site prefix, got %#v", snap.Models)
	}
	if alpha.Name != "alpha-Shared Model" || beta.Name != "beta-Shared Model" {
		t.Fatalf("display names must carry site prefix too: %q / %q", alpha.Name, beta.Name)
	}
	routeA, okA := snap.Routes["alpha-shared-model"]
	routeB, okB := snap.Routes["beta-shared-model"]
	if !okA || !okB {
		t.Fatalf("routes must be keyed by qualified id: %#v", snap.Routes)
	}
	if routeA.UpstreamModel != "shared-model" || routeB.UpstreamModel != "shared-model" {
		t.Fatalf("upstream model ids must stay unqualified: %#v / %#v", routeA, routeB)
	}
	if routeA.Endpoint.BaseURL != "https://alpha.example" || routeA.Endpoint.APIKey != "token-alpha" ||
		routeB.Endpoint.BaseURL != "https://beta.example/v1" || routeB.Endpoint.APIKey != "token-beta" {
		t.Fatalf("per-site endpoints wrong: %#v / %#v", routeA, routeB)
	}
	if routeA.Endpoint.Protocol != localagent.ProtocolOpenAIChat || routeB.Endpoint.Protocol != localagent.ProtocolOpenAIChat {
		t.Fatalf("per-site protocols wrong: %#v / %#v", routeA, routeB)
	}
	if snap.Account != "alpha, beta" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		for _, secret := range []string{"token-alpha", "token-beta"} {
			if strings.Contains(d.Value, secret) {
				t.Fatalf("details leaked secret %q: %#v", secret, snap.Details)
			}
		}
	}
	for _, want := range []string{
		"模型数=2", "DSH 路由=alpha, beta",
		"站点 alpha 上游=https://alpha.example", "站点 alpha 凭据引用=ALPHA_KEY",
		"站点 beta 上游=https://beta.example", "站点 beta 凭据引用=BETA_KEY",
	} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q: %q", want, details)
		}
	}
}

func TestSourceMultiSiteRejectsQualifiedModelIDCollision(t *testing.T) {
	home := writeDSHConfig(t, `
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      a:
        apiKeyEnv: A_KEY
        api: openai-completions
        baseURL: https://a.example
        models: [{id: b-c}]
      a-b:
        apiKeyEnv: AB_KEY
        api: openai-completions
        baseURL: https://ab.example
        models: [{id: c}]
`)
	writeDSHCredentials(t, home, "refs:\n  A_KEY: token-a\n  AB_KEY: token-ab\n")
	_, err := (&source{}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateDegraded || !strings.Contains(le.Message, "冲突") {
		t.Fatalf("collision error = %#v", err)
	}
	for _, d := range le.Details {
		if strings.Contains(d.Value, "token-a") || strings.Contains(d.Value, "token-ab") {
			t.Fatalf("collision details leaked tokens: %#v", le.Details)
		}
	}
}

func TestSourceMultiSiteResolvesEachCredential(t *testing.T) {
	home := writeDSHConfig(t, `
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      alpha:
        apiKeyEnv: ALPHA_KEY
        api: openai-completions
        baseURL: https://alpha.example
        models: [{id: m}]
      beta:
        apiKeyEnv: BETA_KEY
        api: openai-completions
        baseURL: https://beta.example
        models: [{id: m}]
`)
	writeDSHCredentials(t, home, "refs:\n  ALPHA_KEY: token-alpha\n")
	_, err := (&source{}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin || !strings.Contains(le.Message, "BETA_KEY") {
		t.Fatalf("missing per-site credential error = %#v", err)
	}
	for _, d := range le.Details {
		if strings.Contains(d.Value, "token-alpha") {
			t.Fatalf("missing credential details leaked other site's token: %#v", le.Details)
		}
	}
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
	configPath, homePatch, credPath, err := s.paths()
	if err != nil {
		t.Fatal(err)
	}
	if configPath != filepath.Join(tmp, "env-home", "profiles", "env-profile", "cordis.patch.yml") ||
		homePatch != filepath.Join(tmp, "env-home", "cordis.patch.yml") ||
		credPath != filepath.Join(tmp, "env-home", ".credentials.yaml") {
		t.Fatalf("env paths = %q %q %q", configPath, homePatch, credPath)
	}
	s = &source{home: filepath.Join(tmp, "cfg-home"), profile: "cfg-profile"}
	configPath, homePatch, _, err = s.paths()
	if err != nil {
		t.Fatal(err)
	}
	if configPath != filepath.Join(tmp, "cfg-home", "profiles", "cfg-profile", "cordis.patch.yml") ||
		homePatch != filepath.Join(tmp, "cfg-home", "cordis.patch.yml") {
		t.Fatalf("override paths = %q %q", configPath, homePatch)
	}
	s = &source{profile: "../escape"}
	if _, _, _, err := s.paths(); err == nil {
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

func TestDSHReasoningEffortsUnionWireValuesAndDefaults(t *testing.T) {
	home := writeDSHConfig(t, `
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      p:
        apiKeyEnv: YOFC_API_KEY
        api: openai-completions
        baseURL: https://router.example
        defaultContextWindow: 777
        defaultMaxTokens: 555
        models:
          - id: no-thinking
            reasoningEfforts: false
          - id: custom-thinking
            reasoningEfforts:
              max: ultra
              high:
              low: null
              medium: medium
`)
	writeDSHCredentials(t, home, "refs:\n  YOFC_API_KEY: token\n")
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 {
		t.Fatalf("models = %#v", snap.Models)
	}
	noThinking := snap.Models[0]
	if noThinking.ID != "no-thinking" || noThinking.ContextWindow != 777 ||
		noThinking.MaxOutput != 555 || noThinking.Capabilities.Reasoning ||
		len(noThinking.Capabilities.Efforts) != 0 {
		t.Fatalf("no-thinking = %#v", noThinking)
	}
	thinking := snap.Models[1]
	if !thinking.Capabilities.Reasoning ||
		strings.Join(thinking.Capabilities.Efforts, ",") != "medium,ultra" {
		t.Fatalf("custom thinking = %#v", thinking)
	}
}

func TestDSHReadsHomePatchAndProviderRowWinsDictionary(t *testing.T) {
	home := writeDSHConfig(t, dshSuccessConfig)
	writeDSHCredentials(t, home, "refs:\n  YOFC_API_KEY: token\n")
	homePatch := `
- name: "@deepseek-ai/dsh-llm-pi-ai/provider"
  config:
    provider: yofc
    apiKeyEnv: YOFC_API_KEY
    api: openai-completions
    baseURL: https://override.example/v1
    models:
      - id: override-model
`
	if err := os.WriteFile(filepath.Join(home, "cordis.patch.yml"), []byte(homePatch), 0600); err != nil {
		t.Fatal(err)
	}
	snap, err := (&source{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 1 || snap.Models[0].ID != "override-model" ||
		snap.Endpoint.BaseURL != "https://override.example/v1" {
		t.Fatalf("home patch did not override profile dictionary: %#v / %#v", snap.Models, snap.Endpoint)
	}
}

func TestMergeDSHRoutesReplacesDictionaryAndRowOrderWins(t *testing.T) {
	first, err := parsePatchRows([]byte(`
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      old: {apiKeyEnv: K, api: openai-completions, baseURL: https://old.example, models: [{id: old-model}]}
      shared: {apiKeyEnv: K, api: openai-completions, baseURL: https://dict.example, models: [{id: dict-model}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	second, err := parsePatchRows([]byte(`
- name: "@deepseek-ai/dsh-llm-pi-ai/provider"
  config:
    provider: shared
    apiKeyEnv: K
    api: openai-completions
    baseURL: https://row.example
    models: [{id: row-model}]
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      new: {apiKeyEnv: K, api: openai-completions, baseURL: https://new.example, models: [{id: new-model}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := mergeDSHRoutes([][]patchRow{first, second})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := routes["old"]; ok {
		t.Fatal("replaced dictionary kept old route")
	}
	if routes["new"].BaseURL != "https://new.example" || routes["new"].Models[0].ID != "new-model" {
		t.Fatalf("new dictionary route = %#v", routes["new"])
	}
	if routes["shared"].BaseURL != "https://row.example" || routes["shared"].Models[0].ID != "row-model" {
		t.Fatalf("provider row did not override dictionary: %#v", routes["shared"])
	}
}

func TestDSHParseErrorDoesNotLeakConfigValue(t *testing.T) {
	home := writeDSHConfig(t, strings.Replace(dshSuccessConfig, "contextWindow: 1000000", "contextWindow: SYNTHETIC_REVIEW_SECRET_987654321", 1))
	writeDSHCredentials(t, home, "refs:\n  YOFC_API_KEY: token\n")
	_, err := (&source{}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateDegraded {
		t.Fatalf("error = %#v", err)
	}
	if strings.Contains(le.Message, "SYNTHETIC_REVIEW_SECRET") ||
		strings.Contains(le.Message, "cannot unmarshal") {
		t.Fatalf("raw YAML decode text leaked to message: %q", le.Message)
	}
	for _, d := range le.Details {
		if strings.Contains(d.Value, "SYNTHETIC_REVIEW_SECRET") {
			t.Fatalf("raw YAML value leaked to detail: %#v", d)
		}
	}
}
