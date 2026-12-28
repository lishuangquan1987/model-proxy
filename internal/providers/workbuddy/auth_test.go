package workbuddy

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
)

type authTestEnv struct {
	Root          string
	Home          string
	LocalAppData  string
	AppData       string
	XDGConfigHome string
	XDGDataHome   string
}

// isolateAuthEnv 把三端可能读到的目录和覆盖变量全部指向临时目录，测试不接触真实凭据。
func isolateAuthEnv(t *testing.T) authTestEnv {
	t.Helper()
	root := t.TempDir()
	env := authTestEnv{
		Root:          root,
		Home:          filepath.Join(root, "home"),
		LocalAppData:  filepath.Join(root, "local"),
		AppData:       filepath.Join(root, "appdata"),
		XDGConfigHome: filepath.Join(root, "xdg-config"),
		XDGDataHome:   filepath.Join(root, "xdg-data"),
	}
	for _, dir := range []string{env.Home, env.LocalAppData, env.AppData, env.XDGConfigHome, env.XDGDataHome} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", env.Home)
	t.Setenv("USERPROFILE", env.Home)
	t.Setenv("LOCALAPPDATA", env.LocalAppData)
	t.Setenv("APPDATA", env.AppData)
	t.Setenv("XDG_CONFIG_HOME", env.XDGConfigHome)
	t.Setenv("XDG_DATA_HOME", env.XDGDataHome)
	t.Setenv("WORKBUDDY_AUTH_FILE", "")
	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")
	return env
}

func writeAuthFile(t *testing.T, path string, doc any, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func autoAuthDirs(t *testing.T, env authTestEnv) []string {
	t.Helper()
	dirs := authCandidateDirsFor(runtime.GOOS, env.Home, os.Getenv)
	if len(dirs) == 0 {
		t.Skip("no automatic WorkBuddy auth directories on this platform")
	}
	return dirs
}

func authCacheFileIn(dir string) string {
	return filepath.Join(dir, "auth-cache.json")
}

func TestLoadFlatPlaintextNormalizesSecondsAndDoesNotWrite(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "flat-auth.info")
	writeAuthFile(t, path, map[string]any{
		"accessToken":      "synthetic-flat-access",
		"refreshToken":     "synthetic-flat-refresh",
		"expiresAt":        1900000000,
		"refreshExpiresAt": 1900003600,
		"domain":           "cn.example.test",
		"uid":              "synthetic-uid-flat",
		"enterpriseId":     "synthetic-enterprise-flat",
	}, time.Time{})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	store := &AuthStore{authFile: path}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "synthetic-flat-access" || got.RefreshToken != "synthetic-flat-refresh" {
		t.Fatal("flat token fields were not parsed")
	}
	if got.ExpiresAt != 1900000000000 || got.RefreshExpiresAt != 1900003600000 {
		t.Fatalf("second timestamps were not normalized to milliseconds: %d %d", got.ExpiresAt, got.RefreshExpiresAt)
	}
	if got.Domain != "cn.example.test" || got.UID != "synthetic-uid-flat" || got.EnterpriseID != "synthetic-enterprise-flat" {
		t.Fatal("flat metadata fields were not parsed")
	}
	if got.SourcePath != path {
		t.Fatal("SourcePath should point at the loaded file")
	}
	if got.Encrypted {
		t.Fatal("plaintext credentials must not be marked encrypted")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("Load must not modify the desktop auth file")
	}
}

func TestLoadNestedMilliseconds(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "nested-auth.info")
	writeAuthFile(t, path, map[string]any{
		"auth": map[string]any{
			"accessToken":      "synthetic-nested-access",
			"refreshToken":     "synthetic-nested-refresh",
			"expiresAt":        int64(1900000000000),
			"refreshExpiresAt": int64(1900003600000),
			"domain":           "nested.example.test",
		},
		"account": map[string]any{
			"uid":          "synthetic-uid-nested",
			"enterpriseId": "synthetic-enterprise-nested",
		},
		// 顶层同名字段是诱饵：嵌套结构存在时必须使用嵌套字段。
		"accessToken": "synthetic-decoy",
		"uid":         "synthetic-decoy-uid",
	}, time.Time{})

	store := &AuthStore{authFile: path}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "synthetic-nested-access" || got.RefreshToken != "synthetic-nested-refresh" {
		t.Fatal("nested token fields were not parsed")
	}
	if got.ExpiresAt != 1900000000000 || got.RefreshExpiresAt != 1900003600000 {
		t.Fatal("millisecond timestamps should be kept unchanged")
	}
	if got.Domain != "nested.example.test" || got.UID != "synthetic-uid-nested" || got.EnterpriseID != "synthetic-enterprise-nested" {
		t.Fatal("nested metadata fields were not parsed")
	}
	if got.Encrypted {
		t.Fatal("plaintext nested credentials must not be marked encrypted")
	}
}

func encryptedTestLocator(t *testing.T, calls *atomic.Int32) *ElectronLocator {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"version": 1, "atRestSecretKey": syntheticAtRestSecret})
	if err != nil {
		t.Fatal(err)
	}
	return &ElectronLocator{
		locate: func(context.Context) (string, error) { return "synthetic-electron", nil },
		run: func(context.Context, string) ([]byte, error) {
			if calls != nil {
				calls.Add(1)
			}
			return payload, nil
		},
	}
}

func TestLoadDecryptsAccessAndRefreshTokens(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hexDecodeForTest("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	nonce2, err := hexDecodeForTest("00112233445566778899aabc")
	if err != nil {
		t.Fatal(err)
	}
	accessPlain := "synthetic-encrypted-access"
	refreshPlain := "synthetic-encrypted-refresh"
	accessEnv := sealSyntheticEnvelope(t, key, 1, nonce, accessPlain)
	refreshEnv := sealSyntheticEnvelope(t, key, 1, nonce2, refreshPlain)

	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "encrypted-auth.info")
	writeAuthFile(t, path, map[string]any{
		"accessToken":  encryptedValue(t, float64(1), accessEnv),
		"refreshToken": encryptedValue(t, float64(1), refreshEnv),
		"expiresAt":    int64(1900000000000),
		"domain":       "cn.example.test",
		"uid":          "synthetic-uid-encrypted",
	}, time.Time{})

	var calls atomic.Int32
	store := &AuthStore{authFile: path, locator: encryptedTestLocator(t, &calls)}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != accessPlain || got.RefreshToken != refreshPlain {
		t.Fatal("encrypted token fields were not decrypted")
	}
	if !got.Encrypted {
		t.Fatal("decrypted credentials should be marked encrypted")
	}
	if got.SourcePath != path {
		t.Fatal("SourcePath should point at the encrypted file")
	}
	if calls.Load() != 1 {
		t.Fatal("both tokens should share one at-rest key lookup")
	}
}

func TestLoadDetectsEncryptedRefreshTokenWithoutEncryptedAccessToken(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hexDecodeForTest("00112233445566778899aabc")
	if err != nil {
		t.Fatal(err)
	}
	const refreshPlain = "synthetic-refresh-only-encrypted"
	refreshEnv := sealSyntheticEnvelope(t, key, 1, nonce, refreshPlain)

	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "refresh-encrypted-auth.info")
	writeAuthFile(t, path, map[string]any{
		"accessToken":  "synthetic-plain-access",
		"refreshToken": encryptedValue(t, float64(1), refreshEnv),
		"expiresAt":    int64(1900000000000),
		"domain":       "cn.example.test",
	}, time.Time{})

	var calls atomic.Int32
	store := &AuthStore{authFile: path, locator: encryptedTestLocator(t, &calls)}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "synthetic-plain-access" || got.RefreshToken != refreshPlain {
		t.Fatal("encrypted refreshToken should be detected and decrypted")
	}
	if !got.Encrypted {
		t.Fatal("encrypted refreshToken should mark the credential as encrypted")
	}
	if calls.Load() != 1 {
		t.Fatal("encrypted refreshToken should trigger the at-rest key lookup")
	}
}

func hexDecodeForTest(s string) ([]byte, error) {
	return hex.DecodeString(s)
}

func TestLoadReloadsWhenDesktopFileChanges(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "changing-auth.info")
	expires := time.Now().Add(10 * time.Hour).UnixMilli()
	writeAuthFile(t, path, map[string]any{
		"accessToken": "synthetic-access-account-a", "refreshToken": "synthetic-refresh-a",
		"expiresAt": expires, "domain": "cn.example.test", "uid": "uid-account-a",
	}, time.Now().Add(-time.Hour))
	store := &AuthStore{authFile: path}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.UID != "uid-account-a" || got.AccessToken != "synthetic-access-account-a" {
		t.Fatal("initial load should use the desktop credential")
	}

	writeAuthFile(t, path, map[string]any{
		"accessToken": "synthetic-access-account-b", "refreshToken": "synthetic-refresh-b",
		"expiresAt": expires, "domain": "cn.example.test", "uid": "uid-account-b",
	}, time.Now())
	got, err = store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.UID != "uid-account-b" || got.AccessToken != "synthetic-access-account-b" {
		t.Fatal("a changed desktop file should invalidate the in-memory fast path and switch accounts")
	}
}

func TestLoadFreshInMemoryCacheAvoidsSourceReads(t *testing.T) {
	env := isolateAuthEnv(t)
	other := filepath.Join(env.Root, "other-account.info")
	writeAuthFile(t, other, map[string]any{
		"accessToken": "synthetic-other-access", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
		"domain": "cn.example.test", "uid": "uid-other",
	}, time.Time{})
	t.Setenv("WORKBUDDY_AUTH_FILE", other)

	cache := &Auth{
		AccessToken: "synthetic-injected-cache", RefreshToken: "synthetic-injected-refresh",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test", UID: "uid-injected",
	}
	store := &AuthStore{cache: cache}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != cache {
		t.Fatal("a fresh injected in-memory credential should be returned without re-reading configured sources")
	}
}

func TestLoadExplicitMissingPreemptsFreshInMemoryCache(t *testing.T) {
	env := isolateAuthEnv(t)
	freshCache := &Auth{
		AccessToken: "synthetic-injected-cache", RefreshToken: "synthetic-injected-refresh",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test",
	}
	store := &AuthStore{cache: freshCache, authFile: filepath.Join(env.Root, "missing-override.info")}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("a missing explicit authFile must still be an error when a fresh memory cache is present")
	}

	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(env.Root, "missing-env.info"))
	store = &AuthStore{cache: freshCache}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("a missing WORKBUDDY_AUTH_FILE must still be an error when a fresh memory cache is present")
	}
}

