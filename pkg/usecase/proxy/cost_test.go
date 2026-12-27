package proxy_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

var pricedDeployments = llm.NewDeployments([]llm.Deployment{
	{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
	{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-sonnet-4-5"},
	// its own prices win over the cost map's
	{ModelName: "custom", ID: "custom-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o",
		Prices: map[string]any{"input_cost_per_token": 1.0, "output_cost_per_token": 2.0}},
	{ModelName: "unknown", ID: "unknown-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "no-such-model"},
})

type costEnv struct {
	*env
	repo    *spend.Memory
	tracker *spend.Tracker
}

func newCostEnv(t *testing.T, opts ...proxy.Option) *costEnv {
	t.Helper()
	return newCostEnvWith(t, nil, opts...)
}

// newCostEnvWith is newCostEnv with the guardrails gs.
func newCostEnvWith(t *testing.T, gs []guardrail.Guardrail, opts ...proxy.Option) *costEnv {
	t.Helper()
	return newCostEnvPricing(t, gs, cost.DefaultPricer(), opts...)
}

// newCostEnvPricing is newCostEnvWith whose tracker prices the calls with p (as the proxy's config
// sets the proxy's adjustments).
func newCostEnvPricing(t *testing.T, gs []guardrail.Guardrail, p cost.Pricer, opts ...proxy.Option) *costEnv {
	t.Helper()
	e := newEnv(t)
	repo := spend.NewMemory()
	tracker := spend.NewTracker(repo, spend.WithFlushInterval(time.Hour), spend.WithPricer(p),
		spend.WithLogger(slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { _ = tracker.Close(context.Background()) })
	r, err := router.New(pricedDeployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }), noWait)
	if err != nil {
		t.Fatal(err)
	}
	opts = append([]proxy.Option{proxy.WithRouter(r), proxy.WithSpend(tracker, spend.DefaultHeaders())}, opts...)
	e.svc = proxy.New(pricedDeployments, e.gw, gs, e.cbs, opts...)
	return &costEnv{env: e, repo: repo, tracker: tracker}
}

// costHeader names the scopes project=a and session=s1.
func costHeader() http.Header {
	return http.Header{
		"X-Meteor-Cost-Keys":    {"project, session"},
		"X-Meteor-Cost-Project": {"a"},
		"X-Meteor-Cost-Session": {"s1"},
	}
}

func (e *costEnv) call(ctx context.Context, ct hook.CallType, body string, h http.Header, w proxy.Sink) error {
	return e.svc.Create(ctx, proxy.CallInput{CallType: ct, Route: "/route", Body: []byte(body), Header: h}, w)
}

// spent is what the scope spent, once the tracker wrote it.
func (e *costEnv) spent(t *testing.T, s spend.Scope) float64 {
	t.Helper()
	if err := e.tracker.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := e.repo.Spends(t.Context(), []spend.Scope{s})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		return 0
	}
	return got[0].Amount
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

var (
	projectA = spend.Scope{Key: "project", Value: "a"}
	sessionS = spend.Scope{Key: "session", Value: "s1"}
)

func TestCallCostIsLoggedAndCounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, model, answered string
		want                  float64
	}{
		// 1000 input tokens at 2.5e-6, 100 output at 1e-5 (the cost map's gpt-4o)
		{"cost map", "gpt", "gpt-4o-2024-08-06", 0.0035},
		{"deployment prices", "custom", "gpt-4o-2024-08-06", 1200},
		// priced as the model the provider says answered
		{"answering model", "unknown", "gpt-4o-2024-08-06", 0.0035},
		{"no price", "unknown", "no-such-model", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newCostEnv(t)
			e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","model":"`+tc.answered+`","output":[],`+
				`"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}`)
			if err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"`+tc.model+`","input":"hi"}`, costHeader(), httptest.NewRecorder()); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			if len(e.rec.successes) != 1 {
				t.Fatalf("successes %d", len(e.rec.successes))
			}
			p := e.rec.successes[0].Payload
			if !near(p.ResponseCost, tc.want) || p.HiddenParams.ResponseCost != p.ResponseCost {
				t.Errorf("logged cost %v (hidden %v), want %v", p.ResponseCost, p.HiddenParams.ResponseCost, tc.want)
			}
			for _, s := range []spend.Scope{projectA, sessionS} {
				if got := e.spent(t, s); !near(got, tc.want) {
					t.Errorf("%s spent %v, want %v", s, got, tc.want)
				}
			}
		})
	}
}

// TestCostIsAdjustedAndItemized discounts and marks up the cost as litellm_settings say, answers
// with LiteLLM's cost headers and logs its breakdown; the scopes count the adjusted cost.
func TestCostIsAdjustedAndItemized(t *testing.T) {
	t.Parallel()
	margin := 0.1
	adjustments := cost.Adjustments{
		Discounts: []cost.Discount{{Key: "openai", Fraction: 0.5}},
		Margins:   []cost.Margin{{Key: "global", Percentage: &margin}},
	}
	e := newCostEnvPricing(t, nil, cost.Pricer{Map: cost.Default(), Adjustments: adjustments}, proxy.WithCostAdjustments(adjustments))
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","model":"gpt-4o","output":[],`+
		`"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":400},"output_tokens":100,`+
		`"output_tokens_details":{"reasoning_tokens":40},"total_tokens":1100}}`)
	w := httptest.NewRecorder()
	if err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"hi"}`, costHeader(), w); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	// 600 fresh input tokens at 2.5e-6, 400 cached at 1.25e-6, 100 output at 1e-5: 0.003, halved, plus 10%
	const original, want = 0.0015 + 0.0005 + 0.001, 0.00165
	h := w.Header()
	for name, value := range map[string]string{
		"x-litellm-response-cost":                 "0.00165",
		"x-litellm-response-cost-original":        "0.003",
		"x-litellm-response-cost-discount-amount": "0.0015",
		"x-litellm-response-cost-margin-amount":   "0.00015000000000000001",
		"x-litellm-response-cost-margin-percent":  "0.1",
		"x-litellm-response-cost-input":           "0.0015",
		"x-litellm-response-cost-output":          "0.001",
		"x-litellm-response-cost-cache-read":      "0.0005",
		"x-litellm-response-cost-reasoning":       "0.0004",
		"x-litellm-response-cost-tool-usage":      "0.0",
	} {
		if got := h.Get(name); got != value {
			t.Errorf("%s: %q, want %q", name, got, value)
		}
	}
	if got := h.Get("x-litellm-response-cost-cache-creation"); got != "" {
		t.Errorf("cache creation header %q", got)
	}
	p := e.rec.successes[0].Payload
	b := p.CostBreakdown
	if !near(p.ResponseCost, want) || b == nil || b.TotalCost != p.ResponseCost || !near(b.OriginalCost, original) ||
		b.DiscountPercent != 0.5 || b.MarginPercent != 0.1 || b.CacheReadCost == nil || b.ReasoningCost == nil {
		t.Errorf("logged cost %v, breakdown %+v", p.ResponseCost, b)
	}
	if got := e.spent(t, projectA); !near(got, want) {
		t.Errorf("spent %v, want %v", got, want)
	}
}

func TestCallWithoutCostHeadersCountsNowhere(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","output":[],"usage":{"input_tokens":10,"output_tokens":1,"total_tokens":11}}`)
	if err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"hi"}`, nil, httptest.NewRecorder()); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if p := e.rec.successes[0].Payload; p.ResponseCost <= 0 {
		t.Errorf("logged cost %v", p.ResponseCost)
	}
	if _, total, _ := e.repo.ListSpends(t.Context(), spend.Filter{}); total != 0 {
		t.Errorf("%d spends", total)
	}
}

func TestBudgetExceededRefusesTheCall(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	if _, err := e.repo.SetLimit(t.Context(), spend.Limit{Key: "session", MaxBudget: 0.01}); err != nil {
		t.Fatal(err)
	}
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","output":[],"usage":{"input_tokens":4000,"output_tokens":0,"total_tokens":4000}}`)
	body := `{"model":"gpt","input":"hi"}`
	// 0.01 of the session's 0.01: the first call is let through, the next, once the spend is
	// written, is not
	if err := e.call(t.Context(), hook.CallTypeResponses, body, costHeader(), httptest.NewRecorder()); err != nil {
		t.Fatal(err)
	}
	if err := e.tracker.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	err := e.call(t.Context(), hook.CallTypeResponses, body, costHeader(), httptest.NewRecorder())
	pe, ok := errors.AsType[*hook.ProxyError](err)
	if !ok || pe.StatusCode != 400 || pe.Type != "budget_exceeded" || pe.Class != "BudgetExceededError" ||
		!strings.HasPrefix(pe.Message, "Budget has been exceeded! session=s1 Current cost: 0.01") {
		t.Fatalf("err = %#v", err)
	}
	e.gw.mu.Lock()
	sent := len(e.gw.reqs)
	e.gw.mu.Unlock()
	if sent != 1 {
		t.Errorf("%d calls sent upstream", sent)
	}
	// another session has a budget of its own
	h := costHeader()
	h.Set("X-Meteor-Cost-Session", "s2")
	if err := e.call(t.Context(), hook.CallTypeResponses, body, h, httptest.NewRecorder()); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.ErrorInformation.ErrorClass != "BudgetExceededError" {
		t.Errorf("failures %d", len(e.rec.failures))
	}
}

