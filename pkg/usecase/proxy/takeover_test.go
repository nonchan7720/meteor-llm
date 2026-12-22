package proxy_test

import (
	"context"
	"fmt"
	"net/http"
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := routedEnv(t, router.DefaultSettings())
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
