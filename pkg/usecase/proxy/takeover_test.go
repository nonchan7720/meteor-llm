package proxy_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// takeoverEnv is a routedEnv with a second Anthropic group, claude-b, which claude falls back to.
func takeoverEnv(t *testing.T) *env {
	t.Helper()
	deps := llm.NewDeployments(append(deployments.All(),
		llm.Deployment{ModelName: "claude-b", ID: "claude-b-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-y"}))
	e := newEnvOf(t, deps)
	settings := router.DefaultSettings()
	fallbacks, err := router.ParseFallbacks([]any{map[string]any{"claude": []any{"claude-b"}}})
	if err != nil {
		t.Fatal(err)
	}
	settings.Fallbacks = fallbacks
	r, err := router.New(deps.All(), settings, router.WithRandom(func() float64 { return 0 }),
		router.WithClock(time.Now, func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deps, e.gw, nil, e.cbs, proxy.WithRouter(r))
	return e
}

// routerHeaders are the router's headers of h: its attempted retries, attempted fallbacks and max
// retries, "-" for one not sent.
func routerHeaders(h http.Header) string {
	var out []string
	for _, name := range []string{"x-litellm-attempted-retries", "x-litellm-attempted-fallbacks", "x-litellm-max-retries"} {
		v := "-"
		if vs, ok := h[http.CanonicalHeaderKey(name)]; ok {
			v = strings.Join(vs, ",")
		}
		out = append(out, v)
	}
	return strings.Join(out, " ")
}

// A Responses stream that fails before output is retried, and each retry's stream wrapped by the one
// before it: LiteLLM's proxy reads the headers off the first wrapper. Without an event of a stream to
// carry them up (the failure is the first event), the first wrapper keeps those of the first retry;
// with one (held events go out with the failure), each wrapper takes those of the one below it.
func TestTakeoverHeadersResponsesRetries(t *testing.T) {
	t.Parallel()
	failFirst := sseBody(responsesServerError)
	failHeld := sseBody(append(slices.Clone(responsesStart), responsesServerError)...)
	for _, tc := range []struct {
		name, body, stream, want string
	}{
		// retries, fallbacks, max retries
		{"first", `,"num_retries":2`, failFirst, "1 - 2"},
		{"first-3", `,"num_retries":3`, failFirst, "1 - 3"},
		{"held", `,"num_retries":2`, failHeld, "2 - 2"},
		{"no-retry", `,"num_retries":0`, failFirst, "0 0 -"},
		{"held, guarded", `,"num_retries":2`, failHeld, "2 - 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := routedEnv(t, router.DefaultSettings())
			if strings.Contains(tc.name, "guarded") {
				var seen []string
				e = guardedEnv(t, postCall(&seen, ""))
			}
			e.gw.reply = reply(200, "text/event-stream", tc.stream)
			w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true`+tc.body+`}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := routerHeaders(w.Header()); got != tc.want {
				t.Errorf("headers %s, want %s", got, tc.want)
			}
		})
	}
}

// A fallback that answers after the group's retries: every wrapper along the retries takes the
// fallback's headers and writes its own retry count into them, the last retry's count.
func TestTakeoverHeadersResponsesFallback(t *testing.T) {
	t.Parallel()
	fail := reply(200, "text/event-stream", sseBody(responsesServerError))
	for _, tc := range []struct {
		name    string
		replies []func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		want    string
	}{
		{"fallback", []func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error){
			fail, fail, fail, reply(200, "text/event-stream", responsesBackup)}, "2 1 2"},
		{"fallback-retried", []func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error){
			fail, fail, fail, fail, reply(200, "text/event-stream", responsesBackup)}, "2 1 2"},
		// the fallback's own failure raises up through the wrappers: the first keeps its retry's
		{"all-fail", []func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error){fail}, "1 - 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := routedEnv(t, router.DefaultSettings())
			e.gw.reply = replies(tc.replies...)
			budget := 2
			if tc.name == "all-fail" {
				budget = 1
			}
			w, err := e.create(t, hook.CallTypeResponses,
				fmt.Sprintf(`{"model":"gpt-b","input":"hi","stream":true,"num_retries":%d,"fallbacks":["gpt"]}`, budget))
			if err != nil {
				t.Fatal(err)
			}
			if got := routerHeaders(w.Header()); got != tc.want {
				t.Errorf("headers %s, want %s", got, tc.want)
			}
		})
	}
}

