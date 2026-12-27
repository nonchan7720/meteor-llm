package proxy_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

var responsesDone = sseBody(
	`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_up","object":"response","created_at":123,"status":"completed","model":"gpt-4o","output":[]}}`)

// TestResponsesStreamEnd: a provider's Responses stream is whole once its terminal event came, and
// failed without one, whichever API the client called.
func TestResponsesStreamEnd(t *testing.T) {
	t.Parallel()
	const early = "openai closed the responses stream before any terminal event"
	dropped := &llm.ReadError{Kind: llm.ReadIncomplete}
	for _, tt := range []struct {
		name, events string
		err          error
		// class is the logged failure's, "" for a success; failure what the client is told
		class, failure string
		calls          int
	}{
		{"closed early", responsesHead, nil, "APIConnectionError", early, 1},
		{"closed at once", "", nil, "APIConnectionError", early, 3},
		{"done early", responsesHead + "data: [DONE]\n\n" + responsesDone, nil, "APIConnectionError", early, 1},
		{"dropped at the end", responsesHead + responsesDone, dropped, "", "", 1},
		{"unreadable events", "data: {no\n\n" + responsesHead + "data: [1]\n\ndata: null\n\n" + responsesDone + "data: [DONE]\n\n", nil, "", "", 1},
		{"untyped error", responsesHead + `data: {"error":{"message":"boom"}}` + "\n\n", nil, "MidStreamFallbackError", "boom", 1},
		{"untyped error at once", `data: {"error":"odd"}` + "\n\n", nil, "MidStreamFallbackError", "Response API in-stream error", 3},
	} {
		for ct, body := range map[hook.CallType]string{
			hook.CallTypeResponses:         `{"model":"gpt","input":"hi","stream":true}`,
			hook.CallTypeAnthropicMessages: `{"model":"gpt","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"stream":true}`,
		} {
			e := newEnv(t)
			e.gw.reply = reply(200, "text/event-stream", tt.events)
			if tt.err != nil {
				e.gw.reply = failingAfter(tt.events, tt.err)
			}
			w, err := e.create(t, ct, body)
			if err != nil {
				t.Fatalf("%s %s: %v", tt.name, ct, err)
			}
			e.flush(t)
			out := w.Body.String()
			failed := strings.Contains(out, "event: response.failed") || strings.Contains(out, "event: error")
			if failed != (tt.class != "") || !strings.Contains(out, tt.failure) || strings.Contains(out, "data: [") || len(e.gw.reqs) != tt.calls {
				t.Errorf("%s %s: %d calls, answered\n%s", tt.name, ct, len(e.gw.reqs), out)
			}
			if tt.class == "" {
				if len(e.rec.failures) != 0 || len(e.rec.successes) != 1 {
					t.Errorf("%s %s: logged %d failures", tt.name, ct, len(e.rec.failures))
				}
				continue
			}
			// the attempts of a call log one failure
			if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.ErrorInformation.ErrorClass != tt.class {
				t.Errorf("%s %s: logged %d failures, %+v", tt.name, ct, len(e.rec.failures), e.rec.failures[0].Payload.ErrorInformation)
			}
		}
	}
}

// TestResponsesStreamUsage: a response that ended without usage has LiteLLM's estimate of it.
func TestResponsesStreamUsage(t *testing.T) {
	t.Parallel()
	usage := regexp.MustCompile(`"input_tokens":[1-9]\d*,"output_tokens":3\b`)
	for ct, body := range map[hook.CallType]string{
		hook.CallTypeResponses:         `{"model":"gpt","input":"hi","stream":true}`,
		hook.CallTypeAnthropicMessages: `{"model":"gpt","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"stream":true}`,
	} {
		e := countedEnv(t)
		e.gw.reply = reply(200, "text/event-stream", responsesHead+responsesDone)
		w, err := e.create(t, ct, body)
		if err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		if !usage.MatchString(w.Body.String()) {
			t.Errorf("%s: no estimate in\n%s", ct, w.Body.String())
		}
		p := e.rec.successes[0].Payload
		if p.PromptTokens == 0 || p.CompletionTokens != len("hel") || p.Metadata.UsageObject["prompt_tokens_details"] != nil {
			t.Errorf("%s: logged %v", ct, p.Metadata.UsageObject)
		}
	}
}

