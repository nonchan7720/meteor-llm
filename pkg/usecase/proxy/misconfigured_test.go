package proxy_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// The status, class and text of the calls to deployments LiteLLM serves although an extra_headers or base_model
// is of another type than it must be, as its proxy answers them.
func TestMisconfigured(t *testing.T) {
	t.Parallel()
	providers := map[string]llm.Deployment{
		"openai":    {Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
		"azure":     {Provider: llm.ProviderAzure, UpstreamModel: "gpt-4o"},
		"anthropic": {Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x"},
		"converse":  {Provider: llm.ProviderBedrock, UpstreamModel: "converse/anthropic.claude-3-haiku-20240307-v1:0"},
	}
	value := &llm.BadExtraHeaders{Header: "x-a", Type: "int"}
	date := &llm.BadExtraHeaders{Header: "x-a", Type: "datetime.date"}
	name := &llm.BadExtraHeaders{BadName: true, Type: "int"}
	list := &llm.BadExtraHeaders{Type: "list"}
	empty := &llm.BadExtraHeaders{Type: "list", Empty: true}
	zero := &llm.BadExtraHeaders{Type: "int", Empty: true}
	const (
		chat, messages, responses = hook.CallTypeCompletion, hook.CallTypeAnthropicMessages, hook.CallTypeResponses

		header  = "Header value must be str or bytes, not <class 'int'>"
		invalid = "Invalid request format: litellm.APIConnectionError: 'int' object has no attribute "
	)
	for _, tt := range []struct {
		provider string
		ct       hook.CallType
		stream   bool
		headers  *llm.BadExtraHeaders
		base     string
		// status is 0 for a call that is sent
		status         int
		class, message string
	}{
		{provider: "openai", ct: chat, headers: value, status: 500, class: "InternalServerError", message: "OpenAIException - " + header},
		{provider: "openai", ct: messages, headers: value, status: 500, class: "InternalServerError", message: "OpenAIException - " + header},
		{provider: "openai", ct: responses, headers: value, status: 500, class: "InternalServerError", message: "OpenAIException - " + header},
		{provider: "openai", ct: responses, stream: true, headers: value, status: 500, class: "InternalServerError", message: "OpenAIException - " + header},
		{provider: "azure", ct: chat, headers: value, status: 500, class: "APIError", message: "AzureException APIError - " + header},
		{provider: "azure", ct: messages, headers: value, status: 500, class: "APIError", message: "AzureException APIError - " + header},
		{provider: "azure", ct: responses, headers: value, status: 500, class: "APIError", message: "AzureException APIError - " + header},
		{provider: "anthropic", ct: messages, headers: value, status: 400, class: "BadRequestError", message: "header x-a must be a string, got int"},
		{provider: "anthropic", ct: messages, headers: date, status: 500, class: "APIConnectionError", message: "unsupported type date"},
		{provider: "anthropic", ct: responses, headers: value, status: 500, class: "InternalServerError", message: "AnthropicException - " + header},
		{provider: "converse", ct: chat, headers: value, status: 500, class: "APIConnectionError", message: header},
		{provider: "converse", ct: chat, stream: true, headers: value, status: 503, class: "ServiceUnavailableError", message: "BedrockException - " + header},
		{provider: "converse", ct: messages, headers: value, status: 500, class: "APIConnectionError", message: header},

		{provider: "openai", ct: chat, headers: name, status: 500, class: "APIConnectionError"},
		{provider: "openai", ct: messages, headers: name, status: 500, class: "APIConnectionError"},
		{provider: "openai", ct: responses, headers: name, status: 400, class: "APIConnectionError", message: invalid + "'lower'"},
		{provider: "azure", ct: chat, headers: name, status: 400, class: "APIError", message: "Invalid request format: litellm.APIError: AzureException APIError - 'int' object has no attribute 'lower'"},
		{provider: "azure", ct: messages, headers: name, status: 500, class: "APIError"},
		{provider: "azure", ct: responses, headers: name, status: 400, class: "APIConnectionError", message: invalid + "'lower'"},
		{provider: "anthropic", ct: messages, headers: name, status: 500, class: "APIConnectionError"},
		{provider: "converse", ct: responses, headers: name, status: 400, class: "APIConnectionError", message: invalid + "'lower'"},

		{provider: "openai", ct: responses, headers: list, status: 500, class: "APIConnectionError"},
		{provider: "anthropic", ct: messages, headers: list, status: 500, class: "APIConnectionError"},
		{provider: "openai", ct: chat, headers: empty, status: 500, class: "InternalServerError"},
		{provider: "openai", ct: chat, headers: zero, status: 500, class: "APIConnectionError"},
		{provider: "openai", ct: messages, headers: zero},
		{provider: "openai", ct: responses, headers: empty},
		{provider: "azure", ct: chat, headers: empty},
		{provider: "azure", ct: chat, headers: zero, status: 500, class: "APIConnectionError"},
		{provider: "azure", ct: responses, headers: zero},
		{provider: "anthropic", ct: messages, headers: empty, status: 500, class: "APIConnectionError"},
		{provider: "converse", ct: messages, headers: empty},
		{provider: "converse", ct: messages, headers: zero, status: 500, class: "APIConnectionError"},

		{provider: "openai", ct: chat, base: "int", status: 500, class: "APIConnectionError", message: "argument of type 'int' is not iterable"},
		{provider: "openai", ct: messages, base: "int"},
		{provider: "openai", ct: responses, base: "int"},
		{provider: "azure", ct: chat, base: "int", status: 500, class: "APIConnectionError", message: "argument of type 'int' is not iterable"},
		{provider: "azure", ct: messages, base: "int", status: 500, class: "APIConnectionError", message: "argument of type 'int' is not iterable"},
		{provider: "azure", ct: responses, base: "int"},
		{provider: "anthropic", ct: messages, base: "int"},
		{provider: "anthropic", ct: responses, base: "int", status: 400, class: "APIConnectionError", message: invalid + "'lower'"},
		{provider: "converse", ct: chat, base: "int", status: 400, class: "APIConnectionError", message: invalid + "'startswith'"},
		{provider: "converse", ct: messages, base: "int", status: 500, class: "APIConnectionError", message: "has no attribute 'startswith'"},
	} {
		d := providers[tt.provider]
		d.ModelName, d.ID, d.BadExtraHeaders, d.BadBaseModel = "m", "a", tt.headers, tt.base
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{d}))
		body := map[hook.CallType]string{chat: `"messages":[{"role":"user","content":"hi"}]`, messages: `"max_tokens":5,"messages":[{"role":"user","content":"hi"}]`, responses: `"input":"hi"`}[tt.ct]
		if tt.stream {
			body += `,"stream":true`
		}
		what := strings.Join([]string{tt.provider, string(tt.ct), tt.base, cmp.Or(tt.headers, &llm.BadExtraHeaders{}).Type}, " ")
		// it says nothing of the deployment, which does not cool down
		for range 3 {
			_, err := e.create(t, tt.ct, `{"model":"m",`+body+`}`)
			svc, ok := errors.AsType[*hook.ServiceError](err)
			if tt.status == 0 {
				if len(e.gw.reqs) == 0 {
					t.Errorf("%s: not sent: %v", what, err)
				}
				break
			}
			if !ok || svc.StatusCode != tt.status || svc.Class != tt.class || !strings.Contains(svc.Message, tt.message) || len(e.gw.reqs) != 0 {
				t.Errorf("%s: %v, %d calls sent", what, err, len(e.gw.reqs))
			}
		}
	}
}

