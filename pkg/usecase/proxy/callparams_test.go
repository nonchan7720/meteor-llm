package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/bodysafety"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// credentialed is what a call may bring of its own; each secret holds SECRET.
const credentialed = `"api_key":"SECRET-key","extra_headers":{"x-own":"SECRET-header"},"organization":"SECRET-org","timeout":7,` +
	`"stream_timeout":3,"aws_access_key_id":"SECRET-id","aws_secret_access_key":"SECRET-aws","aws_session_token":"SECRET-token",` +
	`"azure_ad_token":"SECRET-azure","zen_api_key":"SECRET-zen","extra_body":{"zed":1,"api_key":"SECRET-extra","azure_ad_token":"SECRET-ad"},` +
	`"router_settings_override":{"fallbacks":[{"gpt":[{"model":"gpt","api_key":"SECRET-hop"}]}]},"user_config":{"model_list":[{"litellm_params":{"api_key":"SECRET-list"}}]}`

// A call's own credentials, headers and timeout, in its body or in what its fallback overrides, are
// the deployment's for the call: never a field of the request the provider gets, nor of a log.
func TestOwnCredentials(t *testing.T) {
	t.Parallel()
	ds := []llm.Deployment{
		{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIBase: "https://dep", APIKey: "dep"},
		{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x", APIKey: "dep"},
		{ModelName: "bedrock", ID: "bedrock-dep", Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0", APIKey: "dep"},
		{ModelName: "azure", ID: "azure-dep", Provider: llm.ProviderAzure, UpstreamModel: "gpt-az", APIBase: "https://dep", APIKey: "dep"},
	}
	inputs := map[hook.CallType]string{
		hook.CallTypeResponses:         `"input":"x"`,
		hook.CallTypeAnthropicMessages: `"max_tokens":5,"messages":[{"role":"user","content":"hi"}]`,
		hook.CallTypeCompletion:        `"messages":[{"role":"user","content":"hi"}]`,
	}
	for _, tc := range []struct {
		ct    hook.CallType
		model string
	}{
		{hook.CallTypeResponses, "gpt"}, {hook.CallTypeResponses, "azure"}, {hook.CallTypeAnthropicMessages, "claude"},
		{hook.CallTypeAnthropicMessages, "bedrock"}, {hook.CallTypeAnthropicMessages, "gpt"}, {hook.CallTypeAnthropicMessages, "azure"},
		{hook.CallTypeCompletion, "gpt"}, {hook.CallTypeCompletion, "azure"},
	} {
		for from, body := range map[string]string{
			"body":     `{"model":"` + tc.model + `",` + inputs[tc.ct] + `,` + credentialed + `}`,
			"fallback": `{"model":"` + tc.model + `",` + inputs[tc.ct] + `,"num_retries":0,"fallbacks":[{"model":"` + tc.model + `","temperature":0.5,` + credentialed + `}]}`,
		} {
			t.Run(string(tc.ct)+"/"+tc.model+"/"+from, func(t *testing.T) {
				t.Parallel()
				e := newEnvOf(t, llm.NewDeployments(ds))
				failed := reply(500, "application/json", `{"error":{"message":"boom"}}`)
				answered := reply(200, "application/json", `{"id":"r","output":[],"content":[],"choices":[]}`)
				if e.gw.reply = answered; from == "fallback" {
					e.gw.reply = replies(failed, answered)
				}
				if _, err := e.create(t, tc.ct, body); err != nil {
					t.Fatal(err)
				}
				req, _ := e.gw.last(t)
				if strings.Contains(string(req.Body), "SECRET") || strings.Contains(string(req.Body), "timeout") {
					t.Errorf("sent upstream: %s", req.Body)
				}
				d := req.Deployment
				if d.APIKey != "SECRET-key" || d.ExtraHeaders["x-own"] != "SECRET-header" || d.Timeout != 7*time.Second || d.StreamTimeout != 3*time.Second {
					t.Errorf("called %+v, want it with the call's own", d)
				}
				if bedrock := tc.model == "bedrock"; (d.AWS.SecretAccessKey == "SECRET-aws") != bedrock || (d.AWS.AccessKeyID == "SECRET-id") != bedrock {
					t.Errorf("AWS credentials %+v", d.AWS)
				}
				e.flush(t)
				for _, ev := range append(e.rec.successes, e.rec.failures...) {
					if b, err := json.Marshal(ev.Payload); err != nil || strings.Contains(string(b), "SECRET") {
						t.Errorf("logged: %s %v", b, err)
					}
				}
			})
		}
	}
}

// The parameters an auto router's tier gives its calls are laid over the client's own.
func TestAutoRouterTierCredentials(t *testing.T) {
	t.Parallel()
	tier := map[string]any{"model_name": "small", "litellm_params": map[string]any{"api_key": "SECRET-tier", "timeout": 7,
		"extra_headers": map[string]any{"x-team": "SECRET-team"}}}
	smart := smartRouterWith(t, nil, map[string]any{"classifier_type": "heuristic", "opensource_classifier_config": nil,
		"tiers": map[string]any{"SIMPLE": tier, "MEDIUM": tier, "COMPLEX": tier, "REASONING": tier}})
	e := newEnvOf(t, llm.NewDeployments(append([]llm.Deployment{smart}, tierGroups()...)))
	e.gw.reply = reply(200, "application/json", chatAnswer)
	if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}],"api_key":"SECRET-own"}`); err != nil {
		t.Fatal(err)
	}
	req, _ := e.gw.last(t)
	if req.Deployment.APIKey != "SECRET-tier" || req.Deployment.Timeout != 7*time.Second || strings.Contains(string(req.Body), "SECRET") {
		t.Errorf("called with the key %q, the timeout %v and %s", req.Deployment.APIKey, req.Deployment.Timeout, req.Body)
	}
	e.flush(t)
	if b, err := json.Marshal(e.rec.successes[0].Payload); err != nil || strings.Contains(string(b), "SECRET") {
		t.Errorf("logged: %s %v", b, err)
	}
}

// The credentials of a call stay with the endpoint they are meant for as it goes along its fallbacks.
func TestCredentialsLeftBehind(t *testing.T) {
	t.Parallel()
	ds := llm.NewDeployments([]llm.Deployment{
		{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x", APIKey: "dep"},
		{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIKey: "dep"},
		{ModelName: "gpt-2", ID: "gpt-2-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIKey: "dep"},
	})
	const boom = `{"error":{"message":"boom"}}`
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"the client's", `"api_key":"own","extra_headers":{"x":"own"},"fallbacks":["gpt"]`, []string{"own map[x:own]", "dep map[]"}},
		{"a fallback's", `"fallbacks":[{"model":"gpt","api_key":"hop","extra_headers":{"x":"hop"}},{"model":"gpt-2","temperature":0}]`,
			[]string{"dep map[]", "hop map[x:hop]", "hop map[x:hop]"}},
		{"a fallback's, to another provider", `"fallbacks":[{"model":"gpt","api_key":"hop","extra_headers":{"x":"hop"}},{"model":"claude","temperature":0}]`,
			[]string{"dep map[]", "hop map[x:hop]", "dep map[]"}},
	} {
		e := newEnvOf(t, ds)
		e.gw.reply = reply(500, "application/json", boom)
		if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"num_retries":0,`+tc.body+`}`); err == nil {
			t.Fatal("served")
		}
		var got []string
		for _, r := range e.gw.reqs {
			got = append(got, fmt.Sprint(r.Deployment.APIKey, " ", r.Deployment.ExtraHeaders))
		}
		if len(got) < len(tc.want) || !slices.Equal(got[:len(tc.want)], tc.want) {
			t.Errorf("%s: called with %q, want %q", tc.name, got, tc.want)
		}
	}
}

