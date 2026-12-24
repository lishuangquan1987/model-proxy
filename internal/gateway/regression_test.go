package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lishuangquan/model-proxy/internal/core"
)

func gwTestCanonicalJSON(t *testing.T, cfg Config) string {
	t.Helper()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	return string(b)
}

func gwTestBreakUsageStore(t *testing.T, dir string) {
	t.Helper()
	usageDir := filepath.Join(dir, "usage")
	if err := os.RemoveAll(usageDir); err != nil {
		t.Fatalf("remove usage dir: %v", err)
	}
	if err := os.WriteFile(usageDir, []byte("not a directory"), 0600); err != nil {
		t.Fatalf("replace usage dir with file: %v", err)
	}
}

func gwTestCaptureErrorLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestGatewayP2ConfigCanonicalizeRoundTrip(t *testing.T) {
	t.Run("update normalizes and reload matches", func(t *testing.T) {
		dir := t.TempDir()
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		err = store.Update(func(c *Config) error {
			c.Server.Port = 0
			c.Server.ShutdownGraceMs = 0
			c.Usage.RetentionDays = 0
			c.Providers["workbuddy"] = json.RawMessage(`{"authFile":"custom-auth.info"}`)
			c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
			c.Models["p"] = ModelPolicy{Disabled: []string{"bad"}, Aliases: map[string]string{"claude": "hy3"}}
			return nil
		})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		got := store.Get()
		if got.Server.Port != 5678 || got.Server.ShutdownGraceMs != 10000 || got.Usage.RetentionDays != 90 {
			t.Fatalf("update did not normalize before switch: %+v %+v", got.Server, got.Usage)
		}
		if !CommonOf(got.Providers["workbuddy"]).Enabled {
			t.Fatalf("update dropped default workbuddy enabled: %s", got.Providers["workbuddy"])
		}
		var wbFields map[string]any
		if err := json.Unmarshal(got.Providers["workbuddy"], &wbFields); err != nil {
			t.Fatalf("workbuddy raw invalid: %v", err)
		}
		if wbFields["authFile"] != "custom-auth.info" {
			t.Fatalf("update dropped partially configured workbuddy field: %v", wbFields)
		}
		reloaded, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("reload after update: %v", err)
		}
		if updateJSON, reloadJSON := gwTestCanonicalJSON(t, got), gwTestCanonicalJSON(t, reloaded.Get()); updateJSON != reloadJSON {
			t.Fatalf("Update->Load semantic mismatch:\nupdate=%s\nreload=%s", updateJSON, reloadJSON)
		}
		if !reflect.DeepEqual(got, reloaded.Get()) {
			t.Fatalf("Update->Load config snapshot mismatch:\nupdate=%+v\nreload=%+v", got, reloaded.Get())
		}
		data, err := os.ReadFile(filepath.Join(dir, "config.json"))
		if err != nil {
			t.Fatalf("read persisted config: %v", err)
		}
		if !strings.Contains(string(data), "custom-auth.info") {
			t.Fatalf("persisted config lost partial workbuddy field: %s", data)
		}
	})

	t.Run("update restores missing default provider", func(t *testing.T) {
		dir := t.TempDir()
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		err = store.Update(func(c *Config) error {
			c.Providers = map[string]json.RawMessage{"p": json.RawMessage(`{"enabled":true}`)}
			c.Usage.Enabled = false
			return nil
		})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		got := store.Get()
		if !CommonOf(got.Providers["workbuddy"]).Enabled {
			t.Fatalf("update did not restore default workbuddy: %v", got.Providers)
		}
		reloaded, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		if updateJSON, reloadJSON := gwTestCanonicalJSON(t, got), gwTestCanonicalJSON(t, reloaded.Get()); updateJSON != reloadJSON {
			t.Fatalf("Update->Load semantic mismatch after restoring default:\nupdate=%s\nreload=%s", updateJSON, reloadJSON)
		}
	})
}

