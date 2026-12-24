package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers"
)

func wbTask7DiscardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func wbTask7Details(details []core.Detail) map[string]string {
	out := make(map[string]string, len(details))
	for _, d := range details {
		out[d.Label] = d.Value
	}
	return out
}

func TestTask7MaskUID(t *testing.T) {
	cases := map[string]string{
		"":                  "",
		"a":                 "****",
		"abcd":              "****",
		"short":             "s****t",
		"uid-test-123456":   "uid****456",
		"another-long-user": "ano****ser",
	}
	for uid, want := range cases {
		if got := maskUID(uid); got != want {
			t.Errorf("maskUID(%q) = %q, want %q", uid, got, want)
		}
	}
}

func TestTask7ProviderNewConfigWarnsUnknownAndDoesNotOverrideEnv(t *testing.T) {
	isolateAuthEnv(t)
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "host-env-electron")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	dir := t.TempDir()
	raw := json.RawMessage(`{"enabled":true,"port":6200,"apiKey":"config-key","candidate":"cn","authFile":"configured-auth.info","electronBin":"configured-electron","appVersion":"9.1.2","cliVersion":"3.4.5","futureThing":123,"anotherUnknown":true}`)
	v, err := New(providers.Deps{Logger: logger, DataDir: dir}, raw)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := v.(*Provider)
	if !ok {
		t.Fatalf("New returned %T", v)
	}
	if p.authFile != "configured-auth.info" || p.electronBin != "configured-electron" || p.appVersion != "9.1.2" || p.cliVersion != "3.4.5" {
		t.Fatalf("provider config fields: %+v", p)
	}
	if p.client == nil || p.catalog == nil || p.catalog.client == nil || p.catalog.cacheDir != dir {
		t.Fatalf("client/catalog defaults not wired: %+v %+v", p.client, p.catalog)
	}
	if got := os.Getenv("WORKBUDDY_ELECTRON_BIN"); got != "host-env-electron" {
		t.Fatalf("New overrode WORKBUDDY_ELECTRON_BIN with %q", got)
	}
	p.auth.mu.Lock()
	authFile, electronBin, generation, locator := p.auth.authFile, p.auth.electronBin, p.auth.generation, p.auth.locator
	p.auth.mu.Unlock()
	if authFile != "configured-auth.info" || electronBin != "configured-electron" || generation == 0 {
		t.Fatalf("AuthStore config not applied via setConfig: file=%q bin=%q generation=%d", authFile, electronBin, generation)
	}
	if locator == nil {
		t.Fatal("AuthStore locator missing")
	}
	locator.mu.Lock()
	explicit := locator.explicitPath
	locator.mu.Unlock()
	if explicit != "configured-electron" {
		t.Fatalf("locator explicit path = %q", explicit)
	}
	logText := logs.String()
	for _, field := range []string{"futureThing", "anotherUnknown"} {
		if !strings.Contains(logText, field) {
			t.Errorf("unknown field %q was not warned: %s", field, logText)
		}
	}
	for _, field := range []string{"enabled", "port", "apiKey", "candidate", "authFile", "electronBin", "appVersion", "cliVersion"} {
		if strings.Contains(logText, "field="+field) {
			t.Errorf("known field %q was warned as unknown: %s", field, logText)
		}
	}
	if !strings.Contains(logText, "unknown WorkBuddy config field ignored") {
		t.Fatalf("unknown warning text missing: %s", logText)
	}
	if got := p.Meta(); got.ID != "workbuddy" || got.Name != "WorkBuddy" || got.Description == "" {
		t.Fatalf("Meta = %+v", got)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	for _, bad := range []json.RawMessage{json.RawMessage(`{bad`), json.RawMessage(`[]`), json.RawMessage(`{"authFile":123}`)} {
		if _, err := New(providers.Deps{Logger: logger}, bad); err == nil {
			t.Errorf("New(%s) expected error", bad)
		}
	}
	v2, err := New(providers.Deps{Logger: logger}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p2 := v2.(*Provider)
	if p2.authFile != "" || p2.electronBin != "" || p2.appVersion != "" || p2.cliVersion != "" {
		t.Fatalf("nil raw defaults: %+v", p2)
	}
	if p2.client == nil || p2.auth == nil || p2.catalog == nil || p2.catalog.client == nil || p2.auth.client == nil {
		t.Fatal("nil deps must still have non-nil clients/stores")
	}
	if p2.catalog.cacheDir != "" || p2.auth.cacheDir != "" {
		t.Fatal("empty DataDir must not invent a cache path")
	}
	if got := os.Getenv("WORKBUDDY_ELECTRON_BIN"); got != "host-env-electron" {
		t.Fatalf("New(nil) overrode env with %q", got)
	}
	if st := p2.Status(context.Background()); st.State != core.StateNeedsLogin {
		t.Fatalf("unloaded provider status = %+v", st)
	}
}

func TestTask7ProviderStatusMemoryOnly(t *testing.T) {
	maskUIDValue := "uid-test-123456"
	caches := []struct {
		name        string
		cache       *Auth
		lastErr     string
		wantState   core.State
		wantAccount string
		wantMessage string
		wantDetails int
	}{
		{name: "no cache", cache: nil, lastErr: "no cached credentials", wantState: core.StateNeedsLogin, wantMessage: "no cached credentials", wantDetails: 2},
		{name: "unexpired ready", cache: &Auth{AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), UID: maskUIDValue, Encrypted: true}, wantState: core.StateReady, wantAccount: "uid****456", wantDetails: 3},
		{name: "unexpired ready keeps last error message", cache: &Auth{AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), UID: maskUIDValue}, lastErr: "temporary upstream error", wantState: core.StateReady, wantAccount: "uid****456", wantMessage: "temporary upstream error", wantDetails: 3},
		{name: "expired without refresh needs login", cache: &Auth{AccessToken: "access", ExpiresAt: time.Now().Add(-time.Minute).UnixMilli(), UID: maskUIDValue}, wantState: core.StateNeedsLogin, wantDetails: 3},
		{name: "expired with refresh remains usable", cache: &Auth{AccessToken: "access", RefreshToken: "refresh", ExpiresAt: time.Now().Add(-time.Minute).UnixMilli(), UID: maskUIDValue}, wantState: core.StateReady, wantAccount: "uid****456", wantDetails: 3},
		{name: "near expiry with refresh", cache: &Auth{AccessToken: "access", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Minute).UnixMilli(), UID: maskUIDValue}, wantState: core.StateReady, wantAccount: "uid****456", wantDetails: 3},
		{name: "missing access with refresh", cache: &Auth{RefreshToken: "refresh", UID: maskUIDValue}, wantState: core.StateReady, wantAccount: "uid****456", wantDetails: 3},
		{name: "empty cache needs login", cache: &Auth{UID: maskUIDValue}, wantState: core.StateNeedsLogin, wantDetails: 3},
	}
	for _, tc := range caches {
		t.Run(tc.name, func(t *testing.T) {
			isolateAuthEnv(t)
			var networkCalls atomic.Int32
			auth := &AuthStore{
				cache: tc.cache,
				locator: &ElectronLocator{
					locate: func(context.Context) (string, error) {
						t.Error("Status must not locate Electron")
						return "", errors.New("unexpected Electron locate")
					},
					run: func(context.Context, string) ([]byte, error) {
						t.Error("Status must not run Electron")
						return nil, errors.New("unexpected Electron run")
					},
				},
			}
			p := &Provider{
				auth: auth, authFile: "/synthetic/auth-info", electronBin: "/synthetic/electron",
				lastErr: tc.lastErr,
				client: &http.Client{Transport: wbTask7RoundTripFunc(func(*http.Request) (*http.Response, error) {
					networkCalls.Add(1)
					return nil, errors.New("unexpected network")
				})},
				logger: wbTask7DiscardLogger(),
			}
			st := p.Status(context.Background())
			if st.State != tc.wantState {
				t.Fatalf("state = %q want %q", st.State, tc.wantState)
			}
			if tc.wantAccount != "" && st.Account != tc.wantAccount {
				t.Fatalf("account = %q want %q", st.Account, tc.wantAccount)
			}
			if tc.wantState == core.StateNeedsLogin && st.Account != "" {
				t.Fatalf("needs_login must not expose account: %q", st.Account)
			}
			if tc.wantMessage != "" && st.Message != tc.wantMessage {
				t.Fatalf("message = %q want %q", st.Message, tc.wantMessage)
			}
			if tc.wantState == core.StateNeedsLogin && tc.wantMessage == "" && st.Message == "" {
				t.Fatal("needs_login should carry an explanatory message")
			}
			if len(st.Details) != tc.wantDetails {
				t.Fatalf("details count=%d want %d: %+v", len(st.Details), tc.wantDetails, st.Details)
			}
			details := wbTask7Details(st.Details)
			if details["凭据文件"] != "/synthetic/auth-info" || details["Electron"] != "/synthetic/electron" {
				t.Fatalf("path details: %+v", details)
			}
			if tc.cache != nil {
				wantFormat := "plaintext"
				if tc.cache.Encrypted {
					wantFormat = "encrypted"
				}
				if details["格式"] != wantFormat {
					t.Fatalf("format detail = %q want %q", details["格式"], wantFormat)
				}
			}
			if networkCalls.Load() != 0 {
				t.Fatal("Status made a network call")
			}
		})
	}
}

