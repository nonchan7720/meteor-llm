package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

var (
	responsesStart = []string{
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_a","object":"response","created_at":1,"status":"in_progress","model":"gpt-4o","output":[]}}`,
		`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_a","object":"response","created_at":1,"status":"in_progress","model":"gpt-4o","output":[]}}`,
	}
	responsesText = []string{
		`{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"type":"message","id":"msg_a","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":3,"output_index":0,"content_index":0,"item_id":"msg_a","part":{"type":"output_text","text":"","annotations":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":4,"output_index":0,"content_index":0,"item_id":"msg_a","delta":"Hello"}`,
	}
	responsesServerError = `{"type":"error","sequence_number":5,"code":"server_error","message":"boom","param":null}`
	// responsesBackup is a whole stream of the fallback
	responsesBackup = sseBody(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_b","object":"response","created_at":2,"status":"in_progress","model":"gpt-4o-mini","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_b","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":2,"output_index":0,"content_index":0,"item_id":"msg_b","delta":" there"}`,
		`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_b","object":"response","created_at":2,"status":"completed","model":"gpt-4o-mini","output":[{"type":"message","id":"msg_b","role":"assistant","status":"completed","content":[{"type":"output_text","text":" there","annotations":[]}]}],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}`,
	)
)

// events are the types and the data of the events of a stream.
func events(t *testing.T, stream string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for block := range strings.SplitSeq(strings.TrimSpace(stream), "\n\n") {
		for line := range strings.SplitSeq(block, "\n") {
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				var m map[string]any
				if err := json.Unmarshal([]byte(v), &m); err != nil {
					t.Fatalf("%v: %s", err, v)
				}
				out = append(out, m)
			}
		}
	}
	return out
}

// A stream that fails before output while a fallback can take over is held back: the client gets
// the fallback's stream alone, as if the first deployment had refused the call.
func TestMidStreamBeforeOutputFallsBack(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(responsesStart, responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup),
	)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	if len(got) != 4 || got[0]["type"] != "response.created" || got[3]["type"] != "response.completed" {
		t.Fatalf("client stream %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "boom") {
		t.Errorf("the first stream's failure reached the client:\n%s", w.Body.String())
	}
	if h := w.Header(); h.Get("x-litellm-attempted-fallbacks") != "1" || h.Get("x-litellm-model-id") != "gpt-b-dep" {
		t.Errorf("headers %v", h)
	}
	// logged as LiteLLM's router logs it: the stream that failed, then the fallback's success
	e.flush(t)
	if len(e.rec.successes) != 1 || len(e.rec.failures) != 1 {
		t.Fatalf("logged %d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
	}
	if f, ok := e.rec.failures[0].Payload, e.rec.successes[0].Payload; f.ModelID != "gpt-dep" || ok.ModelGroup != "gpt-b" ||
		f.ErrorInformation.ErrorClass != "MidStreamFallbackError" || f.CompletionTokens != 0 {
		t.Errorf("failure %s on %s (%d tokens), success of %s", f.ErrorInformation.ErrorClass, f.ModelID, f.CompletionTokens, ok.ModelGroup)
	}
}

// A Responses stream cut after text goes on with a fallback asked to continue it: the client gets
// one stream, the fallback's events numbered on, and the cut is logged as its own failure.
func TestMidStreamContinuesAfterText(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup),
	)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	var text strings.Builder
	for i, ev := range got {
		if ev["sequence_number"] != float64(i) {
			t.Errorf("event %d numbered %v", i, ev["sequence_number"])
		}
		if ev["type"] == "response.output_text.delta" {
			text.WriteString(ev["delta"].(string))
		}
		if ev["type"] == "error" {
			t.Errorf("the provider's failure reached the client: %v", ev)
		}
	}
	if text.String() != "Hello there" || got[len(got)-1]["type"] != "response.completed" {
		t.Fatalf("client stream %s", w.Body.String())
	}
	req, body := e.gw.last(t)
	if req.Deployment.ID != "gpt-b-dep" {
		t.Fatalf("continued on %s", req.Deployment.ID)
	}
	input, _ := body["input"].([]any)
	if len(input) != 3 {
		t.Fatalf("continuation input %v", body["input"])
	}
	assistant, _ := input[1].(map[string]any)
	instruction, _ := input[2].(map[string]any)
	if assistant["role"] != "assistant" || instruction["role"] != "user" ||
		!strings.Contains(instruction["content"].([]any)[0].(map[string]any)["text"].(string), `It ended with "Hello"`) {
		t.Errorf("continuation input %v", input)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || len(e.rec.successes) != 1 {
		t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
	}
	if p := e.rec.failures[0].Payload; p.ErrorInformation.ErrorClass != "MidStreamFallbackError" || p.ModelID != "gpt-dep" {
		t.Errorf("cut logged as %s on %s", p.ErrorInformation.ErrorClass, p.ModelID)
	}
	if p := e.rec.successes[0].Payload; p.ModelGroup != "gpt-b" || p.ModelParameters["fallbacks"] != nil {
		t.Errorf("continuation logged for %s with %v", p.ModelGroup, p.ModelParameters)
	}
}

