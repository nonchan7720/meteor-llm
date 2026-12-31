package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// credentialed is what a call may bring of its own; each secret holds SECRET.
const credentialed = `"api_key":"SECRET-key","extra_headers":{"x-own":"SECRET-header"},"organization":"SECRET-org","timeout":7,` +
	`"stream_timeout":3,"aws_access_key_id":"SECRET-id","aws_secret_access_key":"SECRET-aws","aws_session_token":"SECRET-token",` +
	`"azure_ad_token":"SECRET-azure","zen_api_key":"SECRET-zen","extra_body":{"zed":1,"api_key":"SECRET-extra","azure_ad_token":"SECRET-ad"},` +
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
	if strings.Contains(string(req.Body), "SECRET") || strings.Contains(string(req.Body), "timeout") {
		t.Errorf("sent upstream: %s", req.Body)
	}
	e.flush(t)
	if b, err := json.Marshal(e.rec.successes[0].Payload); err != nil || strings.Contains(string(b), "SECRET") {
		t.Errorf("logged: %s %v", b, err)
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

// The deployment's model is what the call was routed to: an extra_body names no other. The response it, or a
// fallback, continues is sent, once it is checked (TestIDsLaidOverTheRequest).
func TestExtraBodyRoutesNothing(t *testing.T) {
	t.Parallel()
	const stored = `"previous_response_id":"resp_1","conversation":"conv_1"`
	own := llm.EncodeResponseID("openai", "gpt-dep-2", "resp_own")
	for name, tc := range map[string]struct {
		ct     hook.CallType
		body   string
		failed bool
		want   map[string]any
	}{
		"Responses": {hook.CallTypeResponses, `"input":"x","extra_body":{"model":"other","zed":1,"extra_body":{"input":"y"},` + stored + `}`, false,
			map[string]any{"model": "gpt-4o", "input": "x", "zed": 1.0, "previous_response_id": "resp_1", "conversation": "conv_1"}},
		"with one of its own": {hook.CallTypeResponses, `"input":"x","previous_response_id":"` + own + `","extra_body":{"model":"other",` + stored + `}`, false,
			map[string]any{"model": "gpt-4o", "input": "x", "previous_response_id": "resp_1", "conversation": "conv_1"}},
		"Chat": {hook.CallTypeCompletion, `"messages":[],"extra_body":{"model":"other","zed":1,` + stored + `}`, false,
			map[string]any{"model": "gpt-4o", "messages": []any{}, "zed": 1.0, "previous_response_id": "resp_1", "conversation": "conv_1"}},
		"as a string": {hook.CallTypeResponses, `"input":"x","extra_body":"{\"input\":\"y\"}"`, false, map[string]any{"model": "gpt-4o", "input": "x"}},
		"fallback": {hook.CallTypeResponses, `"input":"x","fallbacks":[{"model":"gpt","temperature":0,` + stored + `}]`, true,
			map[string]any{"model": "gpt-4o", "input": "x", "temperature": 0.0, "previous_response_id": "resp_1"}},
		"fallback without the body's": {hook.CallTypeResponses, `"input":"x","previous_response_id":"` + own + `","fallbacks":[{"model":"gpt","api_key":"k","previous_response_id":null}]`, true,
			map[string]any{"model": "gpt-4o", "input": "x"}},
	} {
		settings := router.DefaultSettings()
		settings.ResponsesAffinity = true
		e := newEnvWith(t, deployments, settings)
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

// Whether the answer is streamed, and with its usage, is what the call was checked, guarded and billed
// for: neither an extra_body nor a fallback says otherwise, nor what is meant for the proxy goes along.
func TestStreamedAsAsked(t *testing.T) {
	t.Parallel()
	const (
		other    = `"extra_body":{"stream":true,"stream_options":{"include_usage":false},"guardrails":["g"],"num_retries":9,"zed":1}`
		messages = `"messages":[{"role":"user","content":"x"}]`
		failed   = `{"error":{"message":"boom"}}`
	)
	usage := map[string]any{"include_usage": true}
	for name, tc := range map[string]struct {
		ct     hook.CallType
		body   string
		failed bool
		want   map[string]any
	}{
		"Responses":           {hook.CallTypeResponses, `"input":"x",` + other, false, map[string]any{"input": "x", "zed": 1.0}},
		"Responses, streamed": {hook.CallTypeResponses, `"input":"x","stream":true,"extra_body":{"stream":false}`, false, map[string]any{"input": "x", "stream": true}},
		"Responses, unknown":  {hook.CallTypeResponses, `"input":"x","stream":"true"`, false, map[string]any{"input": "x"}},
		"Responses, fallback": {hook.CallTypeResponses, `"input":"x","fallbacks":[{"model":"gpt","stream":true}]`, true, map[string]any{"input": "x"}},
		"Chat":                {hook.CallTypeCompletion, messages + `,` + other, false, map[string]any{"zed": 1.0}},
		"Chat, streamed": {hook.CallTypeCompletion, messages + `,"stream":true,"extra_body":{"stream":false,"stream_options":{"include_usage":false}}`, false,
			map[string]any{"stream": true, "stream_options": usage}},
		"Chat, fallback":          {hook.CallTypeCompletion, messages + `,"fallbacks":[{"model":"gpt","stream":true}]`, true, map[string]any{}},
		"Chat, streamed fallback": {hook.CallTypeCompletion, messages + `,"stream":true,"fallbacks":[{"model":"gpt","stream":false}]`, true, map[string]any{"stream": true, "stream_options": usage}},
		"Messages, fallback": {hook.CallTypeAnthropicMessages, `"max_tokens":5,` + messages + `,"fallbacks":[{"model":"claude","stream":true}]`, true,
			map[string]any{"max_tokens": 5.0}},
	} {
		e := newEnv(t)
		e.gw.reply = reply(200, "application/json", `{"id":"r","output":[],"choices":[],"content":[]}`)
		if tc.failed {
			e.gw.reply = replies(reply(500, "application/json", failed), e.gw.reply)
		}
		model := "gpt"
		if tc.ct == hook.CallTypeAnthropicMessages {
			model = "claude"
		}
		if _, err := e.create(t, tc.ct, `{"model":"`+model+`","num_retries":0,`+tc.body+`}`); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		_, body := e.gw.last(t)
		delete(body, "model")
		delete(body, "messages")
		if !reflect.DeepEqual(body, tc.want) {
			t.Errorf("%s: sent %v, want %v", name, body, tc.want)
		}
	}
}

// An answer that is no JSON object cannot be checked: a post_call guardrail lets none through.
func TestUnreadableAnswerIsNotLetThrough(t *testing.T) {
	t.Parallel()
	const answer = "data: {\"choices\":[{\"delta\":{\"content\":\"forbidden\"}}]}\n\ndata: [DONE]\n\n"
	for _, guarded := range []bool{true, false} {
		var gs []guardrail.Guardrail
		if guarded {
			gs = append(gs, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}},
				apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) { return in, nil }})
		}
		e := newEnv(t, gs...)
		e.gw.reply = reply(200, "text/event-stream", answer)
		w, err := e.create(t, hook.CallTypeCompletion, `{"model":"gpt","messages":[]}`)
		if se, ok := errors.AsType[*hook.ServiceError](err); ok != guarded || ok && (se.StatusCode != 500 || strings.Contains(se.Error(), "forbidden")) {
			t.Errorf("guarded %t: %v", guarded, err)
		}
		if strings.Contains(w.Body.String(), "forbidden") == guarded {
			t.Errorf("guarded %t: answered %s", guarded, w.Body)
		}
	}
}

