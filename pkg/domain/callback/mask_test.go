package callback_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The parameters a tier gives its calls are logged as LiteLLM's mask_credentials_in_payload returned
// them, but for a secret of less than 32 characters, the headers and the credentials of an endpoint's URL, which it leaves in.
func TestNewPayloadMasksTierParams(t *testing.T) {
	t.Parallel()
	const (
		params = `{"api_key":"sk-secret-value","aws_secret_access_key":"short","aws_region_name":"us-east-1",` +
			`"extra_headers":{"Authorization":"Bearer secret","x-team":"a","X-Api-Key":"abcdefghi"},"keys":["abcdefghij",{"token":"abcdefghij","a":1}],` +
			`"input_cost_per_token":"0.5","private-key":["abcdefghij",null,3],"timeout":7,"vertex_credentials":{"type":"service"},"api_key2":"x","token":"",` +
			`"client_secret":"0123456789abcdef0123456789abcdef","headers":{"a":"Bearer 0123456789abcdef0123456789abcde","b":"Bearer 0123456789abcdef0123456789abcdef"},` +
			`"api_base":"https://user:pass@host/v1"}`
		masked = `{"api_key":"***************","aws_secret_access_key":"*****","aws_region_name":"us-east-1",` +
			`"extra_headers":{"Authorization":"*************","x-team":"*","X-Api-Key":"*********"},"keys":["abcdefghij",{"token":"**********","a":1}],` +
			`"input_cost_per_token":"0.5","private-key":["**********",null,3],"timeout":7,"vertex_credentials":{"type":"service"},"api_key2":"x","token":"",` +
			`"client_secret":"0123************************cdef","headers":{"a":"**************************************","b":"Bear*******************************cdef"},` +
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
	p := callback.NewPayload(callback.PayloadInput{APIBase: "https://user:p@ss@host/v1?api-key=k&v=1&to%6ben=k=&w=1?token=k&deployment=production",
		Request: &hook.Request{Body: map[string]any{"temperature": 0.5, "api_key": "k", "api_base": "b", "extra_headers": map[string]any{"a": "b"},
			"aws_secret_access_key": "s", "client_secret": "s", "extra_body": map[string]any{"api_key": "k"}, "timeout": 1, "num_retries": 1}}})
	if p.APIBase != "https://REDACTED@host/v1?api-key=REDACTED&v=1&to%6ben=REDACTED&w=REDACTED&deployment=production" {
		t.Errorf("api_base %s", p.APIBase)
	}
	for base, want := range map[string]string{
		"https://user:pa/ss@host/v1": "REDACTED", "user:password@host/v1": "REDACTED", "https:/user:password@host/v1": "REDACTED",
		"https:///user:password@host/v1": "REDACTED", "https://host/v1;token=k#t": "https://host/v1;token=REDACTED#REDACTED",
		"https://host/v1?token-alone&v=1": "https://host/v1?REDACTED&v=1", "host:8000/v1": "host:8000/v1", "https://host/a@b": "https://host/a@b", "": "",
	} {
		if p := callback.NewPayload(callback.PayloadInput{APIBase: base, Request: &hook.Request{}}); p.APIBase != want {
			t.Errorf("api_base %s, want %s", p.APIBase, want)
		}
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
		logged = `[{"type":"mcp","server_url":"https://REDACTED@mcp.example/sse?token=REDACTED","authorization":"REDACTED","headers":"REDACTED"},` +
			`{"type":"function","name":"f","parameters":{"properties":{"api_key":{"type":"string","description":"a key"},"headers":{"type":"object"}}}},` +
			`{"type":"shell","environment":{"network_policy":{"domain_secrets":[{"domain":"a.example","name":"KEY","value":"REDACTED"}]}}}]`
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
	if got := p.ModelParameters["mcp_servers"].([]any)[0].(map[string]any)["authorization_token"]; got != "REDACTED" {
		t.Errorf("authorization_token %v", got)
	}
}

// A tier's credentials are masked wherever LiteLLM's names do not tell them: in any URL, by the names the
// proxy knows, and in its tools.
func TestNewPayloadMasksTierCredentials(t *testing.T) {
	t.Parallel()
	const params = `{"extra_body":{"apikey":"SECRET-1","tools":[{"type":"mcp","server_url":"https://u:SECRET-2@mcp.example/sse?token=SECRET-3&x=SECRET-4","authorization":"SECRET-5"},` +
		`{"type":"shell","environment":{"network_policy":{"domain_secrets":[{"domain":"a.example","name":"KEY","value":"SECRET-6"}]}}}]},` +
		`"aws_bedrock_runtime_endpoint":"https://user:SECRET-7@gateway/bedrock","aws_role_name":"SECRET-8","langfuse_host":"https://SECRET-9@langfuse",` +
		`"slack_webhook_url":"https://hooks.example/SECRET-10","note":"see https://u:SECRET-11@host/a, or postgres://u:SECRET-12@db/x?password=SECRET-13",` +
		`"proxy":"https://user:pass SECRET-14@host","azure_ad_token":"SECRET-15","list":["https://u:SECRET-16@host"],"docs_url":"https://host?SECRET-17","other":"https://host/a;v=1?SECRET-18&a=1",` +
		`"model":"small","aws_region_name":"us-east-1","api_base":"https://gateway/v1?api-version=2024-10-21","fallbacks":["gpt",{"gpt":["other"]}]}`
	var given map[string]any
	if err := json.Unmarshal([]byte(params), &given); err != nil {
		t.Fatal(err)
	}
	p := callback.NewPayload(callback.PayloadInput{
		Request: &hook.Request{RoutingDecision: map[string]any{"tier_litellm_params": given}}})
	logged, _ := p.Metadata.RoutingDecision["tier_litellm_params"].(map[string]any)
	b, err := json.Marshal(logged)
	if err != nil || strings.Contains(string(b), "SECRET") {
		t.Errorf("logged %s %v", b, err)
	}
	for _, k := range []string{"model", "aws_region_name", "api_base", "fallbacks"} {
		if !reflect.DeepEqual(logged[k], given[k]) {
			t.Errorf("%s: logged %v, want %v", k, logged[k], given[k])
		}
	}
	if s := string(b); !strings.Contains(s, "mcp.example/sse") || !strings.Contains(s, "@gateway/bedrock") {
		t.Errorf("logged %s: the endpoints are not readable", s)
	}
}