func TestTask7ProviderModelsAuthFailureFallsBackAndRecordsErr(t *testing.T) {
	isolateAuthEnv(t)
	var catalogCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalogCalls.Add(1)
		_, _ = w.Write(wbTask7LiveModelJSON("should-not-fetch"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	authPath := filepath.Join(dir, "missing-auth.info")
	raw, _ := json.Marshal(map[string]string{"authFile": authPath})
	v, err := New(providers.Deps{Logger: wbTask7DiscardLogger(), HTTPClient: srv.Client(), DataDir: dir}, raw)
	if err != nil {
		t.Fatal(err)
	}
	p := v.(*Provider)
	p.auth.baseURL = srv.URL
	p.catalog.baseURL = srv.URL
	cat, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cat.Source != core.SourceFallback || len(cat.Models) != 4 || catalogCalls.Load() != 0 {
		t.Fatalf("auth failure must fall back without network: %+v calls=%d", cat, catalogCalls.Load())
	}
	_, _, lastErr := p.statusSnapshot()
	if lastErr == "" || !strings.Contains(lastErr, "does not exist") {
		t.Fatalf("auth error was not recorded: %q", lastErr)
	}
	st := p.Status(context.Background())
	if st.State != core.StateNeedsLogin || st.Message != lastErr {
		t.Fatalf("status after auth failure: %+v", st)
	}
	if strings.Contains(lastErr, "synthetic-access") {
		t.Fatalf("lastErr leaked token: %q", lastErr)
	}

	if err := writeCatalogCache(dir, wbTask7LiveModelJSON("disk-cache-model")); err != nil {
		t.Fatal(err)
	}
	cat, err = p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cat.Source != core.SourceCache || len(cat.Models) != 1 || cat.Models[0].ID != "disk-cache-model" || catalogCalls.Load() != 0 {
		t.Fatalf("auth failure should use fresh disk cache: %+v calls=%d", cat, catalogCalls.Load())
	}
	_, _, lastErr = p.statusSnapshot()
	if lastErr == "" {
		t.Fatal("auth error must remain recorded after cache fallback")
	}
}

func TestTask7ProviderModelsLiveAndConfiguredVersions(t *testing.T) {
	isolateAuthEnv(t)
	headerCh := make(chan http.Header, 1)
	var catalogCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalogCalls.Add(1)
		headerCh <- r.Header.Clone()
		_, _ = w.Write(wbTask7LiveModelJSON("provider-live"))
	}))
	defer srv.Close()
	v, err := New(providers.Deps{Logger: wbTask7DiscardLogger(), HTTPClient: srv.Client(), DataDir: t.TempDir()},
		json.RawMessage(`{"appVersion":"2.3.4","cliVersion":"5.6.7"}`))
	if err != nil {
		t.Fatal(err)
	}
	p := v.(*Provider)
	p.catalog.baseURL = srv.URL
	p.auth.mu.Lock()
	p.auth.cache = wbTask7FreshAuth("models-access", "")
	p.auth.mu.Unlock()
	p.setLastErr("old error")
	cat, err := p.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cat.Source != core.SourceLive || len(cat.Models) != 1 || cat.Models[0].ID != "provider-live" {
		_, _, lastErr := p.statusSnapshot()
		p.auth.mu.Lock()
		cached := p.auth.cache
		cacheFromLoad := p.auth.cacheFromLoad
		authFile := p.auth.authFile
		p.auth.mu.Unlock()
		t.Fatalf("Models live: %+v calls=%d lastErr=%q cached=%+v cacheFromLoad=%v authFile=%q", cat, catalogCalls.Load(), lastErr, cached, cacheFromLoad, authFile)
	}
	if _, _, lastErr := p.statusSnapshot(); lastErr != "" {
		t.Fatalf("successful Models must clear lastErr: %q", lastErr)
	}
	headers := <-headerCh
	if got := headers.Get("Authorization"); got != "Bearer models-access" {
		t.Fatalf("catalog authorization = %q", got)
	}
	if got := headers.Get("User-Agent"); got != "CLI/5.6.7 CodeBuddy/5.6.7" {
		t.Fatalf("catalog configured CLI UA = %q", got)
	}
	if got := headers.Get("X-IDE-Version"); got != "2.3.4" {
		t.Fatalf("configured X-IDE-Version = %q", got)
	}
}