func TestGatewayP2UpdateCreatesMissingDataDir(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "nested", "data")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("test data dir unexpectedly exists: %v", err)
	}
	store, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig on missing directory: %v", err)
	}
	if err := store.Update(func(c *Config) error {
		c.Server.Port = 6200
		return nil
	}); err != nil {
		t.Fatalf("Update should create missing data directory: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		t.Fatalf("data dir not created: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Fatalf("config file not written: %v", err)
	}
	reloaded, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("reload after first save: %v", err)
	}
	got := reloaded.Get()
	if got.Server.Port != 6200 || !CommonOf(got.Providers["workbuddy"]).Enabled {
		t.Fatalf("reloaded config after first save: %+v", got)
	}
}

func TestGatewayP2AnthropicInvalidTemperatureWithBudgetRejected(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	gwTestEnableProvider(t, cfg, "p")
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
		chat: gwTestTextChat("x"),
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	req := core.ChatRequest{
		Model:       "m1",
		Messages:    gwTestUserMessage("hi"),
		Temperature: gwTestFloatPtr(2.5),
		Reasoning:   &core.Reasoning{BudgetTokens: 100},
	}
	if err := ValidateRequest(req, "anthropic", &p.cat); err == nil {
		t.Fatal("ValidateRequest normalized invalid anthropic input temperature before validating")
	} else {
		gwTestRequireCode(t, err, core.CodeInvalidRequest)
	}
	if n, err := svc.CountTokens(WithChatMeta(context.Background(), "anthropic", false), "p", req); err == nil || n != 0 {
		t.Fatalf("CountTokens accepted invalid anthropic input temperature: %d, %v", n, err)
	} else {
		gwTestRequireCode(t, err, core.CodeInvalidRequest)
	}
	if recs := store.Records(); len(recs) != 0 {
		t.Fatalf("CountTokens wrote records: %+v", recs)
	}
	err = svc.Chat(WithChatMeta(context.Background(), "anthropic", false), "p", req, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeInvalidRequest)
	if p.chatCalls != 0 {
		t.Fatalf("provider called for invalid anthropic input temperature: %d", p.chatCalls)
	}
	recs := store.Records()
	if len(recs) != 1 {
		t.Fatalf("records = %d, want 1", len(recs))
	}
	rec := recs[0]
	if rec.Status != "error" || rec.HTTPStatus != 400 || rec.ErrorCode != string(core.CodeInvalidRequest) || rec.InputTokens != 0 || rec.OutputTokens != 0 {
		t.Fatalf("bad invalid-temperature record: %+v", rec)
	}
	if req.Temperature == nil || *req.Temperature != 2.5 || req.Reasoning == nil || req.Reasoning.BudgetTokens != 100 {
		t.Fatalf("caller request mutated by validation: %+v", req)
	}
}

