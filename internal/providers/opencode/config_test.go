package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

// isolateEnv keeps candidate fallbacks (default home, XDG, LOCALAPPDATA, OPENCODE_CONFIG)
// from observing the developer machine.
func isolateEnv(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "local"))
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("OPENCODE_CONFIG", "")
}

func writeOpencodeFile(t *testing.T, dir, name, content string) string {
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

func TestSourceLoadsJSONCThreeProtocolsAndPrefixedModels(t *testing.T) {
	isolateEnv(t)
	t.Setenv("CHAT_KEY", "chat-env-secret")
	dir := t.TempDir()
	writeOpencodeFile(t, dir, "opencode.jsonc", `{
  // provider entries written by OpenCode
  "provider": {
    "chat": {
      "npm": "@ai-sdk/openai-compatible", "name": "Chat Gateway",
      "options": {"baseURL": "https://chat.example/v1", "apiKey": "{env:CHAT_KEY}"},
      "models": {
        "m-two": {"limit": {"context": 1000}},
        "m-chat": {"name": "Chat Model", "limit": {"context": 128000, "output": 8192}},
      },
    },
    "resp": {
      "npm": "@ai-sdk/openai",
      "options": {"baseURL": "https://resp.example/v1", "apiKey": "literal-responses-secret"},
      "models": {"m-resp": {}},
    },
    "anth": {
      "npm": "@ai-sdk/anthropic",
      "options": {"baseURL": "https://anth.example/v1", "apiKey": "literal-anthropic-secret"},
      "models": {"m-anth": {"name": "Anth"}},
    },
  },
}`)
	snap, err := (&source{configDir: dir}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 4 {
		t.Fatalf("models = %#v", snap.Models)
	}
	wantIDs := []string{"anth-m-anth", "chat-m-chat", "chat-m-two", "resp-m-resp"}
	wantNames := []string{"anth-Anth", "chat-Chat Model", "chat-m-two", "resp-m-resp"}
	for i, m := range snap.Models {
		if m.ID != wantIDs[i] || m.Name != wantNames[i] || !m.Capabilities.Tools || m.Capabilities.Images || m.Capabilities.Reasoning {
			t.Fatalf("model[%d] = %#v", i, m)
		}
	}
	if snap.Models[1].ContextWindow != 128000 || snap.Models[1].MaxOutput != 8192 {
		t.Fatalf("chat context/output = %d/%d", snap.Models[1].ContextWindow, snap.Models[1].MaxOutput)
	}
	if snap.Models[2].ContextWindow != 1000 || snap.Models[2].MaxOutput != 0 {
		t.Fatalf("chat second context/output = %d/%d", snap.Models[2].ContextWindow, snap.Models[2].MaxOutput)
	}
	if snap.Endpoint != (localagent.Endpoint{}) {
		t.Fatalf("opencode uses Routes; Endpoint = %#v", snap.Endpoint)
	}
	if len(snap.Routes) != 4 {
		t.Fatalf("routes = %#v", snap.Routes)
	}
	cases := []struct {
		exposed  string
		upstream string
		protocol localagent.Protocol
		baseURL  string
		apiKey   string
		auth     localagent.AuthMode
	}{
		{"anth-m-anth", "m-anth", localagent.ProtocolAnthropic, "https://anth.example/v1", "literal-anthropic-secret", localagent.AuthXAPIKey},
		{"chat-m-chat", "m-chat", localagent.ProtocolOpenAIChat, "https://chat.example/v1", "chat-env-secret", localagent.AuthBearer},
		{"chat-m-two", "m-two", localagent.ProtocolOpenAIChat, "https://chat.example/v1", "chat-env-secret", localagent.AuthBearer},
		{"resp-m-resp", "m-resp", localagent.ProtocolResponses, "https://resp.example/v1", "literal-responses-secret", localagent.AuthBearer},
	}
	for _, tc := range cases {
		r := snap.Routes[tc.exposed]
		if r.UpstreamModel != tc.upstream || r.Endpoint.Protocol != tc.protocol || r.Endpoint.BaseURL != tc.baseURL || r.Endpoint.APIKey != tc.apiKey || r.Endpoint.Auth != tc.auth {
			t.Fatalf("route %s = %#v", tc.exposed, r)
		}
	}
	if snap.Account != "anth, chat, resp" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		for _, secret := range []string{"chat-env-secret", "literal-responses-secret", "literal-anthropic-secret"} {
			if strings.Contains(d.Value, secret) {
				t.Fatalf("details leaked secret %q: %#v", secret, d)
			}
		}
	}
	for _, want := range []string{
		"OpenCode 配置=" + filepath.Join(dir, "opencode.jsonc"),
		"上游=https://anth.example, https://chat.example, https://resp.example",
		"上游协议=anthropic-messages, openai-completions, responses",
		"模型数=4",
	} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q: %s", want, details)
		}
	}
}