func TestLoadAfterRefreshKeepsRefreshedTokenWithEmptyCacheDir(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "refresh-without-cache-dir.info")
	writeAuthFile(t, path, map[string]any{
		"accessToken": "old-access-synthetic", "refreshToken": "old-refresh-synthetic",
		"expiresAt": int64(1900000000000), "domain": "cn.example.test", "uid": "uid-refresh",
	}, time.Time{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"accessToken":"renewed-access-synthetic","expiresIn":3600}}`)
	}))
	defer srv.Close()

	store := &AuthStore{authFile: path, baseURL: srv.URL, client: srv.Client()}
	if _, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	refreshed, err := store.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.AccessToken != "renewed-access-synthetic" {
		t.Fatal("refresh should update the in-memory credential")
	}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "renewed-access-synthetic" {
		t.Fatal("Load should not discard the refreshed token when no cache directory is configured")
	}
}

func TestLoadExplicitPathMissingAfterSuccessfulLoadIsError(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "vanishing.info")
	writeAuthFile(t, path, map[string]any{
		"accessToken": "synthetic-vanishing-access", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
		"domain": "cn.example.test",
	}, time.Time{})
	store := &AuthStore{authFile: path}
	if _, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("an explicit authFile that disappears must still return an error despite the fresh memory cache")
	}
}

func TestLoadUsesMemoryWhenAutoDetectedFileDisappears(t *testing.T) {
	env := isolateAuthEnv(t)
	dir := autoAuthDirs(t, env)[0]
	path := filepath.Join(dir, activeAuthFileName)
	writeAuthFile(t, path, map[string]any{
		"accessToken": "synthetic-auto-vanishing-access", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
		"domain": "cn.example.test",
	}, time.Time{})
	store := &AuthStore{}
	first, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != first.AccessToken {
		t.Fatal("auto-detected credential disappearing should fall back to the last loaded in-memory credential")
	}
}

func TestLoadRejectsGlobalDomain(t *testing.T) {
	for _, domain := range []string{"workbuddy.ai", "www.workbuddy.ai", "A.B.WORKBUDDY.AI"} {
		t.Run(domain, func(t *testing.T) {
			env := isolateAuthEnv(t)
			path := filepath.Join(env.Root, "global-auth.info")
			writeAuthFile(t, path, map[string]any{
				"accessToken": "synthetic-global-access",
				"expiresAt":   int64(1900000000000),
				"domain":      domain,
			}, time.Time{})
			store := &AuthStore{authFile: path}
			if _, err := store.Load(context.Background()); err == nil {
				t.Fatal("Global credentials must be rejected")
			} else if !strings.Contains(err.Error(), "global edition") || !strings.Contains(err.Error(), "国内版") {
				t.Fatalf("Global rejection should be explicit: %v", err)
			}
		})
	}

	t.Run("encrypted global rejected before Electron lookup", func(t *testing.T) {
		key, err := deriveKey(syntheticAtRestSecret)
		if err != nil {
			t.Fatal(err)
		}
		nonce, err := hexDecodeForTest("00112233445566778899aabb")
		if err != nil {
			t.Fatal(err)
		}
		env := isolateAuthEnv(t)
		path := filepath.Join(env.Root, "global-encrypted-auth.info")
		writeAuthFile(t, path, map[string]any{
			"accessToken": encryptedValue(t, float64(1), sealSyntheticEnvelope(t, key, 1, nonce, "synthetic-global-plain")),
			"domain":      "workbuddy.ai",
		}, time.Time{})
		var calls atomic.Int32
		store := &AuthStore{authFile: path, locator: &ElectronLocator{
			locate: func(context.Context) (string, error) {
				calls.Add(1)
				return "", errors.New("must not be called")
			},
			run: func(context.Context, string) ([]byte, error) {
				calls.Add(1)
				return nil, errors.New("must not be called")
			},
		}}
		if _, err := store.Load(context.Background()); err == nil {
			t.Fatal("encrypted Global credentials must be rejected")
		}
		if calls.Load() != 0 {
			t.Fatal("Global rejection should happen before launching Electron")
		}
	})
}

func TestIsGlobalDomainIsStrict(t *testing.T) {
	cases := map[string]bool{
		"":                     false,
		"workbuddy.ai":         true,
		"www.workbuddy.ai":     true,
		"a.b.workbuddy.ai":     true,
		"WORKBUDDY.AI":         true,
		" workbuddy.ai ":       true,
		"workbuddy.ai.":        true,
		"evilworkbuddy.ai":     false,
		"notworkbuddy.ai":      false,
		"xworkbuddy.ai":        false,
		"workbuddy.ai.evil":    false,
		"workbuddy.ai.cn":      false,
		"workbuddy.ai@evil.io": false,
		"cn.example.test":      false,
	}
	for domain, want := range cases {
		if got := isGlobalDomain(domain); got != want {
			t.Errorf("isGlobalDomain(%q) = %v, want %v", domain, got, want)
		}
	}
}

func TestLoadOverrideAndEnvPriorityAreStrict(t *testing.T) {
	env := isolateAuthEnv(t)
	dirs := autoAuthDirs(t, env)
	now := time.Now()
	autoPath := filepath.Join(dirs[0], activeAuthFileName)
	writeAuthFile(t, autoPath, map[string]any{
		"accessToken": "synthetic-auto-access", "expiresAt": int64(1900000000000), "uid": "uid-auto",
	}, now)
	envPath := filepath.Join(env.Root, "env-auth.info")
	writeAuthFile(t, envPath, map[string]any{
		"accessToken": "synthetic-env-access", "expiresAt": int64(1900000000000), "uid": "uid-env",
	}, now.Add(-time.Hour))
	overridePath := filepath.Join(env.Root, "override-auth.info")
	writeAuthFile(t, overridePath, map[string]any{
		"accessToken": "synthetic-override-access", "expiresAt": int64(1900000000000), "uid": "uid-override",
	}, now.Add(-2*time.Hour))

	t.Setenv("WORKBUDDY_AUTH_FILE", envPath)
	store := &AuthStore{authFile: overridePath}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.SourcePath != overridePath || got.AccessToken != "synthetic-override-access" {
		t.Fatal("explicit override must beat the environment and auto-detection")
	}

	store = &AuthStore{}
	got, err = store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.SourcePath != envPath || got.AccessToken != "synthetic-env-access" {
		t.Fatal("WORKBUDDY_AUTH_FILE must beat auto-detection regardless of mtime")
	}

	missingOverride := filepath.Join(env.Root, "missing-override.info")
	store = &AuthStore{authFile: missingOverride}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("a missing explicit authFile must return an error instead of falling back to env/auto")
	}

	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(env.Root, "missing-env.info"))
	store = &AuthStore{}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("a missing WORKBUDDY_AUTH_FILE must return an error instead of falling back to auto")
	}

	// 显式指定的路径是目录时同样直接失败。
	t.Setenv("WORKBUDDY_AUTH_FILE", "")
	store = &AuthStore{authFile: dirs[0]}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("a directory supplied as authFile must be rejected")
	}
	if _, err := pickAuthFileWithOverride(missingOverride); err == nil {
		t.Fatal("pickAuthFileWithOverride should reject a missing explicit path")
	}
}

func TestLoadExplicitMissingDoesNotFallBackToOwnCache(t *testing.T) {
	env := isolateAuthEnv(t)
	cacheDir := filepath.Join(env.Root, "cache")
	writeAuthFile(t, authCacheFileIn(cacheDir), Auth{
		AccessToken: "synthetic-cached-access", RefreshToken: "synthetic-cached-refresh",
		ExpiresAt: 1900000000000, UID: "uid-cached", SourcePath: "synthetic-source",
	}, time.Time{})
	store := &AuthStore{authFile: filepath.Join(env.Root, "missing.info"), cacheDir: cacheDir}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("missing explicit authFile must not silently use the provider's own cache")
	}
}

func TestAutoDetectionPicksNewestCandidate(t *testing.T) {
	env := isolateAuthEnv(t)
	dirs := autoAuthDirs(t, env)
	now := time.Now()
	paths := make([]string, 0, len(dirs))
	for i, dir := range dirs {
		p := filepath.Join(dir, activeAuthFileName)
		writeAuthFile(t, p, map[string]any{
			"accessToken": fmt.Sprintf("synthetic-auto-%d", i),
			"expiresAt":   int64(1900000000000),
		}, now.Add(time.Duration(i-10)*time.Hour))
		paths = append(paths, p)
	}
	want := paths[len(paths)-1]
	got, err := pickAuthFileWithOverride("")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("auto-detection should pick the most recently modified auth file")
	}
	store := &AuthStore{}
	auth, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if auth.SourcePath != want {
		t.Fatal("Load should use the newest auto-detected auth file")
	}
}

func TestAutoDetectionHistoryFallbackIgnoresGlobalAI(t *testing.T) {
	historyOld := "workbuddy-desktop.1700000000.111.aaaa.info"
	historyNew := "workbuddy-desktop.1700000001.222.bbbb.info"

	t.Run("history when active missing", func(t *testing.T) {
		env := isolateAuthEnv(t)
		dir := autoAuthDirs(t, env)[0]
		now := time.Now()
		writeAuthFile(t, filepath.Join(dir, historyOld), map[string]any{
			"accessToken": "synthetic-history-old", "expiresAt": int64(1900000000000),
		}, now.Add(-2*time.Hour))
		writeAuthFile(t, filepath.Join(dir, historyNew), map[string]any{
			"accessToken": "synthetic-history-new", "expiresAt": int64(1900000000000),
		}, now.Add(-time.Hour))
		writeAuthFile(t, filepath.Join(dir, "workbuddy-desktop-ai.info"), map[string]any{
			"accessToken": "synthetic-global", "expiresAt": int64(1900000000000),
		}, now)

		got, err := pickAuthFileWithOverride("")
		if err != nil {
			t.Fatal(err)
		}
		if got != filepath.Join(dir, historyNew) {
			t.Fatal("missing active file should fall back to the newest same-directory history snapshot")
		}
	})

	t.Run("active file wins over history in same directory", func(t *testing.T) {
		env := isolateAuthEnv(t)
		dir := autoAuthDirs(t, env)[0]
		now := time.Now()
		active := filepath.Join(dir, activeAuthFileName)
		writeAuthFile(t, active, map[string]any{
			"accessToken": "synthetic-active", "expiresAt": int64(1900000000000),
		}, now.Add(-3*time.Hour))
		writeAuthFile(t, filepath.Join(dir, historyNew), map[string]any{
			"accessToken": "synthetic-history", "expiresAt": int64(1900000000000),
		}, now.Add(-time.Hour))

		got, err := pickAuthFileWithOverride("")
		if err != nil {
			t.Fatal(err)
		}
		if got != active {
			t.Fatal("an existing active file should suppress history snapshots in the same directory")
		}
	})

	t.Run("global-only file is ignored", func(t *testing.T) {
		env := isolateAuthEnv(t)
		dir := autoAuthDirs(t, env)[0]
		writeAuthFile(t, filepath.Join(dir, "workbuddy-desktop-ai.info"), map[string]any{
			"accessToken": "synthetic-global", "expiresAt": int64(1900000000000),
		}, time.Now())
		if _, err := pickAuthFileWithOverride(""); !errors.Is(err, errAuthFileAutoNotFound) {
			t.Fatalf("auto-detection should ignore the Global auth file: %v", err)
		}
	})
}

func TestIsHistorySnapshotName(t *testing.T) {
	cases := map[string]bool{
		"workbuddy-desktop.info":                     false,
		"workbuddy-desktop-ai.info":                  false,
		"workbuddy-desktop-ai.1700000000.1.aa.info":  false,
		"workbuddy-desktop.1700000000.1.aa.info":     true,
		"workbuddy-desktop.1700000000.1.aa.info.bak": false,
		"other.info": false,
	}
	for name, want := range cases {
		if got := isHistorySnapshotName(name); got != want {
			t.Errorf("isHistorySnapshotName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestAuthCandidateDirsForPlatforms(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	local := filepath.Join(base, "local")
	appdata := filepath.Join(base, "appdata")
	xdgConfig := filepath.Join(base, "xdg-config")
	xdgData := filepath.Join(base, "xdg-data")
	env := func(vals map[string]string) func(string) string {
		return func(k string) string { return vals[k] }
	}
	buddy := func(dir string) string {
		return filepath.Join(dir, "CodeBuddyExtension", "Data", "Public", "auth")
	}

	win := authCandidateDirsFor("windows", home, env(map[string]string{"LOCALAPPDATA": local, "APPDATA": appdata}))
	wantWin := []string{buddy(local), buddy(appdata), filepath.Join(home, ".workbuddy", "auth")}
	if !reflect.DeepEqual(win, wantWin) {
		t.Fatalf("windows auth dirs = %v, want %v", win, wantWin)
	}

	mac := authCandidateDirsFor("darwin", home, env(nil))
	wantMac := []string{filepath.Join(home, "Library", "Application Support", "CodeBuddyExtension", "Data", "Public", "auth")}
	if !reflect.DeepEqual(mac, wantMac) {
		t.Fatalf("darwin auth dirs = %v, want %v", mac, wantMac)
	}

	linux := authCandidateDirsFor("linux", home, env(map[string]string{"XDG_CONFIG_HOME": xdgConfig, "XDG_DATA_HOME": xdgData}))
	wantLinux := []string{buddy(xdgConfig), buddy(xdgData), filepath.Join(home, ".workbuddy", "auth")}
	if !reflect.DeepEqual(linux, wantLinux) {
		t.Fatalf("linux auth dirs = %v, want %v", linux, wantLinux)
	}

	linuxDefaults := authCandidateDirsFor("linux", home, env(nil))
	wantLinuxDefaults := []string{
		buddy(filepath.Join(home, ".config")),
		buddy(filepath.Join(home, ".local", "share")),
		filepath.Join(home, ".workbuddy", "auth"),
	}
	if !reflect.DeepEqual(linuxDefaults, wantLinuxDefaults) {
		t.Fatalf("linux default auth dirs = %v, want %v", linuxDefaults, wantLinuxDefaults)
	}
}

func TestLoadUsesOwnCacheWhenAutoDetectionFindsNothing(t *testing.T) {
	env := isolateAuthEnv(t)
	cacheDir := filepath.Join(env.Root, "cache")
	want := Auth{
		AccessToken: "synthetic-cached-access", RefreshToken: "synthetic-cached-refresh",
		ExpiresAt: 1900000000000, RefreshExpiresAt: 1900003600000,
		Domain: "cn.example.test", UID: "uid-cached", EnterpriseID: "ent-cached",
		SourcePath: "synthetic-original-path",
	}
	writeAuthFile(t, authCacheFileIn(cacheDir), want, time.Time{})
	store := &AuthStore{cacheDir: cacheDir}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != want.AccessToken || got.RefreshToken != want.RefreshToken || got.UID != want.UID {
		t.Fatal("own auth-cache should be read when auto-detection finds no desktop credentials")
	}
	if store.cache == nil {
		t.Fatal("Load should keep the chosen auth in memory")
	}

	empty := &AuthStore{cacheDir: filepath.Join(env.Root, "empty-cache")}
	if _, err := empty.Load(context.Background()); !errors.Is(err, errAuthFileAutoNotFound) {
		t.Fatalf("no desktop credentials and no own cache should report auto-detection miss: %v", err)
	}
}

func TestLoadOnlyTightensExistingCachePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows DACL migration is covered by auth_acl_windows_test.go")
	}
	env := isolateAuthEnv(t)
	cacheDir := filepath.Join(env.Root, "legacy-cache")
	cachePath := authCacheFileIn(cacheDir)
	writeAuthFile(t, cachePath, Auth{
		AccessToken: "synthetic-legacy-cache-access", RefreshToken: "synthetic-legacy-cache-refresh",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test", UID: "uid-legacy-cache",
	}, time.Time{})
	if err := os.Chmod(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cachePath, 0644); err != nil {
		t.Fatal(err)
	}

	store := &AuthStore{cacheDir: cacheDir}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "synthetic-legacy-cache-access" || got.RefreshToken != "synthetic-legacy-cache-refresh" {
		t.Fatal("Load did not return the existing legacy cache credential")
	}
	if st, err := os.Stat(cacheDir); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0700 {
		t.Fatalf("legacy cache directory mode = %o, want 0700", st.Mode().Perm())
	}
	if st, err := os.Stat(cachePath); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0600 {
		t.Fatalf("legacy cache file mode = %o, want 0600", st.Mode().Perm())
	}
}

func TestLoadChoosesBetweenDesktopAndOwnCache(t *testing.T) {
	future := time.Now().Add(2 * time.Hour).UnixMilli()

	desktopDoc := func(uid, access string, expiresAt, refreshExpiresAt int64) map[string]any {
		return map[string]any{
			"accessToken": access, "refreshToken": "synthetic-desktop-refresh",
			"expiresAt": expiresAt, "refreshExpiresAt": refreshExpiresAt,
			"domain": "cn.example.test", "uid": uid, "enterpriseId": "synthetic-enterprise",
		}
	}

	t.Run("same uid prefers longer refresh lifetime", func(t *testing.T) {
		env := isolateAuthEnv(t)
		cacheDir := filepath.Join(env.Root, "cache")
		writeAuthFile(t, authCacheFileIn(cacheDir), Auth{
			AccessToken: "synthetic-cache-access", RefreshToken: "synthetic-cache-refresh",
			ExpiresAt: future, RefreshExpiresAt: future + 3600_000,
			Domain: "cn.example.test", UID: "uid-same", EnterpriseID: "synthetic-enterprise",
			SourcePath: "synthetic-cache-source",
		}, time.Now())
		desktop := filepath.Join(env.Root, "desktop.info")
		writeAuthFile(t, desktop, desktopDoc("uid-same", "synthetic-desktop-access", future, future+60_000), time.Now().Add(-time.Hour))

		store := &AuthStore{authFile: desktop, cacheDir: cacheDir}
		got, err := store.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.AccessToken != "synthetic-cache-access" || got.RefreshExpiresAt != future+3600_000 {
			t.Fatal("same UID with longer refresh token lifetime should use the refreshed cache")
		}
	})

	t.Run("same uid prefers newer access token when refresh lifetime ties", func(t *testing.T) {
		env := isolateAuthEnv(t)
		cacheDir := filepath.Join(env.Root, "cache")
		writeAuthFile(t, authCacheFileIn(cacheDir), Auth{
			AccessToken: "synthetic-cache-access", RefreshToken: "synthetic-cache-refresh",
			ExpiresAt: future, RefreshExpiresAt: future + 3600_000,
			Domain: "cn.example.test", UID: "uid-same", EnterpriseID: "synthetic-enterprise",
		}, time.Now())
		desktop := filepath.Join(env.Root, "desktop.info")
		writeAuthFile(t, desktop, desktopDoc("uid-same", "synthetic-desktop-access", future+600_000, future+3600_000), time.Now().Add(-time.Hour))

		store := &AuthStore{authFile: desktop, cacheDir: cacheDir}
		got, err := store.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.AccessToken != "synthetic-desktop-access" {
			t.Fatal("same UID with a newer access token should use the desktop credential")
		}
	})

	t.Run("different uid always uses desktop", func(t *testing.T) {
		env := isolateAuthEnv(t)
		cacheDir := filepath.Join(env.Root, "cache")
		writeAuthFile(t, authCacheFileIn(cacheDir), Auth{
			AccessToken: "synthetic-cache-access", RefreshToken: "synthetic-cache-refresh",
			ExpiresAt: future + 3600_000, RefreshExpiresAt: future + 7200_000,
			Domain: "cn.example.test", UID: "uid-old-account",
		}, time.Now())
		desktop := filepath.Join(env.Root, "desktop.info")
		writeAuthFile(t, desktop, desktopDoc("uid-new-account", "synthetic-desktop-access", future, future+60_000), time.Now().Add(-time.Hour))

		store := &AuthStore{authFile: desktop, cacheDir: cacheDir}
		got, err := store.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.AccessToken != "synthetic-desktop-access" || got.UID != "uid-new-account" {
			t.Fatal("a changed UID should discard the stale cache in favour of desktop credentials")
		}
	})

	t.Run("same uid equal timestamps prefers newer cache file mtime", func(t *testing.T) {
		env := isolateAuthEnv(t)
		cacheDir := filepath.Join(env.Root, "cache")
		cachePath := authCacheFileIn(cacheDir)
		writeAuthFile(t, cachePath, Auth{
			AccessToken: "synthetic-cache-access", RefreshToken: "synthetic-cache-refresh",
			ExpiresAt: future, RefreshExpiresAt: future + 3600_000,
			Domain: "cn.example.test", UID: "uid-same", EnterpriseID: "synthetic-enterprise",
		}, time.Now())
		desktop := filepath.Join(env.Root, "desktop.info")
		writeAuthFile(t, desktop, desktopDoc("uid-same", "synthetic-desktop-access", future, future+3600_000), time.Now().Add(-time.Hour))
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(desktop, old, old); err != nil {
			t.Fatal(err)
		}

		store := &AuthStore{authFile: desktop, cacheDir: cacheDir}
		got, err := store.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.AccessToken != "synthetic-cache-access" {
			t.Fatal("equal timestamps should fall back to the most recently modified source")
		}
	})

	t.Run("encrypted desktop without refresh token is authoritative", func(t *testing.T) {
		key, err := deriveKey(syntheticAtRestSecret)
		if err != nil {
			t.Fatal(err)
		}
		nonce, err := hexDecodeForTest("00112233445566778899aabb")
		if err != nil {
			t.Fatal(err)
		}
		env := isolateAuthEnv(t)
		cacheDir := filepath.Join(env.Root, "cache")
		writeAuthFile(t, authCacheFileIn(cacheDir), Auth{
			AccessToken: "synthetic-cache-access", RefreshToken: "synthetic-cache-refresh",
			ExpiresAt: future + 3600_000, RefreshExpiresAt: future + 7200_000,
			Domain: "cn.example.test", UID: "uid-same",
		}, time.Now())
		const desktopPlain = "synthetic-encrypted-desktop-access"
		desktop := filepath.Join(env.Root, "desktop.info")
		writeAuthFile(t, desktop, map[string]any{
			"accessToken": encryptedValue(t, float64(1), sealSyntheticEnvelope(t, key, 1, nonce, desktopPlain)),
			"expiresAt":   future, "refreshExpiresAt": future + 3600_000,
			"domain": "cn.example.test", "uid": "uid-same",
		}, time.Now().Add(-time.Hour))

		var calls atomic.Int32
		store := &AuthStore{authFile: desktop, cacheDir: cacheDir, locator: encryptedTestLocator(t, &calls)}
		got, err := store.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.AccessToken != desktopPlain {
			t.Fatal("encrypted desktop credentials without a readable refresh token should remain authoritative")
		}
	})
}

func TestNormMillis(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int64
	}{
		{"nil", nil, 0},
		{"zero", float64(0), 0},
		{"negative", float64(-5), 0},
		{"seconds float", float64(1900000000), 1900000000000},
		{"milliseconds float", float64(1900000000000), 1900000000000},
		{"seconds int", int(1900000000), 1900000000000},
		{"minutes int64", int64(1900000000000), 1900000000000},
		{"json number seconds", json.Number("1900000000"), 1900000000000},
		{"json number milliseconds", json.Number("1900000000000"), 1900000000000},
		{"string is not a timestamp", "1900000000000", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normMillis(tc.in); got != tc.want {
				t.Fatalf("normMillis(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestRefreshSuccessUpdatesMemoryCacheAndWritesSecureCache(t *testing.T) {
	env := isolateAuthEnv(t)
	desktop := filepath.Join(env.Root, "auth", "workbuddy-desktop.info")
	writeAuthFile(t, desktop, map[string]any{
		"accessToken": "old-access-synthetic", "refreshToken": "old-refresh-synthetic",
		"expiresAt": int64(1900000000000), "refreshExpiresAt": int64(1900009999000),
		"domain": "cn.example.test", "uid": "uid-refresh", "enterpriseId": "ent-refresh",
	}, time.Time{})
	desktopBefore, err := os.ReadFile(desktop)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(env.Root, "provider-cache")

	var mu sync.Mutex
	var seen http.Header
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v2/plugin/auth/token/refresh" {
			t.Errorf("refresh request = %s %s, want POST /v2/plugin/auth/token/refresh", r.Method, r.URL.Path)
		}
		mu.Lock()
		seen = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"accessToken":"new-access-synthetic","refreshToken":"new-refresh-synthetic","expiresIn":3600,"domain":"new-cn.example.test"}}`)
	}))
	defer srv.Close()

	store := &AuthStore{
		authFile: desktop, cacheDir: cacheDir, baseURL: srv.URL,
		appVersion: "9.9.9", cliVersion: "1.2.3",
	}
	loaded, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AccessToken != "old-access-synthetic" {
		t.Fatal("Load should start from the desktop credential")
	}
	if _, err := os.Stat(authCacheFileIn(cacheDir)); !os.IsNotExist(err) {
		t.Fatal("Load must not create the provider auth cache")
	}

	before := time.Now()
	refreshed, err := store.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if calls.Load() != 1 {
		t.Fatalf("refresh should make one request, got %d", calls.Load())
	}
	if refreshed.AccessToken != "new-access-synthetic" || refreshed.RefreshToken != "new-refresh-synthetic" {
		t.Fatal("refresh response tokens were not applied")
	}
	if refreshed.Domain != "new-cn.example.test" {
		t.Fatal("refresh response domain was not applied")
	}
	minExpiry := before.Add(3600*time.Second).UnixMilli() - 2000
	maxExpiry := after.Add(3600*time.Second).UnixMilli() + 2000
	if refreshed.ExpiresAt < minExpiry || refreshed.ExpiresAt > maxExpiry {
		t.Fatalf("expiresIn did not update ExpiresAt to roughly now+3600s: %d", refreshed.ExpiresAt)
	}
	if refreshed.RefreshExpiresAt != 1900009999000 {
		t.Fatal("refresh must preserve refreshExpiresAt")
	}
	if refreshed.UID != "uid-refresh" || refreshed.EnterpriseID != "ent-refresh" || refreshed.SourcePath != desktop {
		t.Fatal("refresh must preserve identity and source metadata")
	}
	if store.cache != refreshed {
		t.Fatal("refreshed credential should become the in-memory cache")
	}

	cachePath := authCacheFileIn(cacheDir)
	cachedBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var cached Auth
	if err := json.Unmarshal(cachedBytes, &cached); err != nil {
		t.Fatal(err)
	}
	if cached.AccessToken != refreshed.AccessToken || cached.RefreshToken != refreshed.RefreshToken ||
		cached.ExpiresAt != refreshed.ExpiresAt || cached.Domain != refreshed.Domain || cached.UID != refreshed.UID {
		t.Fatal("auth-cache.json does not match the refreshed credential")
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(cachePath); err != nil {
			t.Fatal(err)
		} else if st.Mode().Perm() != 0600 {
			t.Fatalf("auth-cache.json mode = %o, want 0600", st.Mode().Perm())
		}
		if st, err := os.Stat(cacheDir); err != nil {
			t.Fatal(err)
		} else if st.Mode().Perm() != 0700 {
			t.Fatalf("cache directory mode = %o, want 0700", st.Mode().Perm())
		}
	}

	desktopAfter, err := os.ReadFile(desktop)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(desktopBefore, desktopAfter) {
		t.Fatal("Refresh must never write back to the desktop auth file")
	}

	mu.Lock()
	headers := seen
	mu.Unlock()
	if headers.Get("X-Refresh-Token") != "old-refresh-synthetic" {
		t.Fatal("refresh request must carry X-Refresh-Token")
	}
	if headers.Get("X-Auth-Refresh-Source") != "workbuddy" {
		t.Fatal("refresh request must carry X-Auth-Refresh-Source: workbuddy")
	}
	if headers.Get("Authorization") != "Bearer old-access-synthetic" {
		t.Fatal("refresh request must carry the current Authorization header")
	}
	if headers.Get("X-User-Id") != "uid-refresh" || headers.Get("X-Enterprise-Id") != "ent-refresh" || headers.Get("X-Domain") != "cn.example.test" {
		t.Fatal("refresh request must carry the identity headers")
	}
	if headers.Get("X-IDE-Type") != "WorkBuddy" || headers.Get("X-IDE-Name") != "WorkBuddy" || headers.Get("X-IDE-Version") != "9.9.9" || headers.Get("X-Product") != "SaaS" {
		t.Fatal("refresh request must carry the client identity headers")
	}
	if headers.Get("User-Agent") != "WorkBuddy/9.9.9 WorkBuddy/9.9.9 CLI/1.2.3" {
		t.Fatalf("refresh User-Agent = %q", headers.Get("User-Agent"))
	}
}

