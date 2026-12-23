package proxy_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// replies answers each upstream call with the next reply.
func replies(rs ...func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	var mu sync.Mutex
	return func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		mu.Lock()
		r := rs[0]
		if len(rs) > 1 {
			rs = rs[1:]
		}
		mu.Unlock()
		return r(ctx, req)
	}
}

// routedEnv is an env whose router has these settings and never waits; opts replace its options.
func routedEnv(t *testing.T, s router.Settings, opts ...router.Option) *env {
	t.Helper()
	e := newEnv(t)
	opts = append([]router.Option{router.WithRandom(func() float64 { return 0 }),
		router.WithClock(time.Now, func(context.Context, time.Duration) error { return nil })}, opts...)
	r, err := router.New(deployments.All(), s, opts...)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deployments, e.gw, nil, e.cbs, proxy.WithRouter(r))
	return e
}

// A 500 is retried at once within the group (on a deployment picked at random again).
func TestRouterRetries(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"boom"}}`), reply(200, "application/json", `{"id":"resp_1"}`))
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":1,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.gw.reqs) != 2 || e.gw.reqs[1].Deployment.ModelName != "gpt" {
		t.Fatalf("upstream calls %d, want a retry within gpt", len(e.gw.reqs))
	}
	h := w.Header()
	if h.Get("x-litellm-attempted-retries") != "1" || h.Get("x-litellm-max-retries") != "1" ||
		h.Get("x-litellm-attempted-fallbacks") != "0" || h.Get("x-litellm-model-id") != e.gw.reqs[1].Deployment.ID {
		t.Errorf("headers %v", h)
	}
	// the router's parameters are the proxy's, not the provider's
	_, body := e.gw.last(t)
	if _, ok := body["num_retries"]; ok {
		t.Errorf("num_retries sent upstream: %v", body)
	}
	if _, ok := body["fallbacks"]; ok {
		t.Errorf("fallbacks sent upstream: %v", body)
	}
}

func TestRouterFallsBack(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	var err error
	if s.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"claude": []any{map[string]any{"model": "gpt-b", "temperature": 0}}}}); err != nil {
		t.Fatal(err)
	}
	e := routedEnv(t, s)
	e.gw.reply = replies(reply(503, "application/json", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`),
		reply(200, "application/json", `{"id":"resp_1","output":[]}`))
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"num_retries":0}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Deployment.ID != "gpt-b-dep" || body["temperature"] != float64(0) {
		t.Errorf("fallback call %s %v, want gpt-b with the hop's temperature", req.Deployment.ID, body)
	}
	if w.Header().Get("x-litellm-attempted-fallbacks") != "1" || w.Header().Get("x-litellm-max-retries") != "" {
		t.Errorf("headers %v", w.Header())
	}
}

func TestRouterNoDeployments(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	limited := func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		r, _ := reply(429, "application/json", `{"error":{"message":"Rate limit reached"}}`)(nil, llm.UpstreamRequest{})
		r.Header.Set("Retry-After", "20")
		return r, nil
	}
	e.gw.reply = limited
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`)
	var svc *hook.ServiceError
	if !errors.As(err, &svc) || svc.StatusCode != 429 || svc.Header.Get("Retry-After") != "" {
		t.Fatalf("%#v, want the provider's 429 without its retry-after", err)
	}
	if len(e.gw.reqs) != 2 {
		t.Fatalf("upstream calls %d, want both deployments tried once", len(e.gw.reqs))
	}
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`)
	nd, ok := errors.AsType[*router.NoDeploymentsError](err)
	if !ok || nd.StatusCode != http.StatusTooManyRequests || nd.Type != "all_deployments_in_cooldown" || w.Header().Get("retry-after") != "20" {
		t.Fatalf("%#v %v, want 429 all_deployments_in_cooldown with retry-after 20", err, w.Header())
	}
	w, err = e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"system":"s","messages":[{"role":"user","content":"x"}]}`)
	if _, ok := errors.AsType[*router.NoDeploymentsError](err); !ok || w.Header().Get("retry-after") != "" {
		t.Errorf("%#v %v, want no retry-after on the Messages API", err, w.Header())
	}
	if len(e.gw.reqs) != 2 {
		t.Errorf("upstream calls %d, want none more", len(e.gw.reqs))
	}
	e.flush(t)
	p := e.rec.failures[len(e.rec.failures)-1].Payload
	if msgs, _ := p.Messages.([]any); len(p.ModelParameters) != 0 || len(msgs) != 1 {
		t.Errorf("model_parameters %v and messages %v of a call no deployment got, want none and the client's", p.ModelParameters, p.Messages)
	}
}

func TestRouterFallsBackFromABadRequest(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = reply(400, "application/json", `{"error":{"message":"bad"}}`)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","fallbacks":["gpt-b"]}`); err == nil {
		t.Fatal("no error")
	}
	// a 400 is not retried, but falls back
	if len(e.gw.reqs) != 2 || e.gw.reqs[1].Deployment.ID != "gpt-b-dep" {
		t.Errorf("upstream calls %d", len(e.gw.reqs))
	}
}

