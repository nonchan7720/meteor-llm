package proxy_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// gateway is a fake provider.
type gateway struct {
	mu    sync.Mutex
	reqs  []llm.UpstreamRequest
	reply func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error)
}

func (g *gateway) Send(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	g.mu.Lock()
	g.reqs = append(g.reqs, req)
	g.mu.Unlock()
	return g.reply(ctx, req)
}

func (g *gateway) last(t *testing.T) (llm.UpstreamRequest, map[string]any) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.reqs) == 0 {
		t.Fatal("no upstream request")
	}
	r := g.reqs[len(g.reqs)-1]
	var body map[string]any
	if r.Body != nil {
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatal(err)
		}
	}
	return r, body
}

func reply(status int, contentType, body string) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	return func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{
			StatusCode: status,
			Header:     http.Header{"Content-Type": {contentType}, "X-Request-Id": {"up-1"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	}
}

// apart is the event stream events read one event at a time, as they come when each is sent alone.
func apart(events string) io.Reader {
	var rs []io.Reader
	for ev := range strings.SplitAfterSeq(events, "\n\n") {
		rs = append(rs, strings.NewReader(ev))
	}
	return io.MultiReader(rs...)
}

// replyApart answers with the event stream events, each event sent alone.
func replyApart(events string) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	return func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(apart(events)),
		}, nil
	}
}

// guard is a fake guardrail.
type guard struct {
	base  guardrail.Base
	apply func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error)
}

func (g *guard) Base() *guardrail.Base { return &g.base }

func (g *guard) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, it guardrail.InputType) (guardrail.Inputs, error) {
	return g.apply(in, it)
}

func upper(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
	out := in
	out.Texts = nil
	for _, t := range in.Texts {
		out.Texts = append(out.Texts, strings.ToUpper(t))
	}
	return out, nil
}

// recorder records log events and implements the proxy hooks.
type recorder struct {
	mu        sync.Mutex
	successes []*callback.LogEvent
	failures  []*callback.LogEvent
	failWith  *hook.HTTPError
	headers   map[string]string
	// failed are the errors the failure hook saw.
	failed []error
}

func (r *recorder) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.successes = append(r.successes, ev)
	return nil
}

func (r *recorder) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, ev)
	return nil
}

func (r *recorder) PostCallFailure(_ context.Context, _ *hook.Request, err error) *hook.HTTPError {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = append(r.failed, err)
	return r.failWith
}

func (r *recorder) ResponseHeaders(context.Context, *hook.Request, map[string]any) map[string]string {
	return r.headers
}

