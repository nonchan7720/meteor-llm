package proxy_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// scripted is an upstream that answers each request with the next of its replies (the last one
// again once they run out), and keeps the requests.
type scripted struct {
	mu      sync.Mutex
	replies []scriptedReply
	got     []scriptedRequest
}

type scriptedReply struct {
	status int
	body   string
}

type scriptedRequest struct {
	path   string
	header http.Header
	body   map[string]any
}

func (s *scripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	s.mu.Lock()
	s.got = append(s.got, scriptedRequest{r.URL.Path, r.Header.Clone(), body})
	rep := s.replies[min(len(s.got), len(s.replies))-1]
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rep.status)
	_, _ = w.Write([]byte(rep.body))
}

func (s *scripted) requests() []scriptedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]scriptedRequest(nil), s.got...)
}

// systemOneEnv is a proxy with deployments on srv, sent through the real gateway and priced by
// LiteLLM's cost map.
func systemOneEnv(t *testing.T, srv *httptest.Server, settings router.Settings, ds ...llm.Deployment) *env {
	t.Helper()
	return systemOneEnvWith(t, srv, settings, nil, ds...)
}

// systemOneEnvWith is systemOneEnv with other options of the proxy.
func systemOneEnvWith(t *testing.T, srv *httptest.Server, settings router.Settings, opts []proxy.Option, ds ...llm.Deployment) *env {
	t.Helper()
	for i := range ds {
		ds[i].APIBase = srv.URL + ds[i].APIBase
	}
	deps := llm.NewDeployments(ds)
	rec := &recorder{}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	cbs.Add(rec, callback.EventBoth)
	r, err := router.New(deps.All(), settings, router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	gw := upstream.New(srv.Client())
	svc := proxy.New(deps, gw, nil, cbs, append([]proxy.Option{proxy.WithRouter(r), proxy.WithCostMap(cost.Default())}, opts...)...)
	return &env{svc: svc, rec: rec, cbs: cbs}
}

func TestSystemOneTypeSafe(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, `{"model":"jev-1.14.0","answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1000,"output_tokens":3}}`}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e := systemOneEnv(t, srv, router.DefaultSettings(),
		llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: "/v1"})
	w, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev","state":"text","questions":{"q":{"type":"noul","instructions":"yes?"}},"temperature":0.2}`)
	if err != nil {
		t.Fatal(err)
	}
	got := up.requests()
	if len(got) != 1 || got[0].path != "/v1/systemone" || got[0].header.Get("Authorization") != "Bearer ts-key" ||
		got[0].body["model"] != "jev-latest" || got[0].body["temperature"] != nil {
		t.Fatalf("upstream got %+v", got)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type %q", ct)
	}
	if h := w.Header().Get("llm_provider-content-type"); h != "" {
		t.Errorf("the provider's headers were passed on: %v", w.Header())
	}
	if resp := decode(t, w.Body.Bytes()); resp["model"] != "jev-1.14.0" {
		t.Errorf("response %v", resp)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("%d successes", len(e.rec.successes))
	}
	p := e.rec.successes[0].Payload
	if p.CallType != "asystemone" || len(p.ModelParameters) != 0 || p.PromptTokens != 1000 || p.CompletionTokens != 3 ||
		math.Abs(p.ResponseCost-4.2e-05) > 1e-12 {
		t.Errorf("logged %s params %v tokens %d/%d cost %v", p.CallType, p.ModelParameters, p.PromptTokens, p.CompletionTokens, p.ResponseCost)
	}
}