func TestRefreshUsesDefaultClientAndFallbackIdentityHeaders(t *testing.T) {
	var mu sync.Mutex
	var seen http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Clone()
		mu.Unlock()
		_, _ = io.WriteString(w, `{"data":{"accessToken":"new-access-synthetic","expiresIn":60}}`)
	}))
	defer srv.Close()

	store := &AuthStore{
		baseURL: srv.URL,
		cache:   &Auth{AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh"},
	}
	got, err := store.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "new-access-synthetic" || got.RefreshToken != "synthetic-refresh" {
		t.Fatal("refresh should work with the default HTTP client and preserve an omitted refresh token")
	}

	mu.Lock()
	headers := seen
	mu.Unlock()
	if headers.Get("X-No-User-Id") != "1" || headers.Get("X-No-Enterprise-Id") != "1" || headers.Get("X-No-Department-Info") != "1" {
		t.Fatal("refresh should carry the X-No-* fallback identity headers when identity fields are empty")
	}
	if headers.Get("X-User-Id") != "" || headers.Get("X-Enterprise-Id") != "" || headers.Get("X-Domain") != "" {
		t.Fatal("refresh must not invent identity values")
	}
	if headers.Get("X-IDE-Version") != "5.9.3" || headers.Get("User-Agent") != "WorkBuddy/5.9.3 WorkBuddy/5.9.3" {
		t.Fatalf("refresh should use conservative defaults for missing versions: %q", headers.Get("User-Agent"))
	}
}