func TestTask7ProviderRefreshUsesNextAfterPersistErrorAndForceReloads(t *testing.T) {
	isolateAuthEnv(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var refreshCalls, catalogCalls atomic.Int32
	var mu sync.Mutex
	catalogAuth := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/plugin/auth/token/refresh":
			refreshCalls.Add(1)
			if got := r.Header.Get("X-Refresh-Token"); got != "old-refresh" {
				t.Errorf("refresh token header = %q", got)
			}
			_, _ = w.Write([]byte(`{"data":{"accessToken":"next-access","refreshToken":"next-refresh","expiresIn":3600}}`))
		case "/v3/config":
			catalogCalls.Add(1)
			mu.Lock()
			catalogAuth = r.Header.Get("Authorization")
			mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer next-access" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write(wbTask7LiveModelJSON("refreshed-model"))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	configDir := t.TempDir()
	authPath := filepath.Join(configDir, "desktop.info")
	writeAuthFile(t, authPath, map[string]any{
		"auth": map[string]any{
			"accessToken": "old-access", "refreshToken": "old-refresh",
			"expiresAt": time.Now().Add(time.Hour).UnixMilli(),
		},
	}, time.Time{})
	blocker := filepath.Join(t.TempDir(), "blocked-cache")
	if err := os.WriteFile(blocker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"authFile": authPath})
	v, err := New(providers.Deps{Logger: logger, HTTPClient: srv.Client(), DataDir: blocker}, raw)
	if err != nil {
		t.Fatal(err)
	}
	p := v.(*Provider)
	p.baseURL = srv.URL
	p.auth.baseURL = srv.URL
	p.catalog.baseURL = srv.URL
	catalogStore := p.catalog
	catalogStore.mu.Lock()
	catalogStore.mem = &core.Catalog{
		Models: []core.Model{{ID: "pre-existing-fresh-cache"}}, Source: core.SourceLive, FetchedAt: time.Now().UTC(),
	}
	catalogStore.memAt = time.Now()
	catalogStore.mu.Unlock()

	if err := p.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if refreshCalls.Load() != 1 || catalogCalls.Load() != 1 {
		t.Fatalf("refreshCalls=%d catalogCalls=%d", refreshCalls.Load(), catalogCalls.Load())
	}
	mu.Lock()
	gotCatalogAuth := catalogAuth
	mu.Unlock()
	if gotCatalogAuth != "Bearer next-access" {
		t.Fatalf("catalog did not use next credentials: %q", gotCatalogAuth)
	}
	catalogStore.mu.Lock()
	liveMem := catalogStore.mem
	catalogStore.mu.Unlock()
	if liveMem == nil || liveMem.Source != core.SourceLive || len(liveMem.Models) != 1 || liveMem.Models[0].ID != "refreshed-model" {
		t.Fatalf("forced catalog reload did not replace memory: %+v", liveMem)
	}
	p.auth.mu.Lock()
	cachedAuth := p.auth.cache
	p.auth.mu.Unlock()
	if cachedAuth == nil || cachedAuth.AccessToken != "next-access" || cachedAuth.RefreshToken != "next-refresh" {
		t.Fatalf("auth memory after refresh: %+v", cachedAuth)
	}
	if !strings.Contains(logs.String(), "persisted with an error") {
		t.Fatalf("expected next+persist-error warning path, logs: %s", logs.String())
	}
	if b, _ := os.ReadFile(blocker); string(b) != "keep" {
		t.Fatalf("blocked cache path was changed: %q", b)
	}
	if _, _, lastErr := p.statusSnapshot(); lastErr != "" {
		t.Fatalf("successful Refresh must clear lastErr: %q", lastErr)
	}
}

