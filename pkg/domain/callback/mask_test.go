package callback_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The parameters a tier gives its calls are logged as LiteLLM's mask_credentials_in_payload returned
// them, but for the headers and the credentials of an endpoint's URL, which it leaves in.
func TestNewPayloadMasksTierParams(t *testing.T) {
	t.Parallel()
	const (
		params = `{"api_key":"sk-secret-value","aws_secret_access_key":"short","aws_region_name":"us-east-1",` +
			`"extra_headers":{"Authorization":"Bearer secret","x-team":"a","X-Api-Key":"abcdefghi"},"keys":["abcdefghij",{"token":"abcdefghij","a":1}],` +
			`"input_cost_per_token":"0.5","private-key":["abcdefghij",null,3],"timeout":7,"vertex_credentials":{"type":"service"},"api_key2":"x","token":"",` +
			`"api_base":"https://user:pass@host/v1"}`
		masked = `{"api_key":"sk-s*******alue","aws_secret_access_key":"*****","aws_region_name":"us-east-1",` +
			`"extra_headers":{"Authorization":"Bear*****cret","x-team":"*","X-Api-Key":"abcd*fghi"},"keys":["abcdefghij",{"token":"abcd**ghij","a":1}],` +
			`"input_cost_per_token":"0.5","private-key":["abcd**ghij",null,3],"timeout":7,"vertex_credentials":{"type":"service"},"api_key2":"x","token":"",` +
			`"api_base":"https://REDACTED@host/v1"}`
	)
	var given, unchanged, want map[string]any
	for s, dst := range map[string][]*map[string]any{params: {&given, &unchanged}, masked: {&want}} {
		for _, d := range dst {
			if err := json.Unmarshal([]byte(s), d); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := callback.NewPayload(callback.PayloadInput{
		Request: &hook.Request{RoutingDecision: map[string]any{"tier": "SIMPLE", "tier_litellm_params": given}}})
	if got := p.Metadata.RoutingDecision["tier_litellm_params"]; !reflect.DeepEqual(got, want) || p.Metadata.RoutingDecision["tier"] != "SIMPLE" {
		t.Errorf("logged %v, want %v", got, want)
	}
	if !reflect.DeepEqual(given, unchanged) {
		t.Errorf("the call's own parameters became %v", given)
	}
}

// Neither an endpoint's credentials nor a parameter that is no provider's reach a log.
func TestNewPayloadLogsNoCredentials(t *testing.T) {
	t.Parallel()
	p := callback.NewPayload(callback.PayloadInput{APIBase: "https://user:p@ss@host/v1?api-key=k&v=1",
		Request: &hook.Request{Body: map[string]any{"temperature": 0.5, "api_key": "k", "api_base": "b", "extra_headers": map[string]any{"a": "b"},
			"aws_secret_access_key": "s", "client_secret": "s", "extra_body": map[string]any{"api_key": "k"}, "timeout": 1, "num_retries": 1}}})
	if p.APIBase != "https://REDACTED@host/v1?api-key=REDACTED&v=1" {
		t.Errorf("api_base %s", p.APIBase)
	}
	if want := map[string]any{"temperature": 0.5}; !reflect.DeepEqual(p.ModelParameters, want) {
		t.Errorf("model_parameters %v, want %v", p.ModelParameters, want)
	}
}

// The credentials of a call's tools are for the provider alone; a tool's own description stays.
func TestNewPayloadMasksToolCredentials(t *testing.T) {
	t.Parallel()
	const (
		tools = `[{"type":"mcp","server_url":"https://u:pw@mcp.example/sse?token=abc","authorization":"mcp-secret-token","headers":{"X-Team":"harmless-name"}},` +
			`{"type":"function","name":"f","parameters":{"properties":{"api_key":{"type":"string","description":"a key"},"headers":{"type":"object"}}}},` +
			`{"type":"shell","environment":{"network_policy":{"domain_secrets":[{"domain":"a.example","name":"KEY","value":"domain-secret"}]}}}]`
		logged = `[{"type":"mcp","server_url":"https://REDACTED@mcp.example/sse?token=REDACTED","authorization":"mcp-********oken","headers":{"X-Team":"harm*****name"}},` +
			`{"type":"function","name":"f","parameters":{"properties":{"api_key":{"type":"string","description":"a key"},"headers":{"type":"object"}}}},` +
			`{"type":"shell","environment":{"network_policy":{"domain_secrets":[{"domain":"a.example","name":"KEY","value":"doma*****cret"}]}}}]`
	)
	var given, want []any
	for s, dst := range map[string]*[]any{tools: &given, logged: &want} {
		if err := json.Unmarshal([]byte(s), dst); err != nil {
			t.Fatal(err)
		}
	}
	servers := []any{map[string]any{"type": "url", "name": "docs", "url": "https://mcp.example", "authorization_token": "mcp-secret-token"}}
	p := callback.NewPayload(callback.PayloadInput{
		Request:  &hook.Request{CallType: hook.CallTypeResponses, Body: map[string]any{"tools": given, "mcp_servers": servers}},
		Response: map[string]any{"tools": given}})
	if !reflect.DeepEqual(p.ModelParameters["tools"], any(want)) || !reflect.DeepEqual(p.Response, map[string]any{"tools": want}) {
		t.Errorf("logged %v and %v\nwant %v", p.ModelParameters["tools"], p.Response, want)
	}
	if got := p.ModelParameters["mcp_servers"].([]any)[0].(map[string]any)["authorization_token"]; got != "mcp-********oken" {
		t.Errorf("authorization_token %v", got)
	}
}