// Before any response reached the client, the response.failed a Responses stream ends with names a
// response LiteLLM makes: a resp_ id, the time now, no model.
func TestFailureEventBeforeAnyResponse(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = reply(200, "text/event-stream", sseBody(responsesServerError))
	before := time.Now().Unix()
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":1}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	if len(got) != 1 || got[0]["type"] != "response.failed" {
		t.Fatalf("client stream %s", w.Body.String())
	}
	resp, _ := got[0]["response"].(map[string]any)
	id, _ := resp["id"].(string)
	created, _ := resp["created_at"].(float64)
	if _, named := resp["model"]; !strings.HasPrefix(id, "resp_") || len(id) != len("resp_")+32 || int64(created) < before || named {
		t.Errorf("response %v", resp)
	}
}

// A stream whose connection drops before any event, its fallback refused, ends with a failure of the
// proxy's own: LiteLLM made its id, no deployment did.
func TestFailureEventOfDroppedStreamHasPlainID(t *testing.T) {
	t.Parallel()
	for name, more := range map[string]string{"fallback refused": `"num_retries":0,"fallbacks":["gpt-b"]`, "retry refused": `"num_retries":1`} {
		e := takeoverEnv(t)
		e.gw.reply = replies(failingAfter("", &llm.ReadError{Err: io.ErrUnexpectedEOF}), reply(500, "application/json", `{"error":{"message":"down"}}`))
		w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,`+more+`}`)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := events(t, w.Body.String())
		if len(got) != 1 || got[0]["type"] != "response.failed" {
			t.Fatalf("%s: client stream %s", name, w.Body.String())
		}
		resp, _ := got[0]["response"].(map[string]any)
		if id, _ := resp["id"].(string); len(id) != len("resp_")+32 {
			t.Errorf("%s: id %s", name, id)
		}
	}
}

// A Messages stream keeps the fallbacks the first stream's headers had when a retry takes over (the
// wrapper merges the retry's headers into its own).
func TestTakeoverHeadersMessagesRetry(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	failing := sseBody(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	e.gw.reply = replies(reply(200, "text/event-stream", failing), reply(200, "text/event-stream", anthropicStream))
	w, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":2,"fallbacks":["gpt"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := routerHeaders(w.Header()); got != "1 0 2" {
		t.Errorf("headers %s, want 1 0 2", got)
	}
}

// A fallback's Messages stream that only a retry may take over is read as the transport delivers it,
// its message_start sent at once: a ping after other frames stays behind them. The headers are the
// fallback's, with the budget of the retries before it.
func TestTakeoverMessagesFallbackRetryOnly(t *testing.T) {
	t.Parallel()
	e := takeoverEnv(t)
	failing := sseBody(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	backup := sseBody(
		`{"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"ping"}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	)
	e.gw.reply = replies(reply(200, "text/event-stream", failing), reply(200, "text/event-stream", failing),
		reply(200, "text/event-stream", backup))
	w, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, ev := range events(t, w.Body.String()) {
		types = append(types, fmt.Sprint(ev["type"]))
	}
	if want := []string{"message_start", "content_block_start", "ping", "content_block_delta"}; !slices.Equal(types[:4], want) {
		t.Errorf("events %v, want %v first", types, want)
	}
	if got := routerHeaders(w.Header()); got != "0 1 1" {
		t.Errorf("headers %s, want 0 1 1", got)
	}
}

// Once the message_start of a stream only a retry may take over went out, the retry's own is
// dropped: the client gets one.
func TestTakeoverMessagesRetryDropsMessageStart(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	failing := sseBody(
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
		`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
	)
	e.gw.reply = replies(reply(200, "text/event-stream", failing), reply(200, "text/event-stream", anthropicStream))
	w, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(w.Body.String(), "event: message_start"); n != 1 || strings.Contains(w.Body.String(), "Overloaded") {
		t.Errorf("client stream %s", w.Body.String())
	}
	// the message_start sent the header, before the retry
	if got := routerHeaders(w.Header()); got != "0 0 -" {
		t.Errorf("headers %s, want 0 0 -", got)
	}
}

// clientTypes are the types of the events the client got.
func clientTypes(t *testing.T, body string) string {
	t.Helper()
	var types []string
	for _, ev := range events(t, body) {
		types = append(types, fmt.Sprint(ev["type"]))
	}
	return strings.Join(types, " ")
}

// TestAnsweredStreamEndsTheCall: claude's stream fails twice, then that of its fallback claude-b, whose
// retry is refused. LiteLLM's claude-b answered the call, so gpt, claude's next fallback, is not asked,
// and the client gets one message_start and the error.
func TestAnsweredStreamEndsTheCall(t *testing.T) {
	t.Parallel()
	const start = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`
	const overloaded = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	const created = `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"gpt-4o","output":[]}}`
	const failed = `{"type":"error","sequence_number":1,"error":{"type":"server_error","code":"server_error","message":"boom"}}`
	stream := func(evs ...string) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return replyApart(sseBody(evs...))
	}
	refused := reply(500, "application/json", `{"error":{"message":"boom","type":"api_error"}}`)
	for _, tt := range []struct {
		name, body, a, b string
		ct               hook.CallType
		replies          []func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		status           int
		want, headers    string
	}{
		{"started", `"max_tokens":5,"messages":[{"role":"user","content":"hi"}]`, "claude", "claude-b", hook.CallTypeAnthropicMessages,
			[]func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error){stream(start, overloaded), stream(start, overloaded), stream(start, overloaded), refused},
			200, "message_start error", "0 1 1"},
		{"first", `"max_tokens":5,"messages":[{"role":"user","content":"hi"}]`, "claude", "claude-b", hook.CallTypeAnthropicMessages,
			[]func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error){stream(start, overloaded), stream(start, overloaded), stream(overloaded), refused},
			500, "", "1 0 1"},
		{"responses", `"input":"hi"`, "gpt", "gpt-b", hook.CallTypeResponses,
			[]func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error){refused, refused, stream(created, failed), refused},
			200, "response.created response.failed", "0 1 -"},
	} {
		e := takeoverEnv(t)
		e.gw.reply = replies(append(tt.replies, reply(200, "text/event-stream", anthropicStream))...)
		w, err := e.create(t, tt.ct, `{"model":"`+tt.a+`","stream":true,"num_retries":1,`+tt.body+
			`,"fallbacks":[{"`+tt.a+`":["`+tt.b+`","gpt-b"]},{"`+tt.b+`":["`+tt.a+`"]}]}`)
		if status, _, _, _ := hook.Describe(err); err != nil && status != tt.status || err == nil && tt.status != 200 {
			t.Errorf("%s: %v, want the status %d", tt.name, err, tt.status)
		}
		if len(e.gw.reqs) != 4 {
			t.Errorf("%s: %d calls upstream, want 4", tt.name, len(e.gw.reqs))
		}
		if got := clientTypes(t, w.Body.String()); got != tt.want {
			t.Errorf("%s: events %q, want %q", tt.name, got, tt.want)
		}
		if got := routerHeaders(w.Header()); got != tt.headers {
			t.Errorf("%s: headers %s, want %s", tt.name, got, tt.headers)
		}
	}
}

