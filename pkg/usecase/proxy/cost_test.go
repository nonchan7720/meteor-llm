package proxy_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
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

func newCostEnv(t *testing.T) *costEnv {
	t.Helper()
	e := newEnv(t)
	repo := spend.NewMemory()
	tracker := spend.NewTracker(repo, spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { _ = tracker.Close(context.Background()) })
	r, err := router.New(pricedDeployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(pricedDeployments, e.gw, nil, e.cbs, proxy.WithRouter(r), proxy.WithSpend(tracker, spend.DefaultHeaders()))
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

func TestCallWithoutCostHeadersCountsNowhere(t *testing.T) {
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
	e := newCostEnv(t)
	if _, err := e.repo.SetLimit(t.Context(), spend.Limit{Key: "session", MaxBudget: 0.01}); err != nil {
		t.Fatal(err)
	}
	e.gw.reply = reply(200, "application/json", `{"id":"resp_1","object":"response","output":[],"usage":{"input_tokens":4000,"output_tokens":0,"total_tokens":4000}}`)
	body := `{"model":"gpt","input":"hi"}`
	// 0.01 of the session's 0.01: the first call is let through, the next is not
	if err := e.call(t.Context(), hook.CallTypeResponses, body, costHeader(), httptest.NewRecorder()); err != nil {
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