// A typesafe deployment's error is LiteLLM's exception, in the proxy's envelope: a 422 a bad
// request, which is not retried.
func TestSystemOneTypeSafeError(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{422, `{"detail":[{"msg":"bad"}]}`}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e := systemOneEnv(t, srv, router.DefaultSettings(),
		llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
	_, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev","state":"text","questions":{"q":{"type":"noul","instructions":"yes?"}}}`)
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || svc.StatusCode != 422 || svc.Class != "BadRequestError" || svc.Body != nil || svc.Type != "invalid_request_error" {
		t.Fatalf("error %#v", err)
	}
	if n := len(up.requests()); n != 1 {
		t.Errorf("%d calls", n)
	}
}

// A call with a number too large for a float is not sent: it fails as a connection that could not be
// made, which the router retries, and its log names where it would have gone.
func TestSystemOneInfinityNotSent(t *testing.T) {
	t.Parallel()
	up := &scripted{}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e := systemOneEnv(t, srv, router.DefaultSettings(),
		llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
	_, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev","state":{"n":1e999},"questions":{"q":{"type":"noul","instructions":"yes?"}}}`)
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || svc.StatusCode != 500 || svc.Class != "APIConnectionError" || svc.Type != "internal_server_error" {
		t.Fatalf("error %#v", err)
	}
	if n := len(up.requests()); n != 0 {
		t.Errorf("%d calls", n)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.APIBase != srv.URL+"/v1/systemone" {
		t.Errorf("failures %+v", e.rec.failures)
	}
}

// An answer with an integer beyond 64 bits is one LiteLLM's proxy cannot write: the client gets its
// bare 500, and the call is logged as the success it was.
func TestSystemOneUnwritable(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, `{"model":"jev-latest","answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1000,"output_tokens":3},"id":18446744073709551616}`}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e := systemOneEnv(t, srv, router.DefaultSettings(),
		llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
	w, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev","state":"text","questions":{"q":{"type":"noul","instructions":"yes?"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Body.String(); w.Code != 500 || got != `{"error":{"message":"Internal server error","type":"internal_server_error"}}` {
		t.Errorf("%d %s", w.Code, got)
	}
	for k := range w.Header() {
		if strings.HasPrefix(strings.ToLower(k), "x-litellm-") {
			t.Errorf("header %s", k)
		}
	}
	e.flush(t)
	if len(e.rec.successes) != 1 || e.rec.successes[0].Payload.PromptTokens != 1000 || e.rec.successes[0].Payload.ResponseCost == 0 {
		t.Errorf("successes %+v", e.rec.successes)
	}
}

// The answer the proxy fails to write is the one the hooks leave: a block takes its place, and
// what a hook takes out or puts in counts.
func TestSystemOneUnwritableAfterHooks(t *testing.T) {
	t.Parallel()
	const long = `{"model":"jev-latest","answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1000,"output_tokens":3},"id":18446744073709551616}`
	for _, tc := range []struct {
		name  string
		reply string
		hook  any
		want  string
		code  int
	}{
		{name: "blocked by a hook", reply: long, hook: editing(func(map[string]any) error { return &hook.ModifyResponseError{Message: "blocked"} }), want: "blocked", code: 200},
		{name: "taken out", reply: long, hook: editing(func(b map[string]any) error { delete(b, "id"); return nil }), want: `"noul":0.9`, code: 200},
		{name: "put in", reply: strings.Replace(long, `,"id":18446744073709551616`, "", 1),
			hook: editing(func(b map[string]any) error { b["x"] = []any{json.Number("-9223372036854775809")}; return nil }), want: "Internal server error", code: 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(&scripted{replies: []scriptedReply{{200, tc.reply}}})
			t.Cleanup(srv.Close)
			e := systemOneEnv(t, srv, router.DefaultSettings(),
				llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
			if tc.hook != nil {
				e.cbs.Add(tc.hook, callback.EventBoth)
			}
			w, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev","state":"text","questions":{"q":{"type":"noul","instructions":"yes?"}}}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Body.String(); w.Code != tc.code || !json.Valid(w.Body.Bytes()) || !strings.Contains(got, tc.want) {
				t.Errorf("%d %s", w.Code, got)
			}
		})
	}
}

// editing is a post-call hook that edits a response, or refuses it.
type editing func(map[string]any) error

func (e editing) PostCallSuccess(_ context.Context, _ *hook.Request, body map[string]any) error {
	return e(body)
}

// A cost the provider states is charged whatever its tokens are.
func TestSystemOneReportedCost(t *testing.T) {
	t.Parallel()
	for usage, want := range map[string]float64{
		`"cached_tokens":18446744073709551616`:                0,
		`"cached_tokens":-1180591620717411303424`:             0,
		`"cached_tokens":18446744073709551616,"cost":0.5`:     0.5,
		`"cached_tokens":-1180591620717411303424,"cost":0.25`: 0.25,
		`"cached_tokens":18446744073709551616,"cost":-1`:      0,
		`"cached_tokens":18446744073709551616,"cost":true`:    0,
		`"cached_tokens":-1180591620717411303424,"cost":0`:    0,
		`"cached_tokens":5,"cost":0.5`:                        0.5,
	} {
		srv := httptest.NewServer(&scripted{replies: []scriptedReply{{200, `{"model":"jev-latest","answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1000,"output_tokens":3,` + usage + `}}`}}})
		t.Cleanup(srv.Close)
		e := systemOneEnv(t, srv, router.DefaultSettings(),
			llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
		if _, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev","state":"text","questions":{"q":{"type":"noul","instructions":"yes?"}}}`); err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		if len(e.rec.successes) != 1 || e.rec.successes[0].Payload.ResponseCost != want {
			t.Errorf("%s: %+v, want %v", usage, e.rec.successes, want)
			continue
		}
		// a call with no price has no breakdown; one the calculator fails on is all output
		priced := strings.HasSuffix(usage, `"cost":0.5`) || strings.HasSuffix(usage, `"cost":0.25`) || strings.HasSuffix(usage, `"cost":0`)
		b := e.rec.successes[0].Payload.CostBreakdown
		if (b != nil) != priced || b != nil && !strings.Contains(usage, ":5,") && (b.InputCost != 0 || b.OutputCost != want) {
			t.Errorf("%s: breakdown %+v", usage, b)
		}
	}
}

// openAIChat is OpenAI's chat completion answering with content.
func openAIChat(content string, prompt, completion int) string {
	c, _ := json.Marshal(content)
	return `{"id":"chatcmpl-1","object":"chat.completion","created":1765000000,"model":"gpt-4o-mini-2024-07-18",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":` + string(c) + `},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":` + itoa(prompt) + `,"completion_tokens":` + itoa(completion) + `,"total_tokens":` + itoa(prompt+completion) + `}}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// A LocalJev deployment asks its model group's chat deployment, again when the answer cannot be
// read; the call is logged once, with the chat calls' tokens and cost.
func TestSystemOneLocalJev(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{
		{200, openAIChat("I think it is billing.", 300, 10)},
		{200, openAIChat(`{"answers":{"q1":[0.2,0.8]}}`, 400, 20)},
	}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e := systemOneEnv(t, srv, router.DefaultSettings(),
		llm.Deployment{ModelName: "gpt-mini", ID: "mini-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini", APIKey: "sk", APIBase: "/v1"},
		llm.Deployment{ModelName: "jev-local", ID: "local-dep", Provider: llm.ProviderLocalJev, UpstreamModel: "gpt-mini"})
	w, err := e.create(t, hook.CallTypeSystemOne,
		`{"model":"jev-local","state":"I was charged twice","questions":{"dept":{"type":"choice","instructions":"Which team?","criteria":{"sales":"pricing","billing":"payments"}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	got := up.requests()
	if len(got) != 2 {
		t.Fatalf("%d chat calls", len(got))
	}
	for _, r := range got {
		rf, _ := r.body["response_format"].(map[string]any)
		if r.path != "/v1/chat/completions" || r.body["model"] != "gpt-4o-mini" || rf["type"] != "json_schema" {
			t.Errorf("chat call %s %v", r.path, r.body)
		}
	}
	if msgs, _ := got[1].body["messages"].([]any); len(msgs) != 4 {
		t.Errorf("the retry is not the correction: %v", got[1].body["messages"])
	}
	resp := decode(t, w.Body.Bytes())
	dept, _ := resp["answers"].(map[string]any)["dept"].(map[string]any)
	usage, _ := resp["usage"].(map[string]any)
	if resp["model"] != "gpt-4o-mini-2024-07-18" || dept["choice"] != "billing" || usage["input_tokens"] != 700.0 || usage["output_tokens"] != 30.0 {
		t.Errorf("response %s", w.Body.Bytes())
	}
	if _, ok := usage["cost"]; ok {
		t.Errorf("the client sees the cost: %v", usage)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 || len(e.rec.failures) != 0 {
		t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
	}
	p := e.rec.successes[0].Payload
	// gpt-4o-mini's prices: 1.5e-07 an input token, 6e-07 an output one
	want := 700*1.5e-07 + 30*6e-07
	if p.CustomLLMProvider != "localjev" || p.Model != "localjev/gpt-mini" || p.PromptTokens != 700 || math.Abs(p.ResponseCost-want) > 1e-12 {
		t.Errorf("logged %s %s tokens %d cost %v, want %v", p.CustomLLMProvider, p.Model, p.PromptTokens, p.ResponseCost, want)
	}
	if b := p.CostBreakdown; b == nil || math.Abs(b.TotalCost-want) > 1e-12 {
		t.Errorf("logged the breakdown %+v, want a total of %v", b, want)
	}
	if u, _ := json.Marshal(p.Metadata.UsageObject); !strings.Contains(string(u), `"prompt_tokens":700`) || !strings.Contains(string(u), `"completion_tokens":30`) {
		t.Errorf("logged the usage %s", u)
	}
}

// A chat call's error is the LocalJev call's, as its deployment answered it; an answer that stays
// unreadable is a 500.
func TestSystemOneLocalJevErrors(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reply  scriptedReply
		status int
		class  string
	}{
		"rate limit": {scriptedReply{429, `{"error":{"message":"slow down","type":"rate_limit_error"}}`}, 429, "RateLimitError"},
		"unreadable": {scriptedReply{200, openAIChat("no idea", 1, 1)}, 500, "InternalServerError"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			up := &scripted{replies: []scriptedReply{tc.reply}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			settings := router.DefaultSettings()
			settings.NumRetries = 0
			e := systemOneEnv(t, srv, settings,
				llm.Deployment{ModelName: "gpt-mini", ID: "mini-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini", APIKey: "sk", APIBase: "/v1"},
				llm.Deployment{ModelName: "jev-local", ID: "local-dep", Provider: llm.ProviderLocalJev, UpstreamModel: "gpt-mini"})
			_, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev-local","state":"x","questions":{"q":{"type":"noul","instructions":"yes?"}}}`)
			status, msg, _, _ := hook.Describe(err)
			svc, _ := errors.AsType[*hook.ServiceError](err)
			if status != tc.status || svc == nil || svc.Class != tc.class {
				t.Fatalf("error %d %q (%#v)", status, msg, err)
			}
			if name == "unreadable" && !strings.Contains(msg, "LocaljevException") {
				t.Errorf("message %q", msg)
			}
			e.flush(t)
			if len(e.rec.failures) != 1 {
				t.Errorf("%d failures logged", len(e.rec.failures))
			}
		})
	}
}

// localJevEnv is a proxy whose LocalJev deployment jev-local asks gpt-mini, an OpenAI deployment
// on up.
func localJevEnv(t *testing.T, up *scripted, settings router.Settings, local llm.Deployment, opts ...proxy.Option) *env {
	t.Helper()
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	local.ModelName, local.ID, local.Provider, local.UpstreamModel = "jev-local", "local-dep", llm.ProviderLocalJev, "gpt-mini"
	ds := []llm.Deployment{
		{ModelName: "gpt-mini", ID: "mini-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini", APIKey: "sk", APIBase: srv.URL + "/v1"},
		local,
	}
	deps := llm.NewDeployments(ds)
	rec := &recorder{}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	cbs.Add(rec, callback.EventBoth)
	r, err := router.New(deps.All(), settings, router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	opts = append([]proxy.Option{proxy.WithRouter(r), proxy.WithCostMap(cost.Default())}, opts...)
	return &env{svc: proxy.New(deps, upstream.New(srv.Client()), nil, cbs, opts...), rec: rec, cbs: cbs}
}

const localJevBody = `{"model":"jev-local","state":"I was charged twice","questions":{"dept":{"type":"choice","instructions":"Which team?","criteria":{"sales":"pricing","billing":"payments"}}}}`

// The chat calls are priced on their own deployment, with its discounts and margins, and the
// LocalJev call costs their sum: no margin is taken twice, and its own prices are not used.
func TestSystemOneLocalJevBilledOnce(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, openAIChat(`{"answers":{"q1":[0.2,0.8]}}`, 400, 20)}}}
	tenth := 0.1
	e := localJevEnv(t, up, router.DefaultSettings(),
		llm.Deployment{Prices: map[string]any{"input_cost_per_token": 1.0, "output_cost_per_token": 1.0}},
		proxy.WithCostAdjustments(cost.Adjustments{Margins: []cost.Margin{{Key: "global", Percentage: &tenth}}}))
	if _, err := e.create(t, hook.CallTypeSystemOne, localJevBody); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("%d successes", len(e.rec.successes))
	}
	want := (400*1.5e-07 + 20*6e-07) * 1.1
	if got := e.rec.successes[0].Payload.ResponseCost; math.Abs(got-want) > 1e-12 {
		t.Errorf("cost %v, want %v", got, want)
	}
}

// An attempt whose answer stays unreadable still used its chat calls: the attempt that answers is
// billed for them too.
func TestSystemOneLocalJevRetryBilled(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{
		{200, openAIChat("I think it is billing.", 300, 10)},
		{200, openAIChat(`{"answers":{"q1":[0.2,0.8]}}`, 400, 20)},
	}}
	settings := router.DefaultSettings()
	settings.NumRetries = 1
	none := 0
	e := localJevEnv(t, up, settings, llm.Deployment{LocalJev: llm.LocalJev{MalformedRetries: &none}})
	w, err := e.create(t, hook.CallTypeSystemOne, localJevBody)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(up.requests()); n != 2 {
		t.Fatalf("%d chat calls", n)
	}
	usage, _ := decode(t, w.Body.Bytes())["usage"].(map[string]any)
	if usage["input_tokens"] != 700.0 || usage["output_tokens"] != 30.0 {
		t.Errorf("usage %v", usage)
	}
	e.flush(t)
	want := 700*1.5e-07 + 30*6e-07
	if p := e.rec.successes[0].Payload; p.PromptTokens != 700 || math.Abs(p.ResponseCost-want) > 1e-12 {
		t.Errorf("logged tokens %d cost %v, want %v", p.PromptTokens, p.ResponseCost, want)
	}
}