var deployments = llm.NewDeployments([]llm.Deployment{
	{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
	{ModelName: "gpt-b", ID: "gpt-b-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini"},
	{ModelName: "gpt", ID: "gpt-dep-2", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-2"},
	{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x"},
	{ModelName: "bedrock-claude", ID: "bedrock-dep", Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0"},
	{ModelName: "bedrock-nova", ID: "nova-dep", Provider: llm.ProviderBedrock, UpstreamModel: "amazon.nova-pro-v1:0"},
	{ModelName: "bedrock-titan", ID: "titan-dep", Provider: llm.ProviderBedrock, UpstreamModel: "amazon.titan-text-express-v1"},
	{ModelName: "bedrock-claude-invoke", ID: "invoke-dep", Provider: llm.ProviderBedrock, UpstreamModel: "invoke/anthropic.claude-3-haiku-20240307-v1:0"},
})

type env struct {
	svc *proxy.Proxy
	gw  *gateway
	rec *recorder
	cbs *callback.Manager
}

func newEnv(t *testing.T, gs ...guardrail.Guardrail) *env {
	t.Helper()
	return newEnvOf(t, deployments, gs...)
}

// newEnvOf is newEnv with other deployments.
func newEnvOf(t *testing.T, deployments *llm.Deployments, gs ...guardrail.Guardrail) *env {
	t.Helper()
	rec := &recorder{}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	cbs.Add(rec, callback.EventBoth)
	gw := &gateway{reply: reply(200, "application/json", `{}`)}
	// the router picks a group's first deployment (a random 0 always does), and retries at once
	r, err := router.New(deployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	return &env{svc: proxy.New(deployments, gw, gs, cbs, proxy.WithRouter(r)), gw: gw, rec: rec, cbs: cbs}
}

// noWait makes a router retry at once: a test waits for no backoff.
var noWait = router.WithClock(time.Now, func(context.Context, time.Duration) error { return nil })

// flush waits for the callbacks and puts the events in the order their calls ended: the callbacks
// of two calls run at once, so the events are recorded in any order.
func (e *env) flush(t *testing.T) {
	t.Helper()
	if err := e.cbs.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	for _, events := range [][]*callback.LogEvent{e.rec.successes, e.rec.failures} {
		slices.SortStableFunc(events, func(a, b *callback.LogEvent) int {
			return cmp.Compare(a.Payload.EndTime, b.Payload.EndTime)
		})
	}
}

func (e *env) create(t *testing.T, ct hook.CallType, body string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	w := httptest.NewRecorder()
	err := e.svc.Create(context.Background(), proxy.CallInput{
		CallType: ct, Route: "/route", Body: []byte(body),
		Header: http.Header{"Anthropic-Beta": {"b1"}, "Authorization": {"Bearer client-key"}},
		Auth:   hook.UserAPIKeyAuth{APIKeyHash: "h"},
	}, w)
	return w, err
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return m
}

func TestResponsesForward(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_up","object":"response","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","guardrails":["x"],"litellm_metadata":{"tags":["t"]},"temperature":0.5}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Method != "POST" || req.Path != "/responses" || req.Deployment.ID != "gpt-dep" {
		t.Errorf("upstream %+v", req)
	}
	if body["model"] != "gpt-4o" || body["input"] != "hi" || body["temperature"] != 0.5 || body["guardrails"] != nil || body["litellm_metadata"] != nil {
		t.Errorf("upstream body %v", body)
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("Anthropic-Beta") != "" {
		t.Errorf("client headers forwarded: %v", req.Header)
	}
	resp := decode(t, w.Body.Bytes())
	if w.Code != 200 || resp["id"] != llm.EncodeResponseID("openai", "gpt-dep", "resp_up") {
		t.Errorf("%d %v", w.Code, resp)
	}
	if w.Header().Get("Content-Type") != "application/json" || w.Header().Get("x-litellm-call-id") == "" ||
		w.Header().Get("x-litellm-model-id") != "gpt-dep" || w.Header().Get("llm_provider-x-request-id") != "up-1" {
		t.Errorf("headers %v", w.Header())
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("successes %d", len(e.rec.successes))
	}
	p := e.rec.successes[0].Payload
	if p.TotalTokens != 5 || p.Model != "openai/gpt-4o" || p.ModelGroup != "gpt" || p.CustomLLMProvider != "openai" || len(p.RequestTags) != 1 || p.ModelID != "gpt-dep" {
		t.Errorf("payload %+v", p)
	}
}

// TestProviderCredentialHeaders: a provider's cookies and credentials reach neither the client nor the
// logs, of an answer, a stream or an error.
func TestProviderCredentialHeaders(t *testing.T) {
	t.Parallel()
	secrets := []string{"Set-Cookie", "Set-Cookie2", "Cookie", "Authorization", "Proxy-Authorization", "Www-Authenticate",
		"Proxy-Authenticate", "X-Auth-Token", "X-Api-Key", "X-Amz-Security-Token", "X-Client-Secret"}
	tallies := map[string]string{"X-Ratelimit-Remaining-Tokens": "9", "X-Amzn-Bedrock-Input-Token-Count": "12",
		"X-Amzn-Bedrock-Output-Token-Count": "5", "X-Amzn-Bedrock-Cache-Read-Input-Token-Count": "0", "X-Token-Usage": "17.5"}
	const input = `{"model":"gpt","input":"hi"`
	for name, tt := range map[string]struct {
		status            int
		contentType, body string
		request           string
	}{
		"answer": {200, "application/json", `{"id":"resp_up","object":"response","output":[]}`, input + `}`},
		"stream": {200, "text/event-stream", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_up\"}}\n\n", input + `,"stream":true}`},
		"error":  {400, "application/json", `{"error":{"message":"no"}}`, input + `}`},
	} {
		e := newEnv(t)
		answer := reply(tt.status, tt.contentType, tt.body)
		e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			resp, err := answer(ctx, req)
			for _, k := range secrets {
				resp.Header.Set(k, "sekret")
			}
			// a name that says a number, whose value is none
			resp.Header.Set("X-Token-Limit", "sekret")
			resp.Header.Set("X-Auth-Request-Id", "sekret")
			for k, v := range tallies {
				resp.Header.Set(k, v)
			}
			return resp, err
		}
		w, err := e.create(t, hook.CallTypeResponses, tt.request)
		h := w.Header().Clone()
		if svc, ok := errors.AsType[*hook.ServiceError](err); ok {
			maps.Copy(h, svc.Header)
		}
		if h.Get("llm_provider-x-request-id") != "up-1" {
			t.Errorf("%s: the provider's request id is missing: %v", name, h)
		}
		for k, v := range tallies {
			if got := h.Get("llm_provider-" + k); got != v {
				t.Errorf("%s: %s is %q, want %q", name, k, got, v)
			}
		}
		e.flush(t)
		logs := e.rec.successes
		if err != nil {
			logs = e.rec.failures
		}
		if len(logs) != 1 {
			t.Fatalf("%s: %d logs", name, len(logs))
		}
		logged, err := json.Marshal(logs[0].Payload)
		if err != nil {
			t.Fatal(err)
		}
		for what, got := range map[string]string{"the client's headers": fmt.Sprint(h), "the log": string(logged)} {
			if strings.Contains(got, "sekret") {
				t.Errorf("%s: a credential is in %s: %s", name, what, got)
			}
		}
	}
}

// TestAnswerBrokenOff: a failure reading an answer that is not a stream is the attempt's, as LiteLLM
// reads it: it is retried, answered with the timeout of the attempt and without the router's headers,
// and of the class LiteLLM's handler of the API gives a broken connection.
func TestAnswerBrokenOff(t *testing.T) {
	t.Parallel()
	dep := func(name string, p llm.Provider, model string) llm.Deployment {
		return llm.Deployment{ModelName: name, ID: name, Provider: p, UpstreamModel: model, Timeout: 30 * time.Second}
	}
	deployments := llm.NewDeployments([]llm.Deployment{
		dep("openai", llm.ProviderOpenAI, "gpt-4o"), dep("azure", llm.ProviderAzure, "gpt"), dep("anthropic", llm.ProviderAnthropic, "claude"),
		dep("invoke", llm.ProviderBedrock, "anthropic.claude-3-haiku-20240307-v1:0"), dep("converse", llm.ProviderBedrock, "amazon.nova-pro-v1:0"),
	})
	for _, tt := range []struct {
		model  string
		ct     hook.CallType
		err    error
		status int
		class  string
		by     string
	}{
		{"openai", hook.CallTypeResponses, incomplete, 500, "InternalServerError", "openai"},
		{"openai", hook.CallTypeCompletion, incomplete, 500, "InternalServerError", "openai"},
		{"openai", hook.CallTypeGetResponses, incomplete, 500, "InternalServerError", "openai"},
		{"openai", hook.CallTypeResponses, timedOut, 408, "", "openai"},
		{"azure", hook.CallTypeResponses, incomplete, 500, "APIError", "azure"},
		{"azure", hook.CallTypeAnthropicMessages, incomplete, 500, "APIConnectionError", "azure"},
		{"anthropic", hook.CallTypeAnthropicMessages, incomplete, 500, "InternalServerError", "anthropic"},
		{"invoke", hook.CallTypeAnthropicMessages, incomplete, 503, "ServiceUnavailableError", "bedrock"},
		{"converse", hook.CallTypeAnthropicMessages, incomplete, 500, "APIConnectionError", "bedrock"},
		{"converse", hook.CallTypeResponses, timedOut, 408, "", "litellm-httpx-handler"},
	} {
		name := fmt.Sprintf("%s %s %v", tt.model, tt.ct, tt.err)
		e := newEnvOf(t, deployments)
		e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			return &llm.UpstreamResponse{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(io.MultiReader(strings.NewReader(`{"id":`), failReader{tt.err}))}, nil
		}
		w := httptest.NewRecorder()
		var err error
		switch tt.ct {
		case hook.CallTypeGetResponses:
			err = e.svc.ResponsesOp(t.Context(), proxy.OpInput{CallType: tt.ct, Method: http.MethodGet, ResponseID: llm.EncodeResponseID("openai", tt.model, "resp_up")}, w)
		default:
			w, err = e.create(t, tt.ct, `{"model":"`+tt.model+`","max_tokens":9,"num_retries":2,"messages":[{"role":"user","content":"hi"}],"input":"hi"}`)
		}
		svc, ok := errors.AsType[*hook.ServiceError](err)
		if !ok || svc.StatusCode != tt.status || svc.Class != tt.class || svc.Service != tt.by {
			t.Errorf("%s: %#v", name, err)
		}
		if tt.ct != hook.CallTypeGetResponses && len(e.gw.reqs) != 3 {
			t.Errorf("%s: %d calls upstream, want 3", name, len(e.gw.reqs))
		}
		h := w.Header()
		if h.Get("x-litellm-timeout") != "30.0" || h.Get("x-litellm-attempted-retries") != "" {
			t.Errorf("%s: headers %v", name, h)
		}
	}
}

// TestFailureLogURL: the log of a call names the URL called, also when the answer fails while it is read
// or none comes, and never a credential of it; a timeout of LiteLLM's Converse handler is its HTTP
// client's.
func TestFailureLogURL(t *testing.T) {
	t.Parallel()
	const base = "https://user:pass@b.example"
	deployments := llm.NewDeployments([]llm.Deployment{
		{ModelName: "claude", ID: "claude", Provider: llm.ProviderAnthropic, UpstreamModel: "claude", APIBase: base + "?sig=abc"},
		{ModelName: "invoke", ID: "invoke", Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0", APIBase: base},
		{ModelName: "nova", ID: "nova", Provider: llm.ProviderBedrock, UpstreamModel: "amazon.nova-pro-v1:0", APIBase: base + "/openai/v1"},
	})
	for _, tt := range []struct {
		name, model string
		ct          hook.CallType
		url         string
		read        error
		send        error
		want, by    string
	}{
		{"read", "nova", hook.CallTypeCompletion, base + "/model/m/converse", incomplete, nil, "https://b.example/model/m/converse", "bedrock"},
		{"late", "nova", hook.CallTypeCompletion, base + "/model/m/converse", timedOut, nil, "https://b.example/model/m/converse", "litellm-httpx-handler"},
		{"late", "nova", hook.CallTypeAnthropicMessages, base + "/model/m/converse", timedOut, nil, "https://b.example/model/m/converse", "litellm-httpx-handler"},
		{"late", "invoke", hook.CallTypeAnthropicMessages, base + "/model/m/invoke", timedOut, nil, "https://b.example/model/m/invoke", "bedrock"},
		{"unanswered", "invoke", hook.CallTypeAnthropicMessages, "", nil, &llm.SendError{URL: base + "/model/m/invoke", Err: incomplete}, "https://b.example/model/m/invoke", "bedrock"},
		{"no URL", "claude", hook.CallTypeAnthropicMessages, "", nil, incomplete, "https://b.example?sig=*****", "anthropic"},
	} {
		e := newEnvOf(t, deployments)
		e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			if tt.send != nil {
				return nil, tt.send
			}
			return &llm.UpstreamResponse{StatusCode: http.StatusOK, URL: tt.url, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(failReader{tt.read})}, nil
		}
		if _, err := e.create(t, tt.ct, `{"model":"`+tt.model+`","max_tokens":9,"num_retries":0,"messages":[{"role":"user","content":"hi"}]}`); err == nil {
			t.Fatalf("%s %s: no failure", tt.model, tt.name)
		}
		e.flush(t)
		if len(e.rec.failures) != 1 {
			t.Fatalf("%s %s: %d failures logged", tt.model, tt.name, len(e.rec.failures))
		}
		p := e.rec.failures[0].Payload
		if p.APIBase != tt.want || *p.ErrorInformation.LLMProvider != tt.by {
			t.Errorf("%s %s: logged %s of %s, want %s of %s", tt.model, tt.name, p.APIBase, *p.ErrorInformation.LLMProvider, tt.want, tt.by)
		}
	}
}

func TestPreCallGuardrailMasks(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "mask", Mode: guardrail.Mode{guardrail.PreCall}, DefaultOn: true}, apply: upper}
	e := newEnv(t, g)
	if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":10,"messages":[{"role":"user","content":"secret"}]}`); err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/v1/messages" || req.Header.Get("Anthropic-Beta") != "b1" {
		t.Errorf("upstream %+v", req)
	}
	if got := body["messages"].([]any)[0].(map[string]any)["content"]; got != "SECRET" {
		t.Errorf("content %v", got)
	}
	if body["max_tokens"] != float64(10) {
		t.Errorf("max_tokens %v", body["max_tokens"])
	}
}

func TestGuardrailNotRequested(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "mask", Mode: guardrail.Mode{guardrail.PreCall}}, apply: upper}
	e := newEnv(t, g)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"secret"}`); err != nil {
		t.Fatal(err)
	}
	if _, body := e.gw.last(t); body["input"] != "secret" {
		t.Errorf("not requested guardrail ran: %v", body["input"])
	}
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"secret","guardrails":["mask"]}`); err != nil {
		t.Fatal(err)
	}
	if _, body := e.gw.last(t); body["input"] != "SECRET" {
		t.Errorf("requested guardrail did not run: %v", body["input"])
	}
}

