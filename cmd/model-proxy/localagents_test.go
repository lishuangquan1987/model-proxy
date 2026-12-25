package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func writeMainTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSetupRuntimeExposesLocalAgentModelLists(t *testing.T) {
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.json"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")

	dshHome := t.TempDir()
	writeMainTestFile(t, filepath.Join(dshHome, "profiles", "desktop", "cordis.patch.yml"), `
- name: "@deepseek-ai/dsh-llm-pi-ai"
  config:
    providers:
      fixture:
        apiKeyEnv: FIXTURE_KEY
        api: openai-completions
        baseURL: https://dsh.example
        models:
          - id: dsh-test-model
`)
	writeMainTestFile(t, filepath.Join(dshHome, ".credentials.yaml"), "refs:\n  FIXTURE_KEY: synthetic-dsh-token\n")
	t.Setenv("DSH_HOME", dshHome)
	t.Setenv("DSH_PROFILE", "")

	claudeDir := t.TempDir()
	claudeSettings, _ := json.Marshal(map[string]any{"env": map[string]string{
		"ANTHROPIC_BASE_URL":   "https://claude.example",
		"ANTHROPIC_AUTH_TOKEN": "synthetic-claude-token",
		"ANTHROPIC_MODEL":      "claude-test-model",
	}})
	writeMainTestFile(t, filepath.Join(claudeDir, "settings.json"), string(claudeSettings))
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)

	codexHome := t.TempDir()
	writeMainTestFile(t, filepath.Join(codexHome, "config.toml"), `
model = "codex-test-model"
model_provider = "fixture"

[model_providers.fixture]
base_url = "https://codex.example"
wire_api = "responses"
experimental_bearer_token = "synthetic-codex-token"
`)
	writeMainTestFile(t, filepath.Join(codexHome, "models.json"),
		`{"models":[{"slug":"codex-test-model","display_name":"Codex Test","visibility":"list"}]}`)
	t.Setenv("CODEX_HOME", codexHome)

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: t.TempDir(), host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	for _, id := range []string{"dsh", "claude-code", "codex"} {
		waitMainTestStatus(t, rt, id, core.StateReady, id)
	}
	for path, model := range map[string]string{
		"/dsh/v1/models":         "dsh-test-model",
		"/claude-code/v1/models": "claude-test-model",
		"/codex/v1/models":       "codex-test-model",
	} {
		request := httptest.NewRequest(http.MethodGet, "http://"+rt.addr+path, nil)
		recorder := httptest.NewRecorder()
		rt.srv.Handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), model) {
			t.Fatalf("%s = %d %s", path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestSetupRuntimeLocalAgentsMissingConfig(t *testing.T) {
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(t.TempDir(), "missing-workbuddy.json"))
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")
	t.Setenv("DSH_HOME", filepath.Join(t.TempDir(), "missing-dsh"))
	t.Setenv("DSH_PROFILE", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "missing-claude"))
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "missing-codex"))

	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	if err := portListener.Close(); err != nil {
		t.Fatal(err)
	}
	rt, err := setupRuntime(cliOptions{dataDir: t.TempDir(), host: "127.0.0.1", port: port, headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rt.warmCancel()
		rt.warmWG.Wait()
		_ = rt.ln.Close()
		closeProviders(rt.prov)
	}()

	for _, id := range []string{"dsh", "claude-code", "codex"} {
		deadline := time.Now().Add(2 * time.Second)
		for {
			st, err := rt.svc.Status(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if st.State == core.StateNeedsLogin {
				if st.Message == "" {
					t.Fatalf("%s needs_login without a message", id)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s missing config status = %#v", id, st)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}