func TestCostKeyWithoutValueIsRefused(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	h := costHeader()
	h.Del("X-Meteor-Cost-Session")
	err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"hi"}`, h, httptest.NewRecorder())
	if pe, ok := errors.AsType[*hook.ProxyError](err); !ok || pe.StatusCode != 400 || !strings.Contains(pe.Message, "x-meteor-cost-session") {
		t.Fatalf("err = %v", err)
	}
}

// readCounter is a provider's stream body that counts what was read of it.
type readCounter struct {
	r      io.Reader
	read   int
	closed bool
}

func (b *readCounter) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.read += n
	return n, err
}

func (b *readCounter) Close() error { b.closed = true; return nil }

// A client that leaves a stream does not stop the provider, which bills the whole answer: the rest of
// the stream is read, and its cost counted.
func TestClientGoneStreamIsReadToTheEnd(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	body := &readCounter{r: strings.NewReader(anthropicStream)}
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}, nil
	}
	err := e.call(t.Context(), hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, costHeader(), failingSink{httptest.NewRecorder()})
	if err != nil {
		t.Fatal(err)
	}
	if body.read != len(anthropicStream) || !body.closed {
		t.Fatalf("read %d of %d bytes, closed %v", body.read, len(anthropicStream), body.closed)
	}
	// 4 input tokens at 3e-6, 6 output at 1.5e-5 (the message_delta's, the last event)
	want := 4*3e-6 + 6*1.5e-5
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("failures %d, successes %d", len(e.rec.failures), len(e.rec.successes))
	}
	if p := e.rec.failures[0].Payload; !near(p.ResponseCost, want) {
		t.Errorf("logged cost %v, want %v", p.ResponseCost, want)
	}
	if got := e.spent(t, projectA); !near(got, want) {
		t.Errorf("spent %v, want %v", got, want)
	}
}

// A client that leaves before the answer does not cancel the call: the answer is read and counted.
func TestClientGoneBeforeTheAnswerIsCounted(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	e.gw.reply = func(upstream context.Context, _ llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		cancel() // the client leaves while the provider answers
		if upstream.Err() != nil {
			return nil, upstream.Err()
		}
		return reply(200, "application/json", `{"id":"resp_1","object":"response","output":[],"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}`)(upstream, llm.UpstreamRequest{})
	}
	if err := e.call(ctx, hook.CallTypeResponses, `{"model":"gpt","input":"hi"}`, costHeader(), httptest.NewRecorder()); err != nil {
		t.Fatal(err)
	}
	if got := e.spent(t, projectA); !near(got, 0.0035) {
		t.Errorf("spent %v", got)
	}
}

