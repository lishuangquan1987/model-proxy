package qwen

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

func writeQwenFile(t *testing.T, dir, name, content string) string {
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

func TestSourceLoadsSingleOpenAIGroupFromJSONCWithPerModelRoutes(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	dir := t.TempDir()
	writeQwenFile(t, dir, "settings.json", `{
  // modelProviders supports comments and trailing commas
  "env": {"OPENAI_API_KEY": "settings-env-key"},
  "modelProviders": {
    "openai": [
      {
        "id": "gpt-5.1", "name": "GPT 5.1", "wireApi": "responses",
        "baseUrl": "https://api.example/v1",
        "generationConfig": {"contextWindowSize": 128000, "modalities": {"image": true}},
      },
      {"id": "gpt-chat"},
    ],
  },
}`)
	snap, err := (&source{configDir: dir}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 || snap.Models[0].ID != "gpt-5.1" || snap.Models[1].ID != "gpt-chat" {
		t.Fatalf("models = %#v", snap.Models)
	}
	first := snap.Models[0]
	if first.Name != "GPT 5.1" || first.ContextWindow != 128000 || !first.Capabilities.Tools || !first.Capabilities.Images || first.Capabilities.Reasoning {
		t.Fatalf("gpt-5.1 metadata = %#v", first)
	}
	second := snap.Models[1]
	if second.Name != "gpt-chat" || second.ContextWindow != 0 || second.Capabilities.Images {
		t.Fatalf("gpt-chat metadata = %#v", second)
	}
	if snap.Endpoint != (localagent.Endpoint{}) {
		t.Fatalf("Qwen snapshots use per-model routes; Endpoint = %#v", snap.Endpoint)
	}
	r1 := snap.Routes["gpt-5.1"]
	if r1.UpstreamModel != "gpt-5.1" || r1.Endpoint.Protocol != localagent.ProtocolResponses || r1.Endpoint.BaseURL != "https://api.example/v1" ||
		r1.Endpoint.APIKey != "settings-env-key" || r1.Endpoint.Auth != localagent.AuthBearer {
		t.Fatalf("gpt-5.1 route = %#v", r1)
	}
	r2 := snap.Routes["gpt-chat"]
	if r2.UpstreamModel != "gpt-chat" || r2.Endpoint.Protocol != localagent.ProtocolOpenAIChat ||
		r2.Endpoint.BaseURL != "https://api.openai.com/v1" || r2.Endpoint.APIKey != "settings-env-key" || r2.Endpoint.Auth != localagent.AuthBearer {
		t.Fatalf("gpt-chat route = %#v", r2)
	}
	if snap.Account != "openai" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		if strings.Contains(d.Value, "settings-env-key") {
			t.Fatalf("details leaked key: %#v", d)
		}
	}
	for _, want := range []string{"Qwen Code 配置=" + filepath.Join(dir, "settings.json"), "上游=https://api.example, https://api.openai.com", "模型数=2"} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q: %s", want, details)
		}
	}
}

