package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/tokens"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

type gwTestProvider struct {
	meta        core.Meta
	cat         core.Catalog
	modelsErr   error
	status      core.Status
	chat        func(context.Context, core.ChatRequest, core.EventSink) error
	chatCalls   int
	modelsCalls int
}

func (f *gwTestProvider) Meta() core.Meta { return f.meta }

func (f *gwTestProvider) Status(context.Context) core.Status { return f.status }

func (f *gwTestProvider) Models(context.Context) (core.Catalog, error) {
	f.modelsCalls++
	if f.modelsErr != nil {
		return core.Catalog{}, f.modelsErr
	}
	return f.cat, nil
}

func (f *gwTestProvider) Chat(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
	f.chatCalls++
	if f.chat != nil {
		return f.chat(ctx, req, emit)
	}
	return nil
}

func (f *gwTestProvider) Close() error { return nil }

func gwTestIntPtr(v int) *int { return &v }

func gwTestFloatPtr(v float64) *float64 { return &v }

func gwTestNoopSink(core.StreamEvent) error { return nil }

func gwTestTextChat(text string) func(context.Context, core.ChatRequest, core.EventSink) error {
	return func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
		if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1", Model: req.Model}); err != nil {
			return err
		}
		if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: text}); err != nil {
			return err
		}
		return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop})
	}
}

func gwTestRequireCode(t *testing.T, err error, code core.ErrorCode) *core.Error {
	t.Helper()
	var ce *core.Error
	if !errors.As(err, &ce) {
		t.Fatalf("want core.Error code %s, got %T: %v", code, err, err)
	}
	if ce.Code != code {
		t.Fatalf("want core.Error code %s, got %s (%v)", code, ce.Code, err)
	}
	return ce
}

func gwTestUsageStore(t *testing.T, dir string) *usage.Store {
	t.Helper()
	store, err := usage.Open(dir, 90)
	if err != nil {
		t.Fatalf("open usage store: %v", err)
	}
	return store
}

func gwTestUserMessage(text string) []core.Message {
	return []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Type: core.PartText, Text: text}}}}
}

func gwTestEnableProvider(t *testing.T, cfg *ConfigStore, id string) {
	t.Helper()
	if err := cfg.Update(func(c *Config) error {
		c.Providers[id] = json.RawMessage(`{"enabled":true}`)
		return nil
	}); err != nil {
		t.Fatalf("enable provider %s: %v", id, err)
	}
}

func TestGatewayDefaultWorkbuddyUsable(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	p := &gwTestProvider{
		meta: core.Meta{ID: "workbuddy", Name: "WorkBuddy"},
		cat:  core.Catalog{Models: []core.Model{{ID: "hy3", Name: "hy3", MaxOutput: 8192}}},
		chat: gwTestTextChat("ok"),
	}
	svc := NewService(cfg, nil, map[string]core.Provider{"workbuddy": p})
	req := core.ChatRequest{Model: "hy3", Messages: gwTestUserMessage("hi")}
	ctx := WithChatMeta(context.Background(), "openai", false)
	n, err := svc.CountTokens(ctx, "workbuddy", req)
	if err != nil {
		t.Fatalf("CountTokens default workbuddy: %v", err)
	}
	if n != 5 {
		t.Fatalf("CountTokens = %d, want 5", n)
	}
	if err := svc.Chat(ctx, "workbuddy", req, gwTestNoopSink); err != nil {
		t.Fatalf("Chat default workbuddy: %v", err)
	}
	if p.chatCalls != 1 {
		t.Fatalf("chat calls = %d, want 1", p.chatCalls)
	}
	if _, err := svc.Catalog(context.Background(), "ghost"); err == nil {
		t.Fatal("unknown provider catalog unexpectedly succeeded")
	} else {
		gwTestRequireCode(t, err, core.CodeNotFound)
	}
	if err := svc.Chat(ctx, "ghost", req, gwTestNoopSink); err == nil {
		t.Fatal("unknown provider chat unexpectedly succeeded")
	} else {
		gwTestRequireCode(t, err, core.CodeNotFound)
	}
}

func TestGatewayAliasDisabledAndUsageOnce(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		c.Models["p"] = ModelPolicy{Disabled: []string{"bad"}, Aliases: map[string]string{"claude": "hy3"}}
		return nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	var gotModel string
	p := &gwTestProvider{
		meta: core.Meta{ID: "p", Name: "P"},
		cat: core.Catalog{Models: []core.Model{
			{ID: "hy3", Name: "hy3", MaxOutput: 8192},
			{ID: "bad", Name: "bad"},
		}},
		chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
			gotModel = req.Model
			return gwTestTextChat("hello")(ctx, req, emit)
		},
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	ctx := WithChatMeta(context.Background(), "openai", true)
	var events []core.StreamEvent
	err = svc.Chat(ctx, "p", core.ChatRequest{
		Model:    "claude",
		Messages: gwTestUserMessage("hi"),
	}, func(e core.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatalf("Chat alias: %v", err)
	}
	if gotModel != "hy3" {
		t.Fatalf("resolved model = %q, want hy3", gotModel)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	recs := store.Records()
	if len(recs) != 1 {
		t.Fatalf("records = %d, want 1: %+v", len(recs), recs)
	}
	rec := recs[0]
	if rec.ID == "" || rec.Time.IsZero() || rec.Time.Location() != time.UTC {
		t.Fatalf("bad identity/time: %+v", rec)
	}
	if rec.Provider != "p" || rec.Protocol != "openai" || !rec.Stream {
		t.Fatalf("bad request metadata: %+v", rec)
	}
	if rec.RequestedModel != "claude" || rec.Model != "hy3" {
		t.Fatalf("bad model metadata: requested=%q model=%q", rec.RequestedModel, rec.Model)
	}
	if rec.InputTokens != 5 || rec.OutputTokens != 2 {
		t.Fatalf("tokens = %d/%d, want 5/2", rec.InputTokens, rec.OutputTokens)
	}
	if rec.Counter != "heuristic-v1" {
		t.Fatalf("counter = %q", rec.Counter)
	}
	if rec.Status != "ok" || rec.HTTPStatus != 200 || rec.ErrorCode != "" || rec.ErrorSummary != "" {
		t.Fatalf("bad status metadata: %+v", rec)
	}
	if rec.DurationMs < 0 || rec.FirstTokenMs < 0 {
		t.Fatalf("negative timing: %+v", rec)
	}

	err = svc.Chat(ctx, "p", core.ChatRequest{Model: "bad"}, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeNotFound)
	if p.chatCalls != 1 {
		t.Fatalf("provider chat called for disabled model: calls=%d", p.chatCalls)
	}
	recs = store.Records()
	if len(recs) != 2 {
		t.Fatalf("records after disabled model = %d, want 2", len(recs))
	}
	rec = recs[len(recs)-1]
	if rec.RequestedModel != "bad" || rec.Model != "" || rec.InputTokens != 0 || rec.OutputTokens != 0 {
		t.Fatalf("bad disabled-model record: %+v", rec)
	}
	if rec.Status != "error" || rec.HTTPStatus != 404 || rec.ErrorCode != string(core.CodeNotFound) || rec.ErrorSummary == "" {
		t.Fatalf("bad disabled-model status: %+v", rec)
	}
	if rec.Protocol != "openai" || !rec.Stream || rec.Counter != "heuristic-v1" {
		t.Fatalf("bad disabled-model metadata: %+v", rec)
	}

	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":false}`)
		return nil
	}); err != nil {
		t.Fatalf("disable provider: %v", err)
	}
	err = svc.Chat(ctx, "p", core.ChatRequest{Model: "hy3"}, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeProviderDisabled)
	if p.chatCalls != 1 {
		t.Fatalf("provider chat called while disabled: calls=%d", p.chatCalls)
	}
	recs = store.Records()
	if len(recs) != 3 {
		t.Fatalf("records after provider disabled = %d, want 3", len(recs))
	}
	rec = recs[len(recs)-1]
	if rec.Status != "error" || rec.HTTPStatus != 404 || rec.ErrorCode != string(core.CodeProviderDisabled) {
		t.Fatalf("bad provider-disabled record: %+v", rec)
	}
	if rec.RequestedModel != "hy3" || rec.InputTokens != 0 || rec.OutputTokens != 0 {
		t.Fatalf("bad provider-disabled token metadata: %+v", rec)
	}
}