// A LocalJev call that fails still used its chat calls: their providers billed them, so the call's
// scopes are charged with them, though its log has no cost, as a failure's.
func TestSystemOneLocalJevFailureCharged(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{
		{200, openAIChat("I think it is billing.", 300, 10)},
		{200, openAIChat("Billing, probably.", 300, 10)},
	}}
	settings := router.DefaultSettings()
	settings.NumRetries = 1
	none := 0
	repo := spend.NewMemory()
	tracker := spend.NewTracker(repo, spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { _ = tracker.Close(context.Background()) })
	e := localJevEnv(t, up, settings, llm.Deployment{LocalJev: llm.LocalJev{MalformedRetries: &none}},
		proxy.WithSpend(tracker, spend.DefaultHeaders()))
	err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeSystemOne, Route: "/route",
		Body: []byte(localJevBody), Header: costHeader()}, httptest.NewRecorder())
	if err == nil {
		t.Fatal("the call answered")
	}
	if n := len(up.requests()); n != 2 {
		t.Fatalf("%d chat calls", n)
	}
	if err := tracker.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Spends(t.Context(), []spend.Scope{projectA})
	if err != nil {
		t.Fatal(err)
	}
	want := 600*1.5e-07 + 20*6e-07
	if len(got) != 1 || !near(got[0].Amount, want) {
		t.Errorf("spent %v, want %v", got, want)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.ResponseCost != 0 {
		t.Errorf("failures %v", e.rec.failures)
	}
}