func TestSourceMultiGroupsPrefixModelsAndRouteEachProtocol(t *testing.T) {
	t.Setenv("A_KEY", "")
	t.Setenv("B_KEY", "")
	dir := t.TempDir()
	writeQwenFile(t, dir, "settings.json", `{
  "env": {"A_KEY": "key-a", "B_KEY": "key-b"},
  "modelProviders": {
    "openai": [{"id": "shared", "envKey": "A_KEY", "baseUrl": "https://oa.example/v1"}],
    "anthropic": [{"id": "shared", "name": "Shared", "envKey": "B_KEY", "baseUrl": "https://an.example/v1"}],
  },
}`)
	snap, err := (&source{configDir: dir}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 || snap.Models[0].ID != "anthropic-shared" || snap.Models[1].ID != "openai-shared" {
		t.Fatalf("models = %#v", snap.Models)
	}
	if snap.Models[0].Name != "anthropic-Shared" || snap.Models[1].Name != "openai-shared" {
		t.Fatalf("display names = %q / %q", snap.Models[0].Name, snap.Models[1].Name)
	}
	a := snap.Routes["anthropic-shared"]
	if a.UpstreamModel != "shared" || a.Endpoint.Protocol != localagent.ProtocolAnthropic || a.Endpoint.BaseURL != "https://an.example/v1" ||
		a.Endpoint.APIKey != "key-b" || a.Endpoint.Auth != localagent.AuthXAPIKey {
		t.Fatalf("anthropic route = %#v", a)
	}
	o := snap.Routes["openai-shared"]
	if o.UpstreamModel != "shared" || o.Endpoint.Protocol != localagent.ProtocolOpenAIChat || o.Endpoint.BaseURL != "https://oa.example/v1" ||
		o.Endpoint.APIKey != "key-a" || o.Endpoint.Auth != localagent.AuthBearer {
		t.Fatalf("openai route = %#v", o)
	}
	if snap.Account != "anthropic, openai" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		for _, secret := range []string{"key-a", "key-b"} {
			if strings.Contains(d.Value, secret) {
				t.Fatalf("details leaked %q: %#v", secret, d)
			}
		}
	}
	for _, want := range []string{"上游=https://an.example, https://oa.example", "上游协议=anthropic-messages, openai-completions", "模型数=2"} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q: %s", want, details)
		}
	}
}