func TestSourceSingleProviderBareIDsAndAuthFileFallback(t *testing.T) {
	isolateEnv(t)
	t.Setenv("OPENCODE_TEST_MISSING_KEY", "")
	dir := t.TempDir()
	writeOpencodeFile(t, dir, "opencode.json", `{
  "provider": {
    "gateway": {
      "npm": "@ai-sdk/openai-compatible",
      "options": {"baseURL": "https://gw.example/v1", "apiKey": "{env:OPENCODE_TEST_MISSING_KEY}"},
      "models": {"z-model": {"name": "Z Model"}, "a-model": {}},
    },
  },
}`)
	authPath := writeOpencodeFile(t, dir, "auth.json", `{
  "gateway": {"type": "api", "key": "auth-file-secret"},
  "other": {"type": "oauth", "key": "oauth-secret-that-must-be-ignored"}
}`)
	snap, err := (&source{configDir: dir, authFile: authPath}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 || snap.Models[0].ID != "a-model" || snap.Models[0].Name != "a-model" || snap.Models[1].ID != "z-model" || snap.Models[1].Name != "Z Model" {
		t.Fatalf("models = %#v", snap.Models)
	}
	if len(snap.Routes) != 2 {
		t.Fatalf("routes = %#v", snap.Routes)
	}
	if r := snap.Routes["a-model"]; r.UpstreamModel != "a-model" || r.Endpoint.APIKey != "auth-file-secret" || r.Endpoint.Auth != localagent.AuthBearer || r.Endpoint.Protocol != localagent.ProtocolOpenAIChat || r.Endpoint.BaseURL != "https://gw.example/v1" {
		t.Fatalf("a-model route = %#v", r)
	}
	if snap.Account != "gateway" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		for _, secret := range []string{"auth-file-secret", "oauth-secret-that-must-be-ignored"} {
			if strings.Contains(d.Value, secret) {
				t.Fatalf("details leaked secret %q: %#v", secret, d)
			}
		}
	}
	for _, want := range []string{"OpenCode auth=" + authPath, "模型数=2"} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q: %s", want, details)
		}
	}
}