// How a call goes with the caller's own key says nothing of the deployment's health.
func TestOwnKeyCoolsNothingDown(t *testing.T) {
	t.Parallel()
	for own, want := range map[string]int{`,"api_key":"own"`: 2, ``: 1} {
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{{ModelName: "gpt", ID: "a", Provider: llm.ProviderOpenAI, UpstreamModel: "m", APIKey: "dep"},
			{ModelName: "gpt", ID: "b", Provider: llm.ProviderOpenAI, UpstreamModel: "m", APIKey: "dep"}}))
		e.gw.reply = replies(reply(401, "application/json", `{"error":{"message":"bad key"}}`), reply(200, "application/json", `{"id":"r","output":[]}`))
		_, _ = e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":0`+own+`}`)
		_, _ = e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":0}`)
		first := 0
		for _, r := range e.gw.reqs {
			if r.Deployment.ID == "a" {
				first++
			}
		}
		if first != want {
			t.Errorf("with%s: the deployment was called %d times, want %d", own, first, want)
		}
	}
}

// The key of a call that stays with its endpoint says nothing of how the call goes on a fallback
// elsewhere, which its own key fails: that one cools down.
func TestKeyLeftBehindCoolsTheFallbackDown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		base string
		want int
	}{"another endpoint": {"https://elsewhere/v1", 1}, "the same endpoint": {"", 2}} {
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "m", APIKey: "dep"},
			{ModelName: "other", ID: "a", Provider: llm.ProviderOpenAI, UpstreamModel: "m", APIKey: "dep", APIBase: tc.base},
			{ModelName: "other", ID: "b", Provider: llm.ProviderOpenAI, UpstreamModel: "m", APIKey: "dep", APIBase: tc.base}}))
		bad := reply(401, "application/json", `{"error":{"message":"bad key"}}`)
		e.gw.reply = replies(bad, bad, reply(200, "application/json", `{"id":"r","output":[]}`))
		_, _ = e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":0,"api_key":"own","fallbacks":["other"]}`)
		_, _ = e.create(t, hook.CallTypeResponses, `{"model":"other","input":"x","num_retries":0}`)
		first := 0
		for _, r := range e.gw.reqs {
			if r.Deployment.ID == "a" {
				first++
			}
		}
		if len(e.gw.reqs) != 3 || first != tc.want {
			t.Errorf("%s: the deployment was called %d times of %d, want %d", name, first, len(e.gw.reqs), tc.want)
		}
	}
}