// TestPingOvertakes: a ping the transport delivered alone goes out at once, one that came with other
// frames keeps its place, on the first stream as on one only a retry may take over.
func TestPingOvertakes(t *testing.T) {
	t.Parallel()
	const start = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`
	const block = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	const delta = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	body := sseBody(start, block, `{"type":"ping"}`, delta)
	for _, tt := range []struct {
		name, more string
		reply      func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		want       string
	}{
		{"alone", `"fallbacks":["gpt"]`, replyApart(body), "ping message_start content_block_start content_block_delta"},
		{"together", `"fallbacks":["gpt"]`, reply(200, "text/event-stream", body), "message_start content_block_start ping content_block_delta"},
		{"alone, retry only", `"num_retries":1`, replyApart(body), "message_start ping content_block_start content_block_delta"},
		{"together, retry only", `"num_retries":1`, reply(200, "text/event-stream", body), "message_start content_block_start ping content_block_delta"},
	} {
		e := routedEnv(t, router.DefaultSettings())
		e.gw.reply = tt.reply
		w, err := e.create(t, hook.CallTypeAnthropicMessages,
			`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],`+tt.more+`}`)
		if err != nil {
			t.Fatal(err)
		}
		if got := clientTypes(t, w.Body.String()); !strings.HasPrefix(got, tt.want) {
			t.Errorf("%s: %s, want %s first", tt.name, got, tt.want)
		}
	}
}

const (
	messageStart = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`
	textDelta    = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
)

