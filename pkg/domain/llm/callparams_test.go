package llm_test

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

const (
	chat      = hook.CallTypeCompletion
	responses = hook.CallTypeResponses
	messages  = hook.CallTypeAnthropicMessages
)

func deployment(p llm.Provider) llm.Deployment {
	return llm.Deployment{ModelName: "g", Provider: p, UpstreamModel: "m", APIBase: "https://dep", APIKey: "dep-key",
		Timeout: time.Minute, ExtraHeaders: map[string]string{"x-dep": "1"}}
}

// What LiteLLM does with each parameter of a call, from what its proxy sent an upstream.
func TestDeploymentWith(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider llm.Provider
		ct       hook.CallType
		params   string
		want     func(*llm.Deployment)
	}{
		{"none", llm.ProviderOpenAI, chat, `{}`, func(*llm.Deployment) {}},
		{"key", llm.ProviderOpenAI, chat, `{"api_key":" k "}`, func(d *llm.Deployment) { d.APIKey = "k" }},
		{"base keeps the key and the headers", llm.ProviderAnthropic, messages, `{"api_base":"https://own"}`, func(d *llm.Deployment) { d.APIBase = "https://own" }},
		{"base_url wins on Chat Completions", llm.ProviderOpenAI, chat, `{"api_base":"https://a","base_url":"https://b"}`, func(d *llm.Deployment) { d.APIBase = "https://b" }},
		{"base_url on Azure's Messages adapter", llm.ProviderAzure, messages, `{"base_url":"https://b"}`, func(d *llm.Deployment) { d.APIBase = "https://b" }},
		{"base_url on Responses", llm.ProviderOpenAI, responses, `{"base_url":"https://b"}`, func(*llm.Deployment) {}},
		{"organization", llm.ProviderOpenAI, chat, `{"organization":"o"}`, func(d *llm.Deployment) { d.Organization = "o" }},
		{"extra_headers replace", llm.ProviderOpenAI, chat, `{"extra_headers":{"a":"1"}}`, func(d *llm.Deployment) { d.ExtraHeaders = map[string]string{"a": "1"} }},
		{"no extra_headers", llm.ProviderOpenAI, chat, `{"extra_headers":null}`, func(d *llm.Deployment) { d.ExtraHeaders = nil }},
		{"headers add", llm.ProviderOpenAI, chat, `{"headers":{"a":"1","X-Dep":"2"}}`, func(d *llm.Deployment) { d.ExtraHeaders = map[string]string{"a": "1", "x-dep": "1"} }},
		{"timeout", llm.ProviderOpenAI, chat, `{"timeout":0.5}`, func(d *llm.Deployment) { d.Timeout = time.Second / 2 }},
		{"timeout as a string", llm.ProviderOpenAI, chat, `{"timeout":"0.5"}`, func(d *llm.Deployment) { d.Timeout = time.Second / 2 }},
		{"no timeout", llm.ProviderOpenAI, chat, `{"timeout":0,"request_timeout":2}`, func(d *llm.Deployment) { d.Timeout = 2 * time.Second }},
		{"stream_timeout", llm.ProviderOpenAI, chat, `{"stream_timeout":2}`, func(d *llm.Deployment) { d.StreamTimeout = 2 * time.Second }},
		{"AWS keys on Bedrock", llm.ProviderBedrock, messages, `{"aws_secret_access_key":"s","aws_region_name":"r"}`, func(d *llm.Deployment) { d.AWS.SecretAccessKey, d.AWS.Region = "s", "r" }},
		{"AWS keys elsewhere", llm.ProviderOpenAI, chat, `{"aws_secret_access_key":"s"}`, func(*llm.Deployment) {}},
		{"Azure's on Azure", llm.ProviderAzure, chat, `{"api_version":"v","client_secret":"s"}`, func(d *llm.Deployment) { d.Azure.APIVersion, d.Azure.ClientSecret = "v", "s" }},
		{"Azure's elsewhere", llm.ProviderOpenAI, chat, `{"api_version":"v","client_secret":"s","azure_ad_token":"t"}`, func(*llm.Deployment) {}},
		{"no key, one in the environment", llm.ProviderOpenAI, chat, `{"api_key":null}`, func(d *llm.Deployment) { d.APIKey = "env" }},
	} {
		want := deployment(tc.provider)
		want.EnvAPIKey = "env"
		d := want
		tc.want(&want)
		got, err := d.With(tc.ct, params(t, tc.params))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v %v\nwant %+v", tc.name, got, err, want)
		}
		if d.ExtraHeaders["x-dep"] != "1" || len(d.ExtraHeaders) != 1 {
			t.Errorf("%s: the deployment's own headers became %v", tc.name, d.ExtraHeaders)
		}
	}
}

func params(t *testing.T, body string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return llm.CallParams(m)
}

