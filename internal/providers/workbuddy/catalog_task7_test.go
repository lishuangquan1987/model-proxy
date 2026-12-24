package workbuddy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func wbTask7CatalogJSON(models string) []byte {
	return []byte(`{"data":{"models":[` + models + `]}}`)
}

func wbTask7LiveModelJSON(id string) []byte {
	return wbTask7CatalogJSON(`{"id":"` + id + `","name":"` + id + `","maxInputTokens":1000,"maxOutputTokens":100,"supportsReasoning":true,"reasoning":{"supportedEfforts":["low","high"]}}`)
}

type wbTask7RoundTripFunc func(*http.Request) (*http.Response, error)

func (f wbTask7RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTask7ParseCatalogWhitelistOrderEmptyAndFilters(t *testing.T) {
	body := []byte(`{"data":{"models":[
		{"id":"first","name":"First","maxInputTokens":1000,"maxOutputTokens":100},
		{"id":"second","name":"Second","maxInputTokens":2000,"maxOutputTokens":200,"supportsImages":true,"supportsReasoning":true,"reasoning":{"supportedEfforts":["low","max"]}},
		{"id":"third","name":"Third","maxInputTokens":3000,"maxOutputTokens":300},
		{"id":"disabled","name":"Disabled","maxInputTokens":1000,"maxOutputTokens":100,"disabled":true},
		{"id":"zero-input","name":"ZeroInput","maxInputTokens":0,"maxOutputTokens":100},
		{"id":"negative-output","name":"NegativeOutput","maxInputTokens":1000,"maxOutputTokens":-1},
		{"id":"bad-type","name":"BadType","maxInputTokens":"not-a-number","maxOutputTokens":100}
	],"agents":[{"name":"cli","models":["third","missing","first","third"]}]}}`)
	models, err := parseCatalog(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "third" || models[1].ID != "first" {
		t.Fatalf("whitelist order/filter mismatch: %+v", models)
	}
	if models[0].Name != "Third" || models[0].ContextWindow != 3000 || models[0].MaxOutput != 300 {
		t.Fatalf("third fields: %+v", models[0])
	}
	if !models[0].Capabilities.Tools {
		t.Fatal("tools capability must be true for parsed models")
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty models", `{"data":{"models":[{"id":"first","name":"First","maxInputTokens":1000,"maxOutputTokens":100},{"id":"second","name":"Second","maxInputTokens":1000,"maxOutputTokens":100}],"agents":[{"name":"cli","models":[]}]}}`},
		{"null models", `{"data":{"models":[{"id":"first","name":"First","maxInputTokens":1000,"maxOutputTokens":100}],"agents":[{"name":"cli","models":null}]}}`},
		{"absent models", `{"data":{"models":[{"id":"first","name":"First","maxInputTokens":1000,"maxOutputTokens":100}],"agents":[{"name":"cli"}]}}`},
	} {
		got, err := parseCatalog([]byte(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got) != 0 {
			t.Fatalf("%s: cli whitelist must take effect even when empty: %+v", tc.name, got)
		}
	}

	noWhitelist, err := parseCatalog([]byte(`{"models":[{"id":"b","name":"B","maxInputTokens":10,"maxOutputTokens":5,"supportsImages":true,"supportsReasoning":true,"reasoning":{"supportedEfforts":["low","max"]}},{"id":"a","name":"A","maxInputTokens":20,"maxOutputTokens":10}],"agents":[{"name":"other","models":["a"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(noWhitelist) != 2 || noWhitelist[0].ID != "b" || noWhitelist[1].ID != "a" {
		t.Fatalf("top-level/no-cli parse: %+v", noWhitelist)
	}
	if !noWhitelist[0].Capabilities.Images || !noWhitelist[0].Capabilities.Reasoning || len(noWhitelist[0].Capabilities.Efforts) != 2 {
		t.Fatalf("capabilities: %+v", noWhitelist[0].Capabilities)
	}
	if _, err := parseCatalog([]byte(`{"data":`)); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}

func TestTask7FallbackCatalogContract(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cat := fallbackCatalogAt(now)
	if cat.Source != core.SourceFallback || !cat.FetchedAt.Equal(now) || len(cat.Models) != 4 {
		t.Fatalf("fallback catalog: %+v", cat)
	}
	want := map[string]int{
		"hy3":                 128000,
		"deepseek-v4.1-flash": 128000,
		"deepseek-v4-pro":     50000,
		"glm-5.3":             48000,
	}
	for _, m := range cat.Models {
		if want[m.ID] != m.MaxOutput || m.ContextWindow != 1000000 || !m.Capabilities.Reasoning || !m.Capabilities.Tools || len(m.Capabilities.Efforts) != 5 {
			t.Fatalf("fallback model %q: %+v", m.ID, m)
		}
	}
	if fallbackCatalog().Source != core.SourceFallback {
		t.Fatal("fallbackCatalog source")
	}
}

func TestTask7CatalogStoreMemoryDiskTTLAndAtomicWrite(t *testing.T) {
	isolateAuthEnv(t)
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	now := base
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v3/config" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = w.Write(wbTask7LiveModelJSON("live-one"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	store := &CatalogStore{
		client: srv.Client(), baseURL: srv.URL, cacheDir: dir,
		now: func() time.Time { return now },
	}
	auth := &Auth{AccessToken: "synthetic-token"}
	cat, err := store.Get(context.Background(), auth, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if cat.Source != core.SourceLive || len(cat.Models) != 1 || cat.Models[0].ID != "live-one" || !cat.FetchedAt.Equal(base) {
		t.Fatalf("first live: %+v", cat)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
	path := pathOf(dir)
	if err := os.Chtimes(path, base, base); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	diskMod := st.ModTime().UTC()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != catalogCacheFileName {
		t.Fatalf("cache dir should only contain catalog.json: entries=%v err=%v", entries, err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatalf("catalog cache mode=%o", st.Mode().Perm())
	}

	now = base.Add(9 * time.Minute)
	cat, _ = store.Get(context.Background(), auth, "", "")
	if cat.Source != core.SourceLive || calls.Load() != 1 {
		t.Fatalf("within memory TTL should be live from memory: %+v calls=%d", cat, calls.Load())
	}
	now = base.Add(11 * time.Minute)
	cat, _ = store.Get(context.Background(), auth, "", "")
	if cat.Source != core.SourceCache || calls.Load() != 1 || !cat.FetchedAt.Equal(diskMod) {
		t.Fatalf("disk fresh should avoid network: %+v calls=%d want mtime %v", cat, calls.Load(), diskMod)
	}
	now = base.Add(25 * time.Hour)
	cat, _ = store.Get(context.Background(), auth, "", "")
	if cat.Source != core.SourceLive || calls.Load() != 2 {
		t.Fatalf("expired disk cache should fetch live: %+v calls=%d", cat, calls.Load())
	}
}

func TestTask7CatalogStoreExpiredCacheFallbackOnFetchFailures(t *testing.T) {
	isolateAuthEnv(t)
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"http 500", http.StatusInternalServerError, `{"error":"unavailable"}`},
		{"invalid json", http.StatusOK, `{not-json`},
		{"empty cli whitelist is not a usable catalog", http.StatusOK, `{"data":{"models":[{"id":"live","name":"Live","maxInputTokens":100,"maxOutputTokens":10}],"agents":[{"name":"cli","models":[]}]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			dir := t.TempDir()
			path := pathOf(dir)
			oldBody := wbTask7LiveModelJSON("cached-old")
			if err := os.WriteFile(path, oldBody, 0600); err != nil {
				t.Fatal(err)
			}
			oldTime := base.Add(-48 * time.Hour)
			if err := os.Chtimes(path, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
			stBefore, _ := os.Stat(path)
			beforeMod := stBefore.ModTime().UTC()
			now := base
			store := &CatalogStore{
				client: srv.Client(), baseURL: srv.URL, cacheDir: dir,
				now: func() time.Time { return now },
			}
			cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
			if err != nil {
				t.Fatalf("cache fallback must not error: %v", err)
			}
			if cat.Source != core.SourceCache || len(cat.Models) != 1 || cat.Models[0].ID != "cached-old" || !cat.FetchedAt.Equal(beforeMod) {
				t.Fatalf("stale cache result: %+v (want mod %v)", cat, beforeMod)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls=%d", calls.Load())
			}
			stAfter, _ := os.Stat(path)
			afterBody, _ := os.ReadFile(path)
			if !stAfter.ModTime().UTC().Equal(beforeMod) || string(afterBody) != string(oldBody) {
				t.Fatalf("failed fetch changed cache file: mtime %v -> %v body=%q", beforeMod, stAfter.ModTime().UTC(), afterBody)
			}
			now = base.Add(11 * time.Minute)
			cat, _ = store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
			if cat.Source != core.SourceCache || calls.Load() != 2 || !cat.FetchedAt.Equal(beforeMod) {
				t.Fatalf("expired cache should retry and keep FetchedAt: %+v calls=%d", cat, calls.Load())
			}
		})
	}

	t.Run("network failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		baseURL := srv.URL
		client := srv.Client()
		srv.Close()
		dir := t.TempDir()
		path := pathOf(dir)
		if err := os.WriteFile(path, wbTask7LiveModelJSON("cached-network"), 0600); err != nil {
			t.Fatal(err)
		}
		oldTime := base.Add(-72 * time.Hour)
		_ = os.Chtimes(path, oldTime, oldTime)
		store := &CatalogStore{client: client, baseURL: baseURL, cacheDir: dir, now: func() time.Time { return base }}
		cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
		if err != nil || cat.Source != core.SourceCache || cat.Models[0].ID != "cached-network" {
			t.Fatalf("network failure cache fallback: %+v err=%v", cat, err)
		}
	})

	t.Run("stale cache works without auth and without network", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
		defer srv.Close()
		dir := t.TempDir()
		path := pathOf(dir)
		_ = os.WriteFile(path, wbTask7LiveModelJSON("cached-no-auth"), 0600)
		oldTime := base.Add(-25 * time.Hour)
		_ = os.Chtimes(path, oldTime, oldTime)
		store := &CatalogStore{client: srv.Client(), baseURL: srv.URL, cacheDir: dir, now: func() time.Time { return base }}
		cat, err := store.Get(context.Background(), nil, "", "")
		if err != nil || cat.Source != core.SourceCache || cat.Models[0].ID != "cached-no-auth" || calls.Load() != 0 {
			t.Fatalf("no-auth stale cache: %+v err=%v calls=%d", cat, err, calls.Load())
		}
	})
}

func TestTask7CatalogStoreNoCacheFallbackAndNoMemoryPoison(t *testing.T) {
	isolateAuthEnv(t)
	var calls atomic.Int32
	var succeed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !succeed.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("temporary failure"))
			return
		}
		_, _ = w.Write(wbTask7LiveModelJSON("after-failure"))
	}))
	defer srv.Close()
	store := &CatalogStore{
		client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir(),
		now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	}
	cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
	if err != nil || cat.Source != core.SourceFallback || len(cat.Models) != 4 || calls.Load() != 1 {
		t.Fatalf("fallback on failed fetch: %+v err=%v calls=%d", cat, err, calls.Load())
	}
	succeed.Store(true)
	cat, err = store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
	if err != nil || cat.Source != core.SourceLive || cat.Models[0].ID != "after-failure" || calls.Load() != 2 {
		t.Fatalf("fallback must not be memoized as a successful catalog: %+v err=%v calls=%d", cat, err, calls.Load())
	}

	cat, err = store.Get(context.Background(), nil, "", "")
	if err != nil || cat.Source != core.SourceLive {
		t.Fatalf("unauthenticated call should still use current valid memory cache: %+v err=%v", cat, err)
	}
	callsBefore := calls.Load()
	emptyCacheDir := t.TempDir()
	store2 := &CatalogStore{client: srv.Client(), baseURL: srv.URL, cacheDir: emptyCacheDir}
	cat, err = store2.Get(context.Background(), nil, "", "")
	if err != nil || cat.Source != core.SourceFallback || calls.Load() != callsBefore {
		t.Fatalf("unauthenticated no-cache call must not hit the network: %+v err=%v", cat, err)
	}
}