// A client that leaves does not cancel the chat calls answering its LocalJev call: their providers
// bill them all the same, so they are answered and the call's scopes charged with them.
func TestSystemOneLocalJevClientLeaves(t *testing.T) {
	t.Parallel()
	reached, canceled := make(chan struct{}), make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// the server sees the client leave once it read the body
		_, _ = io.ReadAll(r.Body)
		close(reached)
		select {
		case <-r.Context().Done():
			canceled <- struct{}{}
		case <-time.After(200 * time.Millisecond):
			_, _ = w.Write([]byte(openAIChat(`{"answers":{"q1":[0.2,0.8]}}`, 400, 20)))
		}
	}))
	t.Cleanup(srv.Close)
	deps := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt-mini", ID: "mini-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini", APIKey: "sk", APIBase: srv.URL + "/v1"},
		{ModelName: "jev-local", ID: "local-dep", Provider: llm.ProviderLocalJev, UpstreamModel: "gpt-mini"},
	})
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	r, err := router.New(deps.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	repo := spend.NewMemory()
	tracker := spend.NewTracker(repo, spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { _ = tracker.Close(context.Background()) })
	svc := proxy.New(deps, upstream.New(srv.Client()), nil, cbs, proxy.WithRouter(r), proxy.WithSpend(tracker, spend.DefaultHeaders()))
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-reached
		cancel()
	}()
	_ = svc.Create(ctx, proxy.CallInput{CallType: hook.CallTypeSystemOne, Route: "/route",
		Body: []byte(localJevBody), Header: costHeader()}, httptest.NewRecorder())
	select {
	case <-canceled:
		t.Fatal("the chat call was canceled")
	default:
	}
	if err := tracker.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Spends(t.Context(), []spend.Scope{projectA})
	if err != nil {
		t.Fatal(err)
	}
	if want := 400*1.5e-07 + 20*6e-07; len(got) != 1 || !near(got[0].Amount, want) {
		t.Errorf("spent %v, want %v", got, want)
	}
}