// The log of a stream a fallback continued has the output limits it was sent, and the tools' credentials
// masked as any other's.
func TestContinuedStreamLogsNoCredentials(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r, err := router.New(deployments.All(), router.DefaultSettings(), noWait)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deployments, e.gw, nil, e.cbs, proxy.WithRouter(r), proxy.WithTokenCounter(tokens.NewCounter(func(s string) int { return len(s) })))
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup),
	)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"],"max_output_tokens":100,`+
		`"tools":[{"type":"mcp","server_label":"docs","server_url":"https://mcp.example","authorization":"SECRET-tool"}]}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("logged %d successes", len(e.rec.successes))
	}
	p := e.rec.successes[0].Payload
	if b, err := json.Marshal(p); err != nil || strings.Contains(string(b), "SECRET") {
		t.Errorf("logged: %s %v", b, err)
	}
	_, body := e.gw.last(t)
	if want, _ := body["max_output_tokens"].(float64); want >= 100 || fmt.Sprint(p.ModelParameters["max_output_tokens"]) != fmt.Sprint(want) {
		t.Errorf("logged max_output_tokens %v, sent %v", p.ModelParameters["max_output_tokens"], want)
	}
}

// batches is a queue that keeps what is published.
type batches struct{ published []spend.Batch }

func (q *batches) Publish(_ context.Context, b spend.Batch) error {
	q.published = append(q.published, b)
	return nil
}
func (q *batches) Consume(ctx context.Context, _ func(context.Context, spend.Batch) error) error {
	<-ctx.Done()
	return nil
}
func (q *batches) Close() error { return nil }

// What a queue gets of a call has no credentials, and prices it by what was sent, an extra_body's fields
// too.
func TestSpendRecordOfOwnParameters(t *testing.T) {
	t.Parallel()
	q := &batches{}
	tracker := spend.NewTracker(spend.NewMemory(), spend.WithQueue(q), spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	d := llm.Deployment{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		APIBase: "https://user:SECRET-password@EU.api.openai.com/SECRET-path/v1?key=SECRET-query"}
	r, err := router.New([]llm.Deployment{d}, router.DefaultSettings(), noWait)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"r","output":[],"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}`)
	e.svc = proxy.New(llm.NewDeployments([]llm.Deployment{d}), e.gw, nil, e.cbs, proxy.WithRouter(r), proxy.WithSpend(tracker, spend.DefaultHeaders()))
	if err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeResponses, Header: costHeader(),
		Body: []byte(`{"model":"gpt","input":"x","service_tier":"flex","extra_body":{"service_tier":"priority","tools":[{"type":"web_search","search_context_size":"high"}]}}`)},
		httptest.NewRecorder()); err != nil {
		t.Fatal(err)
	}
	if err := tracker.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(q.published) != 1 {
		t.Fatalf("published %d batches", len(q.published))
	}
	b, err := json.Marshal(q.published[0])
	if s := string(b); err != nil || strings.Contains(s, "SECRET") || !strings.Contains(s, `"api_base":"https://EU.api.openai.com"`) ||
		!strings.Contains(s, `"service_tier":"priority"`) || !strings.Contains(s, `"search_context_size":"high"`) {
		t.Errorf("published %s %v", s, err)
	}
}

