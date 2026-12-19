package proxy_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// A Messages call with top_k, which the Responses API has no equivalent for, to an OpenAI
// deployment: refused unless the call drops it, which a coding agent's call does by default.
func TestDropParamsByCaller(t *testing.T) {
	t.Parallel()
	const okResponse = `{"id":"resp_up","object":"response","status":"completed","model":"gpt-4o","output":[],
		"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	for _, tt := range []struct {
		name, userAgent, extra string
		policy                 llm.DropParams
		dropped                bool
	}{
		{name: "plain client", userAgent: "anthropic-sdk-go/1.0"},
		{name: "client asks for it", userAgent: "anthropic-sdk-go/1.0", extra: `"drop_params":true,`, dropped: true},
		{name: "client asks with a word", userAgent: "anthropic-sdk-go/1.0", extra: `"drop_params":"yes",`, dropped: true},
		{name: "claude code", userAgent: "claude-cli/2.1.0 (external, cli)", dropped: true},
		{name: "claude code that says no", userAgent: "claude-cli/2.1.0", extra: `"drop_params":false,`},
		{name: "claude code, turned off in the settings", userAgent: "claude-cli/2.1.0", policy: llm.DropParams{NoAgentDefault: true}},
		{name: "deployment drops them", userAgent: "anthropic-sdk-go/1.0", policy: llm.DropParams{Default: true}, dropped: true},
		{name: "settings drop them", userAgent: "anthropic-sdk-go/1.0", extra: `"drop_params":false,`, policy: llm.DropParams{Always: true}, dropped: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gw := &gateway{reply: reply(200, "application/json", okResponse)}
			svc := proxy.New(llm.NewDeployments([]llm.Deployment{
				{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", DropParams: tt.policy},
			}), gw, nil, newEnv(t).cbs)
			err := svc.Create(context.Background(), proxy.CallInput{
				CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages",
				Body:   []byte(`{"model":"gpt",` + tt.extra + `"max_tokens":10,"top_k":5,"messages":[{"role":"user","content":"hi"}]}`),
				Header: http.Header{"User-Agent": {tt.userAgent}},
			}, httptest.NewRecorder())
			if !tt.dropped {
				if httpErr, ok := errors.AsType[*hook.HTTPError](err); !ok || httpErr.StatusCode != http.StatusBadRequest {
					t.Fatalf("error %v, want a 400", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			req, body := gw.last(t)
			if !req.DropParams {
				t.Error("the upstream request does not drop params")
			}
			for _, k := range []string{"top_k", "drop_params"} {
				if _, ok := body[k]; ok {
					t.Errorf("%s sent upstream: %v", k, body)
				}
			}
		})
	}
}

// drop_params is the proxy's: a call that needs no translation is sent without it too.
func TestDropParamsIsNotSent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","drop_params":true}`); err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if _, ok := body["drop_params"]; ok || !req.DropParams {
		t.Errorf("upstream request DropParams %v, body %v", req.DropParams, body)
	}
}