func TestPreCallBlock(t *testing.T) {
	t.Parallel()
	block := &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "Violated guardrail policy"}}
	g := &guard{base: guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, block
	}}
	e := newEnv(t, g)
	e.rec.headers = map[string]string{"x-hook": "1"}
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"bad"}`)
	if !errors.Is(err, block) {
		t.Fatalf("err = %v", err)
	}
	if len(e.gw.reqs) != 0 {
		t.Error("blocked request went upstream")
	}
	if w.Header().Get("x-hook") != "1" || w.Body.Len() != 0 {
		t.Errorf("headers %v body %q", w.Header(), w.Body.String())
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.StatusFields.GuardrailStatus != hook.GuardrailIntervened {
		t.Errorf("failures %+v", e.rec.failures)
	}
}

func TestFailureHookReplacesError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.rec.failWith = &hook.HTTPError{StatusCode: 418, Detail: "teapot"}
	e.gw.reply = reply(500, "application/json", `{"error":{"message":"down"}}`)
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`)
	if !errors.Is(err, e.rec.failWith) {
		t.Errorf("err = %v", err)
	}
}

func TestModifyResponseBlock(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "I can't help with that", Model: "claude"}
	}}
	e := newEnv(t, g)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","messages":[{"role":"user","content":"bad"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	resp := decode(t, w.Body.Bytes())
	if w.Code != 200 || resp["content"].([]any)[0].(map[string]any)["text"] != "I can't help with that" {
		t.Errorf("%d %v", w.Code, resp)
	}
	w, err = e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"messages":[{"role":"user","content":"bad"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(w.Body.String(), "event: message_stop") ||
		!strings.Contains(w.Body.String(), "I can't help with that") {
		t.Errorf("stream %v %s", w.Header(), w.Body.String())
	}
	if len(e.gw.reqs) != 0 {
		t.Error("blocked request went upstream")
	}
	// the failure hooks see the block, as LiteLLM's post_call_failure_hook does; the reply stays a
	// 200 whatever they return, and is logged with the guardrail that intervened
	e.flush(t)
	if len(e.rec.failed) != 2 {
		t.Errorf("failure hooks ran %d times", len(e.rec.failed))
	} else if _, ok := errors.AsType[*hook.ModifyResponseError](e.rec.failed[0]); !ok {
		t.Errorf("failure hook saw %v", e.rec.failed[0])
	}
	if len(e.rec.successes) != 2 || len(e.rec.failures) != 0 {
		t.Errorf("logged %d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
	}

	e = newEnv(t, g)
	e.rec.failWith = &hook.HTTPError{StatusCode: http.StatusForbidden, Detail: "no"}
	if w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","messages":[{"role":"user","content":"bad"}]}`); err != nil || w.Code != 200 {
		t.Errorf("a failure hook changed the block's reply: %v %d", err, w.Code)
	}
}

// TestBlockReplyHeaders: LiteLLM's proxy answers a block with a reply it makes itself, which names
// neither the deployment nor what the call cost: only a Messages one has the call's id. A streamed one
// asks not to be buffered, except on Chat Completions.
func TestBlockReplyHeaders(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "no", Model: "gpt"}
	}}
	for _, tt := range []struct {
		ct         hook.CallType
		body       string
		id, cached bool
	}{
		{hook.CallTypeAnthropicMessages, `{"model":"claude","messages":[{"role":"user","content":"bad"}]`, true, true},
		{hook.CallTypeResponses, `{"model":"gpt","input":"bad"`, false, true},
		{hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"bad"}]`, false, false},
	} {
		for _, stream := range []bool{false, true} {
			body := tt.body + "}"
			if stream {
				body = tt.body + `,"stream":true}`
			}
			w, err := newEnv(t, g).create(t, tt.ct, body)
			if err != nil {
				t.Fatal(err)
			}
			for k := range w.Header() {
				if strings.HasPrefix(k, "X-Litellm-") && (k != "X-Litellm-Call-Id" || !tt.id) {
					t.Errorf("%s, stream %v: %s is sent", tt.ct, stream, k)
				}
			}
			if tt.id != (w.Header().Get("x-litellm-call-id") != "") {
				t.Errorf("%s, stream %v: call id %q", tt.ct, stream, w.Header().Get("x-litellm-call-id"))
			}
			if got := w.Header().Get("Cache-Control") == "no-cache" && w.Header().Get("X-Accel-Buffering") == "no"; got != (stream && tt.cached) {
				t.Errorf("%s, stream %v: buffering headers %v", tt.ct, stream, w.Header())
			}
		}
	}
}

func TestPostCallMasksResponse(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "m", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}, apply: upper}
	e := newEnv(t, g)
	e.gw.reply = reply(200, "application/json", `{"id":"msg_1","type":"message","content":[{"type":"text","text":"secret"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, body := e.gw.last(t); body["messages"].([]any)[0].(map[string]any)["content"] != "hi" {
		t.Error("a post_call guardrail changed the request")
	}
	resp := decode(t, w.Body.Bytes())
	if resp["content"].([]any)[0].(map[string]any)["text"] != "SECRET" || resp["id"] != "msg_1" {
		t.Errorf("response %v", resp)
	}
}

func TestUpstreamErrorPassesThrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(429, "application/json", `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	_, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","messages":[]}`)
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || svc.StatusCode != 429 || svc.Message != "slow down" || string(svc.Body) != `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}` {
		t.Fatalf("err = %#v", err)
	}
	// the attempts of a Messages call log their first failure before a stream
	e.flush(t)
	if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.ErrorInformation.ErrorCode != "429" || len(e.gw.reqs) != 3 {
		t.Errorf("%d failures of %d attempts: %+v", len(e.rec.failures), len(e.gw.reqs), e.rec.failures)
	}
}

func TestUpstreamUnreachable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return nil, context.DeadlineExceeded
	}
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`)
	if svc, ok := errors.AsType[*hook.ServiceError](err); !ok || svc.StatusCode != 408 {
		t.Errorf("timeout: %v", err)
	}
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return nil, errors.New("connection refused")
	}
	_, err = e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`)
	if svc, ok := errors.AsType[*hook.ServiceError](err); !ok || svc.StatusCode != 500 || svc.Body != nil {
		t.Errorf("unreachable: %v", err)
	}
}

func TestBadRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		ct       hook.CallType
		body     string
		contains string
	}{
		{hook.CallTypeResponses, `{`, "invalid JSON"},
		{hook.CallTypeResponses, `[]`, "invalid JSON"},
		{hook.CallTypeResponses, `{"input":"x"}`, "model"},
		{hook.CallTypeResponses, `{"model":"nope"}`, "Invalid model name passed in model=nope"},
	}
	for _, tt := range tests {
		_, err := e.create(t, tt.ct, tt.body)
		httpErr, ok := errors.AsType[*hook.HTTPError](err)
		if !ok || httpErr.StatusCode != 400 || !strings.Contains(err.Error(), tt.contains) {
			t.Errorf("%s: %v", tt.body, err)
		}
	}
}

// A call refused before the proxy found its model is logged as LiteLLM logs it: a model it does not
// know as ProxyModelNotFoundError, with no model group or parameters; a body it cannot read as
// ProxyException, without the requester's details.
func TestBadRequestsLogged(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		ct                hook.CallType
		body, class       string
		noModel, unreadOK bool
	}{
		{hook.CallTypeAnthropicMessages, `{"model":"nope","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, "ProxyModelNotFoundError", true, false},
		{hook.CallTypeResponses, `{"model":`, "ProxyException", false, true},
	} {
		e := newEnv(t)
		err := e.svc.Create(context.Background(), proxy.CallInput{
			CallType: tt.ct, Route: "/route", Body: []byte(tt.body), RequesterIP: "10.0.0.1",
			Header: http.Header{"User-Agent": {"ua/1"}}, Auth: hook.UserAPIKeyAuth{APIKeyHash: "h"},
		}, httptest.NewRecorder())
		if err == nil {
			t.Fatalf("%s: no error", tt.body)
		}
		e.flush(t)
		if len(e.rec.failures) != 1 {
			t.Fatalf("%s: %d failures logged", tt.body, len(e.rec.failures))
		}
		p := e.rec.failures[0].Payload
		if p.ErrorInformation.ErrorClass != tt.class {
			t.Errorf("%s: logged as %s", tt.body, p.ErrorInformation.ErrorClass)
		}
		if tt.noModel && (p.ModelGroup != "" || len(p.ModelParameters) != 0 || p.Model != "nope") {
			t.Errorf("%s: model %q, group %q, parameters %v", tt.body, p.Model, p.ModelGroup, p.ModelParameters)
		}
		if read := p.RequesterIPAddress == "10.0.0.1" && p.UserAgent == "ua/1"; read == tt.unreadOK ||
			(tt.unreadOK && (p.RequesterIPAddress != "" || p.UserAgent != "")) {
			t.Errorf("%s: requester %q, %q", tt.body, p.RequesterIPAddress, p.UserAgent)
		}
	}
}

func sseBody(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		var m map[string]any
		_ = json.Unmarshal([]byte(e), &m)
		b.WriteString("event: " + m["type"].(string) + "\ndata: " + e + "\n\n")
	}
	return b.String()
}

var anthropicStream = sseBody(
	`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"secret"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":6}}`,
	`{"type":"message_stop"}`,
)

func TestStreamPassthrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "text/event-stream", anthropicStream)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"messages":[]}`)
	if err != nil {
		t.Fatal(err)
	}
	if w.Body.String() != anthropicStream || w.Header().Get("Content-Type") != "text/event-stream" || !w.Flushed {
		t.Errorf("stream %v %q", w.Header(), w.Body.String())
	}
	e.flush(t)
	p := e.rec.successes[0].Payload
	if !p.Stream || p.PromptTokens != 4 || p.CompletionTokens != 6 || p.CompletionStartTime == 0 {
		t.Errorf("payload %+v", p)
	}
}

func TestResponsesStreamRewritesID(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "text/event-stream", sseBody(
		`{"type":"response.created","response":{"id":"resp_up","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","item_id":"msg_1","delta":"hi"}`,
		`{"type":"response.completed","response":{"id":"resp_up","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	))
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","stream":true,"input":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	encoded := llm.EncodeResponseID("openai", "gpt-dep", "resp_up")
	if strings.Contains(w.Body.String(), `"resp_up"`) || strings.Count(w.Body.String(), encoded) != 2 {
		t.Errorf("stream %s", w.Body.String())
	}
	e.flush(t)
	if p := e.rec.successes[0].Payload; p.TotalTokens != 2 || p.Response.(map[string]any)["id"] != encoded {
		t.Errorf("payload %+v", p)
	}
}

func TestStreamPostCallBlock(t *testing.T) {
	t.Parallel()
	var seen []string
	g := &guard{base: guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}, apply: func(in guardrail.Inputs, it guardrail.InputType) (guardrail.Inputs, error) {
		seen = append(seen, in.Texts...)
		return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: "blocked"}
	}}
	e := newEnv(t, g)
	e.gw.reply = reply(200, "text/event-stream", anthropicStream)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"messages":[]}`)
	if _, ok := errors.AsType[*hook.HTTPError](err); !ok {
		t.Fatalf("err = %v", err)
	}
	if w.Body.Len() != 0 || len(seen) != 1 || seen[0] != "secret" {
		t.Errorf("body %q seen %v", w.Body.String(), seen)
	}

	g.apply = func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "redacted reply", Model: "claude"}
	}
	w, err = e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"messages":[]}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), "secret") || !strings.Contains(w.Body.String(), "redacted reply") || !strings.Contains(w.Body.String(), `"output_tokens":6`) {
		t.Errorf("block stream %s", w.Body.String())
	}

	// a clean verdict releases the stream as it came; masks are dropped on streams (block only)
	g.apply = upper
	w, err = e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"messages":[]}`)
	if err != nil || w.Body.String() != anthropicStream {
		t.Errorf("released stream %v %q", err, w.Body.String())
	}
}