// moderator refuses every call while it is upstream.
type moderator struct{}

func (moderator) Moderation(context.Context, *hook.Request) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Detail: "refused by moderation"}
}

// stateRewriter replaces the state of a System One call before it is routed.
type stateRewriter struct{}

func (stateRewriter) PreCall(_ context.Context, req *hook.Request) error {
	req.Body["state"] = "rewritten by a hook"
	return nil
}

// The call's moderation hooks run while its chat calls answer it, and refuse it.
func TestSystemOneLocalJevModerated(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, openAIChat(`{"answers":{"q1":[0.2,0.8]}}`, 400, 20)}}}
	e := localJevEnv(t, up, router.DefaultSettings(), llm.Deployment{})
	e.cbs.Add(moderator{}, callback.EventBoth)
	_, err := e.create(t, hook.CallTypeSystemOne, localJevBody)
	if _, msg, _, _ := hook.Describe(err); !strings.Contains(msg, "refused by moderation") {
		t.Fatalf("error %v", err)
	}
}

// gatedModerator refuses a call once its chat call reached the upstream.
type gatedModerator struct{ upstream <-chan struct{} }

func (m gatedModerator) Moderation(ctx context.Context, _ *hook.Request) error {
	select {
	case <-m.upstream:
	case <-ctx.Done():
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Detail: "refused by moderation"}
}

