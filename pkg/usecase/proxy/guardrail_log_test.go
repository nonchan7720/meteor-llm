package proxy_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

var errUnreached = &hook.ServiceError{Service: "down", StatusCode: http.StatusInternalServerError, Message: "no route", Unreached: true}

// scanner is a logging_only guardrail that keeps what it is given to check.
type scanner struct {
	guard
	mu   sync.Mutex
	seen []string
}

func newScanner() *scanner {
	s := &scanner{}
	s.guard = guard{base: guardrail.Base{Name: "log", DefaultOn: true, Mode: guardrail.Mode{guardrail.LoggingOnly}},
		apply: func(in guardrail.Inputs, it guardrail.InputType) (guardrail.Inputs, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.seen = append(s.seen, string(it)+":"+strings.Join(in.Texts, "|"))
			return in, nil
		}}
	return s
}

func (s *scanner) scanned() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.seen, " ")
}

// failingGuard is a guardrail of mode that ends every check with err.
func failingGuard(mode guardrail.EventHook, err error) *guard {
	return &guard{base: guardrail.Base{Name: "down", DefaultOn: true, Mode: guardrail.Mode{mode}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) { return in, err }}
}

// A call whose guardrail could not be reached before the model answered is refused and not logged, as in
// LiteLLM. A stream whose answer it could not check is refused as well, but logged as the success it was;
// what a guardrail refuses of a stream is a failure. The logging_only guardrails check the request of both.
func TestStreamWithoutVerdict(t *testing.T) {
	t.Parallel()
	const answer = `"output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"secret"}]}]`
	responses := `data: {"type":"response.completed","response":{"id":"resp_1","status":"completed",` + answer + "}}\n\n"
	chat := `data: {"id":"c","choices":[{"index":0,"delta":{"content":"secret"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	calls := map[hook.CallType][2]string{
		hook.CallTypeResponses:         {`{"model":"gpt","stream":true,"input":"q"}`, responses},
		hook.CallTypeCompletion:        {`{"model":"gpt","stream":true,"messages":[{"role":"user","content":"q"}]}`, chat},
		hook.CallTypeAnthropicMessages: {`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"q"}]}`, anthropicStream},
	}
	for _, c := range []struct {
		name                string
		mode                guardrail.EventHook
		err                 error
		successes, failures int
		scanned             string
	}{
		{"unreachable before the call", guardrail.PreCall, errUnreached, 0, 0, ""},
		{"unreachable during the call", guardrail.DuringCall, errUnreached, 0, 0, ""},
		{"unreachable after the call", guardrail.PostCall, errUnreached, 1, 0, "request:q"},
		{"blocked", guardrail.PostCall, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}, 0, 1, "request:q"},
		{"answered in its place", guardrail.PostCall, &hook.ModifyResponseError{Message: "no"}, 1, 0, "request:q response:secret"},
	} {
		for ct, call := range calls {
			t.Run(c.name+"/"+string(ct), func(t *testing.T) {
				t.Parallel()
				s := newScanner()
				e := newEnv(t, failingGuard(c.mode, c.err), s)
				e.gw.reply = reply(http.StatusOK, "text/event-stream", call[1])
				w, err := e.create(t, ct, call[0])
				if strings.Contains(w.Body.String(), "secret") {
					t.Errorf("the client got the answer: %s", w.Body)
				}
				if c.err == error(errUnreached) && err == nil && !strings.HasPrefix(w.Body.String(), "event: response.failed\n") {
					t.Errorf("answered %s", w.Body)
				}
				if tried := w.Header().Get("x-litellm-attempted-retries"); c.mode == guardrail.PostCall && tried != "0" {
					t.Errorf("%q attempted retries", tried)
				}
				e.flush(t)
				if len(e.rec.successes) != c.successes || len(e.rec.failures) != c.failures {
					t.Errorf("%d successes and %d failures logged", len(e.rec.successes), len(e.rec.failures))
				}
				if got := s.scanned(); got != c.scanned {
					t.Errorf("scanned %q, want %q", got, c.scanned)
				}
			})
		}
	}
}

// A cached Chat Completions stream that a guardrail refuses is logged with the price the cache saved.
func TestRefusedStreamHitIsPriced(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 0, &guard{base: guardrail.Base{Name: "b", Mode: guardrail.Mode{guardrail.PostCall}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
			return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}
		}})
	e.gw.reply = reply(http.StatusOK, "text/event-stream",
		`data: {"id":"c","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"secret"},"finish_reason":"stop"}]}`+"\n\n"+
			`data: {"id":"c","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100}}`+"\n\ndata: [DONE]\n\n")
	const body = `{"model":"gpt","stream":true,"messages":[{"role":"user","content":"q"}]`
	e.callAs(t, hook.CallTypeCompletion, "/v1/chat/completions", "key", body+"}", nil)
	e.store.wait(t, 1)
	err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeCompletion, Route: "/v1/chat/completions", Header: http.Header{},
		Body: []byte(body + `,"guardrails":["b"]}`), Auth: hook.UserAPIKeyAuth{APIKeyHash: "key"}}, httptest.NewRecorder())
	if err == nil || e.upstreamCalls() != 1 {
		t.Fatalf("err %v after %d upstream calls", err, e.upstreamCalls())
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || !near(e.rec.failures[0].Payload.ResponseCost, 0.0035) {
		t.Errorf("logged %d failures: %+v", len(e.rec.failures), e.rec.failures[0].Payload.ResponseCost)
	}
}