// TestResponsesStreamEndsWithItsCost writes the bill into the usage of the stream's last event, as
// LiteLLM does; a stream sends no cost header (its cost is not known when its header goes out), and
// the log prices the response as the provider sent it.
func TestResponsesStreamEndsWithItsCost(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	stream := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-4o\",\"status\":\"in_progress\",\"output\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"m\",\"output_index\":0,\"content_index\":0,\"delta\":\"hi\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-4o\",\"status\":\"completed\",\"output\":[]," +
		"\"usage\":{\"input_tokens\":1000,\"output_tokens\":100,\"total_tokens\":1100}}}\n\n"
	e.gw.reply = reply(200, "text/event-stream", stream)
	w := httptest.NewRecorder()
	if err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true}`, costHeader(), w); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if !strings.Contains(w.Body.String(), `"cost":0.0035`) {
		t.Errorf("no cost in the last event:\n%s", w.Body.String())
	}
	// the stream's header goes before its cost is known: the breakdown of a call priced at zero
	if got := w.Header().Get("x-litellm-response-cost"); got != "" {
		t.Errorf("cost header %q on a stream", got)
	}
	for _, name := range []string{"original", "discount-amount", "margin-amount", "margin-percent", "input", "output", "tool-usage"} {
		if got := w.Header().Get("x-litellm-response-cost-" + name); got != "0.0" {
			t.Errorf("%s header %q on a stream", name, got)
		}
	}
	p := e.rec.successes[0].Payload
	if !near(p.ResponseCost, 0.0035) || p.CostBreakdown == nil {
		t.Errorf("logged cost %v, breakdown %+v", p.ResponseCost, p.CostBreakdown)
	}
	if got := e.spent(t, projectA); !near(got, 0.0035) {
		t.Errorf("spent %v", got)
	}
}

func TestUnpricedCallLogsAZeroBreakdown(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","model":"no-such-model","output":[],`+
		`"usage":{"input_tokens":10,"output_tokens":1,"total_tokens":11}}`)
	w := httptest.NewRecorder()
	if err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"unknown","input":"hi"}`, costHeader(), w); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if got := w.Header().Get("x-litellm-response-cost"); got != "" {
		t.Errorf("cost header %q for a call no price is known for", got)
	}
	p := e.rec.successes[0].Payload
	if p.ResponseCost != 0 || p.CostBreakdown == nil || *p.CostBreakdown != (cost.Breakdown{}) {
		t.Errorf("logged cost %v, breakdown %+v", p.ResponseCost, p.CostBreakdown)
	}
}

func TestFailedCallAnswersACostOfZero(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	e.gw.reply = reply(500, "application/json", `{"error":{"message":"boom","type":"server_error"}}`)
	w := httptest.NewRecorder()
	if err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"hi"}`, costHeader(), w); err == nil {
		t.Fatal("no error")
	}
	if got := w.Header().Get("x-litellm-response-cost"); got != "0" {
		t.Errorf("cost header %q", got)
	}
	e.flush(t)
	if len(e.rec.failures) == 0 || e.rec.failures[0].Payload.CostBreakdown != nil {
		t.Errorf("failure logged with a breakdown")
	}
}