func TestGatewayP2UndeclaredEffortStrippedFromProviderCopy(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		c.Models["p"] = ModelPolicy{Aliases: map[string]string{
			"nr": "noreason",
			"ne": "noefforts",
			"rs": "reasoning",
		}}
		return nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	var seen core.ChatRequest
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat: core.Catalog{Models: []core.Model{
			{ID: "noreason", Name: "NoReason", Capabilities: core.ModelCapabilities{
				Reasoning: false, Efforts: []string{"high"}, Images: true, Tools: true,
			}},
			{ID: "noefforts", Name: "NoEfforts", Capabilities: core.ModelCapabilities{
				Reasoning: true, Images: true, Tools: true,
			}},
			{ID: "reasoning", Name: "Reasoning", Capabilities: core.ModelCapabilities{
				Reasoning: true, Efforts: []string{"low", "high"}, Images: true, Tools: true,
			}},
		}},
		chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
			seen = req
			return gwTestTextChat("x")(ctx, req, emit)
		},
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	cases := []struct {
		name, model, effort, wantSeenEffort string
	}{
		{"no reasoning capability strips effort despite declared list", "nr", "high", ""},
		{"empty efforts strips declared effort", "ne", "medium", ""},
		{"reasonable capabilities keep allowed effort", "rs", "high", "high"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			reasoning := &core.Reasoning{Effort: tc.effort}
			req := core.ChatRequest{Model: tc.model, Messages: gwTestUserMessage("hi"), Reasoning: reasoning}
			beforeCalls := p.chatCalls
			if err := svc.Chat(context.Background(), "p", req, gwTestNoopSink); err != nil {
				t.Fatalf("Chat: %v", err)
			}
			if p.chatCalls != beforeCalls+1 {
				t.Fatalf("provider chat calls = %d, want %d", p.chatCalls, beforeCalls+1)
			}
			if seen.Reasoning == nil {
				t.Fatal("provider lost reasoning metadata")
			}
			if seen.Reasoning.Effort != tc.wantSeenEffort {
				t.Fatalf("provider reasoning effort = %q, want %q", seen.Reasoning.Effort, tc.wantSeenEffort)
			}
			if seen.Reasoning == reasoning {
				t.Fatal("provider received caller's Reasoning pointer")
			}
			if reasoning.Effort != tc.effort {
				t.Fatalf("caller request reasoning mutated: %q, want %q", reasoning.Effort, tc.effort)
			}
			if _, err := svc.CountTokens(context.Background(), "p", req); err != nil {
				t.Fatalf("CountTokens: %v", err)
			}
			if reasoning.Effort != tc.effort {
				t.Fatalf("caller request reasoning mutated by CountTokens: %q, want %q", reasoning.Effort, tc.effort)
			}
		})
	}
}

func TestGatewayP2AliasValidationOnLoadAndUpdate(t *testing.T) {
	invalid := []struct {
		name    string
		aliases map[string]string
	}{
		{"empty alias name", map[string]string{"": "hy3"}},
		{"empty alias target", map[string]string{"a": ""}},
		{"self reference", map[string]string{"a": "a"}},
		{"chain", map[string]string{"a": "b", "b": "c"}},
		{"cycle", map[string]string{"a": "b", "b": "a"}},
	}
	for _, tc := range invalid {
		tc := tc
		t.Run("load/"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			payload, err := json.Marshal(map[string]any{
				"models": map[string]any{"p": map[string]any{"aliases": tc.aliases}},
			})
			if err != nil {
				t.Fatalf("marshal invalid config payload: %v", err)
			}
			gwWriteConfigFile(t, dir, string(payload))
			store, err := LoadConfig(dir)
			if err == nil {
				t.Fatalf("LoadConfig accepted invalid aliases %v", tc.aliases)
			}
			if store != nil {
				t.Fatalf("LoadConfig returned store on validation error: %+v", store)
			}
			if !strings.Contains(err.Error(), "alias") {
				t.Fatalf("validation error does not mention alias: %v", err)
			}
		})
		t.Run("update/"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store, err := LoadConfig(dir)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			before := gwTestCanonicalJSON(t, store.Get())
			err = store.Update(func(c *Config) error {
				c.Models["p"] = ModelPolicy{Aliases: tc.aliases}
				return nil
			})
			if err == nil {
				t.Fatalf("Update accepted invalid aliases %v", tc.aliases)
			}
			if after := gwTestCanonicalJSON(t, store.Get()); after != before {
				t.Fatalf("Update changed memory on invalid alias:\nbefore=%s\nafter=%s", before, after)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(statErr) {
				t.Fatalf("config file written despite invalid alias: %v", statErr)
			}
		})
	}

	valid := map[string]string{"claude": "hy3", "sonnet": "hy3"}
	t.Run("valid aliases survive load and update", func(t *testing.T) {
		dir := t.TempDir()
		payload, err := json.Marshal(map[string]any{
			"models": map[string]any{"p": map[string]any{"aliases": valid}},
		})
		if err != nil {
			t.Fatalf("marshal valid payload: %v", err)
		}
		gwWriteConfigFile(t, dir, string(payload))
		store, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig valid aliases: %v", err)
		}
		if got := store.Get().Models["p"].Aliases; got["claude"] != "hy3" || got["sonnet"] != "hy3" || len(got) != 2 {
			t.Fatalf("loaded aliases = %v", got)
		}
		dir2 := t.TempDir()
		store2, err := LoadConfig(dir2)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if err := store2.Update(func(c *Config) error {
			c.Models["p"] = ModelPolicy{Aliases: valid}
			return nil
		}); err != nil {
			t.Fatalf("Update valid aliases: %v", err)
		}
		reloaded, err := LoadConfig(dir2)
		if err != nil {
			t.Fatalf("reload valid aliases: %v", err)
		}
		if got := reloaded.Get().Models["p"].Aliases; got["claude"] != "hy3" || got["sonnet"] != "hy3" || len(got) != 2 {
			t.Fatalf("persisted aliases = %v", got)
		}
	})
}

