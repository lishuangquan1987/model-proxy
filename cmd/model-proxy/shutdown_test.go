package main

import (
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
)

type shutdownTestProvider struct {
	closed           atomic.Bool
	done             *atomic.Bool
	closedBeforeDone atomic.Bool
}

func (p *shutdownTestProvider) Meta() core.Meta { return core.Meta{ID: "p", Name: "P"} }
func (p *shutdownTestProvider) Status(context.Context) core.Status {
	return core.Status{}
}
func (p *shutdownTestProvider) Models(context.Context) (core.Catalog, error) {
	return core.Catalog{}, nil
}
func (p *shutdownTestProvider) Chat(context.Context, core.ChatRequest, core.EventSink) error {
	return nil
}
func (p *shutdownTestProvider) Close() error {
	if p.done != nil && !p.done.Load() {
		p.closedBeforeDone.Store(true)
	}
	p.closed.Store(true)
	return nil
}

func TestShutdownForcesTimedOutRequestClosedBeforeProvidersClose(t *testing.T) {
	cfg, err := gateway.LoadConfig(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *gateway.Config) error {
		c.Server.ShutdownGraceMs = 40
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	handlerDone := &atomic.Bool{}
	handlerStarted := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(handlerStarted)
		<-r.Context().Done()
		handlerDone.Store(true)
	})

	active := &activeRequests{}
	srv := &http.Server{Handler: active.wrap(handler), ReadHeaderTimeout: time.Second}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	provider := &shutdownTestProvider{done: handlerDone}
	_, warmCancel := context.WithCancel(context.Background())
	defer warmCancel()
	var warmWG sync.WaitGroup
	rt := &appRuntime{
		cfg: cfg, prov: map[string]core.Provider{"p": provider}, srv: srv, ln: ln,
		addr: ln.Addr().String(), warmCancel: warmCancel, warmWG: &warmWG, active: active,
	}
	errCh := rt.start(true, nil)

	client := &http.Client{Timeout: 3 * time.Second}
	requestDone := make(chan struct{})
	go func() {
		resp, err := client.Get("http://" + ln.Addr().String() + "/block")
		if err == nil {
			_ = resp.Body.Close()
		}
		close(requestDone)
	}()
	select {
	case <-handlerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}

	started := time.Now()
	shutdownErr := rt.shutdown(errCh)
	elapsed := time.Since(started)
	if shutdownErr != nil {
		t.Fatalf("shutdown returned error after grace expiry: %v", shutdownErr)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("forced shutdown took %s", elapsed)
	}
	if !handlerDone.Load() {
		t.Fatal("shutdown returned before the in-flight handler exited")
	}
	if !provider.closed.Load() || provider.closedBeforeDone.Load() {
		t.Fatalf("provider close order wrong: closed=%v closedBeforeHandlerDone=%v", provider.closed.Load(), provider.closedBeforeDone.Load())
	}
	select {
	case <-requestDone:
	case <-time.After(2 * time.Second):
		t.Fatal("forced shutdown left the client request hanging")
	}
}

func TestCloseProvidersIfSafeSkipsWhileHandlersOrWarmWorkersRemain(t *testing.T) {
	for _, tc := range []struct {
		name         string
		handlersDone bool
		warmDone     bool
		wantClosed   bool
	}{
		{"handler still running", false, true, false},
		{"warm worker still running", true, false, false},
		{"both still running", false, false, false},
		{"all stopped", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &shutdownTestProvider{}
			rt := &appRuntime{prov: map[string]core.Provider{"p": p}}
			rt.closeProvidersIfSafe(tc.handlersDone, tc.warmDone)
			if got := p.closed.Load(); got != tc.wantClosed {
				t.Fatalf("closed = %v, want %v", got, tc.wantClosed)
			}
		})
	}
}