// CheckBody is LiteLLM's: a client sets the endpoint its call goes to only where every deployment the
// call can reach lets it, or the proxy does.
func TestCheckBody(t *testing.T) {
	t.Parallel()
	open := []llm.ClientParam{{Name: "api_base"}}
	ds := llm.NewDeployments([]llm.Deployment{
		{ModelName: "closed", ID: "c", Provider: llm.ProviderOpenAI},
		{ModelName: "open", ID: "o", Provider: llm.ProviderOpenAI, ClientParams: open},
		{ModelName: "chained", ID: "h", Provider: llm.ProviderOpenAI, ClientParams: open},
		{ModelName: "some", ID: "s", Provider: llm.ProviderOpenAI, ClientParams: []llm.ClientParam{{Name: "api_base", Pattern: regexp.MustCompile(`https://ok\.`)}}},
	})
	s := router.DefaultSettings()
	var err error
	if s.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"chained": []any{"open"}}, map[string]any{"open": []any{"chained"}},
		map[string]any{"some": []any{"some"}}}); err != nil {
		t.Fatal(err)
	}
	if s.ContextWindowFallbacks, err = router.ParseFallbacks([]any{map[string]any{"chained": []any{"closed"}}}); err != nil {
		t.Fatal(err)
	}
	r, err := router.New(ds.All(), s)
	if err != nil {
		t.Fatal(err)
	}
	taken := func(rules bodysafety.Rules, body string) bool {
		err := proxy.New(ds, nil, nil, nil, proxy.WithRouter(r), proxy.WithClientParams(rules)).CheckBody(proxy.CallInput{Body: []byte(body)})
		if err == nil {
			return true
		}
		pe, ok := err.(*hook.ProxyError)
		if !ok || pe.StatusCode != http.StatusUnauthorized || pe.Type != "auth_error" || pe.Message != "Authentication Error, "+pe.Logged {
			t.Errorf("%s: %#v", body, err)
		}
		return false
	}
	cases := map[string]bool{
		`{"model":"closed","api_key":"k"}`:                                                true,
		`{"model":"closed","api_base":"https://x"}`:                                       false,
		`{"model":"open","api_base":"https://x"}`:                                         false, // its fallback's own fallback does not
		`{"model":"some","api_base":"https://ok.example"}`:                                true,
		`{"model":"some","api_base":"https://x"}`:                                         false,
		`{"model":"some","api_base":"https://ok.example","fallbacks":["closed"]}`:         false,
		`{"model":"some","api_base":"https://ok.example","fallbacks":["nope"]}`:           false,
		`{"model":"some","fallbacks":[{"model":"some","api_base":"https://ok.example"}]}`: true,
		`{"model":"some","fallbacks":[{"model":"some","api_base":"https://x"}]}`:          false,
	}
	for body, want := range cases {
		if got := taken(bodysafety.Rules{}, body); got != want {
			t.Errorf("%s: taken %t, want %t", body, got, want)
		}
	}
	for body := range maps.Keys(cases) {
		if !taken(bodysafety.Rules{AllowAll: true}, body) {
			t.Errorf("%s: refused by a proxy that allows all", body)
		}
	}
}