func TestRefreshFailureDoesNotUpdateMemoryOrCache(t *testing.T) {
	old := Auth{
		AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
		ExpiresAt: 1900000000000, RefreshExpiresAt: 1900009999000,
		Domain: "cn.example.test", UID: "uid-refresh", EnterpriseID: "ent-refresh",
		SourcePath: "synthetic-source-path",
	}
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{
			name: "server error with token-like body", status: http.StatusInternalServerError,
			body:    `{"error":"synthetic-server-echo old-refresh-synthetic old-access-synthetic"}`,
			wantErr: "HTTP 500",
		},
		{
			name: "missing access token", status: http.StatusOK,
			body:    `{"data":{"refreshToken":"synthetic-new-refresh","expiresIn":3600}}`,
			wantErr: "accessToken",
		},
		{name: "malformed json", status: http.StatusOK, body: `{"data":`, wantErr: "decode"},
		{
			name: "global domain response", status: http.StatusOK,
			body:    `{"data":{"accessToken":"synthetic-new-access","expiresIn":3600,"domain":"www.workbuddy.ai"}}`,
			wantErr: "global edition",
		},
		{
			name: "missing expiresIn", status: http.StatusOK,
			body:    `{"data":{"accessToken":"synthetic-new-access"}}`,
			wantErr: "expiresIn",
		},
		{
			name: "zero expiresIn", status: http.StatusOK,
			body:    `{"data":{"accessToken":"synthetic-new-access","expiresIn":0}}`,
			wantErr: "expiresIn",
		},
		{
			name: "negative expiresIn", status: http.StatusOK,
			body:    `{"data":{"accessToken":"synthetic-new-access","expiresIn":-60}}`,
			wantErr: "expiresIn",
		},
		{
			name: "overflowing expiresIn", status: http.StatusOK,
			body:    `{"data":{"accessToken":"synthetic-new-access","expiresIn":1e30}}`,
			wantErr: "expiresIn",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cacheDir := t.TempDir()
			cachePath := authCacheFileIn(cacheDir)
			writeAuthFile(t, cachePath, old, time.Time{})
			beforeBytes, err := os.ReadFile(cachePath)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			cachePtr := new(Auth)
			*cachePtr = old
			store := &AuthStore{baseURL: srv.URL, cacheDir: cacheDir, cache: cachePtr, client: srv.Client()}
			_, refreshErr := store.Refresh(context.Background())
			if refreshErr == nil {
				t.Fatal("failed refresh should return an error")
			}
			if tc.wantErr != "" && !strings.Contains(refreshErr.Error(), tc.wantErr) {
				t.Fatalf("refresh error should mention %q: %v", tc.wantErr, refreshErr)
			}
			if calls.Load() != 1 {
				t.Fatalf("refresh should make one request, got %d", calls.Load())
			}
			if store.cache != cachePtr || *store.cache != old {
				t.Fatal("failed refresh must not replace or mutate the in-memory credential")
			}
			afterBytes, readErr := os.ReadFile(cachePath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !reflect.DeepEqual(beforeBytes, afterBytes) {
				t.Fatal("failed refresh must not rewrite auth-cache.json")
			}
			for _, leaked := range []string{"old-refresh-synthetic", "old-access-synthetic", "synthetic-new-refresh", "synthetic-new-access"} {
				if strings.Contains(refreshErr.Error(), leaked) {
					t.Fatal("refresh error leaked token material")
				}
			}
		})
	}
}

