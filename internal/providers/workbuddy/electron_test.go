package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain 隔离开发机或 CI 上真实设置的 Electron 覆盖路径，避免合成定位器被宿主机环境抢先生效。
func TestMain(m *testing.M) {
	_ = os.Unsetenv("WORKBUDDY_ELECTRON_BIN")
	os.Exit(m.Run())
}

func writeSyntheticFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic-file"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestElectronExecutablesPreferVersionedApp(t *testing.T) {
	root := t.TempDir()
	outer := filepath.Join(root, "WorkBuddy.exe")
	writeSyntheticFile(t, outer)

	older := filepath.Join(root, "versions", "5.9.3", "WorkBuddy-app.exe")
	newer := filepath.Join(root, "versions", "5.12.3", "WorkBuddy-app.exe")
	staging := filepath.Join(root, "versions", ".5.13.2.staging", "WorkBuddy-app.exe")
	writeSyntheticFile(t, older)
	writeSyntheticFile(t, newer)
	writeSyntheticFile(t, staging)

	candidates := electronExecutablesForRoots([]string{root})
	if len(candidates) < 3 {
		t.Fatalf("expected versioned and launcher candidates, got %d", len(candidates))
	}
	if candidates[0] != newer {
		t.Fatal("the newest versioned WorkBuddy-app.exe should be preferred")
	}
	seenOuter := false
	seenNewer := false
	for _, p := range candidates {
		if p == staging {
			t.Fatal("staging version directories must not be selected")
		}
		if p == newer {
			seenNewer = true
		}
		if p == outer {
			if !seenNewer {
				t.Fatal("the outer launcher must come after the versioned executable")
			}
			seenOuter = true
		}
	}
	if !seenOuter {
		t.Fatal("the outer launcher should remain a fallback candidate")
	}

	// 即使先列出的安装根只有外层 launcher，也应全局优先其它根里的版本目录主程序。
	launcherRoot := t.TempDir()
	launcher := filepath.Join(launcherRoot, "WorkBuddy.exe")
	writeSyntheticFile(t, launcher)
	versionRoot := t.TempDir()
	versioned := filepath.Join(versionRoot, "versions", "5.12.3", "WorkBuddy-app.exe")
	writeSyntheticFile(t, versioned)
	got := findElectronExecutableInRoots([]string{launcherRoot, versionRoot})
	if got != versioned {
		t.Fatal("a versioned executable should win over an outer launcher from another root")
	}
	if got := findElectronExecutableInRoots([]string{launcherRoot}); got != launcher {
		t.Fatal("the outer launcher should be used when no versioned executable exists")
	}
}

func TestFindExeEnvOverrideWins(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "synthetic-electron.exe")
	writeSyntheticFile(t, exe)
	t.Setenv("WORKBUDDY_ELECTRON_BIN", exe)
	got, err := findExe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != exe {
		t.Fatal("WORKBUDDY_ELECTRON_BIN should override auto-detection")
	}

	missing := filepath.Join(root, "missing.exe")
	t.Setenv("WORKBUDDY_ELECTRON_BIN", missing)
	if _, err := findExe(context.Background()); err == nil {
		t.Fatal("a missing explicit electron binary must not fall back to auto-detection")
	} else if !strings.Contains(err.Error(), "WORKBUDDY_ELECTRON_BIN") {
		t.Fatal("missing explicit electron binary error should be actionable")
	}

	t.Setenv("WORKBUDDY_ELECTRON_BIN", root)
	if _, err := findExe(context.Background()); err == nil {
		t.Fatal("a directory supplied as WORKBUDDY_ELECTRON_BIN must be rejected")
	}
}