// A stream that fails with only a ping out still ends with its error event: the frames held back are
// not sent, as another deployment was asked.
func TestPingThenDropEndsWithError(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(failingAfter(sseBody(messageStart, `{"type":"ping"}`), &llm.ReadError{Err: io.ErrUnexpectedEOF}),
		reply(500, "application/json", messagesDown))
	w, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["gpt"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := clientTypes(t, w.Body.String()); got != "ping error" {
		t.Errorf("client stream %s", got)
	}
	if !strings.Contains(w.Body.String(), "unexpected EOF") {
		t.Errorf("client stream %s", w.Body.String())
	}
}

// The message_start a retry repeats stands apart from the frames read with it, though it is dropped: a
// ping before it goes out at once, and so does one that comes after it.
func TestPingsAroundRepeatedMessageStart(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	w := httptest.NewRecorder()
	ping := sseBody(`{"type":"ping"}`)
	sent := func(want int) io.Reader {
		return readFunc(func([]byte) (int, error) {
			if got := strings.Count(w.Body.String(), "event: ping"); got != want {
				t.Errorf("%d pings went out, want %d", got, want)
			}
			return 0, io.EOF
		})
	}
	body := io.MultiReader(strings.NewReader(ping+sseBody(messageStart)), sent(1), strings.NewReader(ping), sent(2), strings.NewReader(sseBody(textDelta)))
	e.gw.reply = replies(reply(200, "text/event-stream", messagesOverloaded), func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
	})
	err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages",
		Body: []byte(strings.Replace(messagesRetried, `"num_retries":1`, `"num_retries":2`, 1))}, w)
	if err != nil {
		t.Fatal(err)
	}
	if got := clientTypes(t, w.Body.String()); got != "message_start ping ping content_block_delta" {
		t.Errorf("client stream %s", got)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(b []byte) (int, error) { return f(b) }

// TestMalformedFrameIsSkipped: the Messages stream translated from a Responses stream skips a frame that
// is not JSON, as LiteLLM's Responses stream does: only a stream that ends without its last event fails.
func TestMalformedFrameIsSkipped(t *testing.T) {
	t.Parallel()
	const malformed = "data: {\"type\":\n\n"
	started := sseBody(responsesStart...)
	for _, tc := range []struct{ name, stream, last string }{
		{"before the end", started + malformed + responsesBackup, "message_stop"},
		{"after the end", responsesBackup + malformed, "message_stop"},
		{"no end", started + sseBody(responsesText...) + malformed, "error"},
	} {
		e := routedEnv(t, router.DefaultSettings())
		e.gw.reply = reply(200, "text/event-stream", tc.stream)
		w, err := e.create(t, hook.CallTypeAnthropicMessages,
			`{"model":"gpt","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if err != nil {
			t.Fatal(err)
		}
		if got := clientTypes(t, w.Body.String()); !strings.HasSuffix(got, " "+tc.last) || strings.Count(got, "error")+strings.Count(got, "message_stop") != 1 {
			t.Errorf("%s: events %s, want %s last", tc.name, got, tc.last)
		}
	}
}