func TestGatewayMaxTokensConflict(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	gwTestEnableProvider(t, cfg, "p")
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "m1"}}},
		chat: gwTestTextChat("x"),
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	a, b := 10, 20
	req := core.ChatRequest{Model: "m1", MaxTokens: &a, MaxCompletionTokens: &b}

	err = svc.Chat(context.Background(), "missing", req, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeNotFound)
	recs := store.Records()
	if len(recs) != 1 || recs[0].HTTPStatus != 404 || recs[0].ErrorCode != string(core.CodeNotFound) {
		t.Fatalf("unknown-provider record: %+v", recs)
	}

	err = svc.Chat(context.Background(), "p", req, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeInvalidRequest)
	if p.chatCalls != 0 {
		t.Fatalf("provider chat called on max conflict: calls=%d", p.chatCalls)
	}
	recs = store.Records()
	if len(recs) != 2 {
		t.Fatalf("records = %d, want 2", len(recs))
	}
	rec := recs[len(recs)-1]
	if rec.Status != "error" || rec.HTTPStatus != 400 || rec.ErrorCode != string(core.CodeInvalidRequest) {
		t.Fatalf("bad max-conflict status: %+v", rec)
	}
	if rec.InputTokens != 0 || rec.OutputTokens != 0 {
		t.Fatalf("max conflict tokens = %d/%d, want 0/0", rec.InputTokens, rec.OutputTokens)
	}
}

func TestGatewayAliasSingleHopAndCatalog(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat: core.Catalog{
			Source:    core.SourceCache,
			FetchedAt: time.Unix(1700000000, 0).UTC(),
			Models: []core.Model{
				{ID: "hy3", Name: "Hy", MaxOutput: 8192},
				{ID: "other", Name: "Other", MaxOutput: 4096},
				{ID: "off", Name: "Off"},
			},
		},
	}
	policy := ModelPolicy{
		Disabled: []string{"off"},
		Aliases: map[string]string{
			"claude":    "hy3",
			"sonnet":    "hy3",
			"badalias":  "off",
			"missalias": "nope",
		},
	}
	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		c.Models["p"] = policy
		return nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	svc := NewService(cfg, nil, map[string]core.Provider{"p": p})
	cat, err := svc.Catalog(context.Background(), "p")
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if cat.Source != core.SourceCache || !cat.FetchedAt.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Fatalf("catalog metadata not preserved: %+v", cat)
	}
	got := map[string]core.Model{}
	for _, m := range cat.Models {
		got[m.ID] = m
	}
	if len(got) != 3 {
		t.Fatalf("catalog models = %v, want claude/sonnet/other", got)
	}
	for _, id := range []string{"claude", "sonnet"} {
		m, ok := got[id]
		if !ok || m.Name != "Hy" || m.MaxOutput != 8192 {
			t.Fatalf("bad alias model %s: %+v", id, m)
		}
	}
	if m, ok := got["other"]; !ok || m.Name != "Other" {
		t.Fatalf("missing real model other: %+v", got)
	}
	for _, id := range []string{"hy3", "off", "hop", "badalias", "missalias"} {
		if _, ok := got[id]; ok {
			t.Fatalf("catalog unexpectedly contains %s", id)
		}
	}

	seen := ""
	p.chat = func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
		seen = req.Model
		return gwTestTextChat("x")(ctx, req, emit)
	}
	for _, alias := range []string{"claude", "sonnet"} {
		seen = ""
		if err := svc.Chat(context.Background(), "p", core.ChatRequest{Model: alias}, gwTestNoopSink); err != nil {
			t.Fatalf("Chat(%s): %v", alias, err)
		}
		if seen != "hy3" {
			t.Fatalf("Chat(%s) resolved model = %q, want hy3", alias, seen)
		}
	}
	calls := p.chatCalls
	for _, model := range []string{"hop", "badalias", "missalias", "off", "absent"} {
		err := svc.Chat(context.Background(), "p", core.ChatRequest{Model: model}, gwTestNoopSink)
		gwTestRequireCode(t, err, core.CodeNotFound)
	}
	if p.chatCalls != calls {
		t.Fatalf("provider called for unresolved alias/disabled model: %d -> %d", calls, p.chatCalls)
	}

	if err := cfg.Update(func(c *Config) error {
		c.Models["p"] = ModelPolicy{
			Disabled: []string{"hy3", "off"},
			Aliases:  policy.Aliases,
		}
		return nil
	}); err != nil {
		t.Fatalf("disable alias target: %v", err)
	}
	cat, err = svc.Catalog(context.Background(), "p")
	if err != nil {
		t.Fatalf("Catalog after disabling target: %v", err)
	}
	if len(cat.Models) != 1 || cat.Models[0].ID != "other" {
		t.Fatalf("catalog after disabling target = %+v, want only other", cat.Models)
	}
	err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "claude"}, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeNotFound)
}

