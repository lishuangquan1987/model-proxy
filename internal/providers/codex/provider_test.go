package codex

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

type codexRoundTripFunc func(*http.Request) (*http.Response, error)

func (f codexRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func codexDiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestCodexProviderWarmsFromFilesWithoutHTTP(t *testing.T) {
	writeCodexFixture(t, codexConfigText, codexCatalog)
	var network int32
	deps := providers.Deps{
		Logger: codexDiscardLogger(),
		HTTPClient: &http.Client{Transport: codexRoundTripFunc(func(*http.Request) (*http.Response, error) {
			atomic.AddInt32(&network, 1)
			return nil, errors.New("unexpected network")
		})},
	}
	provider, err := New(deps, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if provider.Meta().ID != "codex" || provider.Meta().Name != "Codex" {
		t.Fatalf("meta = %#v", provider.Meta())
	}
	warm, ok := provider.(interface{ Warm(context.Context) error })
	if !ok {
		t.Fatal("Codex provider does not support Warm")
	}
	if err := warm.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := provider.Status(context.Background())
	if st.State != core.StateReady || st.Account != "deepseek" {
		t.Fatalf("status = %#v", st)
	}
	cat, err := provider.Models(context.Background())
	if err != nil || len(cat.Models) != 2 {
		t.Fatalf("catalog = %#v, err=%v", cat, err)
	}
	if got := atomic.LoadInt32(&network); got != 0 {
		t.Fatalf("Warm or Models made %d HTTP requests", got)
	}
}

func TestCodexProviderHomeOverrideAndBadConfig(t *testing.T) {
	home := writeCodexFixture(t, codexConfigText, codexCatalog)
	t.Setenv("CODEX_HOME", "")
	raw, _ := json.Marshal(map[string]string{"home": home})
	provider, err := New(providers.Deps{Logger: codexDiscardLogger()}, raw)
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
	if _, err := New(providers.Deps{Logger: codexDiscardLogger()}, json.RawMessage(`not-json`)); err == nil {
		t.Fatal("malformed provider config accepted")
	}
}
