package providers

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
)

type stubDriver struct {
	typ string
}

func (d stubDriver) Type() string { return d.typ }
func (d stubDriver) New(string, Deps, json.RawMessage) (core.Provider, error) {
	return nil, errors.New("stub driver New must not be called by resolution tests")
}

func TestDecodeDefinition(t *testing.T) {
	def, ok, err := DecodeDefinition(json.RawMessage(`{"enabled":true,"type":"openai-completions","config":{"baseURL":"https://api.example/v1","apiKey":"secret"}}`))
	if err != nil || !ok {
		t.Fatalf("DecodeDefinition ok=%v err=%v", ok, err)
	}
	if def.Type != "openai-completions" || !strings.Contains(string(def.Config), `"baseURL":"https://api.example/v1"`) {
		t.Fatalf("definition = %#v", def)
	}
	def, ok, err = DecodeDefinition(json.RawMessage(`{"enabled":true,"type":"responses"}`))
	if err != nil || !ok || string(def.Config) != "{}" {
		t.Fatalf("missing config default = %#v ok=%v err=%v", def, ok, err)
	}

	for _, raw := range []string{``, `null`, `{"enabled":true}`, `{"type":""}`, `{"type":null}`, `"not-an-object"`, `[]`} {
		def, ok, err := DecodeDefinition(json.RawMessage(raw))
		if err != nil || ok || def.Type != "" || def.Config != nil {
			t.Errorf("DecodeDefinition(%q) = %#v, ok=%v, err=%v; want ignored", raw, def, ok, err)
		}
	}
	if _, _, err := DecodeDefinition(json.RawMessage(`{"type":123}`)); err == nil || !strings.Contains(err.Error(), "string") {
		t.Fatalf("non-string type error = %v", err)
	}
}

func TestValidInstanceID(t *testing.T) {
	for _, id := range []string{"a", "my-site", "Site_1.2", strings.Repeat("a", 63)} {
		if !ValidInstanceID(id) {
			t.Errorf("ValidInstanceID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"", "-a", ".a", "a/b", "a b", "站点", strings.Repeat("a", 64)} {
		if ValidInstanceID(id) {
			t.Errorf("ValidInstanceID(%q) = true, want false", id)
		}
	}
}

func TestDriverMap(t *testing.T) {
	drivers, err := DriverMap(stubDriver{typ: "openai-completions"}, stubDriver{typ: "anthropic-messages"}, nil)
	if err != nil || len(drivers) != 2 || drivers["openai-completions"].Type() != "openai-completions" {
		t.Fatalf("drivers = %#v, err=%v", drivers, err)
	}
	if _, err := DriverMap(stubDriver{typ: "x"}, stubDriver{typ: "x"}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate driver error = %v", err)
	}
	if _, err := DriverMap(stubDriver{typ: " "}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty driver error = %v", err)
	}
}

func TestResolveDynamicSelectsDriversSortedAndSkipsNonDeclarations(t *testing.T) {
	drivers, err := DriverMap(stubDriver{typ: "openai-completions"}, stubDriver{typ: "anthropic-messages"})
	if err != nil {
		t.Fatal(err)
	}
	builtinIDs := map[string]struct{}{"workbuddy": {}, "dsh": {}}
	providersConfig := map[string]json.RawMessage{
		"workbuddy": json.RawMessage(`{"enabled":true,"type":"should-be-ignored","config":{}}`),
		"dsh":       json.RawMessage(`{"enabled":true}`),
		"unknown":   json.RawMessage(`{"enabled":true}`),
		"weird":     json.RawMessage(`"not-an-object"`),
		"zeta":      json.RawMessage(`{"enabled":true,"type":"openai-completions","config":{"baseURL":"https://z.example"}}`),
		"alpha":     json.RawMessage(`{"enabled":true,"type":"anthropic-messages","config":{"baseURL":"https://a.example","apiKey":"k"}}`),
		"middle":    json.RawMessage(`{"enabled":true,"type":"openai-completions","config":{"baseURL":"https://m.example"}}`),
	}
	got, err := ResolveDynamic(providersConfig, builtinIDs, drivers)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != "alpha" || got[1].ID != "middle" || got[2].ID != "zeta" {
		t.Fatalf("instances = %#v", got)
	}
	if got[0].Driver.Type() != "anthropic-messages" || !strings.Contains(string(got[0].Config), `"apiKey":"k"`) {
		t.Fatalf("alpha instance = %#v", got[0])
	}
	if got[1].Driver.Type() != "openai-completions" || got[2].Driver.Type() != "openai-completions" {
		t.Fatalf("driver selection = %#v / %#v", got[1], got[2])
	}
}

func TestResolveDynamicRejectsInvalidDeclarations(t *testing.T) {
	drivers, err := DriverMap(stubDriver{typ: "openai-completions"})
	if err != nil {
		t.Fatal(err)
	}
	builtinIDs := map[string]struct{}{"workbuddy": {}, "dsh": {}}
	cases := []struct {
		name string
		id   string
		raw  string
		want string
	}{
		{"unknown type", "site", `{"enabled":true,"type":"grpc","config":{}}`, "unknown provider type"},
		{"invalid id slash", "bad/id", `{"enabled":true,"type":"openai-completions","config":{}}`, "provider id"},
		{"invalid id space", "bad site", `{"enabled":true,"type":"openai-completions","config":{}}`, "provider id"},
		{"non-string type", "site", `{"enabled":true,"type":42,"config":{}}`, "must be a string"},
		{"reserved id api", "api", `{"enabled":true,"type":"openai-completions","config":{}}`, "reserved path"},
		{"reserved id v1", "v1", `{"enabled":true,"type":"openai-completions","config":{}}`, "reserved path"},
		{"builtin case variant", "WorkBuddy", `{"enabled":true,"type":"openai-completions","config":{}}`, "conflicts with builtin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResolveDynamic(map[string]json.RawMessage{tc.id: json.RawMessage(tc.raw)}, builtinIDs, drivers)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

// 同键名的大小写变体（"type" 与 "TYPE" 或仅 "Type"/"TYPE"）不能随机命中；小写精确键优先，
// 多个非小写变体同时出现时报歧义错误。
func TestDecodeDefinitionCaseVariantDeterminism(t *testing.T) {
	for i := 0; i < 200; i++ {
		def, ok, err := DecodeDefinition(json.RawMessage(`{"type":"openai-completions","Type":"anthropic-messages","config":{"a":1},"Config":{"b":2}}`))
		if err != nil || !ok || def.Type != "openai-completions" || string(def.Config) != `{"a":1}` {
			t.Fatalf("iteration %d: def=%+v ok=%v err=%v", i, def, ok, err)
		}
	}
	if _, _, err := DecodeDefinition(json.RawMessage(`{"TYPE":"openai-completions","Type":"anthropic-messages","config":{}}`)); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous case variants error = %v", err)
	}
	if _, ok, err := DecodeDefinition(json.RawMessage(`{"TYPE":"openai-completions","CONFIG":{"baseURL":"https://a.example"}}`)); err != nil || !ok {
		t.Fatalf("single case variant rejected: ok=%v err=%v", ok, err)
	}
}