func TestGatewayCapabilitiesAliasChatAndCountTokens(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		c.Models["p"] = ModelPolicy{Aliases: map[string]string{
			"claude-vision": "vision",
			"claude-plain":  "plain",
			"claude-tools":  "tools",
		}}
		return nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	var lastReq core.ChatRequest
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat: core.Catalog{Models: []core.Model{
			{ID: "vision", Name: "Vision", Capabilities: core.ModelCapabilities{
				Images: true, Tools: true, Reasoning: true, Efforts: []string{"low", "high"},
			}},
			{ID: "plain", Name: "Plain", Capabilities: core.ModelCapabilities{Reasoning: true, Efforts: []string{"low"}}},
			{ID: "tools", Name: "Tools", Capabilities: core.ModelCapabilities{Tools: true}},
		}},
		chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
			lastReq = req
			return gwTestTextChat("x")(ctx, req, emit)
		},
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})

	if err := ValidateRequest(core.ChatRequest{Model: "vision", Reasoning: &core.Reasoning{Effort: "medium"}}, "openai", &p.cat); err == nil {
		t.Fatal("ValidateRequest accepted unsupported effort for real model")
	} else {
		gwTestRequireCode(t, err, core.CodeInvalidRequest)
	}
	if err := ValidateRequest(core.ChatRequest{Model: "vision", Reasoning: &core.Reasoning{Effort: "high"}}, "openai", &p.cat); err != nil {
		t.Fatalf("ValidateRequest rejected supported effort: %v", err)
	}

	imageReq := func(model string) core.ChatRequest {
		return core.ChatRequest{Model: model, Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{
			{Type: core.PartImage, Image: &core.Image{URL: "https://example.com/a.png"}},
			{Type: core.PartText, Text: "hi"},
		}}}}
	}
	toolsDefReq := func(model string) core.ChatRequest {
		return core.ChatRequest{Model: model, Tools: []core.Tool{{Name: "lookup", Schema: json.RawMessage(`{"type":"object"}`)}}}
	}
	toolChoiceReq := func(model string) core.ChatRequest {
		return core.ChatRequest{Model: model, ToolChoice: &core.ToolChoice{Mode: core.ToolChoiceAuto}}
	}
	toolCallReq := func(model string) core.ChatRequest {
		return core.ChatRequest{Model: model, Messages: []core.Message{{Role: core.RoleAssistant, Parts: []core.Part{{
			Type:     core.PartToolCall,
			ToolCall: &core.ToolCall{ID: "c1", Name: "lookup", Arguments: json.RawMessage(`{}`)},
		}}}}}
	}
	toolResultReq := func(model string) core.ChatRequest {
		return core.ChatRequest{Model: model, Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{{
			Type:       core.PartToolResult,
			ToolResult: &core.ToolResult{CallID: "c1", Content: "result"},
		}}}}}
	}
	effortReq := func(model, effort string) core.ChatRequest {
		return core.ChatRequest{Model: model, Reasoning: &core.Reasoning{Effort: effort}}
	}

	cases := []struct {
		name      string
		req       core.ChatRequest
		wantCode  core.ErrorCode
		wantModel string
	}{
		{"alias image on plain", imageReq("claude-plain"), core.CodeUnsupported, ""},
		{"alias tools definition on plain", toolsDefReq("claude-plain"), core.CodeUnsupported, ""},
		{"alias tool choice on plain", toolChoiceReq("claude-plain"), core.CodeUnsupported, ""},
		{"alias tool call history on plain", toolCallReq("claude-plain"), core.CodeUnsupported, ""},
		{"alias tool result history on plain", toolResultReq("claude-plain"), core.CodeUnsupported, ""},
		{"alias image on vision", imageReq("claude-vision"), "", "vision"},
		{"alias tools definition on vision", toolsDefReq("claude-vision"), "", "vision"},
		{"alias effort medium on vision", effortReq("claude-vision", "medium"), core.CodeInvalidRequest, ""},
		{"alias effort high on vision", effortReq("claude-vision", "high"), "", "vision"},
		{"alias effort high on plain", effortReq("claude-plain", "high"), core.CodeInvalidRequest, ""},
		{"alias effort low on plain", effortReq("claude-plain", "low"), "", "plain"},
		{"real effort medium on vision", effortReq("vision", "medium"), core.CodeInvalidRequest, ""},
		{"real image on plain", imageReq("plain"), core.CodeUnsupported, ""},
		{"alias effort undeclared on tools", effortReq("claude-tools", "medium"), "", "tools"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name+"/chat", func(t *testing.T) {
			beforeRecs := len(store.Records())
			beforeCalls := p.chatCalls
			lastReq = core.ChatRequest{}
			err := svc.Chat(WithChatMeta(context.Background(), "openai", false), "p", tc.req, gwTestNoopSink)
			recs := store.Records()
			if len(recs) != beforeRecs+1 {
				t.Fatalf("records = %d, want %d", len(recs), beforeRecs+1)
			}
			rec := recs[len(recs)-1]
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("Chat: %v", err)
				}
				if p.chatCalls != beforeCalls+1 {
					t.Fatalf("chat calls = %d, want %d", p.chatCalls, beforeCalls+1)
				}
				if tc.wantModel != "" && lastReq.Model != tc.wantModel {
					t.Fatalf("provider model = %q, want %q", lastReq.Model, tc.wantModel)
				}
				if rec.Status != "ok" || rec.HTTPStatus != 200 || rec.ErrorCode != "" {
					t.Fatalf("bad success record: %+v", rec)
				}
				if rec.Model != tc.wantModel || rec.RequestedModel != tc.req.Model {
					t.Fatalf("bad model metadata: %+v", rec)
				}
			} else {
				gwTestRequireCode(t, err, tc.wantCode)
				if p.chatCalls != beforeCalls {
					t.Fatalf("provider called on capability failure: %d -> %d", beforeCalls, p.chatCalls)
				}
				if rec.Status != "error" || rec.HTTPStatus != HTTPStatusFor(tc.wantCode) || rec.ErrorCode != string(tc.wantCode) {
					t.Fatalf("bad failure record: %+v", rec)
				}
				if rec.RequestedModel != tc.req.Model || rec.InputTokens != 0 || rec.OutputTokens != 0 {
					t.Fatalf("bad failure token metadata: %+v", rec)
				}
			}
		})
		t.Run(tc.name+"/count", func(t *testing.T) {
			beforeRecs := len(store.Records())
			beforeCalls := p.chatCalls
			n, err := svc.CountTokens(WithChatMeta(context.Background(), "openai", false), "p", tc.req)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("CountTokens: %v", err)
				}
				if want := tokens.CountInput(tc.req); n != want {
					t.Fatalf("CountTokens = %d, want %d", n, want)
				}
			} else {
				gwTestRequireCode(t, err, tc.wantCode)
				if n != 0 {
					t.Fatalf("CountTokens error = %d, want 0", n)
				}
			}
			if p.chatCalls != beforeCalls {
				t.Fatalf("CountTokens called provider chat: %d -> %d", beforeCalls, p.chatCalls)
			}
			if len(store.Records()) != beforeRecs {
				t.Fatalf("CountTokens wrote usage records: %d -> %d", beforeRecs, len(store.Records()))
			}
		})
	}
}

func TestGatewayCountTokensProtocolAndAccounting(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		c.Models["p"] = ModelPolicy{Aliases: map[string]string{"claude": "m1"}}
		return nil
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
		chat: gwTestTextChat("x"),
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	req := core.ChatRequest{
		Model:       "claude",
		Messages:    gwTestUserMessage("hi"),
		Temperature: gwTestFloatPtr(1.5),
	}
	if n, err := svc.CountTokens(context.Background(), "p", req); err != nil || n != 5 {
		t.Fatalf("default-protocol CountTokens = %d, %v; want 5, nil", n, err)
	}
	if n, err := svc.CountTokens(WithChatMeta(context.Background(), "openai", false), "p", req); err != nil || n != 5 {
		t.Fatalf("openai CountTokens = %d, %v; want 5, nil", n, err)
	}
	anthCtx := WithChatMeta(context.Background(), "anthropic", false)
	if n, err := svc.CountTokens(anthCtx, "p", req); err == nil || n != 0 {
		t.Fatalf("anthropic temp 1.5 CountTokens = %d, %v; want error", n, err)
	} else {
		gwTestRequireCode(t, err, core.CodeInvalidRequest)
	}

	budgetReq := req
	budgetReq.Temperature = gwTestFloatPtr(0.7)
	budgetReq.Reasoning = &core.Reasoning{BudgetTokens: 100}
	if n, err := svc.CountTokens(anthCtx, "p", budgetReq); err != nil || n != 5 {
		t.Fatalf("anthropic budget normalization CountTokens = %d, %v; want 5, nil", n, err)
	}
	invalidBudgetTempReq := req
	invalidBudgetTempReq.Reasoning = &core.Reasoning{BudgetTokens: 100}
	if _, err := svc.CountTokens(anthCtx, "p", invalidBudgetTempReq); err == nil {
		t.Fatal("anthropic high input temperature with budget was normalized before validation")
	} else {
		gwTestRequireCode(t, err, core.CodeInvalidRequest)
	}
	bigBudgetReq := req
	bigBudgetReq.Temperature = gwTestFloatPtr(0.7)
	bigBudgetReq.Reasoning = &core.Reasoning{BudgetTokens: 4096}
	if _, err := svc.CountTokens(anthCtx, "p", bigBudgetReq); err == nil {
		t.Fatal("anthropic default max budget conflict accepted")
	} else {
		gwTestRequireCode(t, err, core.CodeInvalidRequest)
	}
	maxedReq := req
	maxedReq.Temperature = gwTestFloatPtr(0.7)
	maxedReq.MaxTokens = gwTestIntPtr(50)
	maxedReq.Reasoning = &core.Reasoning{BudgetTokens: 50}
	if _, err := svc.CountTokens(anthCtx, "p", maxedReq); err == nil {
		t.Fatal("anthropic explicit max budget conflict accepted")
	} else {
		gwTestRequireCode(t, err, core.CodeInvalidRequest)
	}
	allowedMaxReq := req
	allowedMaxReq.Temperature = gwTestFloatPtr(0.7)
	allowedMaxReq.MaxTokens = gwTestIntPtr(50)
	allowedMaxReq.Reasoning = &core.Reasoning{BudgetTokens: 49}
	if n, err := svc.CountTokens(anthCtx, "p", allowedMaxReq); err != nil || n != 5 {
		t.Fatalf("anthropic budget below max CountTokens = %d, %v; want 5, nil", n, err)
	}

	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":false}`)
		return nil
	}); err != nil {
		t.Fatalf("disable provider: %v", err)
	}
	if _, err := svc.CountTokens(anthCtx, "p", req); err == nil {
		t.Fatal("CountTokens accepted disabled provider")
	} else {
		gwTestRequireCode(t, err, core.CodeProviderDisabled)
	}
	if _, err := svc.CountTokens(anthCtx, "missing", req); err == nil {
		t.Fatal("CountTokens accepted unknown provider")
	} else {
		gwTestRequireCode(t, err, core.CodeNotFound)
	}
	if p.chatCalls != 0 {
		t.Fatalf("provider chat called by CountTokens: %d", p.chatCalls)
	}
	if recs := store.Records(); len(recs) != 0 {
		t.Fatalf("CountTokens wrote records: %+v", recs)
	}
}

