//go:build !js

package ui

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	mgo "github.com/egoist/mygo/ui"
)

func TestProviderDefinitionBuilderValidationAndKeySemantics(t *testing.T) {
	f := newProviderEditForm(true)
	f.id.Set("my-openai")
	f.baseURL.Set("https://api.example.test/v1")
	f.apiKey.Set("secret-new")
	f.protocol.Set(providerProtocolChat)
	f.auth.Set(providerAuthBearer)
	f.models[0].id.Set("m1")
	f.models[0].name.Set("Model One")
	f.models[0].context.Set(128000)
	f.models[0].maxOutput.Set(8192)
	f.models[0].images.Set(true)
	f.models[0].reasoning.Set(true)
	f.models[0].efforts.Set("low, medium，low")
	def, err := f.definition()
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	if def.ID != "my-openai" || def.Type != "openai-completions" || !def.Enabled ||
		def.Config.BaseURL != "https://api.example.test/v1" || def.Config.APIKey != "secret-new" ||
		def.Config.Auth != "bearer" || len(def.Config.Models) != 1 {
		t.Fatalf("definition = %+v", def)
	}
	m := def.Config.Models[0]
	if m.ID != "m1" || m.Name != "Model One" || m.ContextWindow != 128000 || m.MaxOutput != 8192 ||
		!m.Images || m.Tools == nil || !*m.Tools || !m.Reasoning ||
		strings.Join(m.Efforts, ",") != "low,medium" {
		t.Fatalf("model = %+v", m)
	}

	// 编辑时：ID 只读，API Key 留空表示保留，勾选清除发送哨兵，不能同时输入新 key。
	edit := newProviderEditForm(false)
	edit.originalID = "my-openai"
	edit.fill(providerDefinitionPayload{
		ID: "my-openai", Type: "anthropic-messages", Enabled: true, HasAPIKey: true,
		Config: providerConfigPayload{BaseURL: "https://old.example/v1", APIKey: "****", Auth: "x-api-key",
			Models: []providerModelPayload{{ID: "m1", Name: "Old"}}},
	})
	edit.id.Set("cannot-change")
	keep, err := edit.definition()
	if err != nil {
		t.Fatal(err)
	}
	if keep.ID != "my-openai" || keep.Type != "anthropic-messages" || keep.Config.APIKey != "" ||
		keep.Config.Auth != "x-api-key" || edit.hasAPIKey != true {
		t.Fatalf("edit keep-key definition = %+v hasAPIKey=%v", keep, edit.hasAPIKey)
	}
	edit.clearKey.Set(true)
	cleared, err := edit.definition()
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Config.APIKey != "__clear__" {
		t.Fatalf("clear sentinel = %q", cleared.Config.APIKey)
	}
	edit.apiKey.Set("new-secret")
	if _, err := edit.definition(); err == nil || !strings.Contains(err.Error(), "不能同时") {
		t.Fatalf("simultaneous new key and clear error = %v", err)
	}

	// 手工配置可能只写了 efforts；compatible 会据此认定支持推理，编辑表单须显示实际生效语义。
	legacy := newProviderEditForm(false)
	legacy.originalID = "legacy"
	legacy.fill(providerDefinitionPayload{
		ID: "legacy", Type: "openai-completions", Enabled: true,
		Config: providerConfigPayload{BaseURL: "https://api.example.test/v1",
			Models: []providerModelPayload{{ID: "m1", Reasoning: false, Efforts: []string{"low"}}}},
	})
	if !legacy.models[0].reasoning.Peek() {
		t.Fatal("fill did not reflect that non-empty efforts imply reasoning support")
	}
	legacyDef, err := legacy.definition()
	if err != nil {
		t.Fatal(err)
	}
	if !legacyDef.Config.Models[0].Reasoning || strings.Join(legacyDef.Config.Models[0].Efforts, ",") != "low" {
		t.Fatalf("legacy reasoning/efforts definition = %+v", legacyDef.Config.Models[0])
	}

	bad := func(name string, mutate func(*providerEditForm)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			b := newProviderEditForm(true)
			b.id.Set("valid-id")
			b.baseURL.Set("https://api.example.test/v1")
			b.models[0].id.Set("m1")
			mutate(b)
			if _, err := b.definition(); err == nil {
				t.Fatal("invalid form accepted")
			}
		})
	}
	bad("missing id", func(b *providerEditForm) { b.id.Set("") })
	bad("bad id", func(b *providerEditForm) { b.id.Set("bad/id") })
	bad("missing base URL", func(b *providerEditForm) { b.baseURL.Set("") })
	bad("non-http base URL", func(b *providerEditForm) { b.baseURL.Set("ftp://example.test") })
	bad("base URL user info", func(b *providerEditForm) { b.baseURL.Set("https://user:pass@example.test") })
	bad("no models", func(b *providerEditForm) { b.models = nil })
	bad("empty model id", func(b *providerEditForm) {
		b.models[0].id.Set("")
		b.models[0].name.Set("named only")
	})
	bad("duplicate model id", func(b *providerEditForm) { b.models = append(b.models, b.models[0]) })
	bad("negative context", func(b *providerEditForm) { b.models[0].context.Set(-1) })
	bad("fractional max output", func(b *providerEditForm) { b.models[0].maxOutput.Set(1.5) })
	bad("unknown protocol", func(b *providerEditForm) { b.protocol.Set("something else") })
	bad("unknown auth", func(b *providerEditForm) { b.auth.Set("something else") })
	bad("efforts without reasoning", func(b *providerEditForm) {
		b.models[0].reasoning.Set(false)
		b.models[0].efforts.Set("low, high")
	})
}

