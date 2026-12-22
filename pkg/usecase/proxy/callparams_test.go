package proxy_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/bodysafety"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// credentialed is what a call may bring of its own; each secret holds SECRET.
const credentialed = `"api_key":"SECRET-key","extra_headers":{"x-own":"SECRET-header"},"organization":"SECRET-org","timeout":7,` +
	`"stream_timeout":3,"aws_access_key_id":"SECRET-id","aws_secret_access_key":"SECRET-aws","aws_session_token":"SECRET-token",` +
	`"router_settings_override":{"fallbacks":[{"gpt":[{"model":"gpt","api_key":"SECRET-hop"}]}]},"user_config":{"model_list":[{"litellm_params":{"api_key":"SECRET-list"}}]}`

// A call's own credentials, headers and timeout, in its body or in what its fallback overrides, are
// never a field of the request the provider gets, nor of a log.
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

// The credentials an auto router's tier gives its calls are in no request's body, and masked in the logs.
func TestAutoRouterTierCredentials(t *testing.T) {
	t.Parallel()
	tier := map[string]any{"model_name": "small", "litellm_params": map[string]any{"api_key": "SECRET-tier", "timeout": 7}}
	smart := smartRouterWith(t, nil, map[string]any{"classifier_type": "heuristic", "opensource_classifier_config": nil,
		"tiers": map[string]any{"SIMPLE": tier, "MEDIUM": tier, "COMPLEX": tier, "REASONING": tier}})
	e := newEnvOf(t, llm.NewDeployments(append([]llm.Deployment{smart}, tierGroups()...)))
	e.gw.reply = reply(200, "application/json", chatAnswer)
	if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"smart","messages":[{"role":"user","content":"hi"}],"api_key":"SECRET-own"}`); err != nil {
		t.Fatal(err)
	}
	req, _ := e.gw.last(t)
	if strings.Contains(string(req.Body), "SECRET") || strings.Contains(string(req.Body), "timeout") {
		t.Errorf("sent upstream: %s", req.Body)
	}
	e.flush(t)
	if b, err := json.Marshal(e.rec.successes[0].Payload); err != nil || strings.Contains(string(b), "SECRET") {
		t.Errorf("logged: %s %v", b, err)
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