func TestElectronCommandSetsRunAsNodeAndIgnoresStdin(t *testing.T) {
	cmd := newElectronKeyCommand(context.Background(), "synthetic-electron.exe")
	if cmd.Stdin != nil {
		t.Fatal("stdin must be ignored for the Electron key process")
	}
	if len(cmd.Args) != 3 || cmd.Args[1] != "-e" || cmd.Args[2] != electronScript {
		t.Fatal("Electron process should run the at-rest key script with -e")
	}
	if !strings.Contains(electronScript, "electron_browser_workbuddy_storage") || !strings.Contains(electronScript, "loggerGet") {
		t.Fatal("Electron script does not query the WorkBuddy storage binding")
	}
	if count, value := electronRunAsNodeCount(cmd.Env); count != 1 || value != "1" {
		t.Fatalf("child environment must set ELECTRON_RUN_AS_NODE=1 exactly once (count=%d value=%q)", count, value)
	}

	env := withElectronRunAsNode([]string{"PATH=synthetic", "ELECTRON_RUN_AS_NODE=0", "electron_run_as_node=0", "FOO=bar"})
	if count, value := electronRunAsNodeCount(env); count != 1 || value != "1" {
		t.Fatalf("existing ELECTRON_RUN_AS_NODE entries must be replaced (count=%d value=%q)", count, value)
	}
}

func electronRunAsNodeCount(env []string) (int, string) {
	count := 0
	value := ""
	for _, entry := range env {
		name, val, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, "ELECTRON_RUN_AS_NODE") {
			count++
			value = val
		}
	}
	return count, value
}

func TestAtRestKeyParsesPayloadAndCaches(t *testing.T) {
	expected, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var calledExe string
	var deadlineOK bool
	var deadlineIn time.Duration
	payload, err := json.Marshal(map[string]any{"version": 1, "atRestSecretKey": syntheticAtRestSecret})
	if err != nil {
		t.Fatal(err)
	}
	locator := &ElectronLocator{
		locate: func(context.Context) (string, error) { return "synthetic-electron", nil },
		run: func(ctx context.Context, exe string) ([]byte, error) {
			calls.Add(1)
			calledExe = exe
			deadline, ok := ctx.Deadline()
			deadlineOK = ok
			deadlineIn = time.Until(deadline)
			return payload, nil
		},
	}

	key, err := locator.AtRestKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, expected) {
		t.Fatal("at-rest key does not match the derived test key")
	}
	if calledExe != "synthetic-electron" {
		t.Fatal("locator did not pass the discovered executable to the runner")
	}
	if defaultAtRestTimeout != 20*time.Second {
		t.Fatal("at-rest key timeout must be 20 seconds")
	}
	if !deadlineOK || deadlineIn <= defaultAtRestTimeout-time.Second || deadlineIn > defaultAtRestTimeout {
		t.Fatalf("at-rest key runner should see a 20s deadline, got ok=%v remaining=%s", deadlineOK, deadlineIn)
	}

	again, err := locator.AtRestKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, expected) {
		t.Fatal("cached at-rest key changed between calls")
	}
	if calls.Load() != 1 {
		t.Fatal("successful at-rest key should be cached in memory")
	}
}