// With nowhere to go, a Responses stream cut after text ends with the proxy's own failure event,
// numbered after the last, and the provider's code kept with it.
func TestMidStreamCutWithNoFallback(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...))
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	last := got[len(got)-1]
	resp, _ := last["response"].(map[string]any)
	errObj, _ := resp["error"].(map[string]any)
	if last["type"] != "response.failed" || last["sequence_number"] != float64(5) || errObj["code"] != "server_error" ||
		errObj["provider_specific_fields"].(map[string]any)["code"] != "server_error" {
		t.Fatalf("last event %v", last)
	}
	if len(e.gw.reqs) != 1 {
		t.Errorf("upstream calls %d", len(e.gw.reqs))
	}
}

// A Messages stream's keepalive goes out at once while the frames are held (and the response's
// header with it); the retry that takes over a failure before content is invisible but for the ping.
func TestMidStreamMessagesPingLive(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	failing := sseBody(
		`{"type":"ping"}`,
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
		`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
	)
	e.gw.reply = replies(reply(200, "text/event-stream", failing), reply(200, "text/event-stream", anthropicStream))
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	if got[0]["type"] != "ping" || got[1]["type"] != "message_start" || strings.Contains(w.Body.String(), "Overloaded") {
		t.Fatalf("client stream %s", w.Body.String())
	}
	if len(e.gw.reqs) != 2 {
		t.Errorf("upstream calls %d, want a retry", len(e.gw.reqs))
	}
	// the ping sent the header, before the retry
	if h := w.Header(); h.Get("x-litellm-attempted-retries") != "0" {
		t.Errorf("headers %v", h)
	}
}

// guardedEnv is a routedEnv whose calls go through these guardrails.
func guardedEnv(t *testing.T, gs ...guardrail.Guardrail) *env {
	t.Helper()
	e := routedEnv(t, router.DefaultSettings())
	r, err := router.New(deployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }),
		router.WithClock(time.Now, func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deployments, e.gw, gs, e.cbs, proxy.WithRouter(r))
	return e
}

// postCall is a post_call guardrail that sees the texts of each response, and blocks one with block
// in it (never when block is empty).
func postCall(seen *[]string, block string) *guard {
	return &guard{base: guardrail.Base{Name: "p", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
			*seen = append(*seen, strings.Join(in.Texts, ""))
			if block != "" && strings.Contains(strings.Join(in.Texts, ""), block) {
				return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: "blocked"}
			}
			return in, nil
		}}
}

// A stream that fails is checked by the post_call guardrails all the same: what it streamed is never
// released unchecked.
func TestMidStreamFailureIsGuarded(t *testing.T) {
	t.Parallel()
	var seen []string
	e := guardedEnv(t, postCall(&seen, "Hello"))
	e.gw.reply = reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...))
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0}`)
	if _, ok := errors.AsType[*hook.HTTPError](err); !ok {
		t.Fatalf("err = %v, body %q", err, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "Hello") || len(seen) != 1 {
		t.Errorf("body %q, guardrail saw %q", w.Body.String(), seen)
	}
}

// The post_call guardrails check the whole text the client gets of a stream a fallback continued, not
// the fallback's part alone.
func TestMidStreamContinuationIsGuardedWhole(t *testing.T) {
	t.Parallel()
	var seen []string
	e := guardedEnv(t, postCall(&seen, ""))
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup),
	)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "Hello there" {
		t.Errorf("guardrail saw %q", seen)
	}
	if !strings.Contains(w.Body.String(), `" there"`) {
		t.Errorf("client stream %s", w.Body.String())
	}
}

// pingThenOverloaded is a Messages stream that sent a keepalive, then failed before content.
var pingThenOverloaded = sseBody(
	`{"type":"ping"}`,
	`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
	`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
)