// refusing is a post-call hook that refuses every response.
type refusing struct{}

func (refusing) PostCallSuccess(context.Context, *hook.Request, map[string]any) error {
	return &hook.HTTPError{StatusCode: http.StatusForbidden, Detail: "no"}
}

// A response the proxy does not hand over was still billed by the provider: its cost counts.
func TestRefusedResponseIsCounted(t *testing.T) {
	t.Parallel()
	const usage = `"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}`
	body := `{"id":"resp_1","object":"response","model":"gpt-4o","output":[],` + usage + `}`
	stream := "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-4o\",\"status\":\"completed\",\"output\":[]," + usage + "}}\n\n"
	block := &guard{base: guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}},
		apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
			return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "blocked"}
		}}
	for _, c := range []struct {
		name    string
		gs      []guardrail.Guardrail
		hook    bool
		stream  bool
		wantErr bool
	}{
		{name: "guardrail", gs: []guardrail.Guardrail{block}},
		{name: "guardrail-stream", gs: []guardrail.Guardrail{block}, stream: true},
		{name: "hook", hook: true, wantErr: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newCostEnvWith(t, c.gs)
			if c.hook {
				e.cbs.Add(refusing{}, callback.EventBoth)
			}
			req := `{"model":"gpt","input":"hi"}`
			e.gw.reply = reply(200, "application/json", body)
			if c.stream {
				req = `{"model":"gpt","input":"hi","stream":true}`
				e.gw.reply = reply(200, "text/event-stream", stream)
			}
			err := e.call(t.Context(), hook.CallTypeResponses, req, costHeader(), httptest.NewRecorder())
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v", err)
			}
			e.flush(t)
			if got := e.spent(t, projectA); !near(got, 0.0035) {
				t.Errorf("spent %v, want 0.0035", got)
			}
		})
	}
}