func TestTask7ProviderRefreshWithEmptyCacheDirKeepsCwdCatalogFile(t *testing.T) {
	isolateAuthEnv(t)
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "catalog.json"), []byte("keep-current-directory-file"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			_, _ = w.Write([]byte(`{"data":{"accessToken":"cwd-next-access","expiresIn":3600}}`))
			return
		}
		_, _ = w.Write(wbTask7LiveModelJSON("cwd-live"))
	}))
	defer srv.Close()
	auth := &AuthStore{
		client: srv.Client(), baseURL: srv.URL,
		cache: wbTask7FreshAuth("cwd-old-access", "cwd-refresh"),
	}
	p := &Provider{
		client: srv.Client(), baseURL: srv.URL, auth: auth,
		catalog: &CatalogStore{client: srv.Client(), baseURL: srv.URL, cacheDir: ""},
		logger:  wbTask7DiscardLogger(),
	}
	if err := p.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh with empty cacheDir: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(cwd, "catalog.json"))
	if err != nil {
		t.Fatalf("catalog.json in cwd was removed: %v", err)
	}
	if string(b) != "keep-current-directory-file" {
		t.Fatalf("cwd catalog.json changed to %q", b)
	}
	p.catalog.mu.Lock()
	mem := p.catalog.mem
	p.catalog.mu.Unlock()
	if mem == nil || mem.Source != core.SourceLive || len(mem.Models) != 1 || mem.Models[0].ID != "cwd-live" {
		t.Fatalf("forced reload without disk cache: %+v", mem)
	}
}

func TestTask7ProviderRefreshConcurrentCallsShareOneFlight(t *testing.T) {
	isolateAuthEnv(t)
	var refreshCalls, catalogCalls atomic.Int32
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(releaseRefresh)
		}
	}()
	var startOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			n := refreshCalls.Add(1)
			if n == 1 {
				startOnce.Do(func() { close(refreshStarted) })
				<-releaseRefresh
			}
			_, _ = w.Write([]byte(`{"data":{"accessToken":"concurrent-access","expiresIn":3600}}`))
			return
		}
		catalogCalls.Add(1)
		_, _ = w.Write(wbTask7LiveModelJSON("concurrent-live"))
	}))
	defer srv.Close()
	auth := &AuthStore{
		client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir(),
		cache: wbTask7FreshAuth("concurrent-old", "concurrent-refresh"),
	}
	p := &Provider{
		client: srv.Client(), baseURL: srv.URL, auth: auth,
		catalog: &CatalogStore{client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir()},
		logger:  wbTask7DiscardLogger(),
	}
	firstErr := make(chan error, 1)
	go func() { firstErr <- p.Refresh(context.Background()) }()
	select {
	case <-refreshStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first Refresh did not reach auth refresh endpoint")
	}
	secondStarted := make(chan struct{})
	secondErr := make(chan error, 1)
	go func() {
		close(secondStarted)
		secondErr <- p.Refresh(context.Background())
	}()
	<-secondStarted
	time.Sleep(100 * time.Millisecond)
	close(releaseRefresh)
	released = true
	for i, ch := range []chan error{firstErr, secondErr} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("Refresh %d: %v", i+1, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Refresh %d did not finish", i+1)
		}
	}
	if refreshCalls.Load() != 1 || catalogCalls.Load() != 1 {
		t.Fatalf("concurrent Refresh must share one flight: refreshCalls=%d catalogCalls=%d", refreshCalls.Load(), catalogCalls.Load())
	}
}