func TestGatewayP2AliasKeyCollisionUsesRealID(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		c.Models["p"] = ModelPolicy{Aliases: map[string]string{"claude": "hy3", "sonnet": "hy3"}}
		return nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	seen := ""
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat: core.Catalog{Models: []core.Model{
			{ID: "claude", Name: "RealClaude"},
			{ID: "hy3", Name: "Hy3"},
			{ID: "other", Name: "Other"},
		}},
		chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
			seen = req.Model
			return gwTestTextChat("x")(ctx, req, emit)
		},
	}
	svc := NewService(cfg, nil, map[string]core.Provider{"p": p})
	checkCatalog := func(t *testing.T, want map[string]string) {
		t.Helper()
		cat, err := svc.Catalog(context.Background(), "p")
		if err != nil {
			t.Fatalf("Catalog: %v", err)
		}
		got := map[string]core.Model{}
		for _, m := range cat.Models {
			if _, dup := got[m.ID]; dup {
				t.Fatalf("duplicate catalog id %q in %+v", m.ID, cat.Models)
			}
			got[m.ID] = m
		}
		if len(got) != len(want) {
			t.Fatalf("catalog ids = %v, want %v", got, want)
		}
		for id, name := range want {
			if m, ok := got[id]; !ok || m.Name != name {
				t.Fatalf("catalog model %s = %+v, want name %q", id, m, name)
			}
		}
	}

	checkCatalog(t, map[string]string{"claude": "RealClaude", "sonnet": "Hy3", "other": "Other"})
	if err := svc.Chat(context.Background(), "p", core.ChatRequest{Model: "claude"}, gwTestNoopSink); err != nil {
		t.Fatalf("Chat colliding real id: %v", err)
	}
	if seen != "claude" {
		t.Fatalf("colliding alias key resolved to %q, want real id claude", seen)
	}
	if err := svc.Chat(context.Background(), "p", core.ChatRequest{Model: "sonnet"}, gwTestNoopSink); err != nil {
		t.Fatalf("Chat valid alias: %v", err)
	}
	if seen != "hy3" {
		t.Fatalf("valid alias resolved to %q, want hy3", seen)
	}

	if err := cfg.Update(func(c *Config) error {
		c.Models["p"] = ModelPolicy{
			Disabled: []string{"claude"},
			Aliases:  map[string]string{"claude": "hy3", "sonnet": "hy3"},
		}
		return nil
	}); err != nil {
		t.Fatalf("disable colliding real id: %v", err)
	}
	beforeCalls := p.chatCalls
	err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "claude"}, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeNotFound)
	if p.chatCalls != beforeCalls {
		t.Fatalf("disabled colliding real id called provider: %d -> %d", beforeCalls, p.chatCalls)
	}
	checkCatalog(t, map[string]string{"sonnet": "Hy3", "other": "Other"})
}