// A stream a fallback continued after its text costs what both deployments streamed: the cut's
// prompt and text as counted, on its deployment, and the fallback's answer.
func TestContinuedStreamCountsEveryDeployment(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t, proxy.WithTokenCounter(tokens.NewCounter(func(s string) int { return len(s) })))
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup),
	)
	body := `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["custom"]}`
	if err := e.call(t.Context(), hook.CallTypeResponses, body, costHeader(), httptest.NewRecorder()); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	// the fallback's own prices: 7 input tokens at 1, 2 output tokens at 2
	const fallback = 11.0
	// gpt-4o's text, "Hello", is 5 tokens at 1e-5 on top of the prompt's
	got := e.spent(t, projectA)
	if cut := got - fallback; cut < 5e-5-1e-12 || cut > 1e-3 {
		t.Errorf("spent %v: the cut stream cost %v", got, cut)
	}
}

// A read of a stored response costs nothing, as LiteLLM prices it: its usage is the create's. A
// background response's create billed nothing, so its read is priced, and charged once.
func TestStoredResponseReadsAreChargedOnce(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	const usage = `"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}`
	read := func(t *testing.T, ct hook.CallType, body string) {
		t.Helper()
		e.gw.reply = reply(200, "application/json", body)
		id := llm.EncodeResponseID("openai", "gpt-dep", "resp_1")
		in := proxy.OpInput{CallType: ct, Method: http.MethodGet, ResponseID: id, Header: costHeader()}
		if err := e.svc.ResponsesOp(t.Context(), in, httptest.NewRecorder()); err != nil {
			t.Fatal(err)
		}
		// logged in the background: in the order of the reads
		e.flush(t)
	}
	read(t, hook.CallTypeGetResponses, `{"id":"resp_1","object":"response","model":"gpt-4o","status":"completed","output":[],`+usage+`}`)
	background := `{"id":"resp_1","object":"response","model":"gpt-4o","status":"completed","background":true,"output":[],` + usage + `}`
	read(t, hook.CallTypeGetResponses, background)
	read(t, hook.CallTypeGetResponses, background)
	e.flush(t)
	if len(e.rec.successes) != 3 {
		t.Fatalf("%d reads logged", len(e.rec.successes))
	}
	if p := e.rec.successes[0].Payload; p.ResponseCost != 0 || p.CostBreakdown != nil {
		t.Errorf("a read logged at %v with %+v", p.ResponseCost, p.CostBreakdown)
	}
	for _, ev := range e.rec.successes[1:] {
		if p := ev.Payload; !near(p.ResponseCost, 0.0035) || p.CostBreakdown == nil {
			t.Errorf("a background read logged at %v with %+v", p.ResponseCost, p.CostBreakdown)
		}
	}
	if got := e.spent(t, projectA); !near(got, 0.0035) {
		t.Errorf("spent %v, want the background response's 0.0035 once", got)
	}
}