func TestTask7ProviderConfigurableSetConfigAndEnvPriority(t *testing.T) {
	isolateAuthEnv(t)
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "host-environment-bin")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	v, err := New(providers.Deps{Logger: logger, DataDir: t.TempDir()},
		json.RawMessage(`{"authFile":"old-auth-file","electronBin":"old-electron"}`))
	if err != nil {
		t.Fatal(err)
	}
	p := v.(*Provider)
	fields := p.ConfigFields()
	if len(fields) != 2 || fields[0].Name != "authFile" || fields[1].Name != "electronBin" {
		t.Fatalf("ConfigFields = %+v", fields)
	}
	var got map[string]string
	if err := json.Unmarshal(p.GetConfig(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["authFile"] != "old-auth-file" || got["electronBin"] != "old-electron" {
		t.Fatalf("GetConfig = %+v", got)
	}
	p.auth.mu.Lock()
	p.auth.cache = wbTask7FreshAuth("cached-before-config", "")
	generationBefore := p.auth.generation
	p.auth.mu.Unlock()
	if err := p.SetConfig(context.Background(), json.RawMessage(`{"authFile":"new-auth-file","electronBin":"new-electron","unknownFuture":true}`)); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	if !strings.Contains(logs.String(), "unknownFuture") {
		t.Fatalf("SetConfig unknown field was not warned: %s", logs.String())
	}
	if err := json.Unmarshal(p.GetConfig(), &got); err != nil {
		t.Fatal(err)
	}
	if got["authFile"] != "new-auth-file" || got["electronBin"] != "new-electron" {
		t.Fatalf("GetConfig after SetConfig = %+v", got)
	}
	p.mu.RLock()
	pAuthFile, pElectronBin := p.authFile, p.electronBin
	p.mu.RUnlock()
	if pAuthFile != "new-auth-file" || pElectronBin != "new-electron" {
		t.Fatalf("provider fields not synced: %q %q", pAuthFile, pElectronBin)
	}
	p.auth.mu.Lock()
	authFile, electronBin, generation, cache := p.auth.authFile, p.auth.electronBin, p.auth.generation, p.auth.cache
	p.auth.mu.Unlock()
	if authFile != "new-auth-file" || electronBin != "new-electron" || generation <= generationBefore {
		t.Fatalf("AuthStore fields/generation not updated: %q %q %d -> %d", authFile, electronBin, generationBefore, generation)
	}
	if cache != nil {
		t.Fatal("changed config must clear AuthStore cache via setConfig")
	}
	if got := os.Getenv("WORKBUDDY_ELECTRON_BIN"); got != "host-environment-bin" {
		t.Fatalf("SetConfig overwrote env with %q", got)
	}
	p.locator.mu.Lock()
	explicit := p.locator.explicitPath
	p.locator.mu.Unlock()
	if explicit != "new-electron" {
		t.Fatalf("locator explicitPath = %q", explicit)
	}

	p.auth.mu.Lock()
	p.auth.cache = &Auth{AccessToken: "cache-kept-on-same-config"}
	p.auth.mu.Unlock()
	if err := p.SetConfig(context.Background(), json.RawMessage(`{"authFile":"new-auth-file","electronBin":"new-electron"}`)); err != nil {
		t.Fatal(err)
	}
	p.auth.mu.Lock()
	sameConfigCache := p.auth.cache
	p.auth.mu.Unlock()
	if sameConfigCache == nil || sameConfigCache.AccessToken != "cache-kept-on-same-config" {
		t.Fatalf("unchanged config should not clear cache: %+v", sameConfigCache)
	}
	beforeInvalid := string(p.GetConfig())
	if err := p.SetConfig(context.Background(), json.RawMessage(`{"authFile":`)); err == nil {
		t.Fatal("invalid SetConfig JSON must error")
	}
	if afterInvalid := string(p.GetConfig()); afterInvalid != beforeInvalid {
		t.Fatalf("invalid SetConfig mutated config: %q -> %q", beforeInvalid, afterInvalid)
	}
	if got := os.Getenv("WORKBUDDY_ELECTRON_BIN"); got != "host-environment-bin" {
		t.Fatalf("invalid SetConfig changed env: %q", got)
	}
}

func TestTask7ProviderDiagnoseAndStatusNeverLeakTokens(t *testing.T) {
	isolateAuthEnv(t)
	accessSecret := "ACCESS-TOKEN-DO-NOT-LEAK"
	refreshSecret := "REFRESH-TOKEN-DO-NOT-LEAK"
	var networkCalls atomic.Int32
	auth := &AuthStore{
		cache: &Auth{AccessToken: accessSecret, RefreshToken: refreshSecret, ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), UID: "diagnose-uid-123456", Encrypted: true},
		locator: &ElectronLocator{
			locate: func(context.Context) (string, error) {
				t.Error("Diagnose/Status must not locate Electron")
				return "", errors.New("unexpected locate")
			},
			run: func(context.Context, string) ([]byte, error) {
				t.Error("Diagnose/Status must not run Electron")
				return nil, errors.New("unexpected run")
			},
		},
	}
	p := &Provider{
		auth: auth, authFile: "/synthetic/auth-info", electronBin: "/synthetic/electron",
		lastErr: "temporary error Bearer last-error-secret https://example.test/?token=query-secret /home/alice/private",
		catalog: &CatalogStore{
			mem:   &core.Catalog{Models: []core.Model{{ID: "hy3"}}, Source: core.SourceLive, FetchedAt: time.Now().UTC()},
			memAt: time.Now(),
		},
		client: &http.Client{Transport: wbTask7RoundTripFunc(func(*http.Request) (*http.Response, error) {
			networkCalls.Add(1)
			return nil, errors.New("unexpected network")
		})},
		logger: wbTask7DiscardLogger(),
	}
	details := p.Diagnose(context.Background())
	if len(details) == 0 {
		t.Fatal("Diagnose returned no details")
	}
	var text strings.Builder
	for _, d := range details {
		text.WriteString(d.Label)
		text.WriteByte('\n')
		text.WriteString(d.Value)
		text.WriteByte('\n')
	}
	diagnostics := text.String()
	for _, secret := range []string{accessSecret, refreshSecret, "last-error-secret", "query-secret", "alice"} {
		if strings.Contains(diagnostics, secret) {
			t.Fatalf("Diagnose leaked %q: %s", secret, diagnostics)
		}
	}
	if !strings.Contains(diagnostics, "目录来源") || !strings.Contains(diagnostics, "live") {
		t.Fatalf("Diagnose missing cache source: %s", diagnostics)
	}
	detailMap := wbTask7Details(details)
	if detailMap["格式"] != "encrypted" || detailMap["凭据文件"] != "/synthetic/auth-info" || detailMap["Electron"] != "/synthetic/electron" {
		t.Fatalf("Diagnose details: %+v", details)
	}
	if !strings.Contains(detailMap["最近错误"], "Bearer ***") {
		t.Fatalf("Diagnose last error not sanitized: %q", detailMap["最近错误"])
	}

	status := p.Status(context.Background())
	var statusText strings.Builder
	statusText.WriteString(status.Message)
	statusText.WriteByte('\n')
	statusText.WriteString(status.Account)
	statusText.WriteByte('\n')
	for _, d := range status.Details {
		statusText.WriteString(d.Label)
		statusText.WriteByte(':')
		statusText.WriteString(d.Value)
		statusText.WriteByte('\n')
	}
	for _, secret := range []string{accessSecret, refreshSecret, "last-error-secret", "query-secret", "alice"} {
		if strings.Contains(statusText.String(), secret) {
			t.Fatalf("Status leaked %q: %s", secret, statusText.String())
		}
	}
	if status.State != core.StateReady || status.Account == "diagnose-uid-123456" || !strings.Contains(status.Account, "****") {
		t.Fatalf("Status account/state not masked: %+v", status)
	}
	if networkCalls.Load() != 0 {
		t.Fatal("Diagnose/Status made a network call")
	}

	auth.mu.Lock()
	cachedAfter := auth.cache
	auth.mu.Unlock()
	if cachedAfter == nil || cachedAfter.AccessToken != accessSecret || cachedAfter.RefreshToken != refreshSecret {
		t.Fatal("Diagnose/Status mutated cached credentials")
	}
}