func TestRouterRefusalBeforeTheCallDoesNotCoolDown(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	// the gateway refuses to send what the provider's API cannot express
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return nil, &hook.HTTPError{StatusCode: http.StatusNotFound, Class: "NotFoundError", Detail: "cannot be continued"}
	}
	for i := range 2 {
		_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt-b","input":"x"}`)
		if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusNotFound {
			t.Fatalf("call %d: %#v, want the refusal", i, err)
		}
	}
	if len(e.gw.reqs) != 2 {
		t.Errorf("upstream calls %d, want the lone deployment asked both times", len(e.gw.reqs))
	}
}

func TestRouterConnectionErrorClass(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return nil, errors.New("dial tcp: connection refused")
	}
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt-b","input":"x"}`)
	if svc, ok := errors.AsType[*hook.ServiceError](err); !ok || svc.Class != "APIConnectionError" {
		t.Fatalf("%#v, want an APIConnectionError", err)
	}
}

// The request's own lists: a keyed one is looked up by group; cooldown_time is a number of seconds.
func TestRouterRequestLists(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"boom"}}`), reply(200, "application/json", `{"id":"resp_1"}`))
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":0,"fallbacks":[{"other":["claude"]},{"gpt":["gpt-b"]}]}`); err != nil {
		t.Fatal(err)
	}
	if req, body := e.gw.last(t); req.Deployment.ID != "gpt-b-dep" || body["fallbacks"] != nil {
		t.Errorf("fallback call %s %v", req.Deployment.ID, body)
	}
	for _, body := range []string{
		`{"model":"gpt","input":"x","fallbacks":"gpt-b"}`,
		`{"model":"gpt","input":"x","cooldown_time":"soon"}`,
	} {
		if _, err := e.create(t, hook.CallTypeResponses, body); err == nil {
			t.Errorf("%s: no error", body)
		}
	}
}

// A call is in flight until its response is written: least-busy then sends the next call, one at
// a time, to the group's first deployment again. The request names the strategy, which is the
// proxy's and not sent upstream.
func TestRouterLeastBusy(t *testing.T) {
	t.Parallel()
	// simple-shuffle would pick gpt-dep-2
	e := routedEnv(t, router.DefaultSettings(), router.WithRandom(func() float64 { return 0.99 }))
	for i, stream := range []bool{false, true, false} {
		if stream {
			e.gw.reply = reply(200, "text/event-stream", "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n")
		} else {
			e.gw.reply = reply(200, "application/json", `{"id":"resp_1"}`)
		}
		body := `{"model":"gpt","input":"x","routing_strategy":"least-busy","stream":` + strconv.FormatBool(stream) + `}`
		if _, err := e.create(t, hook.CallTypeResponses, body); err != nil {
			t.Fatal(err)
		}
		req, sent := e.gw.last(t)
		if req.Deployment.ID != "gpt-dep" {
			t.Errorf("call %d went to %s, want gpt-dep", i, req.Deployment.ID)
		}
		if _, ok := sent["routing_strategy"]; ok {
			t.Errorf("routing_strategy sent upstream: %v", sent)
		}
	}
}