func TestAccessBaseURLsListAllLocalIPsForWildcardListen(t *testing.T) {
	old := interfaceAddrsForUI
	t.Cleanup(func() { interfaceAddrsForUI = old })
	interfaceAddrsForUI = func() ([]net.Addr, error) {
		ip := func(s string) net.Addr {
			return &net.IPNet{IP: net.ParseIP(s), Mask: net.CIDRMask(64, 128)}
		}
		return []net.Addr{
			ip("127.0.0.1"),
			ip("192.168.1.20"),
			ip("10.0.0.5"),
			ip("169.254.1.1"),
			ip("fe80::1"),
			ip("2001:db8::5"),
		}, nil
	}
	a := newTestUI(t)
	a.state.Gateway.Host = "0.0.0.0"
	a.state.Gateway.Port = 5678
	got := a.accessBaseURLs()
	want := []string{"http://10.0.0.5:5678", "http://192.168.1.20:5678"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("0.0.0.0 URLs = %v, want %v", got, want)
	}

	a.state.Gateway.Host = "::"
	got = a.accessBaseURLs()
	joined := strings.Join(got, ",")
	for _, wantPart := range []string{"http://10.0.0.5:5678", "http://192.168.1.20:5678", "http://[2001:db8::5]:5678"} {
		if !strings.Contains(joined, wantPart) {
			t.Fatalf(":: URLs = %v, missing %q", got, wantPart)
		}
	}
	if strings.Contains(joined, "127.0.0.1") || strings.Contains(joined, "fe80") || strings.Contains(joined, "169.254") {
		t.Fatalf(":: URLs include loopback/link-local: %v", got)
	}

	// 只有回环地址时回退到回环，保证界面仍给出可用的接入地址。
	interfaceAddrsForUI = func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}}, nil
	}
	a.state.Gateway.Host = "0.0.0.0"
	if got := a.accessBaseURLs(); len(got) != 1 || got[0] != "http://127.0.0.1:5678" {
		t.Fatalf("loopback fallback = %v", got)
	}
	// 明确监听回环时保持单个回环地址，不能把其他网卡地址也列进去。
	interfaceAddrsForUI = old
	a.state.Gateway.Host = "127.0.0.1"
	if got := a.accessBaseURLs(); len(got) != 1 || got[0] != "http://127.0.0.1:5678" {
		t.Fatalf("specific loopback URL = %v", got)
	}
}

func TestProviderOverviewListsAllLocalIPsWhenListeningOnWildcard(t *testing.T) {
	old := interfaceAddrsForUI
	t.Cleanup(func() { interfaceAddrsForUI = old })
	interfaceAddrsForUI = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("192.168.1.20"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("10.0.0.5"), Mask: net.CIDRMask(8, 32)},
		}, nil
	}
	a := newTestUI(t)
	a.config.Server.APIKey = "****"
	a.state.Gateway.Host = "0.0.0.0"
	a.state.Gateway.Port = 5678
	a.stateRev.Set(a.stateRev.Peek() + 1)
	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("查看详情"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	texts := strings.Join(tt.Texts(), " | ")
	for _, want := range []string{
		"http://10.0.0.5:5678/workbuddy/v1", "http://192.168.1.20:5678/workbuddy/v1",
		"http://10.0.0.5:5678/workbuddy", "http://192.168.1.20:5678/workbuddy",
	} {
		if !strings.Contains(texts, want) {
			t.Fatalf("provider overview missing %q: %s", want, texts)
		}
	}
	if strings.Contains(texts, "http://127.0.0.1:5678/workbuddy") {
		t.Fatalf("wildcard listener still displays loopback as provider access URL: %s", texts)
	}
}