func TestGatewayAnthropicTemperatureNormalizationInChat(t *testing.T) {
	cases := []struct {
		name       string
		protocol   string
		inputTemp  float64
		wantTemp   float64
		wantStream bool
	}{
		{name: "anthropic normalizes", protocol: "anthropic", inputTemp: 0.7, wantTemp: 1.0, wantStream: true},
		{name: "openai keeps", protocol: "openai", inputTemp: 1.8, wantTemp: 1.8, wantStream: false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store := gwTestUsageStore(t, dir)
			cfg, err := LoadConfig(dir)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if err := cfg.Update(func(c *Config) error {
				c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
				c.Models["p"] = ModelPolicy{Aliases: map[string]string{"claude": "m1"}}
				return nil
			}); err != nil {
				t.Fatalf("configure: %v", err)
			}
			var seen core.ChatRequest
			p := &gwTestProvider{
				meta: core.Meta{ID: "p"},
				cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
				chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
					seen = req
					return gwTestTextChat("x")(ctx, req, emit)
				},
			}
			svc := NewService(cfg, store, map[string]core.Provider{"p": p})
			req := core.ChatRequest{
				Model:       "claude",
				Messages:    gwTestUserMessage("hi"),
				Temperature: gwTestFloatPtr(tc.inputTemp),
				Reasoning:   &core.Reasoning{BudgetTokens: 100},
			}
			err = svc.Chat(WithChatMeta(context.Background(), tc.protocol, tc.wantStream), "p", req, gwTestNoopSink)
			if err != nil {
				t.Fatalf("Chat: %v", err)
			}
			if seen.Model != "m1" {
				t.Fatalf("provider model = %q, want m1", seen.Model)
			}
			if seen.Temperature == nil || *seen.Temperature != tc.wantTemp {
				t.Fatalf("provider temperature = %v, want %v", seen.Temperature, tc.wantTemp)
			}
			if seen.Reasoning == nil || seen.Reasoning.BudgetTokens != 0 || seen.Reasoning.Effort != "" {
				t.Fatalf("non-reasoning model received reasoning metadata: %+v", seen.Reasoning)
			}
			recs := store.Records()
			if len(recs) != 1 {
				t.Fatalf("records = %d, want 1", len(recs))
			}
			rec := recs[0]
			if rec.Status != "ok" || rec.HTTPStatus != 200 || rec.ErrorCode != "" {
				t.Fatalf("bad record status: %+v", rec)
			}
			if rec.RequestedModel != "claude" || rec.Model != "m1" {
				t.Fatalf("bad record models: %+v", rec)
			}
			if rec.Protocol != tc.protocol || rec.Stream != tc.wantStream {
				t.Fatalf("bad record protocol/stream: %+v", rec)
			}
			if rec.InputTokens != 5 || rec.OutputTokens != 1 {
				t.Fatalf("record tokens = %d/%d, want 5/1", rec.InputTokens, rec.OutputTokens)
			}
		})
	}
}

func TestGatewayUsageDisabledNilStoreAndSingleRecord(t *testing.T) {
	t.Run("disabled records nothing", func(t *testing.T) {
		dir := t.TempDir()
		store := gwTestUsageStore(t, dir)
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if err := cfg.Update(func(c *Config) error {
			c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
			c.Usage.Enabled = false
			return nil
		}); err != nil {
			t.Fatalf("configure: %v", err)
		}
		p := &gwTestProvider{
			meta: core.Meta{ID: "p"},
			cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
			chat: gwTestTextChat("x"),
		}
		svc := NewService(cfg, store, map[string]core.Provider{"p": p})
		if err := svc.Chat(context.Background(), "p", core.ChatRequest{Model: "m1"}, gwTestNoopSink); err != nil {
			t.Fatalf("Chat: %v", err)
		}
		err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "absent"}, gwTestNoopSink)
		gwTestRequireCode(t, err, core.CodeNotFound)
		svc.RecordParseError(context.Background(), "p", "openai", "m1", errors.New("bad json"))
		if recs := store.Records(); len(recs) != 0 {
			t.Fatalf("usage disabled wrote records: %+v", recs)
		}
	})

	t.Run("nil store tolerated", func(t *testing.T) {
		dir := t.TempDir()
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
		svc := NewService(cfg, nil, map[string]core.Provider{"p": p})
		if err := svc.Chat(context.Background(), "p", core.ChatRequest{Model: "m1"}, gwTestNoopSink); err != nil {
			t.Fatalf("Chat with nil store: %v", err)
		}
		err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "absent"}, gwTestNoopSink)
		gwTestRequireCode(t, err, core.CodeNotFound)
		svc.RecordParseError(context.Background(), "p", "openai", "", errors.New("bad json"))
	})

	t.Run("count then chat writes once", func(t *testing.T) {
		dir := t.TempDir()
		store := gwTestUsageStore(t, dir)
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if err := cfg.Update(func(c *Config) error {
			c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
			c.Models["p"] = ModelPolicy{Aliases: map[string]string{"claude": "m1"}}
			return nil
		}); err != nil {
			t.Fatalf("configure: %v", err)
		}
		p := &gwTestProvider{
			meta: core.Meta{ID: "p"},
			cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
			chat: gwTestTextChat("hello"),
		}
		svc := NewService(cfg, store, map[string]core.Provider{"p": p})
		ctx := WithChatMeta(context.Background(), "openai", true)
		req := core.ChatRequest{Model: "claude", Messages: gwTestUserMessage("hi")}
		if n, err := svc.CountTokens(ctx, "p", req); err != nil || n != 5 {
			t.Fatalf("CountTokens = %d, %v; want 5, nil", n, err)
		}
		if recs := store.Records(); len(recs) != 0 {
			t.Fatalf("CountTokens wrote records: %+v", recs)
		}
		if err := svc.Chat(ctx, "p", req, gwTestNoopSink); err != nil {
			t.Fatalf("Chat: %v", err)
		}
		recs := store.Records()
		if len(recs) != 1 {
			t.Fatalf("records after CountTokens+Chat = %d, want 1", len(recs))
		}
		rec := recs[0]
		if rec.InputTokens != 5 || rec.OutputTokens != 2 || rec.Status != "ok" || rec.HTTPStatus != 200 {
			t.Fatalf("bad record: %+v", rec)
		}
	})
}

func TestGatewayHTTPStatusFor(t *testing.T) {
	cases := []struct {
		code core.ErrorCode
		want int
	}{
		{core.CodeInvalidRequest, 400},
		{core.CodeUnsupported, 400},
		{core.CodeNotFound, 404},
		{core.CodeProviderDisabled, 404},
		{core.CodeNeedsLogin, 401},
		{core.CodePermission, 403},
		{core.CodeRateLimited, 429},
		{core.CodeUpstreamUnavailable, 502},
		{core.CodeInternal, 500},
		{core.ErrorCode("future_code"), 500},
	}
	for _, tc := range cases {
		if got := HTTPStatusFor(tc.code); got != tc.want {
			t.Errorf("HTTPStatusFor(%q) = %d, want %d", tc.code, got, tc.want)
		}
	}
}