func TestTask7CatalogStoreUnavailableDiskDoesNotPoisonMemory(t *testing.T) {
	isolateAuthEnv(t)
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	now := base
	var calls atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(wbTask7LiveModelJSON("memory-live"))
	}))
	defer srv.Close()
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	store := &CatalogStore{
		client: srv.Client(), baseURL: srv.URL, cacheDir: blocker,
		now: func() time.Time { return now },
	}
	cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
	if err != nil || cat.Source != core.SourceLive || calls.Load() != 1 {
		t.Fatalf("live result despite unwritable disk: %+v err=%v calls=%d", cat, err, calls.Load())
	}
	now = base.Add(time.Minute)
	cat, err = store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
	if err != nil || cat.Source != core.SourceLive || cat.Models[0].ID != "memory-live" || calls.Load() != 1 {
		t.Fatalf("memory cache must survive disk failure: %+v err=%v calls=%d", cat, err, calls.Load())
	}
	if b, _ := os.ReadFile(blocker); string(b) != "keep" {
		t.Fatalf("unavailable cacheDir file was modified: %q", b)
	}
	now = base.Add(11 * time.Minute)
	fail.Store(true)
	cat, err = store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
	if err != nil || cat.Source != core.SourceCache || calls.Load() != 2 || !cat.FetchedAt.Equal(base) {
		t.Fatalf("after memory expiry without disk should reuse the last valid memory cache: %+v err=%v calls=%d", cat, err, calls.Load())
	}
}

