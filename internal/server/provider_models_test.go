package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
)

func assertOnlyKeys(t *testing.T, obj map[string]any, want ...string) {
	t.Helper()
	if len(obj) != len(want) {
		t.Fatalf("keys = %v, want exactly %v", obj, want)
	}
	for _, key := range want {
		if _, ok := obj[key]; !ok {
			t.Fatalf("missing key %q in %v", key, obj)
		}
	}
}

func TestProviderModelsEndpointReturnsCatalog(t *testing.T) {
	env := newTestEnv(t, "workbuddy", "dsh")
	fetched := time.Unix(1700000000, 0).UTC()
	env.svc.catalog = core.Catalog{
		Models: []core.Model{{
			ID: "hy3", Name: "HY3", ContextWindow: 131072, MaxOutput: 8192,
			Capabilities: core.ModelCapabilities{
				Images: true, Tools: true, Reasoning: true, Efforts: []string{"low", "high"},
			},
		}},
		Source: core.SourceLive, FetchedAt: fetched,
	}
	updateConfig(t, env.cfg, func(c *gateway.Config) {
		c.Models["workbuddy"] = gateway.ModelPolicy{
			Disabled: []string{"old"}, Aliases: map[string]string{"claude-sonnet": "hy3"},
		}
	})

	w := serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	if env.svc.lastCatalogProvider != "workbuddy" {
		t.Fatalf("catalog provider = %q, want workbuddy", env.svc.lastCatalogProvider)
	}
	var got providerModelsView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 1 {
		t.Fatalf("models = %#v", got.Models)
	}
	m := got.Models[0]
	if m.ID != "hy3" || m.Name != "HY3" || m.ContextWindow != 131072 || m.MaxOutput != 8192 ||
		!m.Capabilities.Images || !m.Capabilities.Tools || !m.Capabilities.Reasoning ||
		len(m.Capabilities.Efforts) != 2 || m.Capabilities.Efforts[1] != "high" {
		t.Fatalf("model = %#v", m)
	}
	if len(got.Disabled) != 1 || got.Disabled[0] != "old" || got.Aliases["claude-sonnet"] != "hy3" ||
		got.Source != core.SourceLive || !got.FetchedAt.Equal(fetched) {
		t.Fatalf("view = %#v", got)
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	assertOnlyKeys(t, raw, "models", "disabled", "aliases", "source", "fetchedAt")
	modelObj := raw["models"].([]any)[0].(map[string]any)
	assertOnlyKeys(t, modelObj, "id", "name", "contextWindow", "maxOutput", "capabilities")
	assertOnlyKeys(t, modelObj["capabilities"].(map[string]any), "images", "tools", "reasoning", "efforts")
}

func TestProviderModelsEndpointEmptyAndError(t *testing.T) {
	t.Run("empty catalog is an empty JSON array", func(t *testing.T) {
		env := newTestEnv(t)
		env.svc.catalog = core.Catalog{Source: core.SourceCache}
		w := serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		body := w.Body.String()
		if strings.Contains(body, `"models":null`) {
			t.Fatalf("empty models encoded as null: %s", body)
		}
		var got providerModelsView
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Models == nil || len(got.Models) != 0 || got.Disabled == nil || got.Aliases == nil {
			t.Fatalf("empty view = %#v", got)
		}
	})
	t.Run("catalog error uses API error mapping", func(t *testing.T) {
		env := newTestEnv(t)
		env.svc.catalogErr = &core.Error{Code: core.CodeUpstreamUnavailable, Message: "目录暂不可用"}
		w := serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "", "", nil)
		wantStatus := gateway.HTTPStatusFor(core.CodeUpstreamUnavailable)
		body := assertAPIError(t, w, wantStatus, "upstream_unavailable")
		if body.Error.Message != "目录暂不可用" {
			t.Fatalf("message = %q", body.Error.Message)
		}
	})
	t.Run("server apiKey is required", func(t *testing.T) {
		env := newTestEnv(t)
		updateConfig(t, env.cfg, func(c *gateway.Config) { c.Server.APIKey = "server-secret" })
		w := serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "", "", nil)
		assertAPIError(t, w, http.StatusUnauthorized, "needs_login")
		w = serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "", "",
			bearer("server-secret"))
		if w.Code != http.StatusOK {
			t.Fatalf("authorized status = %d; body = %s", w.Code, w.Body.String())
		}
	})
}

func TestProviderModelsEndpointBoundaries(t *testing.T) {
	t.Run("efforts without levels stays an empty array", func(t *testing.T) {
		env := newTestEnv(t)
		env.svc.catalog = core.Catalog{Models: []core.Model{{ID: "plain", Name: "Plain"}}}
		w := serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
		}
		var raw map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		caps := raw["models"].([]any)[0].(map[string]any)["capabilities"].(map[string]any)
		efforts, ok := caps["efforts"].([]any)
		if !ok || len(efforts) != 0 {
			t.Fatalf("capabilities = %#v", caps)
		}
	})

	t.Run("unknown provider does not call Catalog", func(t *testing.T) {
		env := newTestEnv(t)
		w := serve(env.router, http.MethodGet, "/api/providers/ghost/models", "", "", nil)
		assertAPIError(t, w, http.StatusNotFound, "not_found")
		if env.svc.catalogCalls != 0 {
			t.Fatalf("unknown provider called Catalog %d times", env.svc.catalogCalls)
		}
	})

	t.Run("provider private key does not unlock admin route", func(t *testing.T) {
		env := newTestEnv(t)
		setProviderFields(t, env.cfg, "workbuddy", map[string]any{"apiKey": "wb-key"})
		w := serve(env.router, http.MethodGet, "/api/providers/workbuddy/models", "",
			"example.com", map[string]string{"Authorization": "Bearer wb-key"})
		assertAPIError(t, w, http.StatusForbidden, "permission")
		if env.svc.catalogCalls != 0 {
			t.Fatalf("rejected request called Catalog %d times", env.svc.catalogCalls)
		}
	})

	t.Run("every available provider is registered", func(t *testing.T) {
		env := newTestEnv(t, "workbuddy", "dsh")
		for _, id := range []string{"workbuddy", "dsh"} {
			w := serve(env.router, http.MethodGet, "/api/providers/"+id+"/models", "", "", nil)
			if w.Code != http.StatusOK {
				t.Fatalf("%s status = %d; body = %s", id, w.Code, w.Body.String())
			}
			if env.svc.lastCatalogProvider != id {
				t.Fatalf("Catalog provider = %q, want %s", env.svc.lastCatalogProvider, id)
			}
		}
	})
}