// A strategy LiteLLM lets a request name that this router does not run is refused; others are
// ignored, as LiteLLM ignores them.
func TestRouterRequestStrategy(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1"}`)
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","routing_strategy":"cost-based-routing"}`)
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusBadRequest {
		t.Errorf("%v, want a 400", err)
	}
	for _, s := range []string{`"lar1"`, `"fastest"`, `3`} {
		if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","routing_strategy":`+s+`}`); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

// nested makes another call from the post-call hook of the first, which has its whole response.
type nested struct {
	e    *env
	t    *testing.T
	done bool
}

func (n *nested) PostCallSuccess(context.Context, *hook.Request, map[string]any) error {
	if n.done {
		return nil
	}
	n.done = true
	if _, err := n.e.create(n.t, hook.CallTypeResponses, `{"model":"gpt","input":"x","routing_strategy":"least-busy"}`); err != nil {
		n.t.Error(err)
	}
	return nil
}

// A response that is not streamed ends its call on the deployment once its body is read, before
// the post-call hooks run, as LiteLLM's does: least-busy sends the next call to the same deployment.
func TestRouterCallEndsWithTheBody(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings(), router.WithRandom(func() float64 { return 0.99 }))
	e.cbs.Add(&nested{e: e, t: t}, callback.EventBoth)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1"}`)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","routing_strategy":"least-busy"}`); err != nil {
		t.Fatal(err)
	}
	if len(e.gw.reqs) != 2 || e.gw.reqs[0].Deployment.ID != "gpt-dep" || e.gw.reqs[1].Deployment.ID != "gpt-dep" {
		t.Errorf("calls went to %v, want gpt-dep twice", e.gw.reqs)
	}
}

// The tokens of a response reach the router, streamed or not: usage-based routing sends the next
// call to the deployment that has used fewer this minute.
func TestRouterUsageCountsTheResponseTokens(t *testing.T) {
	t.Parallel()
	for _, stream := range []bool{false, true} {
		e := routedEnv(t, router.DefaultSettings())
		if stream {
			e.gw.reply = reply(200, "text/event-stream", "event: response.completed\n"+
				`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":90,"total_tokens":100}}}`+"\n\n")
		} else {
			e.gw.reply = reply(200, "application/json", `{"id":"resp_1","usage":{"input_tokens":10,"output_tokens":90,"total_tokens":100}}`)
		}
		body := `{"model":"gpt","input":"x","routing_strategy":"usage-based-routing-v2","stream":` + strconv.FormatBool(stream) + `}`
		for range 2 {
			if _, err := e.create(t, hook.CallTypeResponses, body); err != nil {
				t.Fatal(err)
			}
		}
		if len(e.gw.reqs) != 2 || e.gw.reqs[0].Deployment.ID != "gpt-dep" || e.gw.reqs[1].Deployment.ID != "gpt-dep-2" {
			t.Errorf("stream %v: calls went to %v, want gpt-dep then gpt-dep-2", stream, e.gw.reqs)
		}
	}
}

// The token counter's estimate of the request is held against the deployments' tpm; without one a
// request counts no tokens.
func TestRouterTokenCounter(t *testing.T) {
	t.Parallel()
	deps := deployments.All()
	deps[0].Routing.TPM = new(10.0) // gpt-dep, which random 0 picks first
	for _, tc := range []struct {
		name    string
		counter *tokens.Counter
		want    string
	}{
		{"estimate over gpt-dep's tpm", tokens.NewCounter(func(string) int { return 50 }), "gpt-dep-2"},
		{"no counter", nil, "gpt-dep"},
	} {
		e := newEnv(t)
		r, err := router.New(deps, router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
		if err != nil {
			t.Fatal(err)
		}
		e.svc = proxy.New(llm.NewDeployments(deps), e.gw, nil, e.cbs, proxy.WithRouter(r), proxy.WithTokenCounter(tc.counter))
		e.gw.reply = reply(200, "application/json", `{"id":"resp_1"}`)
		if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","routing_strategy":"usage-based-routing-v2"}`); err != nil {
			t.Fatal(err)
		}
		if req, _ := e.gw.last(t); req.Deployment.ID != tc.want {
			t.Errorf("%s: went to %s, want %s", tc.name, req.Deployment.ID, tc.want)
		}
	}
}

