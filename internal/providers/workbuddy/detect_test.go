package workbuddy

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestKindAndDetectorKind(t *testing.T) {
	if Kind.ID != "workbuddy" || Kind.Name != "WorkBuddy" || Kind.Description == "" {
		t.Fatal("WorkBuddy Kind metadata is incomplete")
	}
	if got := (Detector{}).Kind(); got != Kind {
		t.Fatal("Detector.Kind should return the WorkBuddy Kind")
	}
}

func TestDetectorMissingCredentialsIsNotAnError(t *testing.T) {
	isolateAuthEnv(t)
	candidates, err := (Detector{}).Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("missing credentials should produce no candidates, got %d", len(candidates))
	}
}

func TestDetectorStates(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hexDecodeForTest("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	encryptedAccess := encryptedValue(t, float64(1), sealSyntheticEnvelope(t, key, 1, nonce, "synthetic-access"))
	encryptedRefresh := encryptedValue(t, float64(1), sealSyntheticEnvelope(t, key, 1, nonce, "synthetic-refresh"))

	now := time.Now()
	future := now.Add(time.Hour).UnixMilli()
	past := now.Add(-time.Hour).UnixMilli()

	cases := []struct {
		name string
		doc  map[string]any
		want string
	}{
		{
			name: "plaintext ready with future milliseconds",
			doc:  map[string]any{"accessToken": "synthetic-access", "expiresAt": future, "domain": "cn.example.test"},
			want: "ready",
		},
		{
			name: "plaintext ready with future seconds",
			doc:  map[string]any{"accessToken": "synthetic-access", "expiresAt": now.Add(2 * time.Hour).Unix()},
			want: "ready",
		},
		{
			name: "ready with refresh token after expiry",
			doc:  map[string]any{"accessToken": "synthetic-access", "refreshToken": "synthetic-refresh", "expiresAt": past},
			want: "ready",
		},
		{
			name: "needs login when expired without refresh token",
			doc:  map[string]any{"accessToken": "synthetic-access", "expiresAt": past},
			want: "needs_login",
		},
		{
			name: "needs login when refresh token is empty",
			doc:  map[string]any{"accessToken": "synthetic-access", "refreshToken": "", "expiresAt": past},
			want: "needs_login",
		},
		{
			name: "needs login when access token is missing",
			doc:  map[string]any{"expiresAt": future},
			want: "needs_login",
		},
		{
			name: "unknown when accessToken is encrypted",
			doc:  map[string]any{"accessToken": encryptedAccess, "refreshToken": "synthetic-refresh", "expiresAt": future},
			want: "unknown",
		},
		{
			name: "unknown when refreshToken is encrypted",
			doc:  map[string]any{"accessToken": "synthetic-access", "refreshToken": encryptedRefresh, "expiresAt": future},
			want: "unknown",
		},
		{
			name: "nested structure is understood",
			doc: map[string]any{
				"auth":    map[string]any{"accessToken": "synthetic-access", "expiresAt": future},
				"account": map[string]any{"uid": "synthetic-uid"},
			},
			want: "ready",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := isolateAuthEnv(t)
			path := filepath.Join(env.Root, "detect-auth.info")
			writeAuthFile(t, path, tc.doc, time.Time{})
			t.Setenv("WORKBUDDY_AUTH_FILE", path)
			if strings.Contains(tc.name, "unknown") {
				// 探测阶段不得启动 Electron；指向不存在的二进制也不应影响状态判断。
				t.Setenv("WORKBUDDY_ELECTRON_BIN", filepath.Join(env.Root, "missing-electron.exe"))
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			candidates, err := (Detector{}).Detect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(candidates) != 1 {
				t.Fatalf("expected one candidate, got %d", len(candidates))
			}
			c := candidates[0]
			if c.Kind != Kind.ID || c.ID != "cn" || c.Label != "WorkBuddy（国内版）" {
				t.Fatal("candidate identity fields are incorrect")
			}
			if string(c.Auth) != tc.want {
				t.Fatalf("candidate auth = %q, want %q", c.Auth, tc.want)
			}
			if !reflect.DeepEqual(c.Paths, []string{path}) {
				t.Fatal("candidate Paths should list the read-only credential file")
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatal("Detect must not modify the credential file")
			}
		})
	}
}

func TestDetectorIgnoresGlobalAIOnly(t *testing.T) {
	env := isolateAuthEnv(t)
	dirs := autoAuthDirs(t, env)
	writeAuthFile(t, filepath.Join(dirs[0], "workbuddy-desktop-ai.info"), map[string]any{
		"accessToken": "synthetic-global", "expiresAt": time.Now().Add(time.Hour).UnixMilli(),
	}, time.Time{})
	candidates, err := (Detector{}).Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatal("Detector must not report the unsupported Global auth file")
	}
}

func TestDetectorExplicitMissingEnvIsError(t *testing.T) {
	env := isolateAuthEnv(t)
	t.Setenv("WORKBUDDY_AUTH_FILE", filepath.Join(env.Root, "missing.info"))
	candidates, err := (Detector{}).Detect(context.Background())
	if err == nil {
		t.Fatal("an explicitly configured missing auth file should be reported as a configuration error")
	}
	if len(candidates) != 0 {
		t.Fatal("a failed explicit credential path should not produce candidates")
	}
}