func TestGatewayErrorRecordsMapHTTPStatus(t *testing.T) {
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
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	cases := []struct {
		name     string
		provider error
		wantCode core.ErrorCode
	}{
		{"invalid request", &core.Error{Code: core.CodeInvalidRequest, Message: "bad"}, core.CodeInvalidRequest},
		{"unsupported", &core.Error{Code: core.CodeUnsupported, Message: "nope"}, core.CodeUnsupported},
		{"not found", &core.Error{Code: core.CodeNotFound, Message: "gone"}, core.CodeNotFound},
		{"provider disabled", &core.Error{Code: core.CodeProviderDisabled, Message: "off"}, core.CodeProviderDisabled},
		{"needs login", &core.Error{Code: core.CodeNeedsLogin, Message: "login"}, core.CodeNeedsLogin},
		{"permission", &core.Error{Code: core.CodePermission, Message: "denied"}, core.CodePermission},
		{"rate limited", &core.Error{Code: core.CodeRateLimited, Message: "slow"}, core.CodeRateLimited},
		{"upstream unavailable", &core.Error{Code: core.CodeUpstreamUnavailable, Message: "down"}, core.CodeUpstreamUnavailable},
		{"internal", &core.Error{Code: core.CodeInternal, Message: "bug"}, core.CodeInternal},
		{"plain error", errors.New("plain upstream failure"), core.CodeInternal},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			p.chat = func(context.Context, core.ChatRequest, core.EventSink) error {
				return tc.provider
			}
			before := len(store.Records())
			err := svc.Chat(WithChatMeta(context.Background(), "openai", true), "p", core.ChatRequest{
				Model:    "m1",
				Messages: gwTestUserMessage("hi"),
			}, gwTestNoopSink)
			gwTestRequireCode(t, err, tc.wantCode)
			recs := store.Records()
			if len(recs) != before+1 {
				t.Fatalf("records = %d, want %d", len(recs), before+1)
			}
			rec := recs[len(recs)-1]
			if rec.Status != "error" || rec.HTTPStatus != HTTPStatusFor(tc.wantCode) || rec.ErrorCode != string(tc.wantCode) {
				t.Fatalf("bad error record: %+v", rec)
			}
			if rec.Model != "m1" || rec.InputTokens != 5 || rec.OutputTokens != 0 {
				t.Fatalf("bad error record metadata: %+v", rec)
			}
			if rec.ErrorSummary == "" {
				t.Fatalf("empty error summary: %+v", rec)
			}
		})
	}

	p.modelsErr = &core.Error{Code: core.CodeUpstreamUnavailable, Message: "catalog down"}
	before := len(store.Records())
	err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "m1"}, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
	recs := store.Records()
	if len(recs) != before+1 {
		t.Fatalf("model error records = %d, want %d", len(recs), before+1)
	}
	rec := recs[len(recs)-1]
	if rec.Status != "error" || rec.HTTPStatus != 502 || rec.ErrorCode != string(core.CodeUpstreamUnavailable) {
		t.Fatalf("bad catalog error record: %+v", rec)
	}
	if rec.InputTokens != 0 || rec.OutputTokens != 0 {
		t.Fatalf("catalog error tokens = %d/%d, want 0/0", rec.InputTokens, rec.OutputTokens)
	}
	if n, err := svc.CountTokens(context.Background(), "p", core.ChatRequest{Model: "m1"}); err == nil || n != 0 {
		t.Fatalf("CountTokens with catalog error = %d, %v; want 0, error", n, err)
	} else {
		gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
	}
	if len(store.Records()) != before+1 {
		t.Fatalf("CountTokens wrote a record on catalog error: %d", len(store.Records()))
	}

	p.modelsErr = errors.New("raw catalog failure")
	before = len(store.Records())
	err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "m1"}, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeInternal)
	recs = store.Records()
	if len(recs) != before+1 {
		t.Fatalf("raw model error records = %d, want %d", len(recs), before+1)
	}
	rec = recs[len(recs)-1]
	if rec.HTTPStatus != 500 || rec.ErrorCode != string(core.CodeInternal) || rec.Status != "error" {
		t.Fatalf("bad raw catalog error record: %+v", rec)
	}
}

func TestGatewayRecordParseError(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	svc := NewService(cfg, store, nil)
	parseErr := &core.Error{
		Code:    core.CodeInvalidRequest,
		Message: `bad json Bearer top-secret-token at C:\Users\alice\auth.json`,
	}
	svc.RecordParseError(WithChatMeta(context.Background(), "anthropic", true), "p", "anthropic", "claude", parseErr)
	recs := store.Records()
	if len(recs) != 1 {
		t.Fatalf("records = %d, want 1", len(recs))
	}
	rec := recs[0]
	if rec.ID == "" || rec.Time.IsZero() || rec.Time.Location() != time.UTC {
		t.Fatalf("bad parse identity/time: %+v", rec)
	}
	if rec.Provider != "p" || rec.Protocol != "anthropic" || rec.RequestedModel != "claude" || rec.Model != "" {
		t.Fatalf("bad parse metadata: %+v", rec)
	}
	if rec.InputTokens != 0 || rec.OutputTokens != 0 || rec.Counter != "heuristic-v1" {
		t.Fatalf("bad parse tokens/counter: %+v", rec)
	}
	if rec.Stream || rec.Status != "error" || rec.HTTPStatus != 400 || rec.ErrorCode != string(core.CodeInvalidRequest) {
		t.Fatalf("bad parse status: %+v", rec)
	}
	if rec.ErrorSummary == "" || len(rec.ErrorSummary) > 200 {
		t.Fatalf("bad parse summary: %q", rec.ErrorSummary)
	}
	if strings.Contains(rec.ErrorSummary, "top-secret-token") || strings.Contains(rec.ErrorSummary, `C:\Users\alice`) {
		t.Fatalf("parse summary leaked secrets: %q", rec.ErrorSummary)
	}
	if !strings.Contains(rec.ErrorSummary, "Bearer ***") || !strings.Contains(rec.ErrorSummary, "<path>") {
		t.Fatalf("parse summary not redacted: %q", rec.ErrorSummary)
	}

	svc.RecordParseError(context.Background(), "p", "openai", "", errors.New("truncated json"))
	recs = store.Records()
	if len(recs) != 2 {
		t.Fatalf("records after plain parse error = %d, want 2", len(recs))
	}
	rec = recs[1]
	if rec.ID == "" || rec.ID == recs[0].ID {
		t.Fatalf("parse record IDs not unique: %+v", recs)
	}
	if rec.Provider != "p" || rec.Protocol != "openai" || rec.RequestedModel != "" || rec.Model != "" {
		t.Fatalf("bad plain parse metadata: %+v", rec)
	}
	if rec.Status != "error" || rec.HTTPStatus != 400 || rec.ErrorCode != string(core.CodeInvalidRequest) {
		t.Fatalf("bad plain parse status: %+v", rec)
	}
	if rec.InputTokens != 0 || rec.OutputTokens != 0 || rec.ErrorSummary != "truncated json" {
		t.Fatalf("bad plain parse record: %+v", rec)
	}

	svc.RecordParseError(context.Background(), "p", "openai", "m", &core.Error{Code: core.CodeRateLimited, Message: "slow down"})
	recs = store.Records()
	if len(recs) != 3 {
		t.Fatalf("records after mapped parse error = %d, want 3", len(recs))
	}
	if got := recs[2]; got.HTTPStatus != 429 || got.ErrorCode != string(core.CodeRateLimited) {
		t.Fatalf("mapped parse error record = %+v", got)
	}
}