// Once a keepalive went out, the answer has started: an attempt that takes over and is refused ends
// the stream with an error event (the frames held back are dropped), not with an error response
// written onto the stream. A stream only a retry may take over sends its message_start at once too.
func TestMidStreamRefusedAfterPing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"retry", `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`,
			[]string{"ping", "message_start", "error"}},
		{"fallback", `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["gpt"]}`,
			[]string{"ping", "error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := routedEnv(t, router.DefaultSettings())
			e.gw.reply = replies(reply(200, "text/event-stream", pingThenOverloaded),
				reply(500, "application/json", `{"type":"error","error":{"type":"api_error","message":"down"}}`))
			w, err := e.create(t, hook.CallTypeAnthropicMessages, tc.body)
			if err != nil {
				t.Fatalf("err = %v, body %q", err, w.Body.String())
			}
			var got []string
			for _, ev := range events(t, w.Body.String()) {
				got = append(got, fmt.Sprint(ev["type"]))
			}
			if w.Code != 200 || !slices.Equal(got, tc.want) {
				t.Fatalf("client stream %d %q", w.Code, w.Body.String())
			}
			if len(e.gw.reqs) != 2 {
				t.Errorf("upstream calls %d", len(e.gw.reqs))
			}
		})
	}
}

// closeBody is a response body that tells whether it was closed.
type closeBody struct {
	io.Reader
	closed bool
}

func (b *closeBody) Close() error {
	b.closed = true
	return nil
}

// A fallback that answers a continuation without a stream cannot continue it: the stream ends with
// the cut, and the fallback's response is closed.
func TestMidStreamContinuationAnsweredWithoutStream(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	plain := &closeBody{Reader: strings.NewReader(`{"id":"resp_b","object":"response","status":"completed","output":[]}`)}
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...)),
		func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: plain}, nil
		},
	)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	// the failure is the fallback's, not the provider's that cut the stream
	last := got[len(got)-1]
	resp, _ := last["response"].(map[string]any)
	errObj, _ := resp["error"].(map[string]any)
	if last["type"] != "response.failed" || errObj["provider_specific_fields"] != nil || strings.Contains(w.Body.String(), "boom\"}}") {
		t.Errorf("last event %v", last)
	}
	if !plain.closed {
		t.Error("the fallback's response was not closed")
	}
}

// A continuation that no fallback serves is logged as LiteLLM's router logs it: the cut, on the
// deployment cut, whatever the fallbacks did.
func TestMidStreamContinuationFailureLogsTheCut(t *testing.T) {
	t.Parallel()
	cut := reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...))
	for _, tc := range []struct {
		name     string
		fallback func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
	}{
		{"refused", reply(500, "application/json", `{"error":{"message":"down"}}`)},
		{"cut", reply(200, "text/event-stream", sseBody(append(responsesStart, responsesServerError)...))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := routedEnv(t, router.DefaultSettings())
			e.gw.reply = replies(cut, tc.fallback)
			if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			if p := e.rec.failures[0].Payload; p.ErrorInformation.ErrorClass != "MidStreamFallbackError" || p.ModelID != "gpt-dep" {
				t.Errorf("logged %s on %s", p.ErrorInformation.ErrorClass, p.ModelID)
			}
		})
	}
}

// failingSink is a client that went away: writing to it fails.
type failingSink struct{ *httptest.ResponseRecorder }

func (failingSink) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// A client that went away ends the call once the provider's stream is read (see
// TestClientGoneStreamIsReadToTheEnd) and closed, and the deployment is not
// blamed for it.
func TestMidStreamClientGone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stream string }{
		{"ping", sseBody(`{"type":"ping"}`, `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`)},
		{"content", anthropicStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := routedEnv(t, router.DefaultSettings())
			body := &closeBody{Reader: strings.NewReader(tc.stream)}
			e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}, nil
			}
			err := e.svc.Create(context.Background(), proxy.CallInput{
				CallType: hook.CallTypeAnthropicMessages, Route: "/route",
				Body: []byte(`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":0}`),
			}, failingSink{httptest.NewRecorder()})
			if err != nil {
				t.Fatal(err)
			}
			if !body.closed {
				t.Error("the provider's stream was not closed")
			}
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			if p := e.rec.failures[0].Payload; p.ErrorInformation.ErrorClass == "APIConnectionError" {
				t.Errorf("the client's failure logged as the provider's: %+v", p.ErrorInformation)
			}
		})
	}
}