// The tokens counted are the answer's in the client's format: a Converse answer's camelCase usage
// counts. A body that is not JSON is passed on but teaches the router nothing.
func TestRouterLearnsFromTheTranslatedAnswer(t *testing.T) {
	t.Parallel()
	nova := []llm.Deployment{
		{ModelName: "nova", ID: "nova-1", Provider: llm.ProviderBedrock, UpstreamModel: "amazon.nova-pro-v1:0"},
		{ModelName: "nova", ID: "nova-2", Provider: llm.ProviderBedrock, UpstreamModel: "amazon.nova-pro-v1:0"},
	}
	for _, tc := range []struct {
		strategy, body, second string
	}{
		{router.UsageBasedV2, `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn",` +
			`"usage":{"inputTokens":10,"outputTokens":90,"totalTokens":100}}`, "nova-2"},
		// unmeasured, nova-1 is still tried first
		{router.LatencyBased, `not json`, "nova-1"},
	} {
		e := newEnv(t)
		s := router.DefaultSettings()
		s.Strategy = tc.strategy
		r, err := router.New(nova, s, router.WithRandom(func() float64 { return 0 }), noWait)
		if err != nil {
			t.Fatal(err)
		}
		e.svc = proxy.New(llm.NewDeployments(nova), e.gw, nil, e.cbs, proxy.WithRouter(r))
		for range 2 {
			e.gw.reply = reply(200, "application/json", tc.body)
			if _, err := e.create(t, hook.CallTypeResponses, `{"model":"nova","input":"x"}`); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for _, req := range e.gw.reqs {
			got = append(got, req.Deployment.ID)
		}
		if !slices.Equal(got, []string{"nova-1", tc.second}) {
			t.Errorf("%s: calls went to %v, want nova-1 then %s", tc.strategy, got, tc.second)
		}
	}
}

// A call another attempt served after a failure is logged as LiteLLM's router logs it: the first
// failed attempt, then the success, of the group that served it. Neither has the router's parameters,
// and a failure has no stream flag.
func TestRouterLogsTheFirstFailureThenTheSuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, group, model string
	}{
		{"retry", `{"model":"gpt","input":"x","stream":true,"num_retries":1}`, "gpt", ""},
		{"fallback", `{"model":"gpt","input":"x","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`, "gpt-b", "gpt-b-dep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := routedEnv(t, router.DefaultSettings())
			e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"boom"}}`),
				reply(200, "text/event-stream", sseBody(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`)))
			if _, err := e.create(t, hook.CallTypeResponses, tc.body); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 1 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			failed, served := e.rec.failures[0].Payload, e.rec.successes[0].Payload
			if failed.ModelID != "gpt-dep" || failed.ModelGroup != "gpt" || bool(failed.Stream) {
				t.Errorf("failure logged on %s of %s, stream %v", failed.ModelID, failed.ModelGroup, failed.Stream)
			}
			if (tc.model != "" && served.ModelID != tc.model) || served.ModelGroup != tc.group {
				t.Errorf("success logged on %s of %s", served.ModelID, served.ModelGroup)
			}
			for _, p := range []*callback.StandardLoggingPayload{failed, served} {
				for _, k := range []string{"num_retries", "fallbacks"} {
					if _, ok := p.ModelParameters[k]; ok {
						t.Errorf("%s logged with %s", p.Status, k)
					}
				}
			}
		})
	}
}

// A call no attempt served is logged with its first attempt's failure.
func TestRouterLogsTheFirstFailureWhenAllFail(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"first"}}`),
		reply(503, "application/json", `{"error":{"message":"last"}}`))
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":0,"fallbacks":["gpt-b"]}`); err == nil {
		t.Fatal("want the failure")
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
		t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
	}
	if p := e.rec.failures[0].Payload; p.ModelID != "gpt-dep" || p.ErrorInformation.ErrorCode != "500" {
		t.Errorf("logged %s on %s", p.ErrorInformation.ErrorCode, p.ModelID)
	}
}