func TestTask7CatalogStoreTimeoutRespectsShorterContext(t *testing.T) {
	for _, tc := range []struct {
		name        string
		parent      func() (context.Context, context.CancelFunc)
		wantMaxWait time.Duration
	}{
		{
			name: "default ten seconds", parent: func() (context.Context, context.CancelFunc) {
				return context.WithCancel(context.Background())
			},
			wantMaxWait: 10 * time.Second,
		},
		{
			name: "shorter caller context", parent: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 80*time.Millisecond)
			},
			wantMaxWait: 80 * time.Millisecond,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.parent()
			defer cancel()
			var gotRemaining time.Duration
			client := &http.Client{Transport: wbTask7RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				d, ok := r.Context().Deadline()
				if !ok {
					t.Error("catalog request context has no deadline")
				}
				gotRemaining = time.Until(d)
				return nil, context.DeadlineExceeded
			})}
			store := &CatalogStore{client: client, baseURL: "http://catalog.invalid", cacheDir: t.TempDir()}
			cat, err := store.Get(ctx, &Auth{AccessToken: "synthetic"}, "", "")
			if err != nil || cat.Source != core.SourceFallback {
				t.Fatalf("timeout should fall back: %+v err=%v", cat, err)
			}
			if gotRemaining <= 0 || gotRemaining > tc.wantMaxWait+200*time.Millisecond {
				t.Fatalf("deadline remaining=%v want <= %v", gotRemaining, tc.wantMaxWait)
			}
			if tc.wantMaxWait == 80*time.Millisecond && gotRemaining > 200*time.Millisecond {
				t.Fatalf("shorter context not respected: remaining=%v", gotRemaining)
			}
			if tc.wantMaxWait == 10*time.Second && gotRemaining < 9*time.Second {
				t.Fatalf("default fetch deadline unexpectedly short: remaining=%v", gotRemaining)
			}
		})
	}
}