func TestRefreshCacheWriteFailureKeepsRotatedTokenInMemory(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("synthetic-file"), 0600); err != nil {
		t.Fatal(err)
	}
	old := Auth{
		AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
		ExpiresAt: 1900000000000, Domain: "cn.example.test", UID: "uid-refresh",
	}
	cachePtr := new(Auth)
	*cachePtr = old
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"accessToken":"new-access-synthetic","refreshToken":"new-rotated-refresh-synthetic","expiresIn":3600}}`)
	}))
	defer srv.Close()

	store := &AuthStore{baseURL: srv.URL, cacheDir: blocked, cache: cachePtr, client: srv.Client()}
	next, err := store.Refresh(context.Background())
	if err == nil {
		t.Fatal("a cache write failure should be returned instead of silently ignored")
	} else if !strings.Contains(err.Error(), "cache") {
		t.Fatalf("cache write error should be explicit: %v", err)
	}
	if next == nil {
		t.Fatal("cache write failure after a successful refresh should still return the next credential")
	}
	if next.AccessToken != "new-access-synthetic" || next.RefreshToken != "new-rotated-refresh-synthetic" {
		t.Fatal("cache write failure must preserve the new access and rotated refresh token in the returned auth")
	}
	if store.cache != next || store.cache.AccessToken != "new-access-synthetic" || store.cache.RefreshToken != "new-rotated-refresh-synthetic" {
		t.Fatal("cache write failure must keep the rotated token in memory for later use")
	}
}

func TestLoadPrefersMemoryCredentialOverStaleDiskCache(t *testing.T) {
	env := isolateAuthEnv(t)
	now := time.Now()
	desktop := filepath.Join(env.Root, "desktop.info")
	writeAuthFile(t, desktop, Auth{
		AccessToken: "desktop-access", RefreshToken: "desktop-refresh",
		ExpiresAt: now.Add(-2 * time.Hour).UnixMilli(), RefreshExpiresAt: now.Add(2 * time.Hour).UnixMilli(),
		Domain: "cn.example.test", UID: "uid-same",
	}, now.Add(-time.Hour))
	cacheDir := filepath.Join(env.Root, "cache")
	writeAuthFile(t, authCacheFileIn(cacheDir), Auth{
		AccessToken: "stale-disk-access", RefreshToken: "stale-disk-refresh",
		ExpiresAt: now.Add(time.Hour).UnixMilli(), RefreshExpiresAt: now.Add(3 * time.Hour).UnixMilli(),
		Domain: "cn.example.test", UID: "uid-same",
	}, now.Add(-30*time.Minute))
	memory := &Auth{
		AccessToken: "memory-access", RefreshToken: "memory-refresh",
		ExpiresAt: now.Add(4 * time.Minute).UnixMilli(), RefreshExpiresAt: now.Add(4 * time.Hour).UnixMilli(),
		Domain: "cn.example.test", UID: "uid-same",
	}
	info, err := os.Stat(desktop)
	if err != nil {
		t.Fatal(err)
	}
	// This is the state after a successful refresh whose auth-cache write failed: the rotated
	// credential is only in memory and the disk cache still holds a stale earlier refresh.
	store := &AuthStore{
		authFile: desktop, cacheDir: cacheDir, cache: memory, cacheFromLoad: true,
		loadedAuthPath: desktop, loadedAuthInfo: info,
	}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.AccessToken != "memory-access" || got.RefreshToken != "memory-refresh" {
		t.Fatalf("Load regressed to stale credentials: access=%q refresh=%q", got.AccessToken, got.RefreshToken)
	}
	if store.cache != memory {
		t.Fatalf("Load replaced the newer in-memory credential with a stale one")
	}
}

func TestLoadDoesNotLetOtherAccountsMemoryHideCurrentAccountsDiskRefresh(t *testing.T) {
	env := isolateAuthEnv(t)
	now := time.Now()
	desktop := filepath.Join(env.Root, "desktop.info")
	writeAuthFile(t, desktop, Auth{
		AccessToken: "desktop-a-access", RefreshToken: "desktop-a-refresh",
		ExpiresAt: now.Add(-2 * time.Hour).UnixMilli(), RefreshExpiresAt: now.Add(2 * time.Hour).UnixMilli(),
		Domain: "cn.example.test", UID: "uid-a",
	}, now.Add(-time.Hour))
	cacheDir := filepath.Join(env.Root, "cache")
	writeAuthFile(t, authCacheFileIn(cacheDir), Auth{
		AccessToken: "disk-a-access", RefreshToken: "disk-a-refresh",
		ExpiresAt: now.Add(time.Hour).UnixMilli(), RefreshExpiresAt: now.Add(3 * time.Hour).UnixMilli(),
		Domain: "cn.example.test", UID: "uid-a",
	}, now.Add(-30*time.Minute))
	// 账号从 A 切到 B 后切回 A：内存还留着非 fresh 的 B，桌面文件和磁盘 cache 是 A。
	memory := &Auth{
		AccessToken: "memory-b-access", RefreshToken: "memory-b-refresh",
		ExpiresAt: now.Add(4 * time.Minute).UnixMilli(), RefreshExpiresAt: now.Add(4 * time.Hour).UnixMilli(),
		Domain: "cn.example.test", UID: "uid-b",
	}
	info, err := os.Stat(desktop)
	if err != nil {
		t.Fatal(err)
	}
	store := &AuthStore{
		authFile: desktop, cacheDir: cacheDir, cache: memory, cacheFromLoad: true,
		loadedAuthPath: desktop, loadedAuthInfo: info,
	}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.UID != "uid-a" || got.AccessToken != "disk-a-access" || got.RefreshToken != "disk-a-refresh" {
		t.Fatalf("Load = %+v, want fresher uid-a disk credential instead of old uid-b memory or stale desktop", got)
	}
}

func TestRefreshWithoutRefreshToken(t *testing.T) {
	store := &AuthStore{cache: &Auth{AccessToken: "synthetic-access"}}
	if _, err := store.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh without refreshToken should fail")
	}
}

// Close 之后迟到的 Load 不得提交凭据（commitLoaded 门控），Load/Refresh 直接返回 provider_disabled。
func TestClosedAuthStoreRejectsLateLoadCommit(t *testing.T) {
	store := &AuthStore{cache: &Auth{AccessToken: "old-access", RefreshToken: "old-refresh"}}
	snap := authLoadSnapshot{cache: store.cache}
	result := &loadedAuthResult{auth: &Auth{AccessToken: "late-access", RefreshToken: "late-refresh"}}
	store.Close()
	if store.commitLoaded(snap, result) {
		t.Fatal("commitLoaded succeeded after Close")
	}
	store.mu.Lock()
	got := store.cache
	store.mu.Unlock()
	if got == nil || got.AccessToken != "old-access" {
		t.Fatalf("cache changed after closed commitLoaded: %+v", got)
	}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("Load on closed store should fail")
	} else {
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeProviderDisabled {
			t.Fatalf("Load on closed store = %v, want provider_disabled", err)
		}
	}
	if _, err := store.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh on closed store should fail")
	} else {
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != core.CodeProviderDisabled {
			t.Fatalf("Refresh on closed store = %v, want provider_disabled", err)
		}
	}
}

func TestRefreshReplacesExistingCacheFile(t *testing.T) {
	cacheDir := t.TempDir()
	cachePath := authCacheFileIn(cacheDir)
	writeAuthFile(t, cachePath, Auth{
		AccessToken: "stale-cache-access", RefreshToken: "stale-cache-refresh",
		ExpiresAt: 1900000000000, UID: "uid-refresh",
	}, time.Now().Add(-time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"accessToken":"replacement-access-synthetic","expiresIn":3600}}`)
	}))
	defer srv.Close()

	store := &AuthStore{
		baseURL: srv.URL, cacheDir: cacheDir, client: srv.Client(),
		cache: &Auth{
			AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
			ExpiresAt: 1900000000000, UID: "uid-refresh", Domain: "cn.example.test",
		},
	}
	if _, err := store.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var replaced Auth
	if err := json.Unmarshal(b, &replaced); err != nil {
		t.Fatal(err)
	}
	if replaced.AccessToken != "replacement-access-synthetic" {
		t.Fatal("Refresh should atomically replace an existing auth-cache.json")
	}
	if replaced.RefreshToken != "old-refresh-synthetic" {
		t.Fatal("Refresh should preserve the previous refresh token when the response omits it")
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatal("Refresh should not leave temporary cache files behind")
		}
	}
}

