package proxy_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// Every answer of a group with limits tells what is left of them, a failure nothing; a header of the
// provider's own stays.
func TestLimitHeaders(t *testing.T) {
	t.Parallel()
	const (
		text   = `{"id":"resp_up","object":"response","model":"m","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
		stream = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + text + "}\n\n"
	)
	deps := llm.NewDeployments([]llm.Deployment{
		{ModelName: "limited", ID: "a", Provider: llm.ProviderOpenAI, UpstreamModel: "a", Routing: llm.Routing{TPM: new(1000.0), RPM: new(50.0)}},
		{ModelName: "free", ID: "b", Provider: llm.ProviderOpenAI, UpstreamModel: "b"},
	})
	r, err := router.New(deps.All(), router.DefaultSettings(), noWait)
	if err != nil {
		t.Fatal(err)
	}
	gw := &gateway{}
	svc := proxy.New(deps, gw, nil, callback.NewManager(slog.New(slog.DiscardHandler)), proxy.WithRouter(r))
	withLimit := func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		resp, err := reply(200, "application/json", text)(ctx, req)
		resp.Header.Set("x-ratelimit-limit-requests", "777")
		return resp, err
	}
	for _, tc := range []struct {
		name, body, want string
		reply            func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
	}{
		{name: "an answer", body: `{"model":"limited","input":"hi"}`, reply: reply(200, "application/json", text), want: "985/1000 49/50"},
		{name: "a stream, before its tokens count", body: `{"model":"limited","input":"hi","stream":true}`, reply: reply(200, "text/event-stream", stream), want: "985/1000 48/50"},
		{name: "a failure", body: `{"model":"limited","input":"hi"}`, reply: reply(400, "application/json", `{"error":{"message":"bad"}}`), want: "/ /"},
		{name: "a limit of the provider's", body: `{"model":"limited","input":"hi"}`, reply: withLimit, want: "955/1000 46/777"},
		{name: "no limits", body: `{"model":"free","input":"hi"}`, reply: reply(200, "application/json", text), want: "/ /"},
	} {
		gw.reply = tc.reply
		w := httptest.NewRecorder()
		_ = svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeResponses, Route: "/v1/responses", Body: []byte(tc.body), Header: http.Header{}}, w)
		h := func(name string) string { return w.Header().Get("x-ratelimit-" + name) }
		got := strings.Join([]string{h("remaining-tokens") + "/" + h("limit-tokens"), h("remaining-requests") + "/" + h("limit-requests")}, " ")
		if got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// A stream retried within the client's keeps what the first one told on the Messages API, and tells
// nothing on the Responses API, as LiteLLM's do.
func TestLimitHeadersOfARetriedStream(t *testing.T) {
	t.Parallel()
	deps := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "a", Provider: llm.ProviderOpenAI, UpstreamModel: "a", Routing: llm.Routing{RPM: new(50.0), CooldownTime: new(time.Duration(0))}},
		{ModelName: "claude", ID: "b", Provider: llm.ProviderAnthropic, UpstreamModel: "b", Routing: llm.Routing{RPM: new(50.0), CooldownTime: new(time.Duration(0))}},
	})
	for _, tc := range []struct {
		name          string
		ct            hook.CallType
		body, cut, ok string
		want          string
	}{
		{name: "responses", ct: hook.CallTypeResponses, body: `{"model":"gpt","input":"hi","stream":true,"num_retries":1}`,
			cut: "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"over\"}\n\n",
			ok:  "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"output\":[]}}\n\n", want: "/"},
		{name: "messages", ct: hook.CallTypeAnthropicMessages, body: `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"stream":true,"num_retries":1}`,
			cut: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"over\"}}\n\n", ok: anthropicStream, want: "49/50"},
	} {
		r, err := router.New(deps.All(), router.DefaultSettings(), noWait)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		gw := &gateway{reply: func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			calls++
			if calls == 1 {
				return reply(200, "text/event-stream", tc.cut)(ctx, req)
			}
			return reply(200, "text/event-stream", tc.ok)(ctx, req)
		}}
		svc := proxy.New(deps, gw, nil, callback.NewManager(slog.New(slog.DiscardHandler)), proxy.WithRouter(r))
		w := httptest.NewRecorder()
		err = svc.Create(t.Context(), proxy.CallInput{CallType: tc.ct, Route: "/", Body: []byte(tc.body), Header: http.Header{}}, w)
		got := w.Header().Get("x-ratelimit-remaining-requests") + "/" + w.Header().Get("x-ratelimit-limit-requests")
		if err != nil || calls != 2 || got != tc.want {
			t.Errorf("%s: %s after %d calls (%v), want %s after 2", tc.name, got, calls, err, tc.want)
		}
	}
}