// A call left without credentials fails, or goes without them, as LiteLLM's does.
func TestDeploymentWithNoKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider llm.Provider
		ct       hook.CallType
		headers  map[string]any
		status   int
		key      string
	}{
		{"OpenAI chat", llm.ProviderOpenAI, chat, nil, 500, ""},
		{"OpenAI Responses", llm.ProviderOpenAI, responses, nil, 0, "None"},
		{"Anthropic", llm.ProviderAnthropic, messages, nil, 401, ""},
		{"Anthropic, with the header", llm.ProviderAnthropic, messages, map[string]any{"X-Api-Key": "k"}, 0, ""},
		{"Azure chat", llm.ProviderAzure, chat, nil, 500, ""},
		{"Azure Responses", llm.ProviderAzure, responses, nil, 0, ""},
		{"Bedrock", llm.ProviderBedrock, messages, nil, 0, ""},
	} {
		p := map[string]any{"api_key": ""}
		if tc.headers != nil {
			p["extra_headers"] = tc.headers
		}
		got, err := deployment(tc.provider).With(tc.ct, p)
		status := 0
		if he, ok := errors.AsType[*hook.HTTPError](err); ok {
			status = he.StatusCode
		}
		if status != tc.status || (err != nil) != (tc.status != 0) || got.APIKey != tc.key {
			t.Errorf("%s: key %q, %v; want %q and status %d", tc.name, got.APIKey, err, tc.key, tc.status)
		}
	}
}

// A value of the wrong type is refused without being quoted: it may be a secret.
func TestDeploymentWithInvalid(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"api_key":["SECRET"]}`, `{"api_base":{"a":"SECRET"}}`, `{"extra_headers":"SECRET"}`, `{"extra_headers":{"a":["SECRET"]}}`,
		`{"headers":["SECRET"]}`, `{"timeout":"SECRET"}`, `{"stream_timeout":["SECRET"]}`, `{"aws_secret_access_key":["SECRET"]}`,
	} {
		_, err := deployment(llm.ProviderBedrock).With(messages, params(t, body))
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v, want a refusal without the value", body, err)
		}
	}
}

func TestWithoutCallParams(t *testing.T) {
	t.Parallel()
	all := map[string]any{"api_key": "k", "api_base": "b", "base_url": "b", "api_version": "v", "organization": "o", "extra_headers": 1,
		"headers": 1, "timeout": 1, "request_timeout": 1, "stream_timeout": 1, "aws_secret_access_key": "s", "aws_access_key_id": "i",
		"aws_session_token": "t", "client_secret": "s", "azure_ad_token": "t"}
	for api, left := range map[llm.Provider]map[string]any{
		llm.ProviderOpenAI: {"temperature": 1}, llm.ProviderAnthropic: {"temperature": 1}, llm.ProviderAzureChat: {"temperature": 1},
		// LiteLLM's own: it knows azure_ad_token as Azure's alone, and sends OpenAI any field it does not know
		llm.ProviderOpenAIChat: {"temperature": 1, "azure_ad_token": "t"},
	} {
		body := maps.Clone(all)
		body["temperature"] = 1
		if llm.WithoutCallParams(body, api); !reflect.DeepEqual(body, left) {
			t.Errorf("%s: %v left, want %v", api, body, left)
		}
	}
}

// Anthropic's keys stay with Anthropic: see KeepsCallerKey.
func TestKeepsCallerKey(t *testing.T) {
	t.Parallel()
	own := func(p llm.Provider) llm.Deployment { return llm.Deployment{Provider: p, APIKey: "dep-key"} }
	custom, signed := own(llm.ProviderOpenAI), own(llm.ProviderBedrock)
	custom.APIBase, signed.APIKey = "https://custom", ""
	for _, tc := range []struct {
		name  string
		d     llm.Deployment
		owner llm.Provider
		key   string
		want  bool
	}{
		{"Anthropic's key, OpenAI", own(llm.ProviderOpenAI), llm.ProviderAnthropic, "sk-ant-1", false},
		{"Anthropic's key, Bedrock", own(llm.ProviderBedrock), llm.ProviderAnthropic, "sk-ant-1", false},
		{"another key, OpenAI", own(llm.ProviderOpenAI), llm.ProviderAnthropic, "k", true},
		{"another key, Bedrock's AWS credentials", signed, llm.ProviderAnthropic, "k", false},
		{"an endpoint of its own", custom, llm.ProviderAnthropic, "sk-ant-1", true},
		{"a key meant for OpenAI", own(llm.ProviderBedrock), llm.ProviderOpenAI, "sk-ant-1", true},
		{"Anthropic", own(llm.ProviderAnthropic), llm.ProviderAnthropic, "sk-ant-1", true},
	} {
		if got := tc.d.KeepsCallerKey(tc.owner, map[string]any{"api_key": tc.key}); got != tc.want {
			t.Errorf("%s: %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestAllowsClientParam(t *testing.T) {
	t.Parallel()
	d := llm.Deployment{ClientParams: []llm.ClientParam{{Name: "base_url"}, {Name: "api_base", Pattern: regexp.MustCompile(`https://ok\.`)}}}
	for _, tc := range []struct {
		param string
		value any
		want  bool
	}{
		{"base_url", 1, true}, {"api_base", "https://ok.example", true}, {"api_base", "x https://ok.example", false},
		{"api_base", `https://ok\.`, true}, {"api_base", nil, false}, {"langfuse_host", "x", false},
	} {
		if got := d.AllowsClientParam(tc.param, tc.value); got != tc.want {
			t.Errorf("%s %v: %t, want %t", tc.param, tc.value, got, tc.want)
		}
	}
}