func TestRefreshDoesNotBlockLoadDuringNetwork(t *testing.T) {
	env := isolateAuthEnv(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		startedOnce.Do(func() { close(started) })
		<-release
		_, _ = io.WriteString(w, `{"data":{"accessToken":"new-access-synthetic","refreshToken":"new-refresh-synthetic","expiresIn":3600}}`)
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})

	store := &AuthStore{
		baseURL: srv.URL, client: srv.Client(), cacheDir: filepath.Join(env.Root, "provider-cache"),
		cache: &Auth{
			AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
			ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test",
		},
	}
	type refreshResult struct {
		auth *Auth
		err  error
	}
	refreshCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(context.Background())
		refreshCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh request did not start")
	}

	loadCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := store.Load(loadCtx)
	if err != nil {
		t.Fatalf("Load was blocked by the in-flight refresh: %v", err)
	}
	if got.AccessToken != "old-access-synthetic" {
		t.Fatal("Load should observe the old committed credential while refresh is in flight")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected one in-flight refresh request, got %d", calls.Load())
	}

	releaseServer()
	select {
	case res := <-refreshCh:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.auth == nil || res.auth.AccessToken != "new-access-synthetic" {
			t.Fatal("refresh did not return the new credential")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not complete after the server was released")
	}
	if store.cache == nil || store.cache.AccessToken != "new-access-synthetic" {
		t.Fatal("refresh did not commit the new credential after the network call")
	}
}

func TestRefreshWaiterRespectsContextAndSingleflight(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		startedOnce.Do(func() { close(started) })
		<-release
		_, _ = io.WriteString(w, `{"data":{"accessToken":"singleflight-access-synthetic","expiresIn":3600}}`)
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})

	store := &AuthStore{
		baseURL: srv.URL, client: srv.Client(),
		cache: &Auth{
			AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
			ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test",
		},
	}
	type refreshResult struct {
		auth *Auth
		err  error
	}
	firstCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(context.Background())
		firstCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first refresh request did not start")
	}

	waiterCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	waiterCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(waiterCtx)
		waiterCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case res := <-waiterCh:
		if !errors.Is(res.err, context.DeadlineExceeded) {
			t.Fatalf("refresh waiter error = %v, want context deadline exceeded", res.err)
		}
		if res.auth != nil {
			t.Fatal("a canceled refresh waiter should not receive a credential")
		}
	case <-time.After(time.Second):
		t.Fatal("refresh waiter was blocked instead of respecting its context")
	}
	select {
	case <-firstCh:
		t.Fatal("first refresh completed before the server was released")
	default:
	}
	if calls.Load() != 1 {
		t.Fatalf("concurrent refresh should share one request, got %d", calls.Load())
	}

	releaseServer()
	select {
	case res := <-firstCh:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.auth == nil || res.auth.AccessToken != "singleflight-access-synthetic" {
			t.Fatal("first refresh did not receive the new credential")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first refresh did not complete after the server was released")
	}
	if calls.Load() != 1 {
		t.Fatalf("refresh waiters should not create a second request, got %d", calls.Load())
	}
}

func TestRefreshTimeoutDefaultsAndRespectsParent(t *testing.T) {
	if defaultRefreshTimeout != 10*time.Second {
		t.Fatal("refresh timeout must default to 10 seconds")
	}
	blockedRefreshServer := func(t *testing.T) *httptest.Server {
		t.Helper()
		release := make(chan struct{})
		var releaseOnce sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
		}))
		t.Cleanup(func() {
			releaseOnce.Do(func() { close(release) })
			srv.Close()
		})
		return srv
	}

	t.Run("short parent context", func(t *testing.T) {
		isolateAuthEnv(t)
		srv := blockedRefreshServer(t)
		store := &AuthStore{
			baseURL: srv.URL, client: srv.Client(),
			cache: &Auth{AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		_, err := store.Refresh(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("refresh should respect a short parent context: %v", err)
		}
	})

	t.Run("refresh timeout", func(t *testing.T) {
		isolateAuthEnv(t)
		srv := blockedRefreshServer(t)
		store := &AuthStore{
			baseURL: srv.URL, client: srv.Client(), refreshTimeout: 40 * time.Millisecond,
			cache: &Auth{AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()},
		}
		start := time.Now()
		_, err := store.Refresh(context.Background())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("refresh should time out on its own deadline: %v", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("refresh timeout was not applied promptly: %s", elapsed)
		}
	})
}

func TestRefreshCrossOriginRedirectsDoNotLeakRefreshToken(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			var targetCalls atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetCalls.Add(1)
				_, _ = io.WriteString(w, `{"data":{"accessToken":"redirect-target-access","expiresIn":3600}}`)
			}))
			defer target.Close()
			initial := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/steal-refresh-token", status)
			}))
			defer initial.Close()
			isolateAuthEnv(t)

			old := Auth{
				AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
				ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test", UID: "uid-refresh",
			}
			cachePtr := new(Auth)
			*cachePtr = old
			cacheDir := t.TempDir()
			cachePath := authCacheFileIn(cacheDir)
			writeAuthFile(t, cachePath, old, time.Time{})
			beforeBytes, err := os.ReadFile(cachePath)
			if err != nil {
				t.Fatal(err)
			}
			callerClient := &http.Client{Timeout: 2 * time.Second}
			store := &AuthStore{baseURL: initial.URL, client: callerClient, cacheDir: cacheDir, cache: cachePtr}
			next, refreshErr := store.Refresh(context.Background())
			if refreshErr == nil {
				t.Fatal("a cross-origin redirect must be rejected")
			}
			if next != nil {
				t.Fatal("a rejected cross-origin redirect must not return a new credential")
			}
			if targetCalls.Load() != 0 {
				t.Fatal("the cross-origin redirect target received a request")
			}
			if callerClient.CheckRedirect != nil {
				t.Fatal("Refresh must not mutate the caller's http.Client redirect policy")
			}
			if store.cache != cachePtr || *store.cache != old {
				t.Fatal("a rejected redirect must not update in-memory credentials")
			}
			afterBytes, readErr := os.ReadFile(cachePath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !reflect.DeepEqual(beforeBytes, afterBytes) {
				t.Fatal("a rejected redirect must not rewrite the cache")
			}
			if strings.Contains(refreshErr.Error(), "old-refresh-synthetic") || strings.Contains(refreshErr.Error(), "old-access-synthetic") {
				t.Fatal("redirect rejection error leaked token material")
			}
		})
	}
}