func TestProviderEditCreateAndUpdateFlow(t *testing.T) {
	tools := true
	var mu sync.Mutex
	var createdDef, updatedDef providerDefinitionPayload
	createdCh := make(chan struct{}, 1)
	updatedCh := make(chan struct{}, 1)
	definitionCh := make(chan struct{}, 2)
	definition := providerDefinitionPayload{
		ID: "myapi", Type: "anthropic-messages", Enabled: true, HasAPIKey: true,
		Config: providerConfigPayload{
			BaseURL: "https://old.example.test/v1", APIKey: "****", Auth: "x-api-key",
			Models: []providerModelPayload{{ID: "claude-test", Name: "Old Model", Tools: &tools}},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/providers/myapi/definition":
			definitionCh <- struct{}{}
			_ = json.NewEncoder(w).Encode(definition)
		case r.Method == http.MethodPost && r.URL.Path == "/api/providers":
			var def providerDefinitionPayload
			if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
				t.Errorf("decode create: %v", err)
			}
			mu.Lock()
			createdDef = def
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"` + def.ID + `"}`))
			createdCh <- struct{}{}
		case r.Method == http.MethodPut && r.URL.Path == "/api/providers/myapi":
			var def providerDefinitionPayload
			if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
				t.Errorf("decode update: %v", err)
			}
			mu.Lock()
			updatedDef = def
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"myapi"}`))
			updatedCh <- struct{}{}
		case r.Method == http.MethodGet && r.URL.Path == "/api/state":
			_, _ = w.Write([]byte(`{"gateway":{"running":true,"host":"127.0.0.1","port":5678,"state":"running"},"providers":[{"id":"workbuddy","enabled":true,"status":{"state":"ready"}},{"id":"myapi","enabled":true,"custom":true,"status":{"state":"ready"}}],"today":{}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := newTestUI(t)
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), " | "), "添加 Provider") {
		t.Fatal("overview/sidebar is missing the add Provider entry")
	}

	a.startCreateProvider()
	tt.Frame()
	texts := strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(), "添加自定义 Provider", "基础配置", "Provider ID", "上游 URL", "上游 API Key", "模型 1", "保存 Provider")
	if !strings.Contains(texts, "无需手工编辑 config.json") {
		t.Fatal("custom Provider page does not explain that it avoids editing config.json")
	}
	f := a.providerEdit
	f.id.Set("myapi")
	f.baseURL.Set("https://api.example.test/v1")
	f.apiKey.Set("secret-new")
	f.auth.Set(providerAuthBearer)
	f.models[0].id.Set("chat-model")
	f.models[0].name.Set("Chat Model")
	f.models[0].context.Set(128000)
	f.models[0].maxOutput.Set(8192)
	f.models[0].images.Set(true)
	f.models[0].reasoning.Set(true)
	f.models[0].efforts.Set("low, high")
	a.saveProvider()
	waitForSignal(t, createdCh, "create provider request")
	drainQueuedUI(t, tt, pending)
	mu.Lock()
	gotCreate := createdDef
	mu.Unlock()
	if gotCreate.ID != "myapi" || gotCreate.Type != "openai-completions" || !gotCreate.Enabled ||
		gotCreate.Config.BaseURL != "https://api.example.test/v1" || gotCreate.Config.APIKey != "secret-new" ||
		gotCreate.Config.Auth != "bearer" || len(gotCreate.Config.Models) != 1 {
		t.Fatalf("create payload = %+v", gotCreate)
	}
	m := gotCreate.Config.Models[0]
	if m.ID != "chat-model" || m.Name != "Chat Model" || m.ContextWindow != 128000 || m.MaxOutput != 8192 ||
		!m.Images || m.Tools == nil || !*m.Tools || !m.Reasoning || strings.Join(m.Efforts, ",") != "low,high" {
		t.Fatalf("create model payload = %+v", m)
	}
	if a.page.Peek() != pageOverview {
		t.Fatalf("after create page = %q, want overview", a.page.Peek())
	}
	waitFor(t, "state refresh after create", func() bool { return len(pending) > 0 })
	drainQueuedUI(t, tt, pending)

	// 进入已有自定义 Provider 的详情页并点击编辑；定义从 API 回填（密钥不回显）。
	a.openProvider("myapi")
	tt.Frame()
	if err := tt.Click("编辑配置"); err != nil {
		t.Fatalf("click edit: %v", err)
	}
	waitForSignal(t, definitionCh, "load provider definition")
	drainQueuedUI(t, tt, pending)
	f = a.providerEdit
	if f == nil || f.loading || f.baseURL.Peek() != "https://old.example.test/v1" ||
		f.protocol.Peek() != providerProtocolAnthropic || !f.hasAPIKey ||
		f.models[0].name.Peek() != "Old Model" {
		t.Fatalf("loaded edit form = %+v", f)
	}
	texts = strings.Join(tt.Texts(), " | ")
	containsAll(t, tt.Texts(), "编辑自定义 Provider", "当前已保存（不回显）", "删除 Provider")
	if strings.Contains(texts, "secret-new") || strings.Contains(texts, "****") && strings.Contains(texts, `"apiKey"`) {
		t.Fatalf("edit form exposed stored API key: %s", texts)
	}
	f.baseURL.Set("https://new.example.test/v1")
	f.models[0].name.Set("Renamed Model")
	f.clearKey.Set(true)
	a.saveProvider()
	waitForSignal(t, updatedCh, "update provider request")
	drainQueuedUI(t, tt, pending)
	mu.Lock()
	gotUpdate := updatedDef
	mu.Unlock()
	if gotUpdate.ID != "myapi" || gotUpdate.Type != "anthropic-messages" ||
		gotUpdate.Config.BaseURL != "https://new.example.test/v1" || gotUpdate.Config.APIKey != "__clear__" ||
		gotUpdate.Config.Auth != "x-api-key" || gotUpdate.Config.Models[0].Name != "Renamed Model" {
		t.Fatalf("update payload = %+v", gotUpdate)
	}
	if a.page.Peek() != pageProvider || a.providerID.Peek() != "myapi" {
		t.Fatalf("after update page = %q provider=%q", a.page.Peek(), a.providerID.Peek())
	}
}

// 编辑表单有未保存修改时不能静默切页/覆盖草稿；显式取消或保存后可以离开。
func TestUnsavedProviderDraftBlocksNavigation(t *testing.T) {
	a := newTestUI(t)
	a.ctx = context.Background()
	tt := mgo.NewTester(a.View, 1240, 1400)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("添加 Provider"); err != nil {
		t.Fatalf("click add provider: %v", err)
	}
	tt.Frame()
	if a.providerEdit == nil || a.page.Peek() != pageProviderEdit {
		t.Fatalf("create form not opened: page=%q edit=%v", a.page.Peek(), a.providerEdit)
	}
	// 未修改时可以自由离开（通过 UI 点击导航，确保在 UI 上下文内执行）。
	if err := tt.Click("概览"); err != nil {
		t.Fatalf("click overview: %v", err)
	}
	tt.Frame()
	if a.page.Peek() != pageOverview || a.providerEdit != nil {
		t.Fatalf("clean form should leave without block: page=%q edit=%v", a.page.Peek(), a.providerEdit)
	}

	// 修改草稿后：点击导航/添加 Provider/其他 Provider 都应被阻止，草稿保留。
	if err := tt.Click("添加 Provider"); err != nil {
		t.Fatalf("click add provider again: %v", err)
	}
	tt.Frame()
	f := a.providerEdit
	f.baseURL.Set("https://draft.example.test/v1")
	a.bumpProviderEdit()
	tt.Frame()
	before := f.draftKey()
	if err := tt.Click("概览"); err != nil {
		t.Fatalf("click overview with draft: %v", err)
	}
	tt.Frame()
	if a.providerEdit != f || a.page.Peek() != pageProviderEdit || f.draftKey() != before {
		t.Fatalf("draft was replaced or navigation not blocked: page=%q sameForm=%v", a.page.Peek(), a.providerEdit == f)
	}
	// 显式取消可放弃草稿并离开。
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	tt.Frame()
	if a.providerEdit != nil || a.page.Peek() != pageOverview {
		t.Fatalf("cancel did not discard draft/leave edit page: page=%q edit=%v", a.page.Peek(), a.providerEdit)
	}
}

func TestProviderEditPageShowsLoadError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"gone"}}`))
	}))
	defer srv.Close()
	a := newTestUI(t)
	a.client = newAPIClient(srv.URL, func() string { return "" })
	a.ctx = context.Background()
	tt, pending := newModelsTester(t, a)
	a.startEditProvider("myapi")
	tt.Frame()
	waitFor(t, "edit form load error", func() bool { return len(pending) > 0 })
	drainQueuedUI(t, tt, pending)
	containsAll(t, tt.Texts(), "读取 Provider 配置失败", "not_found: gone", "重试")
}