// A refusal cancels the chat call the upstream is answering: the client does not wait for it.
func TestSystemOneLocalJevModerationCancels(t *testing.T) {
	t.Parallel()
	reached, canceled := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// the server sees the client leave once it read the body
		_, _ = io.ReadAll(r.Body)
		close(reached)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-time.After(10 * time.Second):
			_, _ = w.Write([]byte(openAIChat(`{"answers":{"q1":[0.2,0.8]}}`, 400, 20)))
		}
	}))
	t.Cleanup(srv.Close)
	deps := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt-mini", ID: "mini-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini", APIKey: "sk", APIBase: srv.URL + "/v1"},
		{ModelName: "jev-local", ID: "local-dep", Provider: llm.ProviderLocalJev, UpstreamModel: "gpt-mini"},
	})
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	cbs.Add(&recorder{}, callback.EventBoth)
	cbs.Add(gatedModerator{reached}, callback.EventBoth)
	r, err := router.New(deps.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{svc: proxy.New(deps, upstream.New(srv.Client()), nil, cbs, proxy.WithRouter(r)), cbs: cbs}
	start := time.Now()
	_, err = e.create(t, hook.CallTypeSystemOne, localJevBody)
	if _, msg, _, _ := hook.Describe(err); !strings.Contains(msg, "refused by moderation") {
		t.Fatalf("error %v", err)
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the chat call was not canceled")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the refusal took %v", d)
	}
}

// The call is prepared from the body its pre-call hooks left.
func TestSystemOnePreCallRewrite(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, openAIChat(`{"answers":{"q1":[0.2,0.8]}}`, 400, 20)}}}
	e := localJevEnv(t, up, router.DefaultSettings(), llm.Deployment{})
	e.cbs.Add(stateRewriter{}, callback.EventBoth)
	if _, err := e.create(t, hook.CallTypeSystemOne, localJevBody); err != nil {
		t.Fatal(err)
	}
	got := up.requests()
	if len(got) != 1 {
		t.Fatalf("%d chat calls", len(got))
	}
	b, _ := json.Marshal(got[0].body["messages"])
	if !strings.Contains(string(b), "rewritten by a hook") || strings.Contains(string(b), "charged twice") {
		t.Errorf("messages %s", b)
	}
}

// A fallback's parameters are laid over the body the hop it names is prepared from, as LiteLLM's
// router lays them over the call's: the first hop is sent the client's state, the fallback its own.
func TestSystemOneFallbackParams(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{
		{500, `{"detail":"boom"}`},
		{200, `{"model":"jev-1.14.0","answers":{"q":{"type":"noul","noul":0.9}}}`},
	}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	settings := router.DefaultSettings()
	settings.NumRetries = 0
	e := systemOneEnv(t, srv, settings,
		llm.Deployment{ModelName: "jev-a", ID: "a-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"},
		llm.Deployment{ModelName: "jev-b", ID: "b-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
	if _, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev-a","state":"old","questions":{"q":{"type":"noul","instructions":"yes?"}},`+
		`"fallbacks":[{"model":"jev-b","state":"new","extra_headers":{"x-hop":"b"}}]}`); err != nil {
		t.Fatal(err)
	}
	got := up.requests()
	if len(got) != 2 {
		t.Fatalf("%d calls", len(got))
	}
	if got[0].body["state"] != "old" || got[0].header.Get("X-Hop") != "" {
		t.Errorf("the first hop got state %v, x-hop %q", got[0].body["state"], got[0].header.Get("X-Hop"))
	}
	if got[1].body["state"] != "new" || got[1].header.Get("X-Hop") != "b" {
		t.Errorf("the fallback got state %v, x-hop %q", got[1].body["state"], got[1].header.Get("X-Hop"))
	}
	// the success is logged with what its hop was asked
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("%d successes", len(e.rec.successes))
	}
	msgs := e.rec.successes[0].Payload.Messages.([]any)
	if content, _ := msgs[0].(map[string]any)["content"].(string); !strings.Contains(content, `"state": "new"`) {
		t.Errorf("logged %s", content)
	}
}