func TestGatewayCancelStatusAndPartialUsage(t *testing.T) {
	t.Run("context cancelled", func(t *testing.T) {
		dir := t.TempDir()
		store := gwTestUsageStore(t, dir)
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		gwTestEnableProvider(t, cfg, "p")
		ctx, cancel := context.WithCancel(context.Background())
		p := &gwTestProvider{
			meta: core.Meta{ID: "p"},
			cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
			chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
				if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1", Model: req.Model}); err != nil {
					return err
				}
				if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "partial"}); err != nil {
					return err
				}
				cancel()
				return ctx.Err()
			},
		}
		svc := NewService(cfg, store, map[string]core.Provider{"p": p})
		var captured []core.StreamEvent
		err = svc.Chat(WithChatMeta(ctx, "openai", true), "p", core.ChatRequest{
			Model:    "m1",
			Messages: gwTestUserMessage("hi"),
		}, func(e core.StreamEvent) error {
			captured = append(captured, e)
			return nil
		})
		gwTestRequireCode(t, err, core.CodeInternal)
		recs := store.Records()
		if len(recs) != 1 {
			t.Fatalf("records = %d, want 1", len(recs))
		}
		rec := recs[0]
		if rec.Status != "cancelled" || rec.ErrorCode != string(core.CodeInternal) || rec.HTTPStatus != 500 {
			t.Fatalf("bad cancelled record: %+v", rec)
		}
		if rec.RequestedModel != "m1" || rec.Model != "m1" || rec.InputTokens != 5 {
			t.Fatalf("bad cancelled metadata: %+v", rec)
		}
		if want := tokens.CountOutput(captured); rec.OutputTokens != want || want == 0 {
			t.Fatalf("cancelled output tokens = %d, want %d (>0)", rec.OutputTokens, want)
		}
		if rec.DurationMs < 0 || rec.FirstTokenMs < 0 {
			t.Fatalf("negative cancelled timing: %+v", rec)
		}
	})

	t.Run("cancelled with core error keeps code", func(t *testing.T) {
		dir := t.TempDir()
		store := gwTestUsageStore(t, dir)
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		gwTestEnableProvider(t, cfg, "p")
		ctx, cancel := context.WithCancel(context.Background())
		p := &gwTestProvider{
			meta: core.Meta{ID: "p"},
			cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
			chat: func(ctx context.Context, req core.ChatRequest, emit core.EventSink) error {
				if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1"}); err != nil {
					return err
				}
				cancel()
				return &core.Error{Code: core.CodeUpstreamUnavailable, Message: "stopped"}
			},
		}
		svc := NewService(cfg, store, map[string]core.Provider{"p": p})
		err = svc.Chat(WithChatMeta(ctx, "anthropic", true), "p", core.ChatRequest{
			Model:    "m1",
			Messages: gwTestUserMessage("hi"),
		}, gwTestNoopSink)
		gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
		recs := store.Records()
		if len(recs) != 1 {
			t.Fatalf("records = %d, want 1", len(recs))
		}
		rec := recs[0]
		if rec.Status != "cancelled" || rec.ErrorCode != string(core.CodeUpstreamUnavailable) || rec.HTTPStatus != 502 {
			t.Fatalf("bad cancelled record: %+v", rec)
		}
		if rec.OutputTokens != 0 || rec.InputTokens != 5 {
			t.Fatalf("bad cancelled tokens: %+v", rec)
		}
	})

	t.Run("sink error marks cancelled", func(t *testing.T) {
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
				if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1"}); err != nil {
					return err
				}
				return emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "x"})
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
		recs := store.Records()
		if len(recs) != 1 {
			t.Fatalf("records = %d, want 1", len(recs))
		}
		rec := recs[0]
		if rec.Status != "cancelled" || rec.HTTPStatus != 500 || rec.ErrorCode != string(core.CodeInternal) {
			t.Fatalf("bad sink-error record: %+v", rec)
		}
		if rec.InputTokens != 5 || rec.OutputTokens != 1 {
			t.Fatalf("bad sink-error tokens: %+v", rec)
		}
	})
}