func wbTask7AssertDisplayedDetail(t *testing.T, p *Provider, label, want string) {
	t.Helper()
	if got := wbTask7Details(p.Status(context.Background()).Details)[label]; got != want {
		t.Fatalf("Status detail %q = %q, want %q", label, got, want)
	}
	if got := wbTask7Details(p.Diagnose(context.Background()))[label]; got != want {
		t.Fatalf("Diagnose detail %q = %q, want %q", label, got, want)
	}
}

func TestTask7DiagnoseAndStatusDoNotBlockOnCatalogFetch(t *testing.T) {
	isolateAuthEnv(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var releaseOnce sync.Once
	releaseFetch := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFetch()
	client := &http.Client{Transport: wbTask7RoundTripFunc(func(*http.Request) (*http.Response, error) {
		startOnce.Do(func() { close(started) })
		<-release
		return nil, errors.New("blocking catalog fetch released")
	})}
	store := &CatalogStore{client: client, baseURL: "http://catalog.invalid", cacheDir: t.TempDir()}
	store.mu.Lock()
	store.lastSource = core.SourceLive
	store.mu.Unlock()
	auth := &AuthStore{cache: wbTask7FreshAuth("blocking-token", "")}
	p := &Provider{
		catalog: store, auth: auth,
		authFile: "configured-auth", electronBin: "configured-electron",
		logger: wbTask7DiscardLogger(),
	}
	getDone := make(chan error, 1)
	go func() {
		_, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic-catalog-token"}, "", "")
		getDone <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("catalog fetch did not reach blocking transport")
	}

	start := time.Now()
	diagnoseDone := make(chan []core.Detail, 1)
	go func() { diagnoseDone <- p.Diagnose(context.Background()) }()
	select {
	case details := <-diagnoseDone:
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Fatalf("Diagnose took %s while catalog fetch was blocked, want <=200ms", elapsed)
		}
		if got := wbTask7Details(details)["目录来源"]; got != "live" {
			t.Fatalf("Diagnose source while fetch blocked = %q, want live", got)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Diagnose blocked on catalog network fetch")
	}

	start = time.Now()
	statusDone := make(chan core.Status, 1)
	go func() { statusDone <- p.Status(context.Background()) }()
	select {
	case st := <-statusDone:
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Fatalf("Status took %s while catalog fetch was blocked, want <=200ms", elapsed)
		}
		if st.State != core.StateReady {
			t.Fatalf("Status while fetch blocked = %+v", st)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Status blocked on catalog network fetch")
	}

	releaseFetch()
	select {
	case err := <-getDone:
		if err != nil {
			t.Fatalf("released catalog Get returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("catalog Get did not finish after release")
	}
	if got := wbTask7Details(p.Diagnose(context.Background()))["目录来源"]; got != "fallback" {
		t.Fatalf("Diagnose source after failed fetch = %q, want fallback", got)
	}
}

func TestTask7DiagnoseTracksLiveCacheAndFallbackSource(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		isolateAuthEnv(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(wbTask7LiveModelJSON("diagnose-live"))
		}))
		defer srv.Close()
		store := &CatalogStore{client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir()}
		p := &Provider{catalog: store, logger: wbTask7DiscardLogger()}
		cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
		if err != nil || cat.Source != core.SourceLive {
			t.Fatalf("live Get: %+v err=%v", cat, err)
		}
		if got := wbTask7Details(p.Diagnose(context.Background()))["目录来源"]; got != "live" {
			t.Fatalf("Diagnose source = %q, want live", got)
		}
	})

	t.Run("cache", func(t *testing.T) {
		isolateAuthEnv(t)
		dir := t.TempDir()
		if err := writeCatalogCache(dir, wbTask7LiveModelJSON("diagnose-cache")); err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: wbTask7RoundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("fresh disk cache must not fetch from network")
			return nil, errors.New("unexpected network")
		})}
		store := &CatalogStore{client: client, baseURL: "http://unused.invalid", cacheDir: dir}
		p := &Provider{catalog: store, logger: wbTask7DiscardLogger()}
		cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
		if err != nil || cat.Source != core.SourceCache {
			t.Fatalf("cache Get: %+v err=%v", cat, err)
		}
		if got := wbTask7Details(p.Diagnose(context.Background()))["目录来源"]; got != "cache" {
			t.Fatalf("Diagnose source = %q, want cache", got)
		}
	})

	t.Run("fallback is recorded but not stored in TTL memory cache", func(t *testing.T) {
		isolateAuthEnv(t)
		var succeed atomic.Bool
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if !succeed.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write(wbTask7LiveModelJSON("diagnose-recovered"))
		}))
		defer srv.Close()
		store := &CatalogStore{client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir()}
		p := &Provider{catalog: store, logger: wbTask7DiscardLogger()}
		cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
		if err != nil || cat.Source != core.SourceFallback {
			t.Fatalf("failed Get: %+v err=%v", cat, err)
		}
		if got := wbTask7Details(p.Diagnose(context.Background()))["目录来源"]; got != "fallback" {
			t.Fatalf("Diagnose source = %q, want fallback", got)
		}
		store.mu.Lock()
		mem := store.mem
		store.mu.Unlock()
		if mem != nil {
			t.Fatalf("fallback must not be written to TTL memory cache: %+v", mem)
		}
		succeed.Store(true)
		cat, err = store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
		if err != nil || cat.Source != core.SourceLive || calls.Load() != 2 {
			t.Fatalf("after recovery: %+v err=%v calls=%d", cat, err, calls.Load())
		}
		if got := wbTask7Details(p.Diagnose(context.Background()))["目录来源"]; got != "live" {
			t.Fatalf("Diagnose source after recovery = %q, want live", got)
		}
	})
}