func TestTask7CatalogStoreHeaders(t *testing.T) {
	isolateAuthEnv(t)
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write(wbTask7LiveModelJSON("live"))
	}))
	defer srv.Close()
	store := &CatalogStore{
		client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir(),
		now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	}
	auth := &Auth{AccessToken: "catalog-token", UID: "uid-123", EnterpriseID: "ent-456", Domain: "domain-789"}
	_, err := store.Get(context.Background(), auth, "9.8.7", "3.4.5")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"Authorization":   "Bearer catalog-token",
		"User-Agent":      "CLI/3.4.5 CodeBuddy/3.4.5",
		"X-IDE-Type":      "WorkBuddy",
		"X-IDE-Name":      "WorkBuddy",
		"X-IDE-Version":   "9.8.7",
		"X-Product":       "SaaS",
		"X-User-Id":       "uid-123",
		"X-Enterprise-Id": "ent-456",
		"X-Domain":        "domain-789",
	}
	for name, value := range want {
		if got.Get(name) != value {
			t.Errorf("header %s = %q, want %q", name, got.Get(name), value)
		}
	}
	seen := map[string]bool{}
	for _, name := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Conversation-Message-ID"} {
		v := got.Get(name)
		if v == "" || seen[v] {
			t.Errorf("uuid header %s = %q (duplicate or empty)", name, v)
		}
		seen[v] = true
	}

	var fallbackHeaders http.Header
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv2.Close()
	store2 := &CatalogStore{client: srv2.Client(), baseURL: srv2.URL}
	_, _ = store2.Get(context.Background(), &Auth{AccessToken: "t"}, "", "")
	if got := fallbackHeaders.Get("User-Agent"); got != "CLI/2.165.0 CodeBuddy/2.165.0" {
		t.Errorf("default catalog UA = %q", got)
	}
	if fallbackHeaders.Get("X-IDE-Version") != "5.9.3" ||
		fallbackHeaders.Get("X-No-User-Id") != "1" ||
		fallbackHeaders.Get("X-No-Enterprise-Id") != "1" ||
		fallbackHeaders.Get("X-No-Department-Info") != "1" {
		t.Errorf("default identity headers: %v", fallbackHeaders)
	}
	if fallbackHeaders.Get("X-User-Id") != "" || fallbackHeaders.Get("X-Enterprise-Id") != "" || fallbackHeaders.Get("X-Domain") != "" {
		t.Errorf("absent identity should use no-id headers only: %v", fallbackHeaders)
	}
}