// A model group whose deployments are all left out is known: a call to it fails, or its fallbacks serve it.
func TestUnservedGroup(t *testing.T) {
	t.Parallel()
	all := llm.NewDeployments(deployments.All(), llm.Unserved{Group: "left", Before: 1}, llm.Unserved{Group: "true", Listed: "True", Before: 2}, llm.Unserved{Group: "gpt", Before: 3})
	if got := all.Names(); !slices.Equal(got[:4], []string{"gpt", "gpt-b", "True", "claude"}) || slices.Contains(got, "left") {
		t.Errorf("models %v", got)
	}
	settings := router.DefaultSettings()
	var err error
	if settings.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"true": []any{"left", "gpt-b"}}}); err != nil {
		t.Fatal(err)
	}
	routes, err := router.New(all.All(), settings, router.WithUnserved(all.AllUnserved()), noWait)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	e.svc = proxy.New(all, e.gw, nil, e.cbs, proxy.WithRouter(routes))
	for ct, body := range map[hook.CallType]string{hook.CallTypeResponses: `"input":"hi"`, hook.CallTypeCompletion: `"stream":true,"messages":[]`,
		hook.CallTypeAnthropicMessages: `"max_tokens":5,"messages":[{"role":"user","content":"hi"}]`} {
		w, err := e.create(t, ct, `{"model":"left",`+body+`}`)
		he, ok := errors.AsType[*hook.HTTPError](err)
		if !ok || he.StatusCode != 400 || he.Class != "BadRequestError" || len(e.gw.reqs) != 0 ||
			he.Detail != "litellm.BadRequestError: You passed in model=left. There are no healthy deployments for this model" {
			t.Errorf("%s: %#v, %d calls sent", ct, err, len(e.gw.reqs))
		}
		if _, ok := w.Header()["X-Litellm-Model-Id"]; ok {
			t.Errorf("%s: it names a deployment: %v", ct, w.Header())
		}
	}
	for _, body := range []string{`{"model":"true","input":"hi"}`, `{"model":"left","input":"hi","fallbacks":["gpt-b"]}`} {
		if _, err := e.create(t, hook.CallTypeResponses, body); err != nil {
			t.Fatal(err)
		}
		if req, _ := e.gw.last(t); req.Deployment.ID != "gpt-b-dep" {
			t.Errorf("%s: served by %q", body, req.Deployment.ID)
		}
	}
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi"}`); err != nil {
		t.Errorf("a group with a deployment that is served: %v", err)
	}
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"True","input":"hi"}`); err == nil || !strings.Contains(err.Error(), "Invalid model name") {
		t.Errorf("%v", err)
	}
}

// The logs of these calls: a group no deployment serves is a failure of its own, which a fallback does not
// replace, and a request that was prepared names where it would have been sent.
func TestUnservedLogs(t *testing.T) {
	t.Parallel()
	all := llm.NewDeployments([]llm.Deployment{
		{ModelName: "ok", ID: "ok", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
		{ModelName: "bad", ID: "bad", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", BadExtraHeaders: &llm.BadExtraHeaders{Header: "x-a", Type: "int"}},
	}, llm.Unserved{Group: "left"}, llm.Unserved{Group: "true", Listed: "True", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-x"})
	for _, tt := range []struct {
		ct                                       hook.CallType
		body                                     string
		successes                                int
		group, model, base, parameters, provider string
	}{
		{ct: hook.CallTypeAnthropicMessages, body: `{"model":"left","max_tokens":5,"messages":[]}`, group: "left", model: "left", parameters: `{}`},
		{ct: hook.CallTypeResponses, body: `{"model":"left","input":"hi","temperature":1,"fallbacks":["ok"]}`, successes: 1, group: "left", model: "left", parameters: `{}`},
		{ct: hook.CallTypeCompletion, body: `{"model":"left"}`, model: "left", parameters: `{}`},
		{ct: hook.CallTypeResponses, body: `{"model":"True","input":"hi","temperature":1}`, group: "True", model: "openai/gpt-x", provider: "openai", parameters: `{}`},
		{ct: hook.CallTypeResponses, body: `{"model":"bad","input":"hi","temperature":1}`, group: "bad", model: "openai/gpt-4o", provider: "openai",
			base: "https://up.example/responses", parameters: `{"temperature":1}`},
		{ct: hook.CallTypeAnthropicMessages, body: `{"model":"bad","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`, group: "bad", model: "openai/gpt-4o", provider: "openai",
			base: "https://up.example/responses", parameters: `{"include":["reasoning.encrypted_content"],"max_output_tokens":20}`},
	} {
		e := newEnvOf(t, all)
		routes, err := router.New(all.All(), router.DefaultSettings(), router.WithUnserved(all.AllUnserved()), noWait)
		if err != nil {
			t.Fatal(err)
		}
		e.svc = proxy.New(all, e.gw, nil, e.cbs, proxy.WithRouter(routes))
		if _, err := e.create(t, tt.ct, tt.body); (err == nil) != (tt.successes == 1) {
			t.Errorf("%s: %v", tt.body, err)
		}
		e.flush(t)
		if len(e.rec.failures) != 1 || len(e.rec.successes) != tt.successes {
			t.Fatalf("%s: %d failures and %d successes logged", tt.body, len(e.rec.failures), len(e.rec.successes))
		}
		p := e.rec.failures[0].Payload
		parameters, _ := json.Marshal(p.ModelParameters)
		if p.ModelGroup != tt.group || p.Model != tt.model || p.APIBase != tt.base || string(parameters) != tt.parameters || string(p.CustomLLMProvider) != tt.provider {
			t.Errorf("%s: group %q, model %q, base %q, provider %q, parameters %s", tt.body, p.ModelGroup, p.Model, p.APIBase, p.CustomLLMProvider, parameters)
		}
	}
}