// TestLifecycleOfTheFallenBackFrom: a Responses stream whose fallback failed with nothing sent begins
// with the events of the stream it fell back from, and its failure is of that response.
func TestLifecycleOfTheFallenBackFrom(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		group    string
		fallback func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		code     string
	}{
		"dropped": {"claude", failingAfter("", &llm.ReadError{Kind: llm.ReadIncomplete}), "server_error"},
		"failed": {"claude", reply(200, "text/event-stream",
			sseBody(`{"type":"error","error":{"type":"overloaded_error","message":"no"}}`)), "server_error"},
		// a failure no other deployment would serve
		"rejected": {"bedrock-nova", reply(200, "text/event-stream",
			"event: exception\ndata: {\"exceptionType\":\"validationException\",\"message\":\"no\",\"body\":\"{}\"}\n\n"), "invalid_request_error"},
	} {
		e := newEnv(t)
		created := sseBody(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_up","object":"response","created_at":123,"status":"in_progress","model":"gpt-4o","output":[]}}`)
		n := 0
		e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			n++
			if n == 1 {
				return failingAfter(created, &llm.ReadError{Kind: llm.ReadIncomplete})(ctx, req)
			}
			return tt.fallback(ctx, req)
		}
		w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["`+tt.group+`"]}`)
		if err != nil {
			t.Fatal(err)
		}
		got := events(t, w.Body.String())
		if n != 2 || len(got) != 2 {
			t.Fatalf("%s: %d calls, answered\n%s", name, n, w.Body.String())
		}
		first, last := got[0]["response"].(map[string]any), got[1]["response"].(map[string]any)
		if got[1]["type"] != "response.failed" || got[1]["sequence_number"] != 1.0 || last["id"] != first["id"] || last["created_at"] != 123.0 ||
			last["error"].(map[string]any)["code"] != tt.code {
			t.Errorf("%s: answered\n%s", name, w.Body.String())
		}
	}
}

// leavingSink is a client that goes away once the event at comes.
type leavingSink struct {
	*httptest.ResponseRecorder
	at   string
	gone bool
}

func (s *leavingSink) Write(p []byte) (int, error) {
	if s.gone = s.gone || strings.Contains(string(p), "event: "+s.at+"\n"); s.gone {
		return 0, errors.New("broken pipe")
	}
	return s.ResponseRecorder.Write(p)
}

// TestClientGoneFromATranslatedStream: a client that leaves a translated stream, while it goes on or as its
// last events go out, leaves a whole answer, which the provider billed.
func TestClientGoneFromATranslatedStream(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"response.output_text.delta", "response.output_text.done", "response.completed"} {
		e := newCostEnv(t)
		e.gw.reply = reply(200, "text/event-stream", anthropicStream)
		err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"claude","input":"hi","stream":true}`, costHeader(),
			&leavingSink{ResponseRecorder: httptest.NewRecorder(), at: at})
		if err != nil {
			t.Fatal(err)
		}
		// 4 input tokens at 3e-6, 6 output at 1.5e-5
		want := 4*3e-6 + 6*1.5e-5
		if got := e.spent(t, projectA); !near(got, want) {
			t.Errorf("gone at %s: spent %v, want %v", at, got, want)
		}
		e.flush(t)
		if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
			t.Fatalf("gone at %s: %d failures, %d successes", at, len(e.rec.failures), len(e.rec.successes))
		}
		if p := e.rec.failures[0].Payload; !near(p.ResponseCost, want) || !strings.Contains(p.ErrorInformation.ErrorMessage, "client gone") {
			t.Errorf("gone at %s: logged %v for %q, want %v", at, p.ResponseCost, p.ErrorInformation.ErrorMessage, want)
		}
	}
}

// TestGuardedStreamFailsWithItsEvents: a Responses stream a post_call guardrail checks is answered with its
// failure when no retry served the call.
func TestGuardedStreamFailsWithItsEvents(t *testing.T) {
	t.Parallel()
	e := newEnv(t, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}, apply: upper})
	n := 0
	e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		if n++; n == 1 {
			created := sseBody(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_up","object":"response","created_at":123,"status":"in_progress","model":"gpt-4o","output":[]}}`)
			return failingAfter(created, &llm.ReadError{Kind: llm.ReadIncomplete})(ctx, req)
		}
		return reply(500, "application/json", `{"error":{"message":"boom"}}`)(ctx, req)
	}
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if out := w.Body.String(); n < 2 || !strings.HasPrefix(out, "event: response.created") || !strings.Contains(out, "event: response.failed") {
		t.Errorf("%d calls, answered\n%s", n, out)
	}
}