func TestGatewayErrorSummarySanitizedAndBounded(t *testing.T) {
	dir := t.TempDir()
	store := gwTestUsageStore(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	gwTestEnableProvider(t, cfg, "p")
	longMsg := `upstream failed: Bearer sk-super-secret-token at C:\Users\alice\AppData\auth.json and /home/bob/.config/auth.json ` + strings.Repeat("abcdefghij", 40)
	p := &gwTestProvider{
		meta: core.Meta{ID: "p"},
		cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
		chat: func(context.Context, core.ChatRequest, core.EventSink) error {
			return &core.Error{Code: core.CodeUpstreamUnavailable, Message: longMsg}
		},
	}
	svc := NewService(cfg, store, map[string]core.Provider{"p": p})
	err = svc.Chat(context.Background(), "p", core.ChatRequest{Model: "m1", Messages: gwTestUserMessage("hi")}, gwTestNoopSink)
	gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
	recs := store.Records()
	if len(recs) != 1 {
		t.Fatalf("records = %d, want 1", len(recs))
	}
	summary := recs[0].ErrorSummary
	if len(summary) > 200 {
		t.Fatalf("summary length = %d bytes, want <= 200", len(summary))
	}
	if !utf8.ValidString(summary) {
		t.Fatalf("summary is not valid UTF-8: %q", summary)
	}
	if strings.Contains(summary, "sk-super-secret-token") || strings.Contains(summary, `C:\Users\alice`) || strings.Contains(summary, "/home/bob") {
		t.Fatalf("summary leaked sensitive data: %q", summary)
	}
	if !strings.Contains(summary, "Bearer ***") || !strings.Contains(summary, "<path>") {
		t.Fatalf("summary not redacted: %q", summary)
	}
	if !strings.HasSuffix(summary, "…") {
		t.Fatalf("long summary not truncated with ellipsis: %q", summary)
	}
	if got := trimSummary("safe"); got != "safe" {
		t.Fatalf("trimSummary(safe) = %q", got)
	}
	multibyte := trimSummary(strings.Repeat("中", 100))
	if len(multibyte) > 200 || !utf8.ValidString(multibyte) || !strings.HasSuffix(multibyte, "…") {
		t.Fatalf("bad multibyte truncation: len=%d valid=%v value=%q", len(multibyte), utf8.ValidString(multibyte), multibyte)
	}
}

func TestGatewayValidateRequest(t *testing.T) {
	cat := &core.Catalog{Models: []core.Model{
		{
			ID:           "m",
			Capabilities: core.ModelCapabilities{Reasoning: true, Efforts: []string{"low", "high"}},
		},
		{
			ID:           "blind",
			Capabilities: core.ModelCapabilities{Reasoning: false, Efforts: []string{"low", "high"}},
		},
		{
			ID:           "undeclared",
			Capabilities: core.ModelCapabilities{Reasoning: true},
		},
	}}
	invalid := []struct {
		name     string
		protocol string
		req      core.ChatRequest
		cat      *core.Catalog
		want     core.ErrorCode
	}{
		{
			name: "max tokens conflict",
			req:  core.ChatRequest{MaxTokens: gwTestIntPtr(10), MaxCompletionTokens: gwTestIntPtr(20)},
			want: core.CodeInvalidRequest,
		},
		{name: "zero max tokens", req: core.ChatRequest{MaxTokens: gwTestIntPtr(0)}, want: core.CodeInvalidRequest},
		{name: "negative max tokens", req: core.ChatRequest{MaxTokens: gwTestIntPtr(-1)}, want: core.CodeInvalidRequest},
		{name: "zero max completion tokens", req: core.ChatRequest{MaxCompletionTokens: gwTestIntPtr(0)}, want: core.CodeInvalidRequest},
		{name: "negative top_p", req: core.ChatRequest{TopP: gwTestFloatPtr(-0.1)}, want: core.CodeInvalidRequest},
		{name: "high top_p", req: core.ChatRequest{TopP: gwTestFloatPtr(1.5)}, want: core.CodeInvalidRequest},
		{name: "zero top_k", req: core.ChatRequest{TopK: gwTestIntPtr(0)}, want: core.CodeInvalidRequest},
		{name: "negative top_k", req: core.ChatRequest{TopK: gwTestIntPtr(-1)}, want: core.CodeInvalidRequest},
		{name: "negative thinking budget", req: core.ChatRequest{Reasoning: &core.Reasoning{BudgetTokens: -1}}, want: core.CodeInvalidRequest},
		{name: "n greater than one", req: core.ChatRequest{N: 2}, want: core.CodeUnsupported},
		{
			name: "too many stop sequences",
			req:  core.ChatRequest{Stop: []string{"a", "b", "c", "d", "e"}},
			want: core.CodeInvalidRequest,
		},
		{name: "empty stop sequence", req: core.ChatRequest{Stop: []string{"a", ""}}, want: core.CodeInvalidRequest},
		{name: "openai negative temperature", req: core.ChatRequest{Temperature: gwTestFloatPtr(-0.1)}, want: core.CodeInvalidRequest},
		{name: "openai high temperature", req: core.ChatRequest{Temperature: gwTestFloatPtr(2.1)}, want: core.CodeInvalidRequest},
		{
			name: "openai high temperature with budget",
			req: core.ChatRequest{
				Temperature: gwTestFloatPtr(2.5),
				Reasoning:   &core.Reasoning{BudgetTokens: 100},
			},
			want: core.CodeInvalidRequest,
		},
		{
			name:     "anthropic high temperature",
			protocol: "anthropic",
			req:      core.ChatRequest{Temperature: gwTestFloatPtr(1.1)},
			want:     core.CodeInvalidRequest,
		},
		{
			name:     "anthropic high temperature with budget",
			protocol: "anthropic",
			req: core.ChatRequest{
				Temperature: gwTestFloatPtr(2.5),
				Reasoning:   &core.Reasoning{BudgetTokens: 100},
			},
			want: core.CodeInvalidRequest,
		},
		{
			name:     "anthropic negative temperature",
			protocol: "anthropic",
			req:      core.ChatRequest{Temperature: gwTestFloatPtr(-0.1)},
			want:     core.CodeInvalidRequest,
		},
		{
			name:     "anthropic budget reaches default max",
			protocol: "anthropic",
			req:      core.ChatRequest{Reasoning: &core.Reasoning{BudgetTokens: 4096}},
			want:     core.CodeInvalidRequest,
		},
		{
			name:     "anthropic budget reaches explicit max",
			protocol: "anthropic",
			req: core.ChatRequest{
				MaxTokens: gwTestIntPtr(100),
				Reasoning: &core.Reasoning{BudgetTokens: 100},
			},
			want: core.CodeInvalidRequest,
		},
		{
			name: "openai budget reaches max tokens",
			req: core.ChatRequest{
				MaxTokens: gwTestIntPtr(100),
				Reasoning: &core.Reasoning{BudgetTokens: 100},
			},
			want: core.CodeInvalidRequest,
		},
		{
			name: "openai budget reaches max completion tokens",
			req: core.ChatRequest{
				MaxCompletionTokens: gwTestIntPtr(50),
				Reasoning:           &core.Reasoning{BudgetTokens: 50},
			},
			want: core.CodeInvalidRequest,
		},
		{
			name: "openai budget reaches default max",
			req:  core.ChatRequest{Reasoning: &core.Reasoning{BudgetTokens: 4096}},
			want: core.CodeInvalidRequest,
		},
		{
			name: "unsupported effort for real model",
			req:  core.ChatRequest{Model: "m", Reasoning: &core.Reasoning{Effort: "medium"}},
			cat:  cat,
			want: core.CodeInvalidRequest,
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRequest(tc.req, tc.protocol, tc.cat)
			if err == nil {
				t.Fatalf("ValidateRequest unexpectedly accepted request")
			}
			gwTestRequireCode(t, err, tc.want)
		})
	}

	valid := []struct {
		name     string
		protocol string
		req      core.ChatRequest
		cat      *core.Catalog
	}{
		{name: "empty request"},
		{name: "openai zero temperature", req: core.ChatRequest{Temperature: gwTestFloatPtr(0)}},
		{name: "openai max temperature", req: core.ChatRequest{Temperature: gwTestFloatPtr(2)}},
		{
			name: "four stop sequences",
			req:  core.ChatRequest{N: 1, Stop: []string{"a", "b", "c", "d"}},
		},
		{name: "anthropic max temperature", protocol: "anthropic", req: core.ChatRequest{Temperature: gwTestFloatPtr(1)}},
		{
			name:     "anthropic budget with valid input temperature",
			protocol: "anthropic",
			req: core.ChatRequest{
				Temperature: gwTestFloatPtr(0.7),
				Reasoning:   &core.Reasoning{BudgetTokens: 100},
			},
		},
		{
			name:     "anthropic budget below default max",
			protocol: "anthropic",
			req:      core.ChatRequest{Reasoning: &core.Reasoning{BudgetTokens: 4095}},
		},
		{
			name:     "anthropic budget below explicit max",
			protocol: "anthropic",
			req: core.ChatRequest{
				MaxTokens: gwTestIntPtr(100),
				Reasoning: &core.Reasoning{BudgetTokens: 99},
			},
		},
		{
			name: "openai budget below max tokens",
			req: core.ChatRequest{
				MaxTokens: gwTestIntPtr(100),
				Reasoning: &core.Reasoning{BudgetTokens: 99},
			},
		},
		{
			name: "openai budget below max completion tokens",
			req: core.ChatRequest{
				MaxCompletionTokens: gwTestIntPtr(50),
				Reasoning:           &core.Reasoning{BudgetTokens: 49},
			},
		},
		{
			name: "openai equal max tokens",
			req: core.ChatRequest{
				MaxTokens:           gwTestIntPtr(100),
				MaxCompletionTokens: gwTestIntPtr(100),
				Reasoning:           &core.Reasoning{BudgetTokens: 50},
			},
		},
		{
			name: "supported effort for real model",
			req:  core.ChatRequest{Model: "m", Reasoning: &core.Reasoning{Effort: "high"}},
			cat:  cat,
		},
		{
			name: "empty effort for real model",
			req:  core.ChatRequest{Model: "m", Reasoning: &core.Reasoning{Effort: ""}},
			cat:  cat,
		},
		{
			name: "effort without declared whitelist",
			req:  core.ChatRequest{Model: "other", Reasoning: &core.Reasoning{Effort: "medium"}},
			cat:  cat,
		},
		{
			name: "effort for non-reasoning model",
			req:  core.ChatRequest{Model: "blind", Reasoning: &core.Reasoning{Effort: "medium"}},
			cat:  cat,
		},
		{
			name: "effort for reasoning model without declared efforts",
			req:  core.ChatRequest{Model: "undeclared", Reasoning: &core.Reasoning{Effort: "medium"}},
			cat:  cat,
		},
		{
			name: "effort without catalog",
			req:  core.ChatRequest{Model: "m", Reasoning: &core.Reasoning{Effort: "medium"}},
		},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateRequest(tc.req, tc.protocol, tc.cat); err != nil {
				t.Fatalf("ValidateRequest: %v", err)
			}
		})
	}
}

func TestGatewayStatusAndSetProviders(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	p := &gwTestProvider{
		meta:   core.Meta{ID: "p", Name: "P"},
		status: core.Status{State: core.StateReady, Account: "acc", Message: "ok"},
		cat:    core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
		chat:   gwTestTextChat("x"),
	}
	svc := NewService(cfg, nil, map[string]core.Provider{"p": p})
	st, err := svc.Status(context.Background(), "p")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.State != core.StateReady || st.Account != "acc" || st.Message != "ok" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if _, err := svc.Status(context.Background(), "ghost"); err == nil {
		t.Fatal("unknown provider status succeeded")
	} else {
		gwTestRequireCode(t, err, core.CodeNotFound)
	}
	if svc.CounterName() != "heuristic-v1" {
		t.Fatalf("counter name = %q", svc.CounterName())
	}
	if got := svc.CountOutput(nil); got != 0 {
		t.Fatalf("CountOutput(nil) = %d", got)
	}

	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":false}`)
		return nil
	}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if st, err := svc.Status(context.Background(), "p"); err != nil || st.State != core.StateReady {
		t.Fatalf("disabled provider status = %+v, %v", st, err)
	}
	if _, err := svc.Catalog(context.Background(), "p"); err == nil {
		t.Fatal("disabled provider catalog succeeded")
	} else {
		gwTestRequireCode(t, err, core.CodeProviderDisabled)
	}

	if err := cfg.Update(func(c *Config) error {
		c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
		return nil
	}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	svc2 := NewService(cfg, nil, nil)
	if err := svc2.Chat(context.Background(), "p", core.ChatRequest{Model: "m1"}, gwTestNoopSink); err == nil {
		t.Fatal("chat without provider instance succeeded")
	} else {
		gwTestRequireCode(t, err, core.CodeNotFound)
	}
	svc2.SetProviders(map[string]core.Provider{"p": p})
	if err := svc2.Chat(context.Background(), "p", core.ChatRequest{Model: "m1"}, gwTestNoopSink); err != nil {
		t.Fatalf("chat after SetProviders: %v", err)
	}
	svc2.SetProviders(nil)
	if err := svc2.Chat(context.Background(), "p", core.ChatRequest{Model: "m1"}, gwTestNoopSink); err == nil {
		t.Fatal("chat after clearing providers succeeded")
	} else {
		gwTestRequireCode(t, err, core.CodeNotFound)
	}
}