func TestSourceProviderProtocolMappingAndDefaults(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	dir := t.TempDir()
	writeQwenFile(t, dir, "settings.json", `{
  "env": {"OPENAI_API_KEY": "k"},
  "providerProtocol": {"idealab": "openai-responses"},
  "modelProviders": {"idealab": [{"id": "custom-model", "baseUrl": "https://custom.example/v1"}]},
}`)
	snap, err := (&source{configDir: dir}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	route := snap.Routes["custom-model"]
	if route.UpstreamModel != "custom-model" || route.Endpoint.Protocol != localagent.ProtocolResponses || route.Endpoint.BaseURL != "https://custom.example/v1" || route.Endpoint.Auth != localagent.AuthBearer {
		t.Fatalf("route = %#v", route)
	}

	// anthropic 默认 baseUrl 与 x-api-key；openai 默认 baseUrl 与 Bearer 已在其他用例覆盖。
	dir2 := t.TempDir()
	writeQwenFile(t, dir2, "settings.json", `{
  "env": {"ANTHROPIC_API_KEY": "ak"},
  "modelProviders": {"anthropic": [{"id": "claude-x"}]},
}`)
	snap2, err := (&source{configDir: dir2}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ar := snap2.Routes["claude-x"]
	if ar.Endpoint.Protocol != localagent.ProtocolAnthropic || ar.Endpoint.BaseURL != "https://api.anthropic.com" || ar.Endpoint.Auth != localagent.AuthXAPIKey || ar.Endpoint.APIKey != "ak" {
		t.Fatalf("anthropic default route = %#v", ar)
	}
}

func TestSourceOpenAIResponsesWireAPIOverrideAndDefault(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	cases := []struct {
		name     string
		settings string
		protocol localagent.Protocol
	}{
		{
			"published openai-responses defaults to Responses",
			`{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai-responses":[{"id":"m","baseUrl":"https://o.example/v1"}]}}`,
			localagent.ProtocolResponses,
		},
		{
			"published openai-responses accepts responses wireApi",
			`{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai-responses":[{"id":"m","baseUrl":"https://o.example/v1","wireApi":"responses"}]}}`,
			localagent.ProtocolResponses,
		},
		{
			"published openai-responses accepts chat-completions wireApi",
			`{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai-responses":[{"id":"m","baseUrl":"https://o.example/v1","wireApi":"chat-completions"}]}}`,
			localagent.ProtocolOpenAIChat,
		},
		{
			"mapped provider defaults to Responses",
			`{"env":{"OPENAI_API_KEY":"k"},"providerProtocol":{"idealab":"openai-responses"},"modelProviders":{"idealab":[{"id":"m","baseUrl":"https://o.example/v1"}]}}`,
			localagent.ProtocolResponses,
		},
		{
			"mapped provider accepts chat-completions wireApi",
			`{"env":{"OPENAI_API_KEY":"k"},"providerProtocol":{"idealab":"openai-responses"},"modelProviders":{"idealab":[{"id":"m","baseUrl":"https://o.example/v1","wireApi":"chat-completions"}]}}`,
			localagent.ProtocolOpenAIChat,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeQwenFile(t, dir, "settings.json", tc.settings)
			snap, err := (&source{configDir: dir}).Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got := snap.Routes["m"].Endpoint.Protocol; got != tc.protocol {
				t.Fatalf("protocol = %q, want %q", got, tc.protocol)
			}
		})
	}
}

func TestSourceResolvesCredentialsWithQwenPriority(t *testing.T) {
	cases := []struct {
		name     string
		settings string
		process  string
		dotenv   string
		want     string
	}{
		{"process env overrides dotenv and settings env", `{"env":{"MY_KEY":"settings-key"},"modelProviders":{"openai":[{"id":"m","envKey":"MY_KEY","baseUrl":"https://o.example/v1"}]}}`, "process-key", "dotenv-key", "process-key"},
		{"dotenv overrides settings env", `{"env":{"MY_KEY":"settings-key"},"modelProviders":{"openai":[{"id":"m","envKey":"MY_KEY","baseUrl":"https://o.example/v1"}]}}`, "", "dotenv-key", "dotenv-key"},
		{"settings env is the fallback", `{"env":{"MY_KEY":"settings-key"},"modelProviders":{"openai":[{"id":"m","envKey":"MY_KEY","baseUrl":"https://o.example/v1"}]}}`, "", "", "settings-key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeQwenFile(t, dir, "settings.json", tc.settings)
			writeQwenFile(t, dir, ".env", "export MY_KEY="+tc.dotenv+"\n")
			t.Setenv("MY_KEY", tc.process)
			snap, err := (&source{configDir: dir}).Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got := snap.Routes["m"].Endpoint.APIKey; got != tc.want {
				t.Fatalf("api key = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadDotEnvFollowsDotenvParsing(t *testing.T) {
	dir := t.TempDir()
	writeQwenFile(t, dir, ".env", "\uFEFF# comment\n"+
		"export DOUBLE=\"sk-abc # inside\" # trailing comment\n"+
		"SINGLE='key # inside' # another comment\n"+
		"UNQUOTED=key-value # trailing\n"+
		"SPACED = spaced-key \n"+
		"EMPTY=\n"+
		"ESCAPED=\"line\\nnext\\\"quote\\\\slash\"\n"+
		"BAD=\"unterminated\n")
	got := readDotEnv(filepath.Join(dir, ".env"))
	want := map[string]string{
		"DOUBLE":   "sk-abc # inside",
		"SINGLE":   "key # inside",
		"UNQUOTED": "key-value",
		"SPACED":   "spaced-key",
		"ESCAPED":  "line\nnext\"quote\\slash",
	}
	if len(got) != len(want) {
		t.Fatalf("dotenv entries = %#v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("dotenv[%s] = %q, want %q", k, got[k], v)
		}
	}
}

func TestSourceRejectsInvalidQwenConfigs(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("MISSING_KEY_XYZ", "")
	cases := []struct {
		name     string
		settings string
		env      map[string]string
		state    core.State
		want     string
	}{
		{"bad json", `{"modelProviders":`, nil, core.StateDegraded, "无效"},
		{"unterminated block comment", `{"modelProviders":{}} /* unterminated`, nil, core.StateDegraded, "无效"},
		{"no model providers", `{"env":{}}`, nil, core.StateNeedsLogin, "modelProviders"},
		{"empty group", `{"modelProviders":{"openai":[]}}`, nil, core.StateDegraded, "没有配置模型"},
		{"missing model id", `{"modelProviders":{"openai":[{"baseUrl":"https://o.example/v1"}]}}`, nil, core.StateDegraded, "缺少 id"},
		{"unsupported type", `{"modelProviders":{"gemini":[{"id":"g"}]}}`, nil, core.StateDegraded, "暂不支持"},
		{"unsupported oauth", `{"modelProviders":{"qwen-oauth":[{"id":"q"}]}}`, nil, core.StateDegraded, "暂不支持"},
		{"bad wire api", `{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai":[{"id":"m","wireApi":"grpc","baseUrl":"https://o.example/v1"}]}}`, nil, core.StateDegraded, "wireApi"},
		{"fixed protocol mismatched wire", `{"env":{"ANTHROPIC_API_KEY":"k"},"modelProviders":{"anthropic":[{"id":"m","wireApi":"responses"}]}}`, nil, core.StateDegraded, "wireApi"},
		{"missing custom base url", `{"env":{"OPENAI_API_KEY":"k"},"providerProtocol":{"idealab":"openai"},"modelProviders":{"idealab":[{"id":"m"}]}}`, nil, core.StateDegraded, "baseUrl"},
		{"bad base url", `{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai":[{"id":"m","baseUrl":"not-url"}]}}`, nil, core.StateDegraded, "baseUrl"},
		{"missing credential", `{"modelProviders":{"openai":[{"id":"m","envKey":"MISSING_KEY_XYZ","baseUrl":"https://o.example/v1"}]}}`, nil, core.StateNeedsLogin, "MISSING_KEY_XYZ"},
		{"negative context", `{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai":[{"id":"m","baseUrl":"https://o.example/v1","generationConfig":{"contextWindowSize":-1}}]}}`, nil, core.StateDegraded, "contextWindowSize"},
		{"duplicate model", `{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai":[{"id":"m","baseUrl":"https://o.example/v1"},{"id":"m","baseUrl":"https://o.example/v1"}]}}`, nil, core.StateDegraded, "冲突"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeQwenFile(t, dir, "settings.json", tc.settings)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := (&source{configDir: dir}).Load(context.Background())
			var le *localagent.LoadError
			if !errors.As(err, &le) || le.State != tc.state || !strings.Contains(le.Message, tc.want) {
				t.Fatalf("error = %#v, want state=%s containing %q", err, tc.state, tc.want)
			}
		})
	}

	missingDir := filepath.Join(t.TempDir(), "absent")
	_, err := (&source{configDir: missingDir}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin || !strings.Contains(le.Message, "settings.json") {
		t.Fatalf("missing settings error = %#v", err)
	}
}

func TestSourceConfigDirPrecedenceAndConfigurable(t *testing.T) {
	overrideDir := t.TempDir()
	writeQwenFile(t, overrideDir, "settings.json", `{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai":[{"id":"override-model","baseUrl":"https://o.example/v1"}]}}`)
	envDir := t.TempDir()
	writeQwenFile(t, envDir, "settings.json", `{"env":{"OPENAI_API_KEY":"k"},"modelProviders":{"openai":[{"id":"env-model","baseUrl":"https://o.example/v1"}]}}`)
	t.Setenv("QWEN_HOME", envDir)
	if snap, err := (&source{}).Load(context.Background()); err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "env-model" {
		t.Fatalf("QWEN_HOME snapshot = %#v err=%v", snap.Models, err)
	}
	src := &source{}
	if err := src.SetConfig(context.Background(), []byte(`{"configDir":"`+filepath.ToSlash(overrideDir)+`"}`)); err != nil {
		t.Fatal(err)
	}
	if snap, err := src.Load(context.Background()); err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "override-model" {
		t.Fatalf("configDir override snapshot = %#v err=%v", snap.Models, err)
	}
	if got := string(src.GetConfig()); !strings.Contains(got, "configDir") || strings.Contains(got, "OPENAI_API_KEY") {
		t.Fatalf("GetConfig = %s", got)
	}
	if fields := src.ConfigFields(); len(fields) != 1 || fields[0].Name != "configDir" {
		t.Fatalf("ConfigFields = %#v", fields)
	}
}