// A provider that quotes the credentials it was sent tells neither the client nor a log of them.
func TestQuotedCredentials(t *testing.T) {
	t.Parallel()
	d := llm.Deployment{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIKey: "SECRET-deployment",
		APIBase: "https://dep/v1?sig=SECRET-signature"}
	for name, answer := range map[string]func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error){
		"answered": reply(401, "application/json", `{"error":{"message":"Incorrect API key provided: SECRET-deployment"}}`),
		"not reached": func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			return nil, errors.New(`Post "https://dep/v1/responses?sig=SECRET-signature": connection refused`)
		},
	} {
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{d}))
		e.gw.reply = answer
		_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":0}`)
		se, ok := errors.AsType[*hook.ServiceError](err)
		if !ok || strings.Contains(se.Message+string(se.Body), "SECRET") || !strings.Contains(se.Message, "REDACTED") {
			t.Errorf("%s: %#v", name, err)
		}
		e.flush(t)
		if b, err := json.Marshal(e.rec.failures[0].Payload); err != nil || strings.Contains(string(b), "SECRET") {
			t.Errorf("%s: logged: %s %v", name, b, err)
		}
	}
}

// unchecked are requests with the content a guardrail is to stop ("forbidden") only where it replaces the
// body's: in an extra_body, or in a fallback of the request's own.
var unchecked = map[string]struct {
	ct   hook.CallType
	body string
}{
	"Responses":              {hook.CallTypeResponses, `"input":"x","extra_body":{"input":"forbidden"}`},
	"Responses instructions": {hook.CallTypeResponses, `"input":"x","extra_body":{"instructions":"forbidden"}`},
	"Responses items":        {hook.CallTypeResponses, `"input":"x","extra_body":{"input":[{"role":"user","content":[{"type":"input_text","text":"forbidden"}]}]}`},
	"Chat":                   {hook.CallTypeCompletion, `"messages":[{"role":"user","content":"x"}],"extra_body":{"messages":[{"role":"user","content":"forbidden"}]}`},
	"Messages":               {hook.CallTypeAnthropicMessages, `"max_tokens":5,"messages":[{"role":"user","content":"x"}],"extra_body":{"input":"forbidden"}`},
	"fallback":               {hook.CallTypeResponses, `"input":"x","fallbacks":[{"model":"gpt","input":"forbidden"}]`},
	"fallback's extra_body":  {hook.CallTypeResponses, `"input":"x","fallbacks":[{"model":"gpt","temperature":0,"extra_body":{"input":"forbidden"}}]`},
	"fallback of a group":    {hook.CallTypeCompletion, `"messages":[{"role":"user","content":"x"}],"fallbacks":[{"gpt":[{"model":"gpt","messages":[{"role":"user","content":"forbidden"}]}]}]`},
	"fallback of its own":    {hook.CallTypeResponses, `"input":"x","context_window_fallbacks":[{"gpt":[{"input":"forbidden"}]}]`},
}

// A guardrail reads what the provider may get, whatever field of the request holds it: a block is one of
// the call, and nothing is sent.
func TestExtraBodyBlocked(t *testing.T) {
	t.Parallel()
	for name, tc := range unchecked {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall} {
			g := &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{mode}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
				if slices.Contains(in.Texts, "forbidden") {
					return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: "blocked"}
				}
				return in, nil
			}}
			e := newEnv(t, g)
			w, err := e.create(t, tc.ct, `{"model":"gpt",`+tc.body+`}`)
			if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != 400 {
				t.Errorf("%s, %s: %v, answered %s", name, mode, err, w.Body.String())
			}
			if mode == guardrail.PreCall && len(e.gw.reqs) != 0 {
				t.Errorf("%s: sent %s", name, e.gw.reqs[0].Body)
			}
		}
	}
}