// The extra_body of a call another API's request is translated from is laid over the translation, so it is
// checked there: it reaches no stored item or response of another caller's.
func TestExtraBodyOfATranslatedCall(t *testing.T) {
	t.Parallel()
	const messages = `{"model":"gpt","max_tokens":9,"messages":[{"role":"user","content":"x"}],"extra_body":`
	ask := func(e *ownedEnv, who hook.UserAPIKeyAuth, extra string) error {
		return e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages",
			Body: []byte(messages + extra + "}"), Header: http.Header{}, Auth: who}, httptest.NewRecorder())
	}
	e, _ := newItemsEnv(t)
	w, err := e.as(aliceKey, itemsRequest)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := decode(t, w.Body.Bytes())["id"].(string)
	before := e.sent()
	for _, extra := range []string{
		`{"input":[{"type":"item_reference","id":"msg_1"}]}`,
		`{"input":[{"id":"msg_1"}]}`,
		`{"prompt_cache_options":{"comparison_response_id":"` + id + `"}}`,
		`{"prompt_cache_options":{"comparison_response_id":"resp_up"}}`,
		`{"previous_response_id":"` + id + `"}`,
		`{"previous_response_id":"resp_up"}`,
		`{"conversation":"conv_1"}`,
	} {
		if err := ask(e, bobKey, extra); !isForbidden(err) || e.sent() != before {
			t.Errorf("another's %s: %v after %d calls", extra, err, e.sent()-before)
		}
		before = e.sent()
	}
	if err := ask(e, bobKey, `{"input":[{"type":"message","role":"assistant","id":"msg_1","content":"a"}]}`); err != nil {
		t.Fatal(err)
	}
	_, sent := e.gw.last(t)
	if item, _ := sent["input"].([]any)[0].(map[string]any); item["id"] != nil || item["content"] != "a" {
		t.Errorf("another's item with its content: sent %v", sent)
	}
	if err := ask(e, aliceKey, `{"input":[{"type":"item_reference","id":"msg_1"}],"previous_response_id":"`+id+`","prompt_cache_options":{"comparison_response_id":"`+id+`"}}`); err != nil {
		t.Fatal(err)
	}
	_, sent = e.gw.last(t)
	options, _ := sent["prompt_cache_options"].(map[string]any)
	if item, _ := sent["input"].([]any)[0].(map[string]any); item["id"] != "msg_1" || options["comparison_response_id"] != "resp_up" || sent["previous_response_id"] != "resp_up" {
		t.Errorf("one's own: sent %v", sent)
	}
	if err := ask(e, adminKey, `{"conversation":"conv_1"}`); err != nil {
		t.Fatal(err)
	}
	if _, sent = e.gw.last(t); sent["conversation"] != "conv_1" {
		t.Errorf("the admin's: sent %v", sent)
	}
}

