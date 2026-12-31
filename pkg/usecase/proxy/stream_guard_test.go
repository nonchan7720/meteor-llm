package proxy_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

const (
	messagesRetried = `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`
	messagesDown    = `{"type":"error","error":{"type":"api_error","message":"down"}}`
)

var messagesOverloaded = sseBody(
	`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
	`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
)

// A stream that failed before output and whose retry is refused ends with the failure: the events
// held for a post_call guardrail go out once it let them through, with the headers of a stream.
func TestRefusedRetryIsWrittenPastGuard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, down, stream, want string
		ct                             hook.CallType
	}{
		{"responses", `{"model":"gpt","input":"hi","stream":true,"num_retries":1}`, `{"error":{"message":"down"}}`,
			sseBody(append(slices.Clone(responsesStart), responsesServerError)...),
			"response.created response.in_progress response.failed", hook.CallTypeResponses},
		{"messages", messagesRetried, messagesDown, messagesOverloaded, "message_start error", hook.CallTypeAnthropicMessages},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen []string
			e := guardedEnv(t, postCall(&seen, ""))
			e.gw.reply = replies(reply(200, "text/event-stream", tc.stream), reply(500, "application/json", tc.down))
			w, err := e.create(t, tc.ct, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if got := clientTypes(t, w.Body.String()); w.Code != 200 || got != tc.want {
				t.Errorf("client stream %d %q, want %s", w.Code, got, tc.want)
			}
			if w.Header().Get("x-litellm-model-id") == "" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
				t.Errorf("headers %v", w.Header())
			}
		})
	}
}

// A JSON answer that breaks off after a stream's message_start went out ends the stream with the failure.
func TestBrokenAnswerEndsStartedStream(t *testing.T) {
	t.Parallel()
	for name, guards := range map[string]bool{"plain": false, "guarded": true} {
		e := routedEnv(t, router.DefaultSettings())
		if guards {
			var seen []string
			e = guardedEnv(t, postCall(&seen, ""))
		}
		e.gw.reply = replies(reply(200, "text/event-stream", messagesOverloaded), func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(io.MultiReader(strings.NewReader(`{"id":"msg_2",`), failReader{io.ErrUnexpectedEOF}))}, nil
		})
		w, err := e.create(t, hook.CallTypeAnthropicMessages, messagesRetried)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := clientTypes(t, w.Body.String()); w.Code != 200 || got != "message_start error" {
			t.Errorf("%s: client stream %d %q", name, w.Code, got)
		}
		e.flush(t)
		if len(e.rec.failures) != 2 || len(e.rec.successes) != 0 {
			t.Errorf("%s: %d failures, %d successes logged", name, len(e.rec.failures), len(e.rec.successes))
		}
	}
}

// The error a failure hook returns takes the place of the one that ends the stream; the log keeps the
// call's own.
func TestStartedStreamEndsWithTheHooksError(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.rec.failWith = &hook.HTTPError{StatusCode: 418, Detail: "replaced"}
	e.gw.reply = replies(reply(200, "text/event-stream", sseBody(append(slices.Clone(responsesStart), responsesServerError)...)),
		reply(500, "application/json", `{"error":{"message":"down"}}`))
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if b := w.Body.String(); !strings.Contains(b, "replaced") || !strings.Contains(b, "invalid_request_error") || strings.Contains(b, "down") {
		t.Errorf("client stream %s", b)
	}
	e.flush(t)
	if len(e.rec.failed) != 1 || len(e.rec.failures) == 0 {
		t.Fatalf("%d failure hooks, %d logs", len(e.rec.failed), len(e.rec.failures))
	}
	for _, f := range e.rec.failures {
		if strings.Contains(f.Payload.ErrorInformation.ErrorMessage, "replaced") {
			t.Errorf("logged %+v", f.Payload.ErrorInformation)
		}
	}
}