func TestGatewayChatWatchdogTimeouts(t *testing.T) {
	restoreTimeout := func(t *testing.T, firstEvent, idle, total time.Duration) {
		t.Helper()
		oldFirst, oldIdle, oldTotal := chatFirstEventTimeout, chatIdleTimeout, chatTotalTimeout
		chatFirstEventTimeout, chatIdleTimeout, chatTotalTimeout = firstEvent, idle, total
		t.Cleanup(func() {
			chatFirstEventTimeout, chatIdleTimeout, chatTotalTimeout = oldFirst, oldIdle, oldTotal
		})
	}
	setup := func(t *testing.T, chat func(context.Context, core.ChatRequest, core.EventSink) error) (*Service, *usage.Store) {
		t.Helper()
		dir := t.TempDir()
		store := gwTestUsageStore(t, dir)
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Update(func(c *Config) error {
			c.Providers["p"] = json.RawMessage(`{"enabled":true}`)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		p := &gwTestProvider{
			meta: core.Meta{ID: "p"},
			cat:  core.Catalog{Models: []core.Model{{ID: "m1", Name: "M1"}}},
			chat: chat,
		}
		return NewService(cfg, store, map[string]core.Provider{"p": p}), store
	}
	req := core.ChatRequest{Model: "m1", Messages: gwTestUserMessage("hi")}
	metaCtx := WithChatMeta(context.Background(), "openai", true)

	t.Run("idle timeout is an upstream error, not cancelled", func(t *testing.T) {
		restoreTimeout(t, 200*time.Millisecond, 40*time.Millisecond, 2*time.Second)
		svc, store := setup(t, func(ctx context.Context, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1"}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		})
		err := svc.Chat(metaCtx, "p", req, gwTestNoopSink)
		ce := gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
		if !strings.Contains(ce.Message, "idle timeout") {
			t.Fatalf("timeout message = %q", ce.Message)
		}
		recs := store.Records()
		if len(recs) != 1 || recs[0].Status != "error" || recs[0].HTTPStatus != 502 || recs[0].ErrorCode != string(core.CodeUpstreamUnavailable) {
			t.Fatalf("usage record = %+v", recs)
		}
	})

	t.Run("deltas reset the idle timer even when total elapsed exceeds it", func(t *testing.T) {
		restoreTimeout(t, 200*time.Millisecond, time.Second, 4*time.Second)
		svc, store := setup(t, func(_ context.Context, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1"}); err != nil {
				return err
			}
			for i := 0; i < 7; i++ {
				time.Sleep(200 * time.Millisecond)
				if err := emit(core.StreamEvent{Kind: core.EventTextDelta, Text: "x"}); err != nil {
					return err
				}
			}
			return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop})
		})
		if err := svc.Chat(metaCtx, "p", req, gwTestNoopSink); err != nil {
			t.Fatalf("Chat should survive when every gap is below the idle timeout: %v", err)
		}
		if recs := store.Records(); len(recs) != 1 || recs[0].Status != "ok" {
			t.Fatalf("usage record = %+v", recs)
		}
	})

	t.Run("overall timeout fires even when idle would not", func(t *testing.T) {
		restoreTimeout(t, 5*time.Second, 5*time.Second, 50*time.Millisecond)
		svc, store := setup(t, func(ctx context.Context, _ core.ChatRequest, emit core.EventSink) error {
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1"}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		})
		err := svc.Chat(metaCtx, "p", req, gwTestNoopSink)
		ce := gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
		if !strings.Contains(ce.Message, "request timeout") {
			t.Fatalf("timeout message = %q", ce.Message)
		}
		if recs := store.Records(); len(recs) != 1 || recs[0].Status != "error" || recs[0].HTTPStatus != 502 {
			t.Fatalf("usage record = %+v", recs)
		}
	})

	t.Run("slow first event may exceed idle but stays below TTFB", func(t *testing.T) {
		restoreTimeout(t, 200*time.Millisecond, 40*time.Millisecond, time.Second)
		svc, _ := setup(t, func(_ context.Context, _ core.ChatRequest, emit core.EventSink) error {
			time.Sleep(80 * time.Millisecond)
			if err := emit(core.StreamEvent{Kind: core.EventStart, MessageID: "m1"}); err != nil {
				return err
			}
			return emit(core.StreamEvent{Kind: core.EventFinish, FinishReason: core.FinishStop})
		})
		if err := svc.Chat(metaCtx, "p", req, gwTestNoopSink); err != nil {
			t.Fatalf("first event before TTFB deadline should succeed: %v", err)
		}
	})

	t.Run("first event timeout has its own classification", func(t *testing.T) {
		restoreTimeout(t, 40*time.Millisecond, time.Second, 2*time.Second)
		svc, store := setup(t, func(ctx context.Context, _ core.ChatRequest, _ core.EventSink) error {
			<-ctx.Done()
			return ctx.Err()
		})
		err := svc.Chat(metaCtx, "p", req, gwTestNoopSink)
		ce := gwTestRequireCode(t, err, core.CodeUpstreamUnavailable)
		if !strings.Contains(ce.Message, "first event timeout") {
			t.Fatalf("timeout message = %q", ce.Message)
		}
		if recs := store.Records(); len(recs) != 1 || recs[0].Status != "error" || recs[0].HTTPStatus != 502 {
			t.Fatalf("usage record = %+v", recs)
		}
	})
}

func TestStripUndeclaredEffortSeparatesBudgetSupportFromEffortList(t *testing.T) {
	// Claude Code 等模型声明支持推理但不声明 effort 档位，Anthropic 预算通道仍必须保留。
	req := core.ChatRequest{Reasoning: &core.Reasoning{BudgetTokens: 2048}}
	stripUndeclaredEffort(&req, core.Model{Capabilities: core.ModelCapabilities{Reasoning: true, Tools: true}})
	if req.Reasoning.Effort != "" || req.Reasoning.BudgetTokens != 2048 || len(req.Reasoning.AllowedEfforts) != 0 {
		t.Fatalf("reasoning without efforts = %+v, want budget preserved", req.Reasoning)
	}
	// 声明了有限 effort 列表时预算仍保留给支持预算的方言，同时把允许列表带到 OpenAI 方言映射。
	req = core.ChatRequest{Reasoning: &core.Reasoning{BudgetTokens: 1000}}
	stripUndeclaredEffort(&req, core.Model{Capabilities: core.ModelCapabilities{
		Reasoning: true, Efforts: []string{"medium", "ultra"},
	}})
	if req.Reasoning.Effort != "" || req.Reasoning.BudgetTokens != 1000 ||
		len(req.Reasoning.AllowedEfforts) != 2 || req.Reasoning.AllowedEfforts[0] != "medium" {
		t.Fatalf("reasoning with efforts = %+v", req.Reasoning)
	}
	// 完全不声明推理能力才同时清空预算与允许列表。
	req = core.ChatRequest{Reasoning: &core.Reasoning{BudgetTokens: 1000, AllowedEfforts: []string{"high"}}}
	stripUndeclaredEffort(&req, core.Model{Capabilities: core.ModelCapabilities{Reasoning: false}})
	if req.Reasoning.BudgetTokens != 0 || req.Reasoning.Effort != "" || len(req.Reasoning.AllowedEfforts) != 0 {
		t.Fatalf("non-reasoning model reasoning = %+v, want stripped", req.Reasoning)
	}
}