// A request the proxy's own checks refuse (LiteLLM's ProxyException family, raised before it routes)
// ends the call: no other deployment is tried, whatever the fallbacks.
func TestRouterProxyRefusalIsFinal(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	var err error
	if s.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"claude": []any{"gpt-b"}}}); err != nil {
		t.Fatal(err)
	}
	e := routedEnv(t, s)
	refusal := &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "ProxyMissingRequiredParamError",
		Refused: hook.RefusedBeforeDefaults, Detail: "missing required parameter: max_tokens"}
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) { return nil, refusal }
	_, err = e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`)
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.Class != "ProxyMissingRequiredParamError" {
		t.Fatalf("%#v, want the refusal", err)
	}
	if len(e.gw.reqs) != 1 {
		t.Errorf("tried %d deployments, want 1", len(e.gw.reqs))
	}
}

// A request num_retries is read as LiteLLM's retry loop reads it: a value that is no count is
// accepted, and raises only once a failure would be retried.
func TestRouterRetryCounts(t *testing.T) {
	t.Parallel()
	const (
		str   = "'>' not supported between instances of 'str' and 'int'"
		float = "'float' object cannot be interpreted as an integer"
	)
	for _, tc := range []struct {
		n      string
		calls  int
		raised string // empty: the provider's failure, when the call failed
		ok     bool
	}{
		{`2`, 2, "", true}, {`true`, 2, "", true}, {`99999999999999999999`, 2, "", true},
		{`0`, 1, "", false}, {`false`, 1, "", false}, {`0.0`, 1, "", false}, {`-1`, 1, "", false},
		{`-1.5`, 1, "", false}, {`-1e400`, 1, "", false},
		{`"x"`, 1, str, false}, {`"2"`, 1, str, false}, {`1.0`, 1, float, false}, {`1.5`, 1, float, false},
		{`1e400`, 1, float, false}, {`[]`, 1, "'>' not supported between instances of 'list' and 'int'", false},
		{`{}`, 1, "'>' not supported between instances of 'dict' and 'int'", false},
	} {
		e := routedEnv(t, router.DefaultSettings())
		e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"boom"}}`), reply(200, "application/json", `{"id":"resp_1"}`))
		_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":`+tc.n+`}`)
		if (err == nil) != tc.ok || len(e.gw.reqs) != tc.calls {
			t.Errorf("%s: %v after %d calls, want ok=%v after %d", tc.n, err, len(e.gw.reqs), tc.ok, tc.calls)
			continue
		}
		pe, isProxy := errors.AsType[*hook.ProxyError](err)
		if tc.raised != "" && (!isProxy || pe.Message != tc.raised || pe.StatusCode != http.StatusInternalServerError) {
			t.Errorf("%s: %v, want %q", tc.n, err, tc.raised)
		}
		if tc.raised == "" && !tc.ok && isProxy {
			t.Errorf("%s: %v, want the provider's failure", tc.n, err)
		}
	}
	// answered at once, the value is never read
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(reply(200, "application/json", `{"id":"resp_1"}`))
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x","num_retries":"x"}`); err != nil {
		t.Errorf("answered: %v", err)
	}
}