// The during_call guardrails check the call, not its attempts: LiteLLM runs them once, beside the
// router's call, so none can refuse what a retry or a fallback takes over.
func TestDuringCallChecksOnce(t *testing.T) {
	t.Parallel()
	checks := 0
	g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
			if checks++; checks > 1 {
				return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "no way"}
			}
			return in, nil
		}}
	e := guardedEnv(t, g)
	e.gw.reply = replies(reply(200, "text/event-stream", sseBody(append(slices.Clone(responsesStart), responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup))
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := clientTypes(t, w.Body.String()); checks != 1 || !strings.HasSuffix(got, "response.completed") {
		t.Errorf("%d checks, client stream %s", checks, got)
	}
}

// A during_call guardrail does not change how a native Messages stream is read: a ping that came with
// other frames stays behind them.
func TestDuringCallKeepsPingBehindMessageStart(t *testing.T) {
	t.Parallel()
	pass := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) { return in, nil }}
	stream := strings.Replace(anthropicStream, "event: content_block_start", "event: ping\ndata: {\"type\":\"ping\"}\n\nevent: content_block_start", 1)
	for _, gs := range [][]guardrail.Guardrail{nil, {pass}} {
		e := guardedEnv(t, gs...)
		e.gw.reply = reply(200, "text/event-stream", stream)
		w, err := e.create(t, hook.CallTypeAnthropicMessages,
			`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"fallbacks":["gpt"]}`)
		if err != nil {
			t.Fatal(err)
		}
		if got := clientTypes(t, w.Body.String()); !strings.HasPrefix(got, "message_start ping content_block_start") {
			t.Errorf("%d guardrails: events %s", len(gs), got)
		}
	}
}

// A whole Messages stream a post_call guardrail refuses is refused like an answer that is no stream:
// the call failed, not the stream.
func TestRefusedMessagesStreamIsNoStreamFailure(t *testing.T) {
	t.Parallel()
	answer := `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"secret"}],"usage":{"input_tokens":4,"output_tokens":6}}`
	var headers []http.Header
	for _, tc := range []struct{ mediaType, answer, body string }{
		{"application/json", answer, `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`},
		{"text/event-stream", anthropicStream, `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		var seen []string
		e := guardedEnv(t, postCall(&seen, "secret"))
		e.gw.reply = reply(200, tc.mediaType, tc.answer)
		w, err := e.create(t, hook.CallTypeAnthropicMessages, tc.body)
		if _, ok := errors.AsType[*hook.HTTPError](err); !ok {
			t.Fatalf("err = %v, body %q", err, w.Body.String())
		}
		h := w.Header().Clone()
		for k := range h {
			if !strings.HasPrefix(strings.ToLower(k), "x-litellm-response-cost") {
				delete(h, k)
			}
		}
		headers = append(headers, h)
		e.flush(t)
		if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.CostBreakdown != nil {
			t.Errorf("%s: logged %+v", tc.mediaType, e.rec.failures)
		}
	}
	if len(headers[0]) == 0 || len(headers[0]) != len(headers[1]) {
		t.Errorf("cost headers %v, of a stream %v", headers[0], headers[1])
	}
}

// A retry the provider answers without a stream, once the stream it takes over from reached the
// client, is passed on as it came: LiteLLM's native Messages stream is the provider's bytes.
func TestRetryAnsweredWithoutStream(t *testing.T) {
	t.Parallel()
	answer := `{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":4,"output_tokens":6}}`
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(reply(200, "text/event-stream", messagesOverloaded), reply(200, "application/json", answer))
	w, err := e.create(t, hook.CallTypeAnthropicMessages, messagesRetried)
	if err != nil {
		t.Fatal(err)
	}
	head, rest, _ := strings.Cut(w.Body.String(), "\n\n")
	if !strings.HasPrefix(head, "event: message_start") || rest != answer {
		t.Errorf("client stream %s", w.Body.String())
	}
}
