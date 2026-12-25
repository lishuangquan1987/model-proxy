package dsh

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

type dshRoundTripFunc func(*http.Request) (*http.Response, error)

func (f dshRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func dshDiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestDSHProviderWarmsFromFilesWithoutHTTP(t *testing.T) {
	home := writeDSHConfig(t, dshSuccessConfig)
	writeDSHCredentials(t, home, "refs:\n  YOFC_API_KEY: ref-token\n")
	t.Setenv("YOFC_API_KEY", "")
	var network int32
	deps := providers.Deps{
		Logger: dshDiscardLogger(),
		HTTPClient: &http.Client{Transport: dshRoundTripFunc(func(*http.Request) (*http.Response, error) {
			atomic.AddInt32(&network, 1)
			return nil, errors.New("unexpected network")
		})},
	}
	provider, err := New(deps, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if provider.Meta().ID != "dsh" || provider.Meta().Name != "DeepSeek Harness" {
		t.Fatalf("meta = %#v", provider.Meta())
	}
	warm, ok := provider.(interface{ Warm(context.Context) error })
	if !ok {
		t.Fatal("DSH provider does not support Warm")
	}
	if err := warm.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := provider.Status(context.Background())
	if st.State != core.StateReady || st.Account != "yofc" {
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

func TestDSHProviderNewConfigPathOverride(t *testing.T) {
	home := writeDSHConfig(t, dshSuccessConfig)
	writeDSHCredentials(t, home, "refs:\n  YOFC_API_KEY: ref-token\n")
	t.Setenv("DSH_HOME", "")
	t.Setenv("DSH_PROFILE", "")
	raw, _ := json.Marshal(map[string]string{"home": home, "profile": "desktop"})
	provider, err := New(providers.Deps{Logger: dshDiscardLogger(), HTTPClient: http.DefaultClient}, raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok := provider.(core.Configurable)
	if !ok {
		t.Fatal("DSH provider is not configurable")
	}
	fields := cfg.ConfigFields()
	if len(fields) != 2 || fields[0].Name != "home" || fields[1].Name != "profile" {
		t.Fatalf("fields = %#v", fields)
	}
	next, _ := json.Marshal(map[string]string{"home": home, "profile": "desktop"})
	if err := cfg.SetConfig(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	if st := provider.Status(context.Background()); st.State != core.StateReady {
		t.Fatalf("status after SetConfig = %#v", st)
	}
}

func TestDSHProviderNewRejectsMalformedConfig(t *testing.T) {
	if _, err := New(providers.Deps{Logger: dshDiscardLogger()}, json.RawMessage(`not-json`)); err == nil {
		t.Fatal("malformed provider config accepted")
	}
}