func TestDuringCallBlockCancelsUpstream(t *testing.T) {
	t.Parallel()
	block := &hook.HTTPError{StatusCode: 400, Detail: "no"}
	g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}}, apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, block
	}}
	e := newEnv(t, g)
	canceled := make(chan struct{})
	e.gw.reply = func(ctx context.Context, _ llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		select {
		case <-ctx.Done():
			close(canceled)
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, errors.New("not canceled")
		}
	}
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`)
	if !errors.Is(err, block) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-canceled:
	default:
		t.Error("upstream call not canceled")
	}

	g.apply = upper
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1"}`)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`); err != nil {
		t.Fatal(err)
	}
	if _, body := e.gw.last(t); body["input"] != "x" {
		t.Errorf("a during_call guardrail changed what was sent: %v", body["input"])
	}
}

// A Responses stream cut off before response.completed is still checked by the post_call
// guardrails: what it streamed is never released unchecked.
func TestStreamPostCallChecksAStreamWithoutTheFinalEvent(t *testing.T) {
	t.Parallel()
	var seen []string
	g := &guard{base: guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
		seen = append(seen, in.Texts...)
		return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: "blocked"}
	}}
	e := newEnv(t, g)
	e.gw.reply = reply(200, "text/event-stream", "event: response.created\n"+
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}`+"\n\n"+
		"event: response.output_text.delta\n"+
		`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"secret"}`+"\n\n")
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","stream":true,"input":"x"}`)
	if _, ok := errors.AsType[*hook.HTTPError](err); !ok {
		t.Fatalf("err = %v, body %q", err, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "secret") || len(seen) != 1 || seen[0] != "secret" {
		t.Errorf("body %q seen %v", w.Body.String(), seen)
	}
}