func TestElectronLocatorExplicitPathChangeInvalidatesCachedKey(t *testing.T) {
	dir := t.TempDir()
	firstExe := filepath.Join(dir, "WorkBuddy-first.exe")
	secondExe := filepath.Join(dir, "WorkBuddy-second.exe")
	writeSyntheticFile(t, firstExe)
	writeSyntheticFile(t, secondExe)
	firstSecret := "synthetic-first-explicit-secret"
	secondSecret := "synthetic-second-explicit-secret"
	firstPayload, err := json.Marshal(map[string]any{"version": 1, "atRestSecretKey": firstSecret})
	if err != nil {
		t.Fatal(err)
	}
	secondPayload, err := json.Marshal(map[string]any{"version": 1, "atRestSecretKey": secondSecret})
	if err != nil {
		t.Fatal(err)
	}
	firstKey, err := deriveKey(firstSecret)
	if err != nil {
		t.Fatal(err)
	}
	secondKey, err := deriveKey(secondSecret)
	if err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseRun := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseRun)
	var calls atomic.Int32
	seen := make(chan string, 4)
	locator := &ElectronLocator{run: func(ctx context.Context, exe string) ([]byte, error) {
		calls.Add(1)
		seen <- exe
		if exe == firstExe {
			close(started)
			<-release
			return firstPayload, nil
		}
		return secondPayload, nil
	}}
	locator.setExplicitPath(firstExe)
	type result struct {
		key []byte
		err error
	}
	firstCh := make(chan result, 1)
	go func() {
		key, err := locator.AtRestKey(context.Background())
		firstCh <- result{key: key, err: err}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("explicit-path at-rest key lookup did not start")
	}
	if got := <-seen; got != firstExe {
		t.Fatalf("first explicit executable = %q, want %q", got, firstExe)
	}

	locator.setExplicitPath(secondExe)
	key, err := locator.AtRestKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, secondKey) {
		t.Fatal("new explicit executable did not produce the new at-rest key")
	}
	if got := <-seen; got != secondExe {
		t.Fatalf("second explicit executable = %q, want %q", got, secondExe)
	}
	if calls.Load() != 2 {
		t.Fatalf("configured executable change should run one new lookup, got %d total", calls.Load())
	}

	releaseRun()
	select {
	case res := <-firstCh:
		if res.err != nil || !bytes.Equal(res.key, firstKey) {
			t.Fatal("lookup started before the config change did not finish for its original caller")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("old lookup did not finish after release")
	}
	// 旧查询完成后不能把新配置的缓存 key 覆盖回旧值。
	cached, err := locator.AtRestKey(context.Background())
	if err != nil || !bytes.Equal(cached, secondKey) || calls.Load() != 2 {
		t.Fatalf("stale lookup published its key after an explicit-path change: calls=%d err=%v", calls.Load(), err)
	}

	locator.setExplicitPath(filepath.Join(dir, "missing-WorkBuddy.exe"))
	if _, err := locator.AtRestKey(context.Background()); err == nil || calls.Load() != 2 {
		t.Fatal("missing configured Electron executable should fail without invoking the runner")
	}
}

func TestElectronLocatorEnvPathOverridesConfiguredPath(t *testing.T) {
	dir := t.TempDir()
	configExe := filepath.Join(dir, "WorkBuddy-config.exe")
	envExe := filepath.Join(dir, "WorkBuddy-env.exe")
	writeSyntheticFile(t, configExe)
	writeSyntheticFile(t, envExe)
	payload := []byte(`{"version":1,"atRestSecretKey":"` + syntheticAtRestSecret + `"}`)

	var envCalls atomic.Int32
	envSeen := make(chan string, 1)
	locator := &ElectronLocator{run: func(ctx context.Context, exe string) ([]byte, error) {
		envCalls.Add(1)
		envSeen <- exe
		return payload, nil
	}}
	locator.setExplicitPath(configExe)
	t.Setenv("WORKBUDDY_ELECTRON_BIN", envExe)
	if _, err := locator.AtRestKey(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := <-envSeen; got != envExe {
		t.Fatalf("runner used %q while WORKBUDDY_ELECTRON_BIN was set, want %q", got, envExe)
	}
	if envCalls.Load() != 1 {
		t.Fatalf("env+config should run the locator once, got %d", envCalls.Load())
	}

	t.Setenv("WORKBUDDY_ELECTRON_BIN", "")
	var configCalls atomic.Int32
	configSeen := make(chan string, 1)
	configured := &ElectronLocator{run: func(ctx context.Context, exe string) ([]byte, error) {
		configCalls.Add(1)
		configSeen <- exe
		return payload, nil
	}}
	configured.setExplicitPath(configExe)
	if _, err := configured.AtRestKey(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := <-configSeen; got != configExe {
		t.Fatalf("runner used %q after WORKBUDDY_ELECTRON_BIN was cleared, want configured %q", got, configExe)
	}
	if configCalls.Load() != 1 {
		t.Fatalf("configured locator after env clear should run once, got %d", configCalls.Load())
	}
}

func TestAtRestKeyConcurrentSingleflight(t *testing.T) {
	expected, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"version": 1, "atRestSecretKey": syntheticAtRestSecret})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	locator := &ElectronLocator{
		locate: func(context.Context) (string, error) { return "synthetic-electron", nil },
		run: func(context.Context, string) ([]byte, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-release
			return payload, nil
		},
	}

	const goroutines = 8
	type result struct {
		key []byte
		err error
	}
	results := make(chan result, goroutines)
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			key, err := locator.AtRestKey(ctx)
			results <- result{key: key, err: err}
		}()
	}
	close(begin)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("at-rest key runner did not start")
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)

	for r := range results {
		if r.err != nil {
			t.Fatalf("concurrent AtRestKey failed: %v", r.err)
		}
		if !bytes.Equal(r.key, expected) {
			t.Fatal("concurrent AtRestKey returned a wrong key")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("concurrent AtRestKey calls should share one run, ran %d times", calls.Load())
	}
}

