package compatible

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/providers/localagent"
)

func staticSource(protocol localagent.Protocol, raw string) *source {
	return &source{protocol: protocol, raw: func() json.RawMessage { return json.RawMessage(raw) }}
}

func TestSourceLoadsUpstreamConfigAndMetadataDefaults(t *testing.T) {
	src := staticSource(localagent.ProtocolOpenAIChat, `{
		"baseURL": "https://api.example/v1/",
		"apiKey": "  sk-test-secret  ",
		"models": [
			{"id": "m1", "name": "Model One", "contextWindow": 128000, "maxOutput": 8192, "images": true, "reasoning": true, "efforts": ["high", "low", "low"]},
			{"id": "m2", "tools": false}
		]
	}`)
	snap, err := src.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Models) != 2 {
		t.Fatalf("models = %#v", snap.Models)
	}
	m1, m2 := snap.Models[0], snap.Models[1]
	if m1.ID != "m1" || m1.Name != "Model One" || m1.ContextWindow != 128000 || m1.MaxOutput != 8192 {
		t.Fatalf("m1 metadata = %#v", m1)
	}
	if !m1.Capabilities.Tools || !m1.Capabilities.Images || !m1.Capabilities.Reasoning {
		t.Fatalf("m1 capabilities = %#v", m1.Capabilities)
	}
	if got := strings.Join(m1.Capabilities.Efforts, ","); got != "high,low" {
		t.Fatalf("m1 efforts = %q", got)
	}
	if m2.ID != "m2" || m2.Name != "m2" || m2.ContextWindow != 0 || m2.MaxOutput != 0 || m2.Capabilities.Tools || m2.Capabilities.Images || m2.Capabilities.Reasoning {
		t.Fatalf("m2 defaults = %#v", m2)
	}
	if snap.Routes != nil {
		t.Fatalf("single upstream should not use per-model routes")
	}
	ep := snap.Endpoint
	if ep.Protocol != localagent.ProtocolOpenAIChat || ep.BaseURL != "https://api.example/v1/" || ep.APIKey != "sk-test-secret" || ep.Auth != localagent.AuthBearer {
		t.Fatalf("endpoint = %#v", ep)
	}
	if snap.Account != "https://api.example" {
		t.Fatalf("account = %q", snap.Account)
	}
	details := ""
	for _, d := range snap.Details {
		details += d.Label + "=" + d.Value + ";"
		if strings.Contains(d.Value, "sk-test-secret") || strings.Contains(d.Value, "/v1") {
			t.Fatalf("details leaked secret or URL path: %#v", d)
		}
	}
	for _, want := range []string{"上游=https://api.example", "上游协议=openai-completions", "模型数=2"} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q: %s", want, details)
		}
	}
}

func TestDriversDefaultAuthAndMetadata(t *testing.T) {
	cases := []struct {
		driverType string
		protocol   localagent.Protocol
		wantAuth   localagent.AuthMode
	}{
		{"openai-completions", localagent.ProtocolOpenAIChat, localagent.AuthBearer},
		{"anthropic-messages", localagent.ProtocolAnthropic, localagent.AuthXAPIKey},
		{"responses", localagent.ProtocolResponses, localagent.AuthBearer},
	}
	for _, tc := range cases {
		t.Run(tc.driverType, func(t *testing.T) {
			var drv *driver
			for _, d := range Drivers() {
				if d.Type() == tc.driverType {
					drv = d.(*driver)
				}
			}
			if drv == nil {
				t.Fatalf("driver %q not returned by Drivers()", tc.driverType)
			}
			if drv.Type() != tc.driverType || drv.protocol != tc.protocol {
				t.Fatalf("driver = %#v", drv)
			}
			snap, err := staticSource(tc.protocol, `{"baseURL":"http://127.0.0.1:11434/v1","models":[{"id":"llama3"}]}`).Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if snap.Endpoint.Protocol != tc.protocol || snap.Endpoint.Auth != tc.wantAuth || snap.Endpoint.APIKey != "" {
				t.Fatalf("endpoint = %#v", snap.Endpoint)
			}
			if len(snap.Models) != 1 || snap.Models[0].ID != "llama3" || snap.Models[0].Name != "llama3" || !snap.Models[0].Capabilities.Tools {
				t.Fatalf("models = %#v", snap.Models)
			}
			// 显式 auth 要覆盖协议默认：Anthropic 默认 x-api-key，这里改为 bearer；其余默认 bearer，这里改为 x-api-key。
			explicitAuth, wantExplicit := "x-api-key", localagent.AuthXAPIKey
			if tc.protocol == localagent.ProtocolAnthropic {
				explicitAuth, wantExplicit = "bearer", localagent.AuthBearer
			}
			if explicit, err := staticSource(tc.protocol, `{"baseURL":"https://api.example","apiKey":"k","auth":"`+explicitAuth+`","models":[{"id":"m"}]}`).Load(context.Background()); err != nil || explicit.Endpoint.Auth != wantExplicit {
				t.Fatalf("explicit auth override failed: %#v / %v", explicit.Endpoint, err)
			}
		})
	}
}