// A during_call passthrough guardrail is answered with the block reply, as a pre_call one is.
func TestDuringCallPassthroughBlockReplies(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}}, apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
		return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "I can't help with that"}
	}}
	e := newEnv(t, g)
	e.gw.reply = func(ctx context.Context, _ llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for _, tc := range []struct {
		ct   hook.CallType
		body string
	}{
		{hook.CallTypeResponses, `{"model":"gpt","input":"bad"}`},
		{hook.CallTypeAnthropicMessages, `{"model":"claude","messages":[{"role":"user","content":"bad"}]}`},
		{hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"messages":[{"role":"user","content":"bad"}]}`},
	} {
		w, err := e.create(t, tc.ct, tc.body)
		if err != nil {
			t.Fatalf("%s: err = %v", tc.body, err)
		}
		if w.Code != 200 || !strings.Contains(w.Body.String(), "I can't help with that") {
			t.Errorf("%s: %d %s", tc.body, w.Code, w.Body.String())
		}
	}
}

// ctxBody is a response body that fails once its call's context is canceled, as an HTTP response
// body does.
type ctxBody struct {
	ctx context.Context
	r   io.Reader
}

func (b *ctxBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.r.Read(p)
}

func (b *ctxBody) Close() error { return nil }

// TestDuringCallPassKeepsStream: once the during_call guardrails let a call through, its stream is
// read to the end: the upstream call is not canceled when the guardrails are done.
func TestDuringCallPassKeepsStream(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}}, apply: upper}
	e := newEnv(t, g)
	stream := sseBody(
		`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
	)
	e.gw.reply = func(ctx context.Context, _ llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(&ctxBody{ctx: ctx, r: strings.NewReader(stream)})}, nil
	}
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","stream":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "response.completed") {
		t.Errorf("stream cut short:\n%s", w.Body.String())
	}
}

