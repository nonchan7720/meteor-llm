package proxy_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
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
	return newEnvWith(t, deployments, router.DefaultSettings(), gs...)
}

// newEnvWith is newEnvOf with the router's settings.
func newEnvWith(t *testing.T, deployments *llm.Deployments, settings router.Settings, gs ...guardrail.Guardrail) *env {
	t.Helper()
	rec := &recorder{}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	cbs.Add(rec, callback.EventBoth)
	gw := &gateway{reply: reply(200, "application/json", `{}`)}
	// the router picks a group's first deployment (a random 0 always does), and retries at once
	r, err := router.New(deployments.All(), settings, router.WithRandom(func() float64 { return 0 }), noWait)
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
		// check is responses_api_deployment_check: without it the call is routed as any other
		check bool
	}{
		{"same group", "gpt-dep-2", "gpt-dep-2", "gpt-4o-2", true},
		{"another group", "gpt-b-dep", "gpt-dep", "gpt-4o", true},
		{"no check", "gpt-dep-2", "gpt-dep", "gpt-4o", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := router.DefaultSettings()
			s.ResponsesAffinity = tt.check
			e := newEnvWith(t, deployments, s)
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

// TestCountTokens: the count is rebuilt for Anthropic's count_tokens API, with the token-counting
// beta and none of the client's headers, and answered with the provider's count, as LiteLLM's
// AnthropicTokenCounter does.
func TestCountTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"input_tokens":12,"context_management":{"original_input_tokens":20},"extra":1}`)
	w := httptest.NewRecorder()
	err := e.svc.CountTokens(context.Background(), proxy.CallInput{
		CallType: hook.CallTypeAnthropicCountTokens,
		Header:   http.Header{"Anthropic-Beta": {"b1"}, "Anthropic-Version": {"2023-01-01"}},
		Body: []byte(`{"model":"claude","max_tokens":5,"context_management":{"edits":[{"type":"clear_tool_uses_20250919"}]},` +
			`"messages":[{"role":"system","content":"S"},{"role":"user","content":"hi"}]}`),
	}, w)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/v1/messages/count_tokens" || body["model"] != "claude-x" || body["max_tokens"] != nil {
		t.Errorf("%+v %v", req, body)
	}
	if got := req.Header.Get("Anthropic-Beta"); got != "context-management-2025-06-27,token-counting-2024-11-01" {
		t.Errorf("anthropic-beta %q", got)
	}
	if got := req.Header.Get("Anthropic-Version"); got != "2023-06-01" {
		t.Errorf("anthropic-version %q", got)
	}
	if fmt.Sprint(body["system"]) != "[map[text:S type:text]]" || len(body["messages"].([]any)) != 1 {
		t.Errorf("system %v messages %v", body["system"], body["messages"])
	}
	if got := w.Body.String(); got != `{"input_tokens":12,"context_management":{"original_input_tokens":20},"litellm_count_source":"provider"}` {
		t.Errorf("answer %s", got)
	}
	// LiteLLM's proxy gives the call an id, as any other
	if w.Header().Get("x-litellm-call-id") == "" {
		t.Error("no call id")
	}
}

// TestCountTokensErrors: every failure is answered in the Anthropic envelope LiteLLM's count_tokens
// builds, a provider's Anthropic error body passed on as it is, with none of its headers.
func TestCountTokensErrors(t *testing.T) {
	t.Parallel()
	count := func(e *env, body string, header http.Header) (int, string) {
		err := e.svc.CountTokens(context.Background(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Header: header, Body: []byte(body)}, httptest.NewRecorder())
		se, ok := errors.AsType[*hook.ServiceError](err)
		if !ok {
			t.Fatalf("err = %v", err)
		}
		if len(se.Header) != 0 {
			t.Errorf("headers passed: %v", se.Header)
		}
		return se.StatusCode, string(se.Body)
	}
	e := newEnv(t)
	for _, body := range []string{`{"model":"claude"}`, `{"model":"claude","messages":[]}`, `{"model":"nope","messages":[]}`} {
		if status, got := count(e, body, nil); status != 400 || got != `{"error":{"message":"messages parameter is required","type":"invalid_request_error"},"type":"error"}` {
			t.Errorf("%s: %d %s", body, status, got)
		}
	}
	if len(e.gw.reqs) != 0 {
		t.Errorf("a refused count reached the provider: %+v", e.gw.reqs)
	}

	e.gw.reply = reply(429, "application/json", `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	status, got := count(e, `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`, http.Header{"X-Request-Id": {"rq-1"}})
	if status != 429 || got != `{"error":{"message":"slow down","type":"rate_limit_error"},"request_id":"rq-1","type":"error"}` {
		t.Errorf("429: %d %s", status, got)
	}

	e.gw.reply = reply(503, "text/plain", `{"message":"down"}`)
	status, got = count(e, `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`, nil)
	if status != 503 || got != `{"error":{"message":"down","type":"api_error"},"type":"error"}` {
		t.Errorf("503: %d %s", status, got)
	}

	e.gw.reply = reply(200, "application/json", `{"input_tokens":null}`)
	if status, _ = count(e, `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`, nil); status != 500 {
		t.Errorf("a reply without a count: %d", status)
	}
}

// TestCountTokensOfAnUnknownModel: a model without a deployment gets the proxy's own estimate, once the body is
// checked, and is refused as before when LiteLLM counts it with another tokenizer.
func TestCountTokensOfAnUnknownModel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	svc := proxy.New(deployments, e.gw, nil, e.cbs, proxy.WithTokenCounter(tokens.NewCounter(func(string) int { return 1 })))
	count := func(body string) (string, error) {
		w := httptest.NewRecorder()
		err := svc.CountTokens(context.Background(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Body: []byte(body)}, w)
		return w.Body.String(), err
	}
	// a message costs 3, its role and its text 1 each here, the reply 3
	got, err := count(`{"model":"nope","messages":[{"role":"user","content":"hi"}]}`)
	if err != nil || got != `{"input_tokens":8,"litellm_count_source":"local_estimate"}` {
		t.Errorf("%s %v", got, err)
	}
	for body, want := range map[string]string{
		`{"messages":[{"role":"user","content":"hi"}]}`:                                "model parameter is required",
		`{"model":"nope","messages":[{"role":"user","content":"hi"}],"tools":"x"}`:     "tools: Input should be a valid list",
		`{"model":"claude-opus-4-8","messages":[{"role":"user","content":"hi"}]}`:      "Invalid model name passed in model=claude-opus-4-8.",
		`{"model":"nope","messages":[{"role":"user","content":[{"type":"mystery"}]}]}`: "The token counter can't count content blocks of type mystery",
	} {
		if status, message, _, _ := hook.Describe(second(count(body))); status != http.StatusBadRequest || !strings.Contains(message, want) {
			t.Errorf("%s: %d %s", body, status, message)
		}
	}
	if len(e.gw.reqs) != 0 {
		t.Errorf("an estimate reached the provider: %+v", e.gw.reqs)
	}
}

func second[A, B any](_ A, b B) B { return b }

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
	err = e.svc.CountTokens(context.Background(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Body: []byte(`{"model":"bedrock-claude","messages":[{"role":"user","content":"hi"}]}`)}, httptest.NewRecorder())
	if status, _, _, ok := hook.Describe(err); !ok || status != http.StatusBadRequest {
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