func TestSourceRejectsInvalidUpstreamConfig(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		state core.State
		want  string
	}{
		{"empty config", ``, core.StateNeedsLogin, "尚未配置"},
		{"empty object config", `{}`, core.StateNeedsLogin, "尚未配置"},
		{"whitespace empty object config", `{   }`, core.StateNeedsLogin, "尚未配置"},
		{"null config", `null`, core.StateNeedsLogin, "尚未配置"},
		{"bad json", `{"baseURL":`, core.StateDegraded, "配置无效"},
		{"missing baseURL", `{"models":[{"id":"m"}]}`, core.StateDegraded, "baseURL"},
		{"bad baseURL", `{"baseURL":"not a url","models":[{"id":"m"}]}`, core.StateDegraded, "baseURL"},
		{"userinfo baseURL", `{"baseURL":"https://user:pass@api.example/v1","models":[{"id":"m"}]}`, core.StateDegraded, "baseURL"},
		{"missing models", `{"baseURL":"https://api.example","models":[]}`, core.StateDegraded, "没有配置模型"},
		{"missing model id", `{"baseURL":"https://api.example","models":[{"name":"nameless"}]}`, core.StateDegraded, "模型配置无效"},
		{"negative capacity", `{"baseURL":"https://api.example","models":[{"id":"m","maxOutput":-1}]}`, core.StateDegraded, "模型配置无效"},
		{"duplicate model", `{"baseURL":"https://api.example","models":[{"id":"m"},{"id":"m"}]}`, core.StateDegraded, "重复"},
		{"bad auth", `{"baseURL":"https://api.example","auth":"digest","models":[{"id":"m"}]}`, core.StateDegraded, "auth"},
		{"bad auth does not echo value", `{"baseURL":"https://api.example","auth":"sk-should-not-be-echoed","models":[{"id":"m"}]}`, core.StateDegraded, "auth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := staticSource(localagent.ProtocolOpenAIChat, tc.raw).Load(context.Background())
			var le *localagent.LoadError
			if !errors.As(err, &le) || le.State != tc.state || !strings.Contains(le.Message, tc.want) {
				t.Fatalf("error = %#v, want state=%s containing %q", err, tc.state, tc.want)
			}
			if strings.Contains(err.Error(), "should-not-be-echoed") {
				t.Fatalf("error echoed invalid auth value: %v", err)
			}
		})
	}
}

func TestSourceReadsCurrentConfigOnEveryLoad(t *testing.T) {
	current := `{"baseURL":"https://one.example/v1","apiKey":"secret-one","models":[{"id":"m1"}]}`
	src := &source{protocol: localagent.ProtocolOpenAIChat, raw: func() json.RawMessage { return json.RawMessage(current) }}
	first, err := src.Load(context.Background())
	if err != nil || len(first.Models) != 1 || first.Models[0].ID != "m1" || first.Endpoint.APIKey != "secret-one" {
		t.Fatalf("first snapshot = %#v, err=%v", first, err)
	}
	current = `{"baseURL":"https://two.example/v1","apiKey":"secret-two","models":[{"id":"m2"}]}`
	second, err := src.Load(context.Background())
	if err != nil || len(second.Models) != 1 || second.Models[0].ID != "m2" || second.Endpoint.BaseURL != "https://two.example/v1" || second.Endpoint.APIKey != "secret-two" {
		t.Fatalf("second snapshot did not reflect CurrentConfig: %#v, err=%v", second, err)
	}
}

func TestSourceGetConfigMasksAPIKey(t *testing.T) {
	raw := `{"baseURL":"https://api.example","apiKey":"upstream-secret","models":[{"id":"m"}]}`
	got := string(staticSource(localagent.ProtocolOpenAIChat, raw).GetConfig())
	if strings.Contains(got, "upstream-secret") {
		t.Fatalf("GetConfig leaked key: %s", got)
	}
	var doc struct {
		BaseURL string `json:"baseURL"`
		APIKey  string `json:"apiKey"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil || doc.BaseURL != "https://api.example" || doc.APIKey != "****" {
		t.Fatalf("masked config = %#v, err=%v (%s)", doc, err, got)
	}
	if got := string(staticSource(localagent.ProtocolOpenAIChat, `{}`).GetConfig()); got != "{}" {
		t.Fatalf("empty GetConfig = %q", got)
	}
}