func TestSourceAuthFallbackIgnoresOAuthAndMissingKeyIsNeedsLogin(t *testing.T) {
	isolateEnv(t)
	dir := t.TempDir()
	authPath := writeOpencodeFile(t, dir, "auth.json", `{
  "gateway": {"type": "oauth", "key": "oauth-secret-value"}
}`)
	writeOpencodeFile(t, dir, "opencode.json", `{
  "provider": {"gateway": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://gw.example/v1"}, "models": {"m": {}}}},
}`)
	_, err := (&source{configDir: dir, authFile: authPath}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin || !strings.Contains(le.Message, "未配置 API Key") || !strings.Contains(le.Message, "gateway") {
		t.Fatalf("error = %#v", err)
	}
	if strings.Contains(err.Error(), "oauth-secret-value") {
		t.Fatalf("error leaked oauth token: %v", err)
	}

	// api-type entry with empty key also counts as unset
	writeOpencodeFile(t, dir, "auth.json", `{"gateway": {"type": "api", "key": "  "}}`)
	_, err = (&source{configDir: dir, authFile: authPath}).Load(context.Background())
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin {
		t.Fatalf("empty api key error = %#v", err)
	}

	// a corrupt auth file only matters when a key is actually needed
	writeOpencodeFile(t, dir, "auth.json", `{not json`)
	_, err = (&source{configDir: dir, authFile: authPath}).Load(context.Background())
	if !errors.As(err, &le) || le.State != core.StateDegraded || !strings.Contains(le.Message, "auth 文件无效") {
		t.Fatalf("corrupt auth error = %#v", err)
	}

	// explicit config key bypasses the corrupt auth file
	writeOpencodeFile(t, dir, "opencode.json", `{
  "provider": {"gateway": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://gw.example/v1", "apiKey": "config-key"}, "models": {"m": {}}}},
}`)
	if snap, err := (&source{configDir: dir, authFile: authPath}).Load(context.Background()); err != nil || snap.Routes["m"].Endpoint.APIKey != "config-key" {
		t.Fatalf("literal key with corrupt auth: %#v / %v", snap, err)
	}
}

func TestSourceResolveAPIKey(t *testing.T) {
	t.Setenv("OPENCODE_KEY_A", "key-a")
	t.Setenv("OPENCODE_KEY_EMPTY", "")
	cases := []struct {
		raw, want string
	}{
		{"", ""},
		{"   ", ""},
		{"literal-key", "literal-key"},
		{"  literal-key  ", "literal-key"},
		{"{env:OPENCODE_KEY_A}", "key-a"},
		{"{env:OPENCODE_KEY_EMPTY}", ""},
		{"{env:OPENCODE_KEY_MISSING}", ""},
		{"prefix-{env:OPENCODE_KEY_A}-suffix", "prefix-key-a-suffix"},
		{"{env:OPENCODE_KEY_A}{env:OPENCODE_KEY_A}", "key-akey-a"},
	}
	for _, tc := range cases {
		if got := resolveAPIKey(tc.raw); got != tc.want {
			t.Fatalf("resolveAPIKey(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestSourceRejectsInvalidOpenCodeConfigs(t *testing.T) {
	isolateEnv(t)
	cases := []struct {
		name     string
		settings string
		state    core.State
		want     string
	}{
		{"bad json", `{"provider":`, core.StateDegraded, "无效"},
		{"unterminated block comment", `{"provider": {}} /* unterminated`, core.StateDegraded, "无效"},
		{"no providers", `{"$schema":"https://opencode.ai/config.json"}`, core.StateNeedsLogin, "尚未配置"},
		{"empty providers", `{"provider":{}}`, core.StateNeedsLogin, "尚未配置"},
		{"provider without models", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://gw.example/v1","apiKey":"k"},"models":{}}}}`, core.StateNeedsLogin, "尚未配置"},
		{"missing npm", `{"provider":{"gw":{"options":{"baseURL":"https://gw.example/v1","apiKey":"k"},"models":{"m":{}}}}}`, core.StateDegraded, "暂不支持 provider gw"},
		{"unknown npm", `{"provider":{"gw":{"npm":"@ai-sdk/google","options":{"baseURL":"https://gw.example/v1","apiKey":"k"},"models":{"m":{}}}}}`, core.StateDegraded, "暂不支持 provider gw"},
		{"missing base url", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"apiKey":"k"},"models":{"m":{}}}}}`, core.StateDegraded, "baseURL"},
		{"relative base url", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"/v1","apiKey":"k"},"models":{"m":{}}}}}`, core.StateDegraded, "baseURL"},
		{"userinfo base url", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://user:pass-secret@gw.example/v1","apiKey":"k"},"models":{"m":{}}}}}`, core.StateDegraded, "baseURL"},
		{"missing key", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://gw.example/v1"},"models":{"m":{}}}}}`, core.StateNeedsLogin, "未配置 API Key"},
		{"negative context", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://gw.example/v1","apiKey":"k"},"models":{"m":{"limit":{"context":-1}}}}}}`, core.StateDegraded, "limit"},
		{"negative output", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://gw.example/v1","apiKey":"k"},"models":{"m":{"limit":{"output":-1}}}}}}`, core.StateDegraded, "limit"},
		{"whitespace model id", `{"provider":{"gw":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://gw.example/v1","apiKey":"k"},"models":{"   ":{}}}}}`, core.StateDegraded, "缺少 id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeOpencodeFile(t, dir, "opencode.json", tc.settings)
			_, err := (&source{configDir: dir}).Load(context.Background())
			var le *localagent.LoadError
			if !errors.As(err, &le) || le.State != tc.state || !strings.Contains(le.Message, tc.want) {
				t.Fatalf("error = %#v, want state=%s containing %q", err, tc.state, tc.want)
			}
			if strings.Contains(err.Error(), "pass-secret") {
				t.Fatalf("error leaked URL password: %v", err)
			}
		})
	}

	missingDir := filepath.Join(t.TempDir(), "absent")
	_, err := (&source{configDir: missingDir}).Load(context.Background())
	var le *localagent.LoadError
	if !errors.As(err, &le) || le.State != core.StateNeedsLogin || !strings.Contains(le.Message, "未找到 OpenCode") {
		t.Fatalf("missing config error = %#v", err)
	}
}

func TestSourceConfigPathPrecedenceAndConfigFields(t *testing.T) {
	isolateEnv(t)
	dir := t.TempDir()
	jsoncPath := writeOpencodeFile(t, dir, "opencode.jsonc", `{
  "provider": {"gw": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://gw.example/v1", "apiKey": "k"}, "models": {"from-jsonc": {}}}},
}`)
	writeOpencodeFile(t, dir, "opencode.json", `{
  "provider": {"gw": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://gw.example/v1", "apiKey": "k"}, "models": {"from-json": {}}}},
}`)
	if snap, err := (&source{configDir: dir}).Load(context.Background()); err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "from-jsonc" {
		t.Fatalf("jsonc preference = %#v err=%v", snap.Models, err)
	}
	if err := os.Remove(jsoncPath); err != nil {
		t.Fatal(err)
	}
	if snap, err := (&source{configDir: dir}).Load(context.Background()); err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "from-json" {
		t.Fatalf("json fallback = %#v err=%v", snap.Models, err)
	}

	envPath := writeOpencodeFile(t, t.TempDir(), "env-opencode.json", `{
  "provider": {"gw": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://gw.example/v1", "apiKey": "k"}, "models": {"from-env": {}}}},
}`)
	t.Setenv("OPENCODE_CONFIG", envPath)
	if snap, err := (&source{configDir: dir}).Load(context.Background()); err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "from-env" {
		t.Fatalf("OPENCODE_CONFIG override = %#v err=%v", snap.Models, err)
	}

	explicitPath := writeOpencodeFile(t, t.TempDir(), "explicit.json", `{
  "provider": {"gw": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://gw.example/v1", "apiKey": "k"}, "models": {"from-path": {}}}},
}`)
	src := &source{}
	if err := src.SetConfig(context.Background(), []byte(`{"configPath":"`+filepath.ToSlash(explicitPath)+`","configDir":"`+filepath.ToSlash(dir)+`","authFile":"A"}`)); err != nil {
		t.Fatal(err)
	}
	snap, err := src.Load(context.Background())
	if err != nil || len(snap.Models) != 1 || snap.Models[0].ID != "from-path" {
		t.Fatalf("configPath override = %#v err=%v", snap.Models, err)
	}
	raw := string(src.GetConfig())
	for _, want := range []string{`"configPath"`, `"configDir"`, `"authFile":"A"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("GetConfig missing %s: %s", want, raw)
		}
	}
	if strings.Contains(raw, `"apiKey"`) {
		t.Fatalf("GetConfig includes secret field: %s", raw)
	}
	fields := src.ConfigFields()
	if len(fields) != 3 || fields[0].Name != "configPath" || fields[1].Name != "configDir" || fields[2].Name != "authFile" {
		t.Fatalf("ConfigFields = %#v", fields)
	}
}

func TestSourceAuthFileCandidates(t *testing.T) {
	isolateEnv(t)
	home := os.Getenv("USERPROFILE")
	dir := t.TempDir()
	writeOpencodeFile(t, dir, "opencode.json", `{
  "provider": {"gw": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "https://gw.example/v1"}, "models": {"m": {}}}},
}`)
	xdgRoot := filepath.Join(t.TempDir(), "xdg")
	xdgDir := filepath.Join(xdgRoot, "opencode")
	writeOpencodeFile(t, xdgDir, "auth.json", `{"gw":{"type":"api","key":"xdg-key"}}`)
	t.Setenv("XDG_DATA_HOME", xdgRoot)
	if snap, err := (&source{configDir: dir}).Load(context.Background()); err != nil || snap.Routes["m"].Endpoint.APIKey != "xdg-key" {
		t.Fatalf("XDG auth = %#v err=%v", snap, err)
	}

	t.Setenv("XDG_DATA_HOME", "")
	homeAuth := filepath.Join(home, ".local", "share", "opencode")
	writeOpencodeFile(t, homeAuth, "auth.json", `{"gw":{"type":"api","key":"home-key"}}`)
	if snap, err := (&source{configDir: dir}).Load(context.Background()); err != nil || snap.Routes["m"].Endpoint.APIKey != "home-key" {
		t.Fatalf("home auth = %#v err=%v", snap, err)
	}

	if runtime.GOOS == "windows" {
		if err := os.Remove(filepath.Join(homeAuth, "auth.json")); err != nil {
			t.Fatal(err)
		}
		localDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "opencode")
		writeOpencodeFile(t, localDir, "auth.json", `{"gw":{"type":"api","key":"local-key"}}`)
		if snap, err := (&source{configDir: dir}).Load(context.Background()); err != nil || snap.Routes["m"].Endpoint.APIKey != "local-key" {
			t.Fatalf("LOCALAPPDATA auth = %#v err=%v", snap, err)
		}
	}
}
