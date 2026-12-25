package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

type claudeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f claudeRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func claudeDiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestClaudeCodeProviderWarmsFromSettingsWithoutHTTP(t *testing.T) {
	writeClaudeSettings(t, claudeSettings)
	var network int32
	deps := providers.Deps{
		Logger: claudeDiscardLogger(),
		HTTPClient: &http.Client{Transport: claudeRoundTripFunc(func(*http.Request) (*http.Response, error) {
			atomic.AddInt32(&network, 1)
			return nil, errors.New("unexpected network")
		})},
	}
	provider, err := New(deps, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if provider.Meta().ID != "claude-code" || provider.Meta().Name != "Claude Code" {
		t.Fatalf("meta = %#v", provider.Meta())
	}
	warm, ok := provider.(interface{ Warm(context.Context) error })
	if !ok {
		t.Fatal("Claude Code provider does not support Warm")
	}
	if err := warm.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := provider.Status(context.Background())
	if st.State != core.StateReady || st.Account != "https://claude.example" {
		t.Fatalf("status = %#v", st)
	}
	cat, err := provider.Models(context.Background())
	if err != nil || len(cat.Models) != 3 {
		t.Fatalf("catalog = %#v, err=%v", cat, err)
	}
	if got := atomic.LoadInt32(&network); got != 0 {
		t.Fatalf("Warm or Models made %d HTTP requests", got)
	}
}

func TestClaudeCodeProviderConfigDirOverrideAndBadConfig(t *testing.T) {
	dir := writeClaudeSettings(t, claudeSettings)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	raw, _ := json.Marshal(map[string]string{"configDir": dir})
	provider, err := New(providers.Deps{Logger: claudeDiscardLogger()}, raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := provider.(core.Configurable)
	if err := cfg.SetConfig(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if st := provider.Status(context.Background()); st.State != core.StateReady {
		t.Fatalf("status = %#v", st)
	}
	if _, err := New(providers.Deps{Logger: claudeDiscardLogger()}, json.RawMessage(`not-json`)); err == nil {
		t.Fatal("malformed provider config accepted")
	}
}