func TestTask7StatusAndDiagnoseShowObservedAuthPath(t *testing.T) {
	t.Run("auto detected file", func(t *testing.T) {
		env := isolateAuthEnv(t)
		dirs := autoAuthDirs(t, env)
		authPath := filepath.Join(dirs[0], activeAuthFileName)
		writeAuthFile(t, authPath, map[string]any{
			"auth": map[string]any{
				"accessToken": "auto-access", "refreshToken": "auto-refresh",
				"expiresAt": time.Now().Add(time.Hour).UnixMilli(),
			},
			"account": map[string]any{"uid": "auto-uid"},
		}, time.Time{})
		v, err := New(providers.Deps{Logger: wbTask7DiscardLogger(), DataDir: t.TempDir()}, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		p := v.(*Provider)
		if p.authFile != "" {
			t.Fatalf("config authFile should be empty for auto detection: %q", p.authFile)
		}
		if _, err := p.auth.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := p.auth.loadedSourcePath(); got != authPath {
			t.Fatalf("loadedSourcePath = %q, want %q", got, authPath)
		}
		wbTask7AssertDisplayedDetail(t, p, "凭据文件", authPath)
	})

	t.Run("WORKBUDDY_AUTH_FILE override", func(t *testing.T) {
		isolateAuthEnv(t)
		envPath := filepath.Join(t.TempDir(), "environment-auth.info")
		writeAuthFile(t, envPath, map[string]any{
			"auth": map[string]any{
				"accessToken": "env-access", "refreshToken": "env-refresh",
				"expiresAt": time.Now().Add(time.Hour).UnixMilli(),
			},
		}, time.Time{})
		t.Setenv("WORKBUDDY_AUTH_FILE", envPath)
		v, err := New(providers.Deps{Logger: wbTask7DiscardLogger(), DataDir: t.TempDir()}, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		p := v.(*Provider)
		if _, err := p.auth.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := p.auth.loadedSourcePath(); got != envPath {
			t.Fatalf("loadedSourcePath = %q, want env path %q", got, envPath)
		}
		wbTask7AssertDisplayedDetail(t, p, "凭据文件", envPath)
	})

	t.Run("Auth.SourcePath from own cache fallback", func(t *testing.T) {
		env := isolateAuthEnv(t)
		cacheDir := t.TempDir()
		sourcePath := filepath.Join(env.Home, ".workbuddy", "auth", activeAuthFileName)
		cached := &Auth{
			AccessToken: "cache-access", RefreshToken: "cache-refresh",
			ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), UID: "cache-uid",
			SourcePath: sourcePath,
		}
		if err := writeAuthCache(cacheDir, cached); err != nil {
			t.Fatal(err)
		}
		auth := &AuthStore{cacheDir: cacheDir}
		if _, err := auth.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := auth.loadedSourcePath(); got != sourcePath {
			t.Fatalf("loadedSourcePath = %q, want cached SourcePath %q", got, sourcePath)
		}
		p := &Provider{
			auth: auth, authFile: "configured-auth-file-should-not-display",
			electronBin: "configured-electron", logger: wbTask7DiscardLogger(),
		}
		wbTask7AssertDisplayedDetail(t, p, "凭据文件", sourcePath)
	})
}

func TestTask7StatusAndDiagnoseShowActuallyResolvedElectronPath(t *testing.T) {
	payload := []byte(`{"version":1,"atRestSecretKey":"` + syntheticAtRestSecret + `"}`)
	newProvider := func(locator *ElectronLocator, configured string) *Provider {
		auth := &AuthStore{cache: wbTask7FreshAuth("electron-path-token", "")}
		return &Provider{
			auth: auth, locator: locator, authFile: "configured-auth",
			electronBin: configured, logger: wbTask7DiscardLogger(),
		}
	}

	t.Run("environment override wins over configured path", func(t *testing.T) {
		isolateAuthEnv(t)
		envExe := filepath.Join(t.TempDir(), "WorkBuddy-env.exe")
		configExe := filepath.Join(t.TempDir(), "WorkBuddy-config.exe")
		writeSyntheticFile(t, envExe)
		writeSyntheticFile(t, configExe)
		t.Setenv("WORKBUDDY_ELECTRON_BIN", envExe)
		seen := make(chan string, 1)
		locator := &ElectronLocator{run: func(_ context.Context, exe string) ([]byte, error) {
			seen <- exe
			return payload, nil
		}}
		locator.setExplicitPath(configExe)
		if _, err := locator.AtRestKey(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := <-seen; got != envExe {
			t.Fatalf("runner used %q, want env executable %q", got, envExe)
		}
		if got := locator.resolvedBinaryPath(); got != envExe {
			t.Fatalf("resolvedBinaryPath = %q, want env %q", got, envExe)
		}
		wbTask7AssertDisplayedDetail(t, newProvider(locator, configExe), "Electron", envExe)
	})

	t.Run("configured explicit path", func(t *testing.T) {
		isolateAuthEnv(t)
		configExe := filepath.Join(t.TempDir(), "WorkBuddy-config.exe")
		writeSyntheticFile(t, configExe)
		seen := make(chan string, 1)
		locator := &ElectronLocator{run: func(_ context.Context, exe string) ([]byte, error) {
			seen <- exe
			return payload, nil
		}}
		locator.setExplicitPath(configExe)
		if _, err := locator.AtRestKey(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := <-seen; got != configExe {
			t.Fatalf("runner used %q, want configured %q", got, configExe)
		}
		if got := locator.resolvedBinaryPath(); got != configExe {
			t.Fatalf("resolvedBinaryPath = %q, want %q", got, configExe)
		}
		wbTask7AssertDisplayedDetail(t, newProvider(locator, "display-placeholder"), "Electron", configExe)
	})

	t.Run("auto detected path", func(t *testing.T) {
		isolateAuthEnv(t)
		autoExe := filepath.Join(t.TempDir(), "auto", "WorkBuddy.exe")
		seen := make(chan string, 1)
		locator := &ElectronLocator{
			locate: func(context.Context) (string, error) { return autoExe, nil },
			run: func(_ context.Context, exe string) ([]byte, error) {
				seen <- exe
				return payload, nil
			},
		}
		if _, err := locator.AtRestKey(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := <-seen; got != autoExe {
			t.Fatalf("runner used %q, want auto detected %q", got, autoExe)
		}
		if got := locator.resolvedBinaryPath(); got != autoExe {
			t.Fatalf("resolvedBinaryPath = %q, want auto %q", got, autoExe)
		}
		wbTask7AssertDisplayedDetail(t, newProvider(locator, "display-placeholder"), "Electron", autoExe)
	})
}