// TestKeyBoundScopesAreCounted: a virtual key whose metadata binds cost scopes counts every call
// against them, and a call may not name another value for them, nor a key the binding does not list.
func TestKeyBoundScopesAreCounted(t *testing.T) {
	t.Parallel()
	team := spend.Scope{Key: "team", Value: "t1"}
	auth := hook.UserAPIKeyAuth{KeyMetadata: map[string]any{
		spend.MetadataScopes:     map[string]any{"team": "t1"},
		spend.MetadataHeaderKeys: []any{"session", "team"},
	}}
	e := newCostEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","model":"gpt-4o-2024-08-06","output":[],`+
		`"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}`)
	call := func(h http.Header) error {
		return e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeResponses, Route: "/route",
			Body: []byte(`{"model":"gpt","input":"hi"}`), Header: h, Auth: auth}, httptest.NewRecorder())
	}
	// without cost headers, and naming the session
	if err := call(nil); err != nil {
		t.Fatal(err)
	}
	if err := call(http.Header{"X-Meteor-Cost-Keys": {"session, team"}, "X-Meteor-Cost-Session": {"s1"}, "X-Meteor-Cost-Team": {"t1"}}); err != nil {
		t.Fatal(err)
	}
	if got := e.spent(t, team); !near(got, 0.007) {
		t.Errorf("team spent %v, want 0.007", got)
	}
	if got := e.spent(t, sessionS); !near(got, 0.0035) {
		t.Errorf("session spent %v, want 0.0035", got)
	}
	for name, h := range map[string]http.Header{
		"another team": {"X-Meteor-Cost-Keys": {"team"}, "X-Meteor-Cost-Team": {"t2"}},
		"unlisted key": {"X-Meteor-Cost-Keys": {"project"}, "X-Meteor-Cost-Project": {"a"}},
	} {
		err := call(h)
		if pe, ok := errors.AsType[*hook.ProxyError](err); !ok || pe.StatusCode != http.StatusForbidden || pe.Type != "auth_error" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// a read of a stored response is refused as a call is, not charged to no scope
	op := proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet,
		ResponseID: llm.EncodeResponseID("openai", "gpt-dep", "resp_1"), Auth: auth,
		Header: http.Header{"X-Meteor-Cost-Keys": {"team"}, "X-Meteor-Cost-Team": {"t2"}}}
	if pe, ok := errors.AsType[*hook.ProxyError](e.svc.ResponsesOp(t.Context(), op, httptest.NewRecorder())); !ok || pe.StatusCode != http.StatusForbidden {
		t.Errorf("read naming another team: %v", pe)
	}
	e.gw.mu.Lock()
	sent := len(e.gw.reqs)
	e.gw.mu.Unlock()
	if sent != 2 {
		t.Errorf("%d calls sent upstream, want 2", sent)
	}
	// a team over its budget refuses the key's calls, whatever they name
	if _, err := e.repo.SetLimit(t.Context(), spend.Limit{Key: "team", Value: "t1", MaxBudget: 0.007}); err != nil {
		t.Fatal(err)
	}
	e.tracker.Forget(team)
	if pe, ok := errors.AsType[*hook.ProxyError](call(nil)); !ok || pe.Type != "budget_exceeded" {
		t.Errorf("over budget: %v", pe)
	}
}

// TestMaskedStreamCostsTheSame prices a stream that a post_call guardrail masked by the usage its provider reported,
// not by that of the final event the client gets: this holds the proxy's own cost, and the tokens of the stream that a
// fallback continued, which are billed on their own.
func TestMaskedStreamCostsTheSame(t *testing.T) {
	t.Parallel()
	half := cost.Adjustments{Discounts: []cost.Discount{{Key: "openai", Fraction: 0.5}}}
	cut := sseBody(append(append(slices.Clone(responsesStart), responsesText...),
		`{"type":"response.failed","sequence_number":5,"response":{"id":"resp_a","object":"response","status":"failed","model":"gpt-4o","output":[],"error":{"code":"server_error","message":"boom"},"usage":{"input_tokens":100000,"output_tokens":100,"total_tokens":100100}}}`)...)
	for name, streams := range map[string][]string{"discount": {responsesBackup}, "continued": {cut, responsesBackup}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logged [2]*callback.StandardLoggingPayload
			for i, apply := range []func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error){
				func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) { return in, nil }, upper,
			} {
				g := &guard{base: guardrail.Base{Name: "g", DefaultOn: true, MaskResponseContent: true, Mode: guardrail.Mode{guardrail.PostCall}}, apply: apply}
				e := newCostEnvPricing(t, []guardrail.Guardrail{g}, cost.Pricer{Map: cost.Default(), Adjustments: half}, proxy.WithCostAdjustments(half))
				var answers []func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
				for _, s := range streams {
					answers = append(answers, reply(200, "text/event-stream", s))
				}
				e.gw.reply = replies(answers...)
				if err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["custom"]}`, costHeader(), httptest.NewRecorder()); err != nil {
					t.Fatal(err)
				}
				e.flush(t)
				if len(e.rec.successes) != 1 {
					t.Fatalf("%d successes", len(e.rec.successes))
				}
				logged[i] = e.rec.successes[0].Payload
			}
			if plain, masked := logged[0], logged[1]; plain.ResponseCost <= 0 || masked.ResponseCost != plain.ResponseCost || masked.TotalTokens != plain.TotalTokens {
				t.Errorf("masked: %v for %d tokens, else %v for %d", masked.ResponseCost, masked.TotalTokens, plain.ResponseCost, plain.TotalTokens)
			}
		})
	}
}