func TestRefreshSameOriginRedirectIsAllowedAndCallerClientUnchanged(t *testing.T) {
	isolateAuthEnv(t)
	var redirected atomic.Int32
	var redirectProblems atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/plugin/auth/token/refresh" {
			http.Redirect(w, r, "/redirected-refresh", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/redirected-refresh" {
			redirected.Add(1)
			if r.Method != http.MethodPost || r.Header.Get("X-Refresh-Token") != "old-refresh-synthetic" ||
				r.Header.Get("X-Auth-Refresh-Source") != "workbuddy" {
				redirectProblems.Add(1)
			}
			_, _ = io.WriteString(w, `{"data":{"accessToken":"redirected-access-synthetic","expiresIn":3600}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	var originalRedirectCalls atomic.Int32
	originalCheckRedirect := func(req *http.Request, via []*http.Request) error {
		originalRedirectCalls.Add(1)
		return nil
	}
	callerClient := &http.Client{Timeout: 2 * time.Second, CheckRedirect: originalCheckRedirect}
	store := &AuthStore{
		baseURL: srv.URL, client: callerClient,
		cache: &Auth{
			AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
			ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test",
		},
	}
	next, err := store.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if next.AccessToken != "redirected-access-synthetic" {
		t.Fatal("same-origin redirect should be followed and return the redirected response")
	}
	if redirected.Load() != 1 {
		t.Fatalf("same-origin redirected request count = %d, want 1", redirected.Load())
	}
	if redirectProblems.Load() != 0 {
		t.Fatal("same-origin redirect did not preserve the refresh method/headers")
	}
	if originalRedirectCalls.Load() != 1 {
		t.Fatalf("caller CheckRedirect should still be invoked for same-origin redirects, got %d calls", originalRedirectCalls.Load())
	}
	if reflect.ValueOf(callerClient.CheckRedirect).Pointer() != reflect.ValueOf(originalCheckRedirect).Pointer() {
		t.Fatal("Refresh must not replace the caller's CheckRedirect function")
	}
	if callerClient.Timeout != 2*time.Second {
		t.Fatal("Refresh must not mutate the caller's client timeout")
	}
}

func TestAutoDetectionActiveFileAnywhereBeatsNewerHistory(t *testing.T) {
	env := isolateAuthEnv(t)
	dirs := autoAuthDirs(t, env)
	if len(dirs) < 2 {
		t.Skip("requires at least two automatic auth directories on this platform")
	}
	now := time.Now()
	active := filepath.Join(dirs[0], activeAuthFileName)
	writeAuthFile(t, active, map[string]any{
		"accessToken": "synthetic-active-old-account", "expiresAt": int64(1900000000000),
	}, now.Add(-3*time.Hour))
	history := filepath.Join(dirs[len(dirs)-1], "workbuddy-desktop.1700000002.333.cccc.info")
	writeAuthFile(t, history, map[string]any{
		"accessToken": "synthetic-newer-history-account", "expiresAt": int64(1900000000000),
	}, now)

	got, err := pickAuthFileWithOverride("")
	if err != nil {
		t.Fatal(err)
	}
	if got != active {
		t.Fatal("history snapshots must only be used when no active credential file exists in any directory")
	}
}

func TestLoadDetectsAtomicReplacementWithSameMtime(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "atomic-auth.info")
	mod := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	writeAuthFile(t, path, map[string]any{
		"accessToken": "synthetic-old-account-access", "refreshToken": "synthetic-old-account-refresh",
		"expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(), "domain": "cn.example.test", "uid": "uid-old-account",
	}, mod)
	store := &AuthStore{authFile: path}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.UID != "uid-old-account" {
		t.Fatal("initial load should return the old account")
	}

	tmp := filepath.Join(env.Root, "atomic-replacement.info")
	writeAuthFile(t, tmp, map[string]any{
		"accessToken": "synthetic-new-account-access", "refreshToken": "synthetic-new-account-refresh",
		"expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(), "domain": "cn.example.test", "uid": "uid-new-account",
	}, mod)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(mod) {
		t.Fatal("test setup: atomic replacement should preserve the same mtime")
	}
	if store.loadedAuthInfo == nil || os.SameFile(info, store.loadedAuthInfo) {
		t.Fatal("test setup: atomic replacement should change the file identity")
	}

	got, err = store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.UID != "uid-new-account" || got.AccessToken != "synthetic-new-account-access" {
		t.Fatal("an atomic file replacement with the same mtime must invalidate the in-memory fast path")
	}
}

func TestLoadRetriesWhenDesktopFileChangesDuringRead(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "changing-mid-read.info")
	oldMod := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	writeAuthFile(t, path, map[string]any{
		"accessToken": "synthetic-mid-read-old", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
		"domain": "cn.example.test", "uid": "uid-mid-read-old",
	}, oldMod)
	newMod := oldMod.Add(time.Minute)
	newBytes, err := json.Marshal(map[string]any{
		"accessToken": "synthetic-mid-read-new", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
		"domain": "cn.example.test", "uid": "uid-mid-read-new",
	})
	if err != nil {
		t.Fatal(err)
	}

	oldHook := authFileReadHook
	var hookOnce sync.Once
	var hookErr error
	authFileReadHook = func(f *os.File) {
		hookOnce.Do(func() {
			if err := os.WriteFile(f.Name(), newBytes, 0600); err != nil {
				hookErr = err
				return
			}
			if err := os.Chtimes(f.Name(), newMod, newMod); err != nil {
				hookErr = err
			}
		})
	}
	defer func() { authFileReadHook = oldHook }()

	store := &AuthStore{authFile: path}
	got, err := store.Load(context.Background())
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got.UID != "uid-mid-read-new" || got.AccessToken != "synthetic-mid-read-new" {
		t.Fatal("Load should safely retry when the credential file changes during the read")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if store.loadedAuthInfo == nil || !os.SameFile(info, store.loadedAuthInfo) || !info.ModTime().Equal(store.loadedAuthInfo.ModTime()) {
		t.Fatal("Load must record the metadata of the file snapshot it actually read")
	}
}

func TestLoadFailsWhenDesktopFileKeepsChanging(t *testing.T) {
	env := isolateAuthEnv(t)
	path := filepath.Join(env.Root, "always-changing.info")
	writeAuthFile(t, path, map[string]any{
		"accessToken": "synthetic-always-changing", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
	}, time.Now().Add(-time.Hour))
	oldHook := authFileReadHook
	var attempts atomic.Int32
	authFileReadHook = func(f *os.File) {
		n := attempts.Add(1)
		content := fmt.Sprintf(`{"accessToken":"synthetic-changing-%d","expiresAt":1900000000000}`, n)
		_ = os.WriteFile(f.Name(), []byte(content), 0600)
		mod := time.Now().Add(time.Duration(n) * time.Minute)
		_ = os.Chtimes(f.Name(), mod, mod)
	}
	defer func() { authFileReadHook = oldHook }()

	store := &AuthStore{authFile: path}
	if _, err := store.Load(context.Background()); err == nil {
		t.Fatal("Load should return an error when the credential file never stabilizes")
	}
	if attempts.Load() < 2 {
		t.Fatal("Load should retry a changing credential file before returning an error")
	}
}

func TestRefreshDiscardsStaleResultWhenDesktopCredentialsChange(t *testing.T) {
	cases := []struct {
		name       string
		newUID     string
		newAccess  string
		newRefresh string
	}{
		{
			name: "different uid", newUID: "uid-new-account",
			newAccess: "new-account-access-synthetic", newRefresh: "new-account-refresh-synthetic",
		},
		{
			name: "same uid rotated", newUID: "uid-old-account",
			newAccess: "rotated-same-uid-access-synthetic", newRefresh: "rotated-same-uid-refresh-synthetic",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := isolateAuthEnv(t)
			desktop := filepath.Join(env.Root, "switching-auth.info")
			writeAuthFile(t, desktop, map[string]any{
				"accessToken": "old-account-access-synthetic", "refreshToken": "old-account-refresh-synthetic",
				"expiresAt":        time.Now().Add(5 * time.Hour).UnixMilli(),
				"refreshExpiresAt": time.Now().Add(48 * time.Hour).UnixMilli(),
				"domain":           "cn.example.test", "uid": "uid-old-account",
			}, time.Now().Add(-time.Hour))

			started := make(chan struct{})
			release := make(chan struct{})
			var startedOnce sync.Once
			var releaseOnce sync.Once
			releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				startedOnce.Do(func() { close(started) })
				<-release
				_, _ = io.WriteString(w, `{"data":{"accessToken":"stale-refresh-access-synthetic","refreshToken":"stale-refresh-refresh-synthetic","expiresIn":3600,"domain":"cn.example.test"}}`)
			}))
			t.Cleanup(func() {
				releaseServer()
				srv.Close()
			})

			cacheDir := filepath.Join(env.Root, "provider-cache")
			store := &AuthStore{authFile: desktop, cacheDir: cacheDir, baseURL: srv.URL, client: srv.Client()}
			first, err := store.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if first.UID != "uid-old-account" {
				t.Fatal("initial Load did not return the old account")
			}
			type refreshResult struct {
				auth *Auth
				err  error
			}
			refreshCh := make(chan refreshResult, 1)
			go func() {
				auth, err := store.Refresh(context.Background())
				refreshCh <- refreshResult{auth: auth, err: err}
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("refresh request did not start")
			}

			writeAuthFile(t, desktop, map[string]any{
				"accessToken": tc.newAccess, "refreshToken": tc.newRefresh,
				"expiresAt":        time.Now().Add(20 * time.Hour).UnixMilli(),
				"refreshExpiresAt": time.Now().Add(72 * time.Hour).UnixMilli(),
				"domain":           "cn.example.test", "uid": tc.newUID,
			}, time.Now())
			switched, err := store.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if switched.UID != tc.newUID || switched.AccessToken != tc.newAccess {
				t.Fatal("Load did not observe the switched desktop credentials")
			}
			if _, err := os.Stat(authCacheFileIn(cacheDir)); !os.IsNotExist(err) {
				t.Fatal("Load should not create the provider cache file")
			}

			releaseServer()
			var result refreshResult
			select {
			case result = <-refreshCh:
			case <-time.After(5 * time.Second):
				t.Fatal("stale refresh did not complete after the server was released")
			}
			if result.err == nil {
				t.Fatal("a refresh that started before the credential switch should be rejected")
			}
			if result.auth != nil {
				t.Fatal("a stale refresh result must not be returned")
			}
			if !strings.Contains(result.err.Error(), "changed") {
				t.Fatalf("credential change conflict should be explicit: %v", result.err)
			}
			store.mu.Lock()
			memory := store.cache
			store.mu.Unlock()
			if memory == nil || memory.UID != tc.newUID || memory.AccessToken != tc.newAccess ||
				strings.Contains(memory.AccessToken, "stale-refresh") {
				t.Fatal("stale refresh overwrote the newer account in memory")
			}
			if _, err := os.Stat(authCacheFileIn(cacheDir)); !os.IsNotExist(err) {
				t.Fatal("stale refresh wrote its old result to the provider cache")
			}
			if calls.Load() != 1 {
				t.Fatalf("stale refresh should make one request, got %d", calls.Load())
			}
		})
	}
}

func TestRefreshLeaderCancellationDoesNotCancelFollower(t *testing.T) {
	isolateAuthEnv(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		startedOnce.Do(func() { close(started) })
		<-release
		_, _ = io.WriteString(w, `{"data":{"accessToken":"follower-refresh-access-synthetic","expiresIn":3600}}`)
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})
	store := &AuthStore{
		baseURL: srv.URL, client: srv.Client(),
		cache: &Auth{
			AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
			ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test",
		},
	}
	type refreshResult struct {
		auth *Auth
		err  error
	}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(leaderCtx)
		leaderCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("leader refresh request did not start")
	}

	followerStarted := make(chan struct{})
	followerCh := make(chan refreshResult, 1)
	go func() {
		close(followerStarted)
		auth, err := store.Refresh(context.Background())
		followerCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case <-followerStarted:
	case <-time.After(time.Second):
		t.Fatal("follower refresh goroutine did not start")
	}
	time.Sleep(20 * time.Millisecond)
	cancelLeader()

	select {
	case res := <-leaderCh:
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("leader refresh error = %v, want context canceled", res.err)
		}
		if res.auth != nil {
			t.Fatal("canceled leader refresh should not return a credential")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled refresh leader did not return promptly")
	}
	if calls.Load() != 1 {
		t.Fatalf("leader cancellation should not cancel or duplicate the shared request, got %d", calls.Load())
	}

	releaseServer()
	select {
	case res := <-followerCh:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.auth == nil || res.auth.AccessToken != "follower-refresh-access-synthetic" {
			t.Fatal("follower did not receive the shared refresh result")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follower did not complete the shared refresh")
	}
	if calls.Load() != 1 {
		t.Fatalf("follower should reuse the shared refresh request, got %d", calls.Load())
	}
	store.mu.Lock()
	cached := store.cache
	store.mu.Unlock()
	if cached == nil || cached.AccessToken != "follower-refresh-access-synthetic" {
		t.Fatal("shared refresh result was not committed to memory")
	}
}

func TestRefreshSurvivesRepeatedUnchangedLoadsNearExpiry(t *testing.T) {
	env := isolateAuthEnv(t)
	desktop := filepath.Join(env.Root, "near-expiry-auth.info")
	writeAuthFile(t, desktop, map[string]any{
		"accessToken": "near-expiry-old-access-synthetic", "refreshToken": "near-expiry-old-refresh-synthetic",
		"expiresAt":        time.Now().Add(4 * time.Minute).UnixMilli(),
		"refreshExpiresAt": time.Now().Add(24 * time.Hour).UnixMilli(),
		"domain":           "cn.example.test", "uid": "uid-near-expiry",
	}, time.Time{})
	cacheDir := filepath.Join(env.Root, "provider-cache")

	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedOnce.Do(func() { close(started) })
		<-release
		_, _ = io.WriteString(w, `{"data":{"accessToken":"near-expiry-new-access-synthetic","refreshToken":"near-expiry-new-refresh-synthetic","expiresIn":3600,"domain":"cn.example.test"}}`)
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})

	store := &AuthStore{authFile: desktop, cacheDir: cacheDir, baseURL: srv.URL, client: srv.Client()}
	if _, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	type refreshResult struct {
		auth *Auth
		err  error
	}
	refreshCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(context.Background())
		refreshCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh request did not start")
	}

	for i := 0; i < 3; i++ {
		got, err := store.Load(context.Background())
		if err != nil {
			t.Fatalf("repeated Load %d failed: %v", i, err)
		}
		if got.AccessToken != "near-expiry-old-access-synthetic" {
			t.Fatalf("repeated Load %d returned unexpected token", i)
		}
	}

	releaseServer()
	var result refreshResult
	select {
	case result = <-refreshCh:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not complete after unchanged repeated Loads")
	}
	if result.err != nil {
		t.Fatalf("unchanged repeated Loads wrongly invalidated refresh: %v", result.err)
	}
	if result.auth == nil || result.auth.AccessToken != "near-expiry-new-access-synthetic" ||
		result.auth.RefreshToken != "near-expiry-new-refresh-synthetic" {
		t.Fatal("refresh did not return the rotated tokens")
	}
	store.mu.Lock()
	inMemory := store.cache
	store.mu.Unlock()
	if inMemory == nil || inMemory.AccessToken != "near-expiry-new-access-synthetic" ||
		inMemory.RefreshToken != "near-expiry-new-refresh-synthetic" {
		t.Fatal("refresh result was not committed to memory after unchanged Loads")
	}
	raw, err := os.ReadFile(authCacheFileIn(cacheDir))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk Auth
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.AccessToken != "near-expiry-new-access-synthetic" || onDisk.RefreshToken != "near-expiry-new-refresh-synthetic" {
		t.Fatal("refresh result was not persisted after unchanged repeated Loads")
	}
}

func TestConcurrentSlowLoadsOfUnchangedCredentialSucceed(t *testing.T) {
	env := isolateAuthEnv(t)
	desktop := filepath.Join(env.Root, "concurrent-near-expiry-auth.info")
	writeAuthFile(t, desktop, map[string]any{
		"accessToken": "concurrent-near-expiry-access-synthetic", "refreshToken": "concurrent-near-expiry-refresh-synthetic",
		"expiresAt": time.Now().Add(4 * time.Minute).UnixMilli(),
		"domain":    "cn.example.test", "uid": "uid-concurrent-near-expiry",
	}, time.Time{})

	const iterations = 20
	const workers = 8
	for iteration := 0; iteration < iterations; iteration++ {
		store := &AuthStore{authFile: desktop}
		type result struct {
			auth *Auth
			err  error
		}
		start := make(chan struct{})
		results := make(chan result, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				auth, err := store.Load(context.Background())
				results <- result{auth: auth, err: err}
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		for r := range results {
			if r.err != nil {
				t.Fatalf("iteration %d concurrent Load failed: %v", iteration, r.err)
			}
			if r.auth == nil || r.auth.AccessToken != "concurrent-near-expiry-access-synthetic" {
				t.Fatalf("iteration %d concurrent Load returned wrong credential", iteration)
			}
		}
	}
}

func TestSetConfigBumpsGenerationAndClearsState(t *testing.T) {
	env := isolateAuthEnv(t)
	oldPath := filepath.Join(env.Root, "config-old.info")
	newPath := filepath.Join(env.Root, "config-new.info")
	writeAuthFile(t, oldPath, map[string]any{
		"accessToken": "config-old-access-synthetic", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
		"domain": "cn.example.test", "uid": "uid-config-old",
	}, time.Time{})
	writeAuthFile(t, newPath, map[string]any{
		"accessToken": "config-new-access-synthetic", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(),
		"domain": "cn.example.test", "uid": "uid-config-new",
	}, time.Time{})

	store := &AuthStore{authFile: oldPath, locator: &ElectronLocator{}}
	if got, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	} else if got.UID != "uid-config-old" {
		t.Fatal("initial Load did not return the old config credential")
	}
	store.mu.Lock()
	before := store.generation
	store.mu.Unlock()

	store.setConfig(newPath, "synthetic-electron-config-path")
	store.mu.Lock()
	generation := store.generation
	cache := store.cache
	authFile := store.authFile
	electronBin := store.electronBin
	store.mu.Unlock()
	if generation <= before {
		t.Fatal("setConfig must increment generation")
	}
	if cache != nil {
		t.Fatal("setConfig must clear cached credentials")
	}
	if authFile != newPath || electronBin != "synthetic-electron-config-path" {
		t.Fatal("setConfig did not store authFile/electronBin")
	}
	store.locator.mu.Lock()
	explicitPath := store.locator.explicitPath
	store.locator.mu.Unlock()
	if explicitPath != "synthetic-electron-config-path" {
		t.Fatal("setConfig did not propagate electronBin to the locator")
	}
	if got, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	} else if got.UID != "uid-config-new" {
		t.Fatal("Load after setConfig did not use the new authFile")
	}
}

func TestSetConfigInvalidatesInFlightRefresh(t *testing.T) {
	env := isolateAuthEnv(t)
	desktop := filepath.Join(env.Root, "config-refresh-auth.info")
	writeAuthFile(t, desktop, map[string]any{
		"accessToken": "config-refresh-old-access-synthetic", "refreshToken": "config-refresh-old-refresh-synthetic",
		"expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(), "domain": "cn.example.test", "uid": "uid-config-refresh",
	}, time.Time{})
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedOnce.Do(func() { close(started) })
		<-release
		_, _ = io.WriteString(w, `{"data":{"accessToken":"config-refresh-stale-access","refreshToken":"config-refresh-stale-refresh","expiresIn":3600}}`)
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})

	cacheDir := filepath.Join(env.Root, "config-refresh-cache")
	store := &AuthStore{authFile: desktop, cacheDir: cacheDir, baseURL: srv.URL, client: srv.Client()}
	if _, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	type refreshResult struct {
		auth *Auth
		err  error
	}
	refreshCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(context.Background())
		refreshCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("config refresh request did not start")
	}
	store.setConfig(desktop, "synthetic-electron-after-config")

	releaseServer()
	var result refreshResult
	select {
	case result = <-refreshCh:
	case <-time.After(5 * time.Second):
		t.Fatal("config refresh did not complete after release")
	}
	if result.err == nil || result.auth != nil {
		t.Fatalf("config change should invalidate in-flight refresh: auth=%v err=%v", result.auth, result.err)
	}
	if !strings.Contains(result.err.Error(), "changed") {
		t.Fatalf("config change conflict should be explicit: %v", result.err)
	}
	if _, err := os.Stat(authCacheFileIn(cacheDir)); !os.IsNotExist(err) {
		t.Fatal("invalidated refresh after setConfig wrote cache")
	}
	if got, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	} else if got.AccessToken != "config-refresh-old-access-synthetic" {
		t.Fatal("Load after config-invalidated refresh returned unexpected credential")
	}
}

func TestSetConfigKeepsRefreshFlightBarrier(t *testing.T) {
	env := isolateAuthEnv(t)
	oldDesktop := filepath.Join(env.Root, "barrier-old-auth.info")
	newDesktop := filepath.Join(env.Root, "barrier-new-auth.info")
	writeAuthFile(t, oldDesktop, map[string]any{
		"accessToken": "barrier-old-access-synthetic", "refreshToken": "barrier-old-refresh-synthetic",
		"expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(), "domain": "cn.example.test", "uid": "uid-barrier-old",
	}, time.Time{})
	writeAuthFile(t, newDesktop, map[string]any{
		"accessToken": "barrier-new-access-synthetic", "refreshToken": "barrier-new-refresh-synthetic",
		"expiresAt": time.Now().Add(10 * time.Hour).UnixMilli(), "domain": "cn.example.test", "uid": "uid-barrier-new",
	}, time.Time{})

	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			startedOnce.Do(func() { close(started) })
			<-release
			_, _ = io.WriteString(w, `{"data":{"accessToken":"barrier-stale-access","refreshToken":"barrier-stale-refresh","expiresIn":3600}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"accessToken":"barrier-refreshed-access-synthetic","refreshToken":"barrier-refreshed-refresh-synthetic","expiresIn":3600}}`)
	}))
	t.Cleanup(func() {
		releaseServer()
		srv.Close()
	})

	cacheDir := filepath.Join(env.Root, "barrier-cache")
	store := &AuthStore{authFile: oldDesktop, cacheDir: cacheDir, baseURL: srv.URL, client: srv.Client()}
	if _, err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	type refreshResult struct {
		auth *Auth
		err  error
	}
	oldCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(context.Background())
		oldCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("barrier refresh did not start")
	}

	store.setConfig(newDesktop, "synthetic-electron-barrier")
	newCh := make(chan refreshResult, 1)
	go func() {
		auth, err := store.Refresh(context.Background())
		newCh <- refreshResult{auth: auth, err: err}
	}()
	select {
	case res := <-newCh:
		t.Fatalf("Refresh during config-invalidated flight should wait for the old flight, got auth=%v err=%v", res.auth, res.err)
	case <-time.After(150 * time.Millisecond):
	}
	if calls.Load() != 1 {
		t.Fatalf("Refresh during config-invalidated flight started a second HTTP request: calls=%d", calls.Load())
	}

	releaseServer()
	var oldResult refreshResult
	select {
	case oldResult = <-oldCh:
	case <-time.After(5 * time.Second):
		t.Fatal("old barrier refresh did not finish after release")
	}
	if oldResult.auth != nil || !errors.Is(oldResult.err, errRefreshCredentialChanged) {
		t.Fatalf("old barrier refresh should end with stale conflict: auth=%v err=%v", oldResult.auth, oldResult.err)
	}
	var newResult refreshResult
	select {
	case newResult = <-newCh:
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh waiter did not return after the old barrier flight finished")
	}
	if newResult.auth != nil || !errors.Is(newResult.err, errRefreshCredentialChanged) {
		t.Fatalf("Refresh waiter should observe the old flight's stale conflict: auth=%v err=%v", newResult.auth, newResult.err)
	}
	if calls.Load() != 1 {
		t.Fatalf("waiting for the old flight must not issue another HTTP request: calls=%d", calls.Load())
	}

	refreshed, err := store.Refresh(context.Background())
	if err != nil {
		t.Fatalf("refresh after old barrier flight completed should succeed: %v", err)
	}
	if refreshed == nil || refreshed.AccessToken != "barrier-refreshed-access-synthetic" ||
		refreshed.RefreshToken != "barrier-refreshed-refresh-synthetic" {
		t.Fatal("refresh after the barrier did not use the new config and commit new tokens")
	}
	if calls.Load() != 2 {
		t.Fatalf("refresh after the barrier should issue exactly one new request, calls=%d", calls.Load())
	}
}