// An extra_body that is no object fails a Responses API call, a Messages call translated into one too, and is
// logged with the parameters the call was mapped to.
func TestExtraBodyNoObject(t *testing.T) {
	t.Parallel()
	ds := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", APIBase: "https://up/v1"},
		{ModelName: "azure", ID: "azure-dep", Provider: llm.ProviderAzure, UpstreamModel: "dep", APIBase: "https://up"},
	})
	for _, tt := range []struct {
		call   hook.CallType
		body   string
		client int
	}{
		{hook.CallTypeResponses, `{"model":"gpt","input":"hi","max_output_tokens":4,"num_retries":0,"extra_body":"x"}`, 400},
		{hook.CallTypeResponses, `{"model":"gpt","input":"hi","max_output_tokens":4,"num_retries":0,"stream":true,"extra_body":"x"}`, 500},
		{hook.CallTypeResponses, `{"model":"azure","input":"hi","max_output_tokens":4,"num_retries":0,"extra_body":[["input","other"]]}`, 400},
		{hook.CallTypeAnthropicMessages, `{"model":"gpt","messages":[{"role":"user","content":"hi"}],"max_tokens":4,"num_retries":0,"extra_body":1}`, 500},
	} {
		e := newEnvOf(t, ds)
		_, err := e.create(t, tt.call, tt.body)
		if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != 500 || he.Class != "APIConnectionError" || len(e.gw.reqs) != 0 {
			t.Errorf("%s: %v, %d sent", tt.body, err, len(e.gw.reqs))
		}
		if status, _, _, _ := hook.Describe(err); status != tt.client {
			t.Errorf("%s: the client gets %d, want %d", tt.body, status, tt.client)
		}
		e.flush(t)
		if len(e.rec.failures) != 1 {
			t.Fatalf("%s: %d logs", tt.body, len(e.rec.failures))
		}
		if p := e.rec.failures[0].Payload; asJSON(t, p.ModelParameters["max_output_tokens"]) != 16.0 || p.APIBase != "" {
			t.Errorf("%s: logged %+v", tt.body, p)
		}
	}
}

// An extra_body sends the call to no model but the routed one, nor asks for another answer than the request:
// OpenAI and Azure get the others of its fields, over the request's, and on Anthropic LiteLLM refuses what it
// builds from the request itself, or leaves it out with drop_params.
func TestRouterExtraBody(t *testing.T) {
	t.Parallel()
	ds := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
		{ModelName: "azure", ID: "azure-dep", Provider: llm.ProviderAzure, UpstreamModel: "dep"},
		{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-sonnet-4-5"},
	})
	const (
		guarded = `"extra_body":{"model":"m2","stream":true,"system":"s","tools":[],"messages":[],"top_k":3}`
		claude  = `"messages":[{"content":[{"text":"hi","type":"text"}],"role":"user"}],"model":"claude-sonnet-4-5"`
	)
	for _, tt := range []struct{ model, fields, want string }{
		{"gpt", `"extra_body":{"model":"m2","stream":true,"input":"other","top_k":3}`, `{"input":"other","model":"gpt-4o","top_k":3}`},
		{"azure", `"extra_body":{"model":"m2","stream":true,"input":"other","top_k":3}`, `{"input":"other","model":"dep","top_k":3}`},
		{"claude", guarded, ""},
		{"claude", `"extra_body":{"model":null}`, ""},
		{"claude", guarded + `,"drop_params":true`, `{"max_tokens":64000,` + claude + `,"top_k":3}`},
		{"claude", `"max_output_tokens":10,"extra_body":{"max_tokens":11}`, ""},
		{"claude", `"max_output_tokens":10,"extra_body":{"max_tokens":99999999999999999999}`, ""},
		{"claude", `"max_output_tokens":10,"extra_body":{"max_tokens":11},"drop_params":true`, `{"max_tokens":10,` + claude + `}`},
		{"claude", `"max_output_tokens":10,"extra_body":{"max_tokens":9}`, `{"max_tokens":9,` + claude + `}`},
		{"claude", `"extra_body":"x"`, ""},
		{"claude", `"extra_body":[],"drop_params":true`, ""},
		{"gpt", `"extra_body":[]`, `{"input":"hi","model":"gpt-4o"}`},
		{"azure", `"extra_body":""`, `{"input":"hi","model":"dep"}`},
	} {
		e := newEnvOf(t, ds)
		_, err := e.create(t, hook.CallTypeResponses, `{"model":"`+tt.model+`","input":"hi",`+tt.fields+`}`)
		if tt.want == "" {
			if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != 400 || len(e.gw.reqs) != 0 {
				t.Errorf("%s %s: %v, %d sent", tt.model, tt.fields, err, len(e.gw.reqs))
			}
			continue
		}
		if err != nil || len(e.gw.reqs) == 0 {
			t.Errorf("%s %s: %v", tt.model, tt.fields, err)
		} else if got := string(e.gw.reqs[0].Body); got != tt.want {
			t.Errorf("%s %s: sent %s, want %s", tt.model, tt.fields, got, tt.want)
		}
	}
}