func TestGatewayP2TrimSummaryExtendedRedaction(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		secrets  []string
		contains []string
		exact    string
	}{
		{
			name:     "bearer token",
			in:       "upstream failed Bearer bearer-secret-123",
			secrets:  []string{"bearer-secret-123"},
			contains: []string{"Bearer ***"},
		},
		{
			name:     "standalone sk token",
			in:       "upstream rejected sk-proj-abcdef1234567890",
			secrets:  []string{"sk-proj-abcdef1234567890"},
			contains: []string{"sk-***"},
		},
		{
			name:     "x-api-key header",
			in:       "request x-api-key: header-secret-123 failed",
			secrets:  []string{"header-secret-123"},
			contains: []string{"x-api-key: ***"},
		},
		{
			name:     "x_api_key assignment",
			in:       "X_API_KEY=underscore-secret-456",
			secrets:  []string{"underscore-secret-456"},
			contains: []string{"X_API_KEY=***"},
		},
		{
			name:     "query api_key",
			in:       "GET https://example.test/v1?api_key=query-secret-123&x=1",
			secrets:  []string{"query-secret-123"},
			contains: []string{"?api_key=***&x=1"},
		},
		{
			name:     "query key",
			in:       "GET https://example.test/v1?x=1&key=key-secret-123",
			secrets:  []string{"key-secret-123"},
			contains: []string{"&key=***"},
		},
		{
			name:     "query token",
			in:       "GET https://example.test/v1?token=token-secret-123",
			secrets:  []string{"token-secret-123"},
			contains: []string{"?token=***"},
		},
		{
			name:     "query access_token",
			in:       "GET https://example.test/v1?access_token=access-secret-123&x=1",
			secrets:  []string{"access-secret-123"},
			contains: []string{"?access_token=***&x=1"},
		},
		{
			name:    "windows absolute path",
			in:      `open C:\Users\alice\AppData\secret.txt failed`,
			secrets: []string{`C:\Users\alice`, `AppData\secret.txt`},
			exact:   "open <path> failed",
		},
		{
			name:    "unc path",
			in:      `open \\fileserver\share\secret.txt failed`,
			secrets: []string{`\\fileserver`, `share\secret.txt`},
			exact:   "open <path> failed",
		},
		{
			name:  "posix absolute paths",
			in:    `paths /root/.ssh/id_rsa /tmp/work/a /var/log/x /etc/passwd /opt/app/c /private/var/x /mnt/disk/y /Volumes/Disk/z`,
			exact: "paths <path> <path> <path> <path> <path> <path> <path> <path>",
		},
		{
			name:  "bare posix absolute roots",
			in:    "read /tmp and /etc then /root",
			exact: "read <path> and <path> then <path>",
		},
		{
			name:  "plain short text unchanged",
			in:    "not_found: unknown provider: ghost",
			exact: "not_found: unknown provider: ghost",
		},
		{
			name:  "prose with key=value unchanged",
			in:    "the key=value pair and task-force and disk-usage and risk-free",
			exact: "the key=value pair and task-force and disk-usage and risk-free",
		},
		{
			name:  "harmless url unchanged",
			in:    "see https://example.test/v1/docs for details",
			exact: "see https://example.test/v1/docs for details",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := trimSummary(tc.in)
			if tc.exact != "" {
				if got != tc.exact {
					t.Fatalf("trimSummary = %q, want %q", got, tc.exact)
				}
				return
			}
			for _, secret := range tc.secrets {
				if strings.Contains(got, secret) {
					t.Fatalf("summary leaked %q: %q", secret, got)
				}
			}
			for _, want := range tc.contains {
				if !strings.Contains(got, want) {
					t.Fatalf("summary %q missing %q", got, want)
				}
			}
			if len(got) > 200 || !utf8.ValidString(got) {
				t.Fatalf("summary violates size/UTF-8 boundary: len=%d valid=%v value=%q", len(got), utf8.ValidString(got), got)
			}
		})
	}
}