func TestTask7CatalogStoreNilClientUsesDefault(t *testing.T) {
	isolateAuthEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(wbTask7LiveModelJSON("nil-client-live"))
	}))
	defer srv.Close()
	store := &CatalogStore{client: nil, baseURL: srv.URL}
	cat, err := store.Get(context.Background(), &Auth{AccessToken: "synthetic"}, "", "")
	if err != nil || cat.Source != core.SourceLive || len(cat.Models) != 1 || cat.Models[0].ID != "nil-client-live" {
		t.Fatalf("nil HTTP client default: %+v err=%v", cat, err)
	}
}

func TestTask7CatalogStoreWaiterRespectsContextDeadline(t *testing.T) {
	isolateAuthEnv(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFetch := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release
		}
		_, _ = w.Write(wbTask7LiveModelJSON("catalog-after-wait"))
	}))
	t.Cleanup(func() {
		releaseFetch()
		srv.Close()
	})
	store := &CatalogStore{
		client: srv.Client(), baseURL: srv.URL, cacheDir: t.TempDir(),
	}
	type result struct {
		cat core.Catalog
		err error
	}
	firstDone := make(chan result, 1)
	go func() {
		cat, err := store.Get(context.Background(), &Auth{AccessToken: "first-token"}, "", "")
		firstDone <- result{cat: cat, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first catalog Get did not reach upstream")
	}

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelWait()
	start := time.Now()
	_, err := store.Get(waitCtx, &Auth{AccessToken: "second-token"}, "", "")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting Get err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("waiting Get took %s, want <=200ms", elapsed)
	}
	if calls.Load() != 1 {
		t.Fatalf("waiting Get started extra upstream request: calls=%d", calls.Load())
	}

	waiterDone := make(chan result, 1)
	go func() {
		cat, err := store.Get(context.Background(), &Auth{AccessToken: "waiter-token"}, "", "")
		waiterDone <- result{cat: cat, err: err}
	}()
	select {
	case got := <-waiterDone:
		t.Fatalf("waiter returned before first fetch released: %+v", got)
	case <-time.After(20 * time.Millisecond):
	}
	releaseFetch()
	select {
	case got := <-firstDone:
		if got.err != nil || got.cat.Source != core.SourceLive || len(got.cat.Models) != 1 || got.cat.Models[0].ID != "catalog-after-wait" {
			t.Fatalf("first Get after release: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first catalog Get did not finish after release")
	}
	select {
	case got := <-waiterDone:
		if got.err != nil || got.cat.Source != core.SourceLive || len(got.cat.Models) != 1 || got.cat.Models[0].ID != "catalog-after-wait" {
			t.Fatalf("queued Get should reuse fresh memory: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued catalog Get did not finish")
	}
	cat, err := store.Get(context.Background(), &Auth{AccessToken: "later-token"}, "", "")
	if err != nil || cat.Source != core.SourceLive || len(cat.Models) != 1 || cat.Models[0].ID != "catalog-after-wait" {
		t.Fatalf("subsequent Get from cache: %+v err=%v", cat, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("released/follow-up Gets should reuse cache, calls=%d", calls.Load())
	}
}