func TestAtRestKeyCanceledContextDoesNotStartOrJoinFlight(t *testing.T) {
	t.Run("already canceled context does not start a runner", func(t *testing.T) {
		started := make(chan struct{})
		var calls atomic.Int32
		locator := &ElectronLocator{
			locate: func(context.Context) (string, error) { return "synthetic-electron", nil },
			run: func(context.Context, string) ([]byte, error) {
				if calls.Add(1) == 1 {
					close(started)
				}
				return []byte(`{"version":1,"atRestSecretKey":"` + syntheticAtRestSecret + `"}`), nil
			},
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := locator.AtRestKey(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled AtRestKey should return context.Canceled, got %v", err)
		}
		select {
		case <-started:
			t.Fatal("AtRestKey started the Electron runner despite a canceled context")
		case <-time.After(100 * time.Millisecond):
		}
		if calls.Load() != 0 {
			t.Fatalf("canceled AtRestKey invoked the runner %d times", calls.Load())
		}

		// 取消的调用不能污染 flight；后续有效调用应正常启动并缓存成功结果。
		key, err := locator.AtRestKey(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(key) == 0 || calls.Load() != 1 {
			t.Fatal("a valid AtRestKey call after cancellation should start the runner once")
		}
		canceledAgain, cancelAgain := context.WithCancel(context.Background())
		cancelAgain()
		cached, err := locator.AtRestKey(canceledAgain)
		if err != nil || !bytes.Equal(cached, key) || calls.Load() != 1 {
			t.Fatal("a successfully cached key should still be returned without starting another runner")
		}
	})

	t.Run("already canceled context does not join an in-flight lookup", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseLookup := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseLookup)
		var calls atomic.Int32
		payload, err := json.Marshal(map[string]any{"version": 1, "atRestSecretKey": syntheticAtRestSecret})
		if err != nil {
			t.Fatal(err)
		}
		locator := &ElectronLocator{
			locate: func(context.Context) (string, error) { return "synthetic-electron", nil },
			run: func(context.Context, string) ([]byte, error) {
				if calls.Add(1) == 1 {
					close(started)
				}
				<-release
				return payload, nil
			},
		}
		type result struct {
			key []byte
			err error
		}
		firstCh := make(chan result, 1)
		go func() {
			key, err := locator.AtRestKey(context.Background())
			firstCh <- result{key: key, err: err}
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("first AtRestKey lookup did not start")
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := locator.AtRestKey(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled AtRestKey should return context.Canceled, got %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("canceled AtRestKey should not join or start another runner, got %d runs", calls.Load())
		}
		releaseLookup()
		select {
		case res := <-firstCh:
			if res.err != nil || len(res.key) == 0 {
				t.Fatalf("first AtRestKey lookup failed: %v", res.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("first AtRestKey lookup did not complete")
		}
	})
}

func TestAtRestKeyTimeoutAndRetryAfterError(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		locator := &ElectronLocator{
			locate:  func(context.Context) (string, error) { return "synthetic-electron", nil },
			timeout: 30 * time.Millisecond,
			run: func(ctx context.Context, _ string) ([]byte, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		_, err := locator.AtRestKey(context.Background())
		if err == nil {
			t.Fatal("at-rest key fetch should time out")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout error should wrap context.DeadlineExceeded: %v", err)
		}
		if !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("timeout error should be explicit: %v", err)
		}
	})

	t.Run("retry after failure", func(t *testing.T) {
		payload, err := json.Marshal(map[string]any{"version": 1, "atRestSecretKey": syntheticAtRestSecret})
		if err != nil {
			t.Fatal(err)
		}
		var locateCalls atomic.Int32
		var runCalls atomic.Int32
		locator := &ElectronLocator{
			locate: func(context.Context) (string, error) {
				if locateCalls.Add(1) == 1 {
					return "", errors.New("WORKBUDDY_ELECTRON_BIN not set; synthetic transient failure")
				}
				return "synthetic-electron", nil
			},
			run: func(context.Context, string) ([]byte, error) {
				runCalls.Add(1)
				return payload, nil
			},
		}
		if _, err := locator.AtRestKey(context.Background()); err == nil {
			t.Fatal("first at-rest key attempt should fail")
		}
		key, err := locator.AtRestKey(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(key) == 0 {
			t.Fatal("retry after a transient locator error should return a key")
		}
		if locateCalls.Load() != 2 || runCalls.Load() != 1 {
			t.Fatal("a failed at-rest lookup should be retried, then cached after success")
		}
	})

	t.Run("runner failure is returned", func(t *testing.T) {
		locator := &ElectronLocator{
			locate: func(context.Context) (string, error) { return "synthetic-electron", nil },
			run: func(context.Context, string) ([]byte, error) {
				return nil, errors.New("exit status 3")
			},
		}
		_, err := locator.AtRestKey(context.Background())
		if err == nil || !strings.Contains(err.Error(), "exit status 3") {
			t.Fatalf("runner failure should be returned to the caller: %v", err)
		}
	})
}

func TestParseAtRestKeyPayloadErrors(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{"empty", ""},
		{"not json", "not-json"},
		{"missing version", `{"atRestSecretKey":"synthetic-secret-never-print"}`},
		{"wrong version", `{"version":2,"atRestSecretKey":"synthetic-secret-never-print"}`},
		{"missing secret", `{"version":1}`},
		{"empty secret", `{"version":1,"atRestSecretKey":""}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseAtRestKeyPayload([]byte(tc.payload))
			if err == nil {
				t.Fatal("invalid at-rest key payload should be rejected")
			}
			if strings.Contains(err.Error(), "synthetic-secret-never-print") {
				t.Fatal("payload error leaked a secret")
			}
		})
	}

	key, err := parseAtRestKeyPayload([]byte(" {\"version\":1,\"atRestSecretKey\":\"" + syntheticAtRestSecret + "\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, want) {
		t.Fatal("parsed at-rest key payload derived the wrong key")
	}
}

func TestRegistryValuesProduceInstallRoots(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Work Buddy")
	exe := filepath.Join(root, "WorkBuddy.exe")
	uninstallExe := filepath.Join(root, "Uninstall WorkBuddy.exe")

	for _, tc := range []struct {
		name      string
		icon      string
		uninstall string
		location  string
	}{
		{"unquoted display icon", exe + ",0", "", ""},
		{"quoted display icon", `"` + exe + `",0`, "", ""},
		{"quoted uninstall string", "", `"` + uninstallExe + `" /allusers`, ""},
		{"unquoted uninstall string with spaces", "", uninstallExe + " /allusers", ""},
		{"install location", "", "", root},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roots := installRootsFromRegistryValues(tc.icon, tc.uninstall, tc.location)
			found := false
			for _, got := range roots {
				if filepath.Clean(got) == filepath.Clean(root) {
					found = true
				}
			}
			if !found {
				t.Fatalf("registry value did not produce install root %q: %v", root, roots)
			}
		})
	}

	if roots := installRootsFromRegistryValues("", "msiexec.exe /x {00000000-0000-0000-0000-000000000000}", ""); len(roots) != 0 {
		t.Fatalf("msiexec uninstall command must not produce an install root: %v", roots)
	}
	if roots := installRootsFromRegistryValues("", "", ""); len(roots) != 0 {
		t.Fatalf("empty registry values should not produce roots: %v", roots)
	}
}