// A fallback hop's drop_params wins over the body's, either way, as LiteLLM reads drop_params from
// the call's parameters, which the hop overrides.
func TestSystemOneFallbackDropParams(t *testing.T) {
	t.Parallel()
	const answer = `{"model":"jev-1.14.0","answers":{"q":{"type":"noul","noul":0.9}}}`
	deployments := []llm.Deployment{
		{ModelName: "jev-a", ID: "a-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"},
		{ModelName: "jev-b", ID: "b-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"},
	}
	settings := router.DefaultSettings()
	settings.NumRetries = 0
	const questions = `"state":"s","safety_identifier":"u","questions":{"q":{"type":"noul","instructions":"yes?"}}`

	// the body keeps safety_identifier, which TypeSafe does not take: jev-a refuses it, the hop drops it
	up := &scripted{replies: []scriptedReply{{200, answer}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e := systemOneEnv(t, srv, settings, slices.Clone(deployments)...)
	if _, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev-a",`+questions+`,"fallbacks":[{"model":"jev-b","drop_params":true}]}`); err != nil {
		t.Fatal(err)
	}
	if got := up.requests(); len(got) != 1 || got[0].body["safety_identifier"] != nil {
		t.Errorf("upstream got %+v", got)
	}

	// the body drops it, the hop does not: jev-a is sent and fails, the hop refuses it unsent (and the
	// call fails with jev-a's error, as LiteLLM's router raises the first)
	up = &scripted{replies: []scriptedReply{{500, `{"detail":"boom"}`}, {200, answer}}}
	srv = httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e = systemOneEnv(t, srv, settings, slices.Clone(deployments)...)
	_, err := e.create(t, hook.CallTypeSystemOne, `{"model":"jev-a","drop_params":true,`+questions+`,"fallbacks":[{"model":"jev-b","drop_params":false}]}`)
	if err == nil {
		t.Error("the call succeeded")
	}
	if got := up.requests(); len(got) != 1 {
		t.Errorf("%d calls", len(got))
	}
}

// Two headers whose names differ in case alone are sent as one, their values joined in their order
// (the extra one, then the client's), as httpx sends the two keys of LiteLLM's dict.
func TestSystemOneHeadersDifferingInCase(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{{200, `{"model":"jev-1.14.0","answers":{"q":{"type":"noul","noul":0.9}}}`}}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	e := systemOneEnv(t, srv, router.DefaultSettings(),
		llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
	err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeSystemOne, Route: "/route",
		Body: []byte(`{"model":"jev","state":"text","questions":{"q":{"type":"noul","instructions":"yes?"}},` +
			`"extra_headers":{"Typesafe-Danger-Zone-Images":"true"}}`),
		Header: http.Header{"Typesafe-Danger-Zone-Images": {"false"}}}, httptest.NewRecorder())
	if err != nil {
		t.Fatal(err)
	}
	got := up.requests()
	if len(got) != 1 {
		t.Fatalf("%d calls", len(got))
	}
	if v := got[0].header.Values("Typesafe-Danger-Zone-Images"); !slices.Equal(v, []string{"true, false"}) {
		t.Errorf("upstream got %q", v)
	}
}

// A body that is no JSON object is refused with a failure log but no call id, as LiteLLM's proxy
// answers before it gives the call one; a body that is one but fails the route's own checks has
// neither.
func TestSystemOneUnreadableBody(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		body string
		logs int
	}{{`[]`, 1}, {`null`, 1}, {`"x"`, 1}, {`{not json`, 1}, {`{}`, 0}} {
		up := &scripted{}
		srv := httptest.NewServer(up)
		t.Cleanup(srv.Close)
		e := systemOneEnv(t, srv, router.DefaultSettings(),
			llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
		w, err := e.create(t, hook.CallTypeSystemOne, c.body)
		if err == nil {
			t.Fatalf("%s answered", c.body)
		}
		if id := w.Header().Get("x-litellm-call-id"); id != "" {
			t.Errorf("%s: call id %q", c.body, id)
		}
		e.flush(t)
		if n := len(e.rec.failures); n != c.logs {
			t.Errorf("%s: %d failure logs, want %d", c.body, n, c.logs)
		}
		if n := len(up.requests()); n != 0 {
			t.Errorf("%s: %d upstream calls", c.body, n)
		}
	}
}