// How far a call came that a setting of its deployment fails is what its log shows.
func TestMisconfiguredLogs(t *testing.T) {
	t.Parallel()
	const chat, messages, responses = hook.CallTypeCompletion, hook.CallTypeAnthropicMessages, hook.CallTypeResponses
	azure := llm.Deployment{Provider: llm.ProviderAzure, UpstreamModel: "dep", APIBase: "https://azure.example"}
	claude := llm.Deployment{Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x", APIBase: "https://claude.example"}
	openAI := llm.Deployment{Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIBase: "https://openai.example"}
	value, name, list := &llm.BadExtraHeaders{Header: "x-a", Type: "int"}, &llm.BadExtraHeaders{BadName: true, Type: "int"}, &llm.BadExtraHeaders{Type: "list"}
	for what, tt := range map[string]struct {
		d                          llm.Deployment
		ct                         hook.CallType
		headers                    *llm.BadExtraHeaders
		base                       string
		stream                     bool
		provider, sent, parameters string
		code, normalized           string
	}{
		"azure chat":            {d: azure, ct: chat, headers: value, provider: "azure", sent: azure.APIBase, parameters: `{"stream":false}`, code: "500"},
		"azure messages":        {d: azure, ct: messages, headers: value, provider: "azure", sent: azure.APIBase, parameters: `{"max_tokens":5}`, code: "500"},
		"azure messages stream": {d: azure, ct: messages, headers: value, stream: true, provider: "azure", sent: azure.APIBase, parameters: `{"max_tokens":5,"stream":true,"stream_options":{"include_usage":true}}`, code: "500"},
		"openai messages stream": {d: openAI, ct: messages, headers: value, stream: true, provider: "openai", sent: "https://up.example/responses",
			parameters: `{"include":["reasoning.encrypted_content"],"max_output_tokens":5,"stream":true}`, code: "500"},
		"azure chat name":      {d: azure, ct: chat, headers: name, provider: "azure", sent: azure.APIBase, parameters: `{"stream":false}`, code: "500", normalized: "500_PROVIDER_INTERNAL_ERROR"},
		"azure responses name": {d: azure, ct: responses, headers: name, provider: "azure", parameters: `{}`, code: "500"},
		"claude name":          {d: claude, ct: responses, headers: name, provider: "anthropic", sent: claude.APIBase, parameters: `{}`, code: "500"},
		"claude messages name": {d: claude, ct: messages, headers: name, parameters: `{}`, code: "500"},
		"claude messages":      {d: claude, ct: messages, headers: value, parameters: `{}`, code: "400"},
		"openai messages name": {d: openAI, ct: messages, headers: name, provider: "openai", parameters: `{"include":["reasoning.encrypted_content"],"max_output_tokens":5}`, code: "500"},
		"openai chat":          {d: openAI, ct: chat, headers: value, provider: "openai", sent: openAI.APIBase, parameters: `{"stream":false}`, code: "500"},
		"openai chat empty":    {d: openAI, ct: chat, headers: &llm.BadExtraHeaders{Type: "list", Empty: true}, provider: "openai", sent: openAI.APIBase, parameters: `{"stream":false}`, code: "500"},
		"openai list":          {d: openAI, ct: responses, headers: list, parameters: `{}`, code: "500"},
		"openai base model":    {d: openAI, ct: chat, base: "int", parameters: `{}`, code: "500"},
		"claude base model":    {d: claude, ct: responses, base: "int", parameters: `{}`, code: "500"},
	} {
		d := tt.d
		d.ModelName, d.ID, d.BadExtraHeaders, d.BadBaseModel = "m", "a", tt.headers, tt.base
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{d}))
		body := map[hook.CallType]string{chat: `"messages":[{"role":"user","content":"hi"}]`, messages: `"max_tokens":5,"messages":[{"role":"user","content":"hi"}]`, responses: `"input":"hi"`}[tt.ct]
		if tt.stream {
			body += `,"stream":true`
		}
		if _, err := e.create(t, tt.ct, `{"model":"m","num_retries":0,`+body+`}`); err == nil {
			t.Errorf("%s: served", what)
		}
		e.flush(t)
		if len(e.rec.failures) != 1 {
			t.Fatalf("%s: %d failures logged", what, len(e.rec.failures))
		}
		p := e.rec.failures[0].Payload
		parameters, _ := json.Marshal(p.ModelParameters)
		if string(p.CustomLLMProvider) != tt.provider || p.APIBase != tt.sent || string(parameters) != tt.parameters || p.ErrorInformation.ErrorCode != tt.code ||
			tt.normalized != "" && string(p.ErrorInformation.NormalizedError) != tt.normalized {
			t.Errorf("%s: provider %q, base %q, parameters %s, code %s", what, p.CustomLLMProvider, p.APIBase, parameters, p.ErrorInformation.ErrorCode)
		}
	}
}