// A cut stream is continued with the extra_body it was made with, as LiteLLM's router does it: its output
// limit is lowered as the body's own is, and its input replaces the one that says what to continue.
func TestExtraBodyOfAContinuedStream(t *testing.T) {
	t.Parallel()
	for extra, want := range map[string]map[string]any{
		`{"max_output_tokens":50,"zed":1}`: {"items": 3, "max_output_tokens": 45.0, "zed": 1.0},
		`{"input":"other"}`:                {"items": 0, "max_output_tokens": 95.0, "zed": nil},
	} {
		e := countedEnv(t)
		e.gw.reply = replies(reply(200, "text/event-stream", sseBody(slices.Concat(responsesStart, responsesText, []string{responsesServerError})...)),
			reply(200, "text/event-stream", responsesBackup))
		if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"],"max_output_tokens":100,"extra_body":`+extra+`}`); err != nil {
			t.Fatal(err)
		}
		req, body := e.gw.last(t)
		items, _ := body["input"].([]any)
		if got := map[string]any{"items": len(items), "max_output_tokens": body["max_output_tokens"], "zed": body["zed"]}; req.Deployment.ID != "gpt-b-dep" || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: continued on %s with %s", extra, req.Deployment.ID, req.Body)
		}
	}
}

// However a call ends, no log of it and no spend record holds a credential the client wrote in its body, in
// its extra_body or on a fallback, or the administrator on a fallback of the config.
func TestOwnCredentialsAreInNoLog(t *testing.T) {
	t.Parallel()
	const credentials = `"api_key":"SECRET-key","api_base":"https://user:SECRET-password@own.test/SECRET-path?sig=SECRET-query",` +
		`"base_url":"https://user:SECRET-password@own.test/v1","aws_access_key_id":"SECRET-id","aws_secret_access_key":"SECRET-aws",` +
		`"aws_session_token":"SECRET-session","aws_bearer_token_bedrock":"SECRET-bearer","azure_ad_token":"SECRET-ad","client_secret":"SECRET-client",` +
		`"azure_password":"SECRET-pass","vertex_credentials":{"private_key":"SECRET-vertex"},"zen_api_key":"SECRET-zen","organization":"SECRET-org",` +
		`"headers":{"Authorization":"Bearer SECRET-header"},"extra_headers":{"x-own":"SECRET-extra"},` +
		`"litellm_params":{"api_key":"SECRET-params"},"optional_params":{"api_key":"SECRET-optional"},"proxy_server_request":{"body":{"api_key":"SECRET-request"}}`
	inputs := map[hook.CallType]string{
		hook.CallTypeResponses:         `"input":"x"`,
		hook.CallTypeAnthropicMessages: `"max_tokens":5,"messages":[{"role":"user","content":"x"}]`,
		hook.CallTypeCompletion:        `"messages":[{"role":"user","content":"x"}]`,
	}
	bodies := map[string]string{
		"body":              credentials,
		"extra_body":        `"extra_body":{` + credentials + `}`,
		"fallbacks":         `"fallbacks":[{"model":"%",` + credentials + `}]`,
		"extra_body of one": `"fallbacks":[{"model":"%","extra_body":{` + credentials + `}}]`,
		"by group":          `"fallbacks":[{"%":[{"model":"%",` + credentials + `}]}]`,
		"override":          `"router_settings_override":{"fallbacks":[{"%":[{"model":"%",` + credentials + `}]}]}`,
		"config":            `"temperature":1`,
	}
	blocks := &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: "blocked"}
	}}
	failed := reply(500, "application/json", `{"error":{"message":"boom"}}`)
	answered := reply(200, "application/json", `{"id":"r","output":[],"content":[],"choices":[],"usage":{"input_tokens":1,"output_tokens":1,"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	for outcome, tc := range map[string]struct {
		reply func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		more  string
		gs    []guardrail.Guardrail
	}{
		"answered":      {reply: answered},
		"fallen back":   {reply: replies(failed, answered)},
		"failed":        {reply: failed},
		"failed stream": {reply: failed, more: `,"stream":true`},
		"unreachable": {reply: func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			return nil, errors.New("connection refused")
		}},
		"blocked":        {reply: answered, gs: []guardrail.Guardrail{blocks}},
		"wrong type":     {reply: answered, more: `,"timeout":"SECRET-timeout","num_retries":"SECRET-retries"`},
		"no such model":  {reply: answered, more: `,"model":"nope"`},
		"wrong fallback": {reply: failed, more: `,"context_window_fallbacks":[7]`},
	} {
		for ct, input := range inputs {
			for _, model := range []string{"gpt", "bedrock"} {
				for at, body := range bodies {
					settings := router.DefaultSettings()
					settings.NumRetries, settings.DisableCooldowns = 0, true
					if at == "config" {
						hop := map[string]any{}
						if err := json.Unmarshal([]byte(`{"model":"`+model+`",`+credentials+`}`), &hop); err != nil {
							t.Fatal(err)
						}
						var err error
						if settings.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{model: []any{hop}}}); err != nil {
							t.Fatal(err)
						}
					}
					ds := []llm.Deployment{
						{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIKey: "dep"},
						{ModelName: "bedrock", ID: "bedrock-dep", Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0", APIKey: "dep"},
					}
					r, err := router.New(ds, settings, noWait)
					if err != nil {
						t.Fatal(err)
					}
					q := &batches{}
					tracker := spend.NewTracker(spend.NewMemory(), spend.WithQueue(q), spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
					e := newEnv(t)
					e.gw.reply = tc.reply
					e.svc = proxy.New(llm.NewDeployments(ds), e.gw, tc.gs, e.cbs, proxy.WithRouter(r), proxy.WithSpend(tracker, spend.DefaultHeaders()))
					name := strings.Join([]string{outcome, string(ct), model, at}, ", ")
					_ = e.svc.Create(t.Context(), proxy.CallInput{CallType: ct, Header: costHeader(),
						Body: []byte(`{"model":"` + model + `",` + input + `,` + strings.ReplaceAll(body, "%", model) + tc.more + `}`)}, httptest.NewRecorder())
					if err := tracker.Close(t.Context()); err != nil {
						t.Fatal(err)
					}
					e.flush(t)
					events := slices.Concat(e.rec.successes, e.rec.failures)
					if len(events) == 0 {
						t.Errorf("%s: not logged", name)
					}
					for _, ev := range events {
						if b, err := json.Marshal(ev.Payload); err != nil || strings.Contains(string(b), "SECRET") {
							t.Errorf("%s: logged %s %v", name, b, err)
						}
					}
					if b, err := json.Marshal(q.published); err != nil || strings.Contains(string(b), "SECRET") {
						t.Errorf("%s: published %s %v", name, b, err)
					}
				}
			}
		}
	}
}