// A LocalJev attempt that fails and a TypeSafe fallback that answers: the response and its log
// keep TypeSafe's usage, as TypeSafe billed it, and the call costs TypeSafe's answer and the
// failed attempt's chat call, which its provider billed too.
func TestSystemOneLocalJevFallbackToTypeSafe(t *testing.T) {
	t.Parallel()
	up := &scripted{replies: []scriptedReply{
		{200, openAIChat("I think it is billing.", 300, 10)},
		{200, `{"model":"jev-1.14.0","answers":{"dept":{"type":"choice","choice":"billing","confidence":0.9,"probabilities":{"sales":0.1,"billing":0.9}}},"usage":{"input_tokens":1000,"output_tokens":3,"cost":0.01}}`},
	}}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	none := 0
	deps := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt-mini", ID: "mini-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini", APIKey: "sk", APIBase: srv.URL + "/v1"},
		{ModelName: "jev-local", ID: "local-dep", Provider: llm.ProviderLocalJev, UpstreamModel: "gpt-mini", LocalJev: llm.LocalJev{MalformedRetries: &none}},
		{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key", APIBase: srv.URL},
	})
	rec := &recorder{}
	cbs := callback.NewManager(slog.New(slog.DiscardHandler))
	cbs.Add(rec, callback.EventBoth)
	settings := router.DefaultSettings()
	settings.NumRetries = 0
	r, err := router.New(deps.All(), settings, router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	repo := spend.NewMemory()
	tracker := spend.NewTracker(repo, spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { _ = tracker.Close(context.Background()) })
	e := &env{svc: proxy.New(deps, upstream.New(srv.Client()), nil, cbs, proxy.WithRouter(r), proxy.WithCostMap(cost.Default()),
		proxy.WithSpend(tracker, spend.DefaultHeaders())), rec: rec, cbs: cbs}
	w := httptest.NewRecorder()
	body := strings.Replace(localJevBody, `"model":"jev-local",`, `"model":"jev-local","fallbacks":[{"model":"jev"}],`, 1)
	if err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeSystemOne, Route: "/route", Body: []byte(body), Header: costHeader()}, w); err != nil {
		for _, r := range up.requests() {
			t.Log(r.path, r.body["model"])
		}
		t.Fatal(err)
	}
	if n := len(up.requests()); n != 2 {
		t.Fatalf("%d upstream calls", n)
	}
	usage, _ := decode(t, w.Body.Bytes())["usage"].(map[string]any)
	if usage["input_tokens"] != float64(1000) || usage["output_tokens"] != float64(3) {
		t.Errorf("response usage %v", usage)
	}
	want := 0.01 + 300*1.5e-07 + 10*6e-07
	e.flush(t)
	if len(rec.successes) != 1 {
		t.Fatalf("%d successes", len(rec.successes))
	}
	if p := rec.successes[0].Payload; p.PromptTokens != 1000 || p.CompletionTokens != 3 || !near(p.ResponseCost, want) {
		t.Errorf("logged tokens %d/%d cost %v, want 1000/3 %v", p.PromptTokens, p.CompletionTokens, p.ResponseCost, want)
	}
	if err := tracker.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Spends(t.Context(), []spend.Scope{projectA})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !near(got[0].Amount, want) {
		t.Errorf("spent %v, want %v", got, want)
	}
}

// A System One call refused for its key is logged, whether its body would pass the route's checks
// or not, as LiteLLM logs it before it reads the body: with no message and no requester metadata.
func TestSystemOneRefusedIsLogged(t *testing.T) {
	t.Parallel()
	refusal := &hook.ProxyError{StatusCode: http.StatusUnauthorized, Message: "Authentication Error, No api key passed in."}
	for _, body := range []string{`{}`, `{"model":"jev","questions":{"q":{"type":"noul","instructions":"x"}}}`,
		`{"model":"jev","state":"x","questions":{"q":{"type":"noul","instructions":"x"}}}`} {
		up := &scripted{}
		srv := httptest.NewServer(up)
		t.Cleanup(srv.Close)
		e := systemOneEnv(t, srv, router.DefaultSettings(),
			llm.Deployment{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "ts-key"})
		w := httptest.NewRecorder()
		err := e.svc.Refuse(t.Context(), proxy.CallInput{CallType: hook.CallTypeSystemOne, Route: "/v1/systemone", Body: []byte(body)}, w, refusal)
		if err != refusal {
			t.Errorf("%s: error %v", body, err)
		}
		if v := w.Header().Get("x-litellm-response-cost"); v != "" {
			t.Errorf("%s: response cost %q", body, v)
		}
		e.flush(t)
		if n := len(e.rec.failures); n != 1 {
			t.Errorf("%s: %d failure logs", body, n)
			continue
		}
		p := e.rec.failures[0].Payload
		if model := cmp.Or(p.Model, "none"); strings.Contains(body, `"jev"`) && model != "typesafe/jev-latest" || p.ModelGroup != "" && p.ModelGroup != "jev" {
			t.Errorf("%s: model %s, group %q", body, model, p.ModelGroup)
		}
		if m, _ := json.Marshal(p.Messages); string(m) != `[{"content":"default-message-value","role":"user"}]` {
			t.Errorf("%s: messages %s", body, m)
		}
		if p.Metadata.RequesterMetadata != nil {
			t.Errorf("%s: requester metadata %v", body, p.Metadata.RequesterMetadata)
		}
		if n := len(up.requests()); n != 0 {
			t.Errorf("%s: %d upstream calls", body, n)
		}
	}
}