// TestPreviousResponseIDRoutes: as LiteLLM's router, a previous_response_id pins the call to the
// deployment that made the response when that deployment is in the model group asked for; another
// group's deployment is not used, and the call goes to the group asked for.
func TestPreviousResponseIDRoutes(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, dep, wantDep, wantModel string
	}{
		{"same group", "gpt-dep-2", "gpt-dep-2", "gpt-4o-2"},
		{"another group", "gpt-b-dep", "gpt-dep", "gpt-4o"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			prev := llm.EncodeResponseID("openai", tt.dep, "resp_prev")
			if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","previous_response_id":"`+prev+`"}`); err != nil {
				t.Fatal(err)
			}
			req, body := e.gw.last(t)
			if body["previous_response_id"] != "resp_prev" || req.Deployment.ID != tt.wantDep || body["model"] != tt.wantModel {
				t.Errorf("upstream %+v %v", req.Deployment, body)
			}
		})
	}
}

// TestResponsesOpFailures: a call on a stored response is not retried on the deployment its id names, and
// is, as any call of the group, when the id names a model group.
func TestResponsesOpFailures(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		id    string
		calls int
	}{{"gpt-b-dep", 1}, {"gpt-b", 3}} {
		e := newEnv(t)
		e.gw.reply = reply(500, "application/json", `{"error":{"message":"down"}}`)
		w := httptest.NewRecorder()
		err := e.svc.ResponsesOp(t.Context(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet,
			ResponseID: llm.EncodeResponseID("openai", tt.id, "resp_up")}, w)
		if svc, ok := errors.AsType[*hook.ServiceError](err); !ok || svc.StatusCode != http.StatusInternalServerError {
			t.Errorf("%s: %v", tt.id, err)
		}
		if len(e.gw.reqs) != tt.calls {
			t.Errorf("%s: %d calls upstream, want %d", tt.id, len(e.gw.reqs), tt.calls)
		}
		if h := w.Header(); h.Get("x-litellm-model-id") != "gpt-b-dep" || h.Get("x-litellm-model-name") != "openai/gpt-4o-mini" {
			t.Errorf("%s: headers %v", tt.id, h)
		}
	}
}

// TestUnknownResponseKeepsDeployment: the 404 of a stored response, whose id names a model group or a
// deployment, does not cool the deployment down, and is answered as the provider's error.
func TestUnknownResponseKeepsDeployment(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"gpt-b", "gpt-b-dep"} {
		e := newEnv(t)
		in := proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: llm.EncodeResponseID("openai", id, "resp_up")}
		e.gw.reply = reply(http.StatusNotFound, "application/json", `{"error":{"message":"no such response"}}`)
		w := httptest.NewRecorder()
		err := e.svc.ResponsesOp(t.Context(), in, w)
		if svc, ok := errors.AsType[*hook.ServiceError](err); !ok || svc.StatusCode != http.StatusNotFound || w.Header().Get("x-litellm-timeout") == "" {
			t.Fatalf("%s: the unknown response: %v, headers %v", id, err, w.Header())
		}
		e.gw.reply = reply(http.StatusOK, "application/json", `{"id":"resp_up"}`)
		if err := e.svc.ResponsesOp(t.Context(), in, httptest.NewRecorder()); err != nil {
			t.Errorf("%s: the next call: %v", id, err)
		}
	}
}

func TestResponsesOps(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := llm.EncodeResponseID("openai", "gpt-b-dep", "resp_1")
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response"}`)
	w := httptest.NewRecorder()
	err := e.svc.ResponsesOp(context.Background(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: "GET", ResponseID: id, Query: "include=x"}, w)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := e.gw.last(t)
	if req.Method != "GET" || req.Path != "/responses/resp_1" || req.Query != "include=x" || req.Deployment.ID != "gpt-b-dep" || req.Body != nil {
		t.Errorf("upstream %+v", req)
	}
	if decode(t, w.Body.Bytes())["id"] != id {
		t.Errorf("response %s", w.Body.String())
	}

	e.gw.reply = reply(200, "application/json", `{"object":"list","data":[]}`)
	w = httptest.NewRecorder()
	if err := e.svc.ResponsesOp(context.Background(), proxy.OpInput{CallType: hook.CallTypeListInputItems, Method: "GET", ResponseID: id, Suffix: "/input_items"}, w); err != nil {
		t.Fatal(err)
	}
	if req, _ := e.gw.last(t); req.Path != "/responses/resp_1/input_items" || w.Body.String() != `{"object":"list","data":[]}` {
		t.Errorf("input items %+v %s", req, w.Body.String())
	}

	// a provider id cannot name a deployment when there are several
	err = e.svc.ResponsesOp(context.Background(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: "GET", ResponseID: "resp_plain"}, httptest.NewRecorder())
	if e, ok := errors.AsType[*hook.HTTPError](err); !ok || e.StatusCode != 400 {
		t.Errorf("err = %v", err)
	}
}

func TestCountTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"input_tokens":12}`)
	w := httptest.NewRecorder()
	err := e.svc.CountTokens(context.Background(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Body: []byte(`{"model":"claude","messages":[]}`)}, w)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/v1/messages/count_tokens" || body["model"] != "claude-x" || w.Body.String() != `{"input_tokens":12}` {
		t.Errorf("%+v %v %s", req, body, w.Body.String())
	}
	// LiteLLM's proxy gives the call an id, as any other: the client's, if it sent one
	if w.Header().Get("x-litellm-call-id") == "" {
		t.Error("no call id")
	}
	w = httptest.NewRecorder()
	err = e.svc.CountTokens(context.Background(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens,
		Header: http.Header{"X-Litellm-Call-Id": {"my-call"}}, Body: []byte(`{"model":"claude","messages":[]}`)}, w)
	if id := w.Header().Get("x-litellm-call-id"); err != nil || id != "my-call" {
		t.Errorf("call id %q, %v", id, err)
	}
}

func TestModels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got := e.svc.Models()
	if len(got) != 7 || got[0] != "gpt" || got[3] != "bedrock-claude" {
		t.Errorf("models %v", got)
	}
}

// TestBedrock: Claude on Bedrock takes the Messages API as it is (the gateway sends it with
// InvokeModel); what LiteLLM sends through Converse is refused.
func TestBedrock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":3,"output_tokens":1}}`)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"bedrock-claude","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Deployment.ID != "bedrock-dep" || req.Path != "/v1/messages" || req.Header.Get("Anthropic-Beta") != "b1" || body["model"] != "anthropic.claude-3-haiku-20240307-v1:0" {
		t.Errorf("upstream %+v %v", req, body)
	}
	if got := decode(t, w.Body.Bytes()); got["id"] != "msg_1" {
		t.Errorf("response %v", got)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 || e.rec.successes[0].Payload.CustomLLMProvider != "bedrock" {
		t.Errorf("logged %+v", e.rec.successes)
	}

	n := len(e.gw.reqs)
	for _, tt := range []struct {
		ct   hook.CallType
		body string
	}{
		// LiteLLM sends these to InvokeModel in formats other than the Messages API's
		{hook.CallTypeResponses, `{"model":"bedrock-claude-invoke","input":"hi"}`},
		{hook.CallTypeAnthropicMessages, `{"model":"bedrock-titan","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		_, err := e.create(t, tt.ct, tt.body)
		if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusBadRequest || !strings.Contains(fmt.Sprint(he.Detail), "not served") {
			t.Errorf("%s %s: %v", tt.ct, tt.body, err)
		}
	}
	err = e.svc.CountTokens(context.Background(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Body: []byte(`{"model":"bedrock-claude","messages":[]}`)}, httptest.NewRecorder())
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusBadRequest {
		t.Errorf("count_tokens: %v", err)
	}
	if len(e.gw.reqs) != n {
		t.Errorf("a refused call reached the provider: %+v", e.gw.reqs[n:])
	}
}

// A call refused before it ran (its key did not authenticate) goes through the failure hooks and
// is logged as a failure, as LiteLLM's post_call_failure_hook logs it.
func TestRefusedCallsAreLogged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	refusal := &hook.ProxyError{StatusCode: http.StatusUnauthorized, Message: "Authentication Error, No api key passed in."}
	w := httptest.NewRecorder()
	err := e.svc.Refuse(t.Context(), proxy.CallInput{
		CallType: hook.CallTypeResponses, Route: "/v1/responses", Body: []byte(`{"model":"gpt","input":"hi"}`),
		Auth: hook.UserAPIKeyAuth{APIKeyHash: "wrong-key-hash"},
	}, w, refusal)
	if err != refusal {
		t.Errorf("error %v", err)
	}
	if len(e.gw.reqs) != 0 {
		t.Error("a refused call went upstream")
	}
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("%d failures logged", len(e.rec.failures))
	}
	p := e.rec.failures[0].Payload
	if p.Model != "openai/gpt-4o" || p.ModelGroup != "gpt" || p.Metadata.KeyHash != "wrong-key-hash" || p.ErrorInformation.ErrorCode != "401" {
		t.Errorf("payload %+v", p)
	}

	// a failure hook can still replace the error; a body that is not JSON is logged too
	e = newEnv(t)
	e.rec.failWith = &hook.HTTPError{StatusCode: http.StatusForbidden, Detail: "no"}
	err = e.svc.Refuse(t.Context(), proxy.CallInput{CallType: hook.CallTypeAnthropicMessages, Body: []byte(`{`)}, httptest.NewRecorder(), refusal)
	if err != e.rec.failWith {
		t.Errorf("error %v", err)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("%d failures logged", len(e.rec.failures))
	}
}

// A guardrail sees the request's attachments it cannot read, so that it can refuse them.
func TestGuardrailSeesAttachments(t *testing.T) {
	t.Parallel()
	var seen guardrail.Inputs
	g := &guard{base: guardrail.Base{Name: "a", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
		seen = in
		return in, nil
	}}
	e := newEnv(t, g)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","output":[]}`)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":[{"role":"user","content":[{"type":"input_text","text":"read"},{"type":"input_file","file_id":"file_1"}]}]}`); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen.Attachments, ",") != "input_file" || strings.Join(seen.Texts, ",") != "read" {
		t.Errorf("inputs %+v", seen)
	}
}