func TestGatewayP2UsageAppendFailureLogged(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	gwTestEnableProvider(t, cfg, "p")
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
		chat: gwTestTextChat("response text must not be logged"),
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	logs := gwTestCaptureErrorLogs(t)
	gwTestBreakUsageStore(t, dir)

	req := core.ChatRequest{Model: "m1", Messages: gwTestUserMessage("prompt secret must not be logged")}
	if err := svc.Chat(WithChatMeta(context.Background(), "openai", true), "p", req, gwTestNoopSink); err != nil {
		t.Fatalf("Chat failed because usage append failed: %v", err)
	}
	out := logs.String()
	for _, want := range []string{"provider=p", "recordID=", "err="} {
		if !strings.Contains(out, want) {
			t.Fatalf("usage append log missing %q: %s", want, out)
		}
	}
	for _, leak := range []string{"prompt secret", "response text"} {
		if strings.Contains(out, leak) {
			t.Fatalf("usage append log leaked message content %q: %s", leak, out)
		}
	}

	logs.Reset()
	parseErr := errors.New(`bad json Bearer parse-log-secret at /root/secret.txt`)
	svc.RecordParseError(context.Background(), "p", "anthropic", "claude", parseErr)
	out = logs.String()
	for _, want := range []string{"provider=p", "recordID=", "err="} {
		if !strings.Contains(out, want) {
			t.Fatalf("parse-error append log missing %q: %s", want, out)
		}
	}
	for _, leak := range []string{"parse-log-secret", "/root/secret.txt"} {
		if strings.Contains(out, leak) {
			t.Fatalf("parse-error append log leaked error content %q: %s", leak, out)
		}
	}

	logs.Reset()
	p.chat = func(context.Context, core.ChatRequest, core.EventSink) error {
		return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "upstream Bearer log-secret-xyz at /tmp/x"}
	}
	err = svc.Chat(WithChatMeta(context.Background(), "openai", true), "p", req, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
	out = logs.String()
	for _, want := range []string{"provider=p", "recordID=", "err="} {
		if !strings.Contains(out, want) {
			t.Fatalf("failed-chat append log missing %q: %s", want, out)
		}
	}
	for _, leak := range []string{"log-secret-xyz", "/tmp/x"} {
		if strings.Contains(out, leak) {
			t.Fatalf("failed-chat append log leaked error content %q: %s", leak, out)
		}
	}
}

func TestGatewayP2SinkErrorIgnoredByProviderStillCancelled(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	gwTestEnableProvider(t, cfg, "p")
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
		chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
			_ = emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1", Model: req.Model})
			_ = emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "x"})
			return nil // 模拟 provider 忽略 sink 错误
		},
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	sinkErr := errors.New("client disconnected")
	err = svc.Chat(WithChatMeta(context.Background(), "openai", true), "p", core.ChatRequest{
		Model:    "m1",
		Messages: gwTestUserMessage("hi"),
	}, func(e core.StreamEvent) error {
		if e.Kind == core.EventTextDelta {
			return sinkErr
		}
		return nil
	})
	gwTestRequireCode(t, err, core.CodeInternal)
	if !errors.Is(err, sinkErr) {
		t.Fatalf("returned error does not wrap sink error: %v", err)
	}
	recs := store.Records()
	if len(recs) != 1 {
		t.Fatalf("records = %d, want 1; %+v", len(recs), recs)
	}
	rec := recs[0]
	if rec.Status != "cancelled" || rec.HTTPStatus != 500 || rec.ErrorCode != string(core.CodeInternal) {
		t.Fatalf("ignored sink error recorded as success/error: %+v", rec)
	}
	if rec.InputTokens != 5 || rec.OutputTokens != 1 {
		t.Fatalf("bad ignored-sink-error tokens: %+v", rec)
	}
}