// What a guardrail masks is masked where it is sent from, and in the log.
func TestExtraBodyMasked(t *testing.T) {
	t.Parallel()
	for name, tc := range unchecked {
		g := &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
			out := in
			out.Texts = nil
			for _, s := range in.Texts {
				out.Texts = append(out.Texts, strings.ReplaceAll(s, "forbidden", "MASKED"))
			}
			return out, nil
		}}
		e := newEnv(t, g)
		e.gw.reply = reply(200, "application/json", `{"id":"r","output":[],"choices":[]}`)
		if strings.HasPrefix(name, "fallback") {
			failure := reply(500, "application/json", `{"error":{"message":"boom"}}`)
			if strings.Contains(tc.body, "context_window") {
				failure = reply(400, "application/json", `{"error":{"message":"This model's maximum context length is 10 tokens","code":"context_length_exceeded"}}`)
			}
			e.gw.reply = replies(failure, e.gw.reply)
		}
		if _, err := e.create(t, tc.ct, `{"model":"gpt","num_retries":0,`+tc.body+`}`); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		req, _ := e.gw.last(t)
		if s := string(req.Body); !strings.Contains(s, "MASKED") || strings.Contains(s, "forbidden") {
			t.Errorf("%s: sent %s", name, s)
		}
		e.flush(t)
		for _, ev := range append(e.rec.successes, e.rec.failures...) {
			if b, err := json.Marshal(ev.Payload); err != nil || strings.Contains(string(b), "forbidden") {
				t.Errorf("%s: logged %s %v", name, b, err)
			}
		}
	}
}

// The deployment's model and the stored objects the body names are what the call was routed and checked
// for: neither an extra_body nor a fallback names others.
func TestExtraBodyRoutesNothing(t *testing.T) {
	t.Parallel()
	const theirs = `"previous_response_id":"resp_theirs","conversation":"conv_theirs"`
	own := llm.EncodeResponseID("openai", "gpt-dep-2", "resp_own")
	for name, tc := range map[string]struct {
		ct     hook.CallType
		body   string
		failed bool
		want   map[string]any
	}{
		"Responses": {hook.CallTypeResponses, `"input":"x","extra_body":{"model":"other","zed":1,"extra_body":{"input":"y"},` + theirs + `}`, false,
			map[string]any{"model": "gpt-4o", "input": "x", "zed": 1.0}},
		"with one of its own": {hook.CallTypeResponses, `"input":"x","previous_response_id":"` + own + `","extra_body":{"model":"other",` + theirs + `}`, false,
			map[string]any{"model": "gpt-4o-2", "input": "x", "previous_response_id": "resp_own"}},
		"Chat": {hook.CallTypeCompletion, `"messages":[],"extra_body":{"model":"other","zed":1,` + theirs + `}`, false,
			map[string]any{"model": "gpt-4o", "messages": []any{}, "zed": 1.0}},
		"as a string": {hook.CallTypeResponses, `"input":"x","extra_body":"{\"input\":\"y\"}"`, false, map[string]any{"model": "gpt-4o", "input": "x"}},
		"fallback": {hook.CallTypeResponses, `"input":"x","fallbacks":[{"model":"gpt","temperature":0,` + theirs + `}]`, true,
			map[string]any{"model": "gpt-4o", "input": "x", "temperature": 0.0}},
		"fallback without the body's": {hook.CallTypeResponses, `"input":"x","previous_response_id":"` + own + `","fallbacks":[{"model":"gpt","api_key":"k","previous_response_id":null}]`, true,
			map[string]any{"model": "gpt-4o", "input": "x"}},
	} {
		e := newEnv(t)
		e.gw.reply = reply(200, "application/json", `{"id":"r","output":[],"choices":[]}`)
		if tc.failed {
			e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"boom"}}`), e.gw.reply)
		}
		if _, err := e.create(t, tc.ct, `{"model":"gpt","num_retries":0,`+tc.body+`}`); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, body := e.gw.last(t); !reflect.DeepEqual(body, tc.want) {
			t.Errorf("%s: sent %v, want %v", name, body, tc.want)
		}
	}
}

// The log of a body refused before its caller is known names no end user.
func TestRefusedBodyNamesNoEndUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := proxy.CallInput{CallType: hook.CallTypeResponses, Body: []byte(`{"model":"gpt","input":"x","user":"u-1","api_base":"https://x"}`)}
	refusal := e.svc.CheckBody(in)
	if refusal == nil {
		t.Fatal("taken")
	}
	_ = e.svc.Refuse(t.Context(), in, httptest.NewRecorder(), refusal)
	e.flush(t)
	if p := e.rec.failures[0].Payload; p.EndUser != "" || p.Metadata.KeyEndUserID != "" {
		t.Errorf("logged the end user %q, %q", p.EndUser, p.Metadata.KeyEndUserID)
	}
}
