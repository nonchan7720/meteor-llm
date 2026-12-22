package proxy_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

const (
	keptChat = `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"gpt-4o-mini-2024-07-18",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"kept"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":1000,"completion_tokens":1000,"total_tokens":2000}}`
	keptResponse = `{"id":"resp_up","object":"response","model":"gpt-4o-mini","output":[{"type":"message","content":[{"type":"output_text","text":"kept"}]}],` +
		`"usage":{"input_tokens":1000,"output_tokens":1000,"total_tokens":2000}}`
)

type upstreamReply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)

// byUpstream answers each model's calls with its reply, in order: the last one again.
func byUpstream(models map[string][]upstreamReply) upstreamReply {
	calls := map[string]int{}
	return func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		var body struct{ Model string }
		_ = json.Unmarshal(req.Body, &body)
		answers := models[body.Model]
		i := min(calls[body.Model], len(answers)-1)
		calls[body.Model]++
		return answers[i](ctx, req)
	}
}

// asked are the models the gateway was asked for since the last call.
func (e *cacheEnv) asked() []string {
	e.gw.mu.Lock()
	defer e.gw.mu.Unlock()
	var out []string
	for _, r := range e.gw.reqs {
		var body struct{ Model string }
		_ = json.Unmarshal(r.Body, &body)
		out = append(out, body.Model)
	}
	e.gw.reqs = nil
	return out
}

// hits are the logs of the calls the cache answered.
func (e *cacheEnv) hits(t *testing.T) []*callback.StandardLoggingPayload {
	t.Helper()
	e.flush(t)
	var out []*callback.StandardLoggingPayload
	for _, l := range e.rec.successes {
		if p := l.Payload; p.CacheHit != nil && *p.CacheHit {
			out = append(out, p)
		}
	}
	return out
}

// An answer is kept under the group that gave it, and each attempt looks up its own: a fallback's
// answers its group's calls and the fallback's later ones, never the call before it was sent. A
// Chat Completions hit is logged as the deployment picked for it, any other as the last one asked.
func TestResponseCacheFallback(t *testing.T) {
	t.Parallel()
	failed := reply(500, "application/json", `{"error":{"message":"boom"}}`)
	for name, tc := range map[string]struct {
		ct                 hook.CallType
		route, content     string
		answer             upstreamReply
		group, id, asModel string
	}{
		"chat": {hook.CallTypeCompletion, "/v1/chat/completions", `"messages":[{"role":"user","content":"hi"}]`,
			reply(200, "application/json", keptChat), "gpt-b", "gpt-b-dep", "openai/gpt-backup"},
		"responses": {hook.CallTypeResponses, "/v1/responses", `"input":"hi"`,
			reply(200, "application/json", keptResponse), "gpt", "gpt-dep", "openai/gpt-4o"},
		"responses stream": {hook.CallTypeResponses, "/v1/responses", `"input":"hi","stream":true`,
			reply(200, "text/event-stream", responsesBackup), "gpt", "gpt-dep", "openai/gpt-4o"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// the fallback's model has no price: the answer's own has
			e := newCacheEnvOf(t, 0, llm.NewDeployments([]llm.Deployment{
				{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
				{ModelName: "gpt-b", ID: "gpt-b-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-backup"},
			}))
			e.gw.reply = byUpstream(map[string][]upstreamReply{"gpt-4o": {failed}, "gpt-backup": {tc.answer}})
			call := func(model, extra string) *httptest.ResponseRecorder {
				return e.callAs(t, tc.ct, tc.route, "k", `{"model":"`+model+`",`+tc.content+`,"num_retries":0`+extra+`}`, nil)
			}
			const backup = `,"fallbacks":["gpt-b"]`
			call("gpt", backup)
			if got := e.asked(); !slices.Equal(got, []string{"gpt-4o", "gpt-backup"}) {
				t.Fatalf("asked %v", got)
			}
			e.store.wait(t, 1)
			w := call("gpt", backup)
			if got := e.asked(); !slices.Equal(got, []string{"gpt-4o"}) {
				t.Fatalf("the call again asked %v, want the group's deployment alone", got)
			}
			if h := w.Header(); h.Get("x-litellm-attempted-fallbacks") != "1" || h.Get("x-litellm-model-id") != "gpt-b-dep" || h.Get("x-litellm-cache-key") == "" {
				t.Errorf("headers %v", h)
			}
			call("gpt-b", "")
			if got := e.asked(); got != nil {
				t.Errorf("the fallback's own call asked %v, want its hit", got)
			}
			hits := e.hits(t)
			if len(hits) != 2 {
				t.Fatalf("logged %d hits, want 2", len(hits))
			}
			slices.SortFunc(hits, func(a, b *callback.StandardLoggingPayload) int { return strings.Compare(a.ModelGroup, b.ModelGroup) })
			if tc.group == "gpt-b" {
				hits = hits[:1]
			}
			p := hits[0]
			if p.ModelGroup != tc.group || p.ModelID != tc.id || p.Model != tc.asModel || p.HiddenParams.ModelID != "gpt-b-dep" {
				t.Errorf("hit logged as %s %s %s (%s)", p.ModelGroup, p.ModelID, p.Model, p.HiddenParams.ModelID)
			}
			if p.SavedCacheCost == 0 || p.ResponseCost != 0 {
				t.Errorf("hit cost %v, saved %v", p.ResponseCost, p.SavedCacheCost)
			}
		})
	}
}

// What a fallback sets of the request is in its attempt's key, and its cache controls are the
// attempt's.
func TestResponseCacheFallbackParams(t *testing.T) {
	t.Parallel()
	failed := reply(500, "application/json", `{"error":{"message":"boom"}}`)
	e := newCacheEnv(t, 0)
	e.gw.reply = byUpstream(map[string][]upstreamReply{"gpt-4o": {failed}, "gpt-4o-mini": {reply(200, "application/json", keptResponse)}})
	const failing = `{"model":"gpt","input":"hi","temperature":1,"num_retries":0,"fallbacks":[{"model":"gpt-b",`
	e.call(t, "k", failing+`"cache":{"no-store":true}}]}`, nil)
	e.call(t, "k", failing+`"temperature":0.5}]}`, nil)
	e.store.wait(t, 1)
	e.asked()
	e.flush(t)
	if p := e.rec.successes[len(e.rec.successes)-1].Payload; p.ModelParameters["temperature"] != json.Number("0.5") {
		t.Errorf("the fallback logged with %v, want its own temperature", p.ModelParameters)
	}
	for _, tc := range []struct {
		body string
		want []string
	}{
		{failing + `"temperature":0.5}]}`, []string{"gpt-4o"}},
		{`{"model":"gpt-b","input":"hi","temperature":0.5}`, nil},
		{`{"model":"gpt-b","input":"hi","temperature":1}`, []string{"gpt-4o-mini"}},
	} {
		e.call(t, "k", tc.body, nil)
		if got := e.asked(); !slices.Equal(got, tc.want) {
			t.Errorf("%s asked %v, want %v", tc.body, got, tc.want)
		}
	}
}

// A cut stream's continuation is looked up and kept as the fallback's call to go on with it; the
// call's own answer is not kept.
func TestResponseCacheContinuation(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 0)
	cut := reply(200, "text/event-stream", sseBody(slices.Concat(responsesStart, responsesText, []string{responsesServerError})...))
	e.gw.reply = byUpstream(map[string][]upstreamReply{"gpt-4o": {cut}, "gpt-4o-mini": {reply(200, "text/event-stream", responsesBackup)}})
	const body = `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`
	first := e.call(t, "k", body, nil)
	e.store.wait(t, 1)
	e.asked()
	second := e.call(t, "k", body, nil)
	if got := e.asked(); !slices.Equal(got, []string{"gpt-4o"}) {
		t.Fatalf("the call again asked %v, want the group's deployment alone", got)
	}
	text := func(w *httptest.ResponseRecorder) string {
		var b strings.Builder
		for i, ev := range events(t, w.Body.String()) {
			if ev["sequence_number"] != float64(i) {
				t.Errorf("event %d numbered %v", i, ev["sequence_number"])
			}
			if ev["type"] == "response.output_text.delta" {
				b.WriteString(ev["delta"].(string))
			}
		}
		return b.String()
	}
	if a, b := text(first), text(second); a != "Hello there" || b != a {
		t.Errorf("the client read %q, then %q", a, b)
	}
	if len(e.store.m) != 1 {
		t.Errorf("%d entries, want the continuation's alone", len(e.store.m))
	}
	if hits := e.hits(t); len(hits) != 1 || hits[0].ModelGroup != "gpt" || hits[0].APIBase != "" {
		t.Errorf("hits %+v", hits)
	}
}

// A deployment that may not take the call has no hit either: the answer the cache holds is not
// given, and a fallback is asked, and looked up, in its place. The refused pick is logged as the
// failure of the group.
func TestResponseCacheRefusedPick(t *testing.T) {
	t.Parallel()
	limit := 0.0
	e := newCacheEnvOf(t, 0, llm.NewDeployments([]llm.Deployment{
		{ModelName: "full", ID: "full-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", Routing: llm.Routing{TPM: &limit}},
		{ModelName: "gpt-b", ID: "gpt-b-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini"},
	}))
	e.gw.reply = reply(200, "application/json", keptResponse)
	const byUsage = `,"routing_strategy":"usage-based-routing-v2"`
	body := func(extra string) string { return `{"model":"full","input":"hi","num_retries":0` + extra + `}` }
	e.call(t, "k", body(""), nil)
	e.store.wait(t, 1)
	e.call(t, "k", body(""), nil)
	if got := e.asked(); len(got) != 1 {
		t.Fatalf("asked %v, want the first call alone", got)
	}
	err := e.svc.Create(context.Background(), proxy.CallInput{
		CallType: hook.CallTypeResponses, Route: "/v1/responses", Body: []byte(body(byUsage)), Header: map[string][]string{},
		Auth: hook.UserAPIKeyAuth{APIKeyHash: "k"},
	}, httptest.NewRecorder())
	if !router.Refused(err) {
		t.Fatalf("a full group answered %v", err)
	}
	for _, want := range [][]string{{"gpt-4o-mini"}, nil} {
		e.call(t, "k", body(byUsage+`,"fallbacks":["gpt-b"]`), nil)
		if got := e.asked(); !slices.Equal(got, want) {
			t.Errorf("asked %v, want %v", got, want)
		}
		e.store.wait(t, 2)
	}
	if hits := e.hits(t); len(hits) != 2 {
		t.Errorf("logged %d hits, want 2", len(hits))
	}
	if len(e.rec.failures) != 3 {
		t.Fatalf("logged %d failures, want each refused pick's", len(e.rec.failures))
	}
	for _, l := range e.rec.failures {
		p := l.Payload
		if p.Model != "full" || p.ModelGroup != "full" || p.CustomLLMProvider != "" || p.APIBase != "" || len(p.ModelParameters) != 0 ||
			p.ErrorInformation.ErrorClass != "RateLimitError" || p.ErrorInformation.NormalizedError != "429_NO_HEALTHY_DEPLOYMENTS" {
			t.Errorf("refused pick logged as %s of %s (%q %q), %s %v, %v", p.Model, p.ModelGroup, p.CustomLLMProvider, p.APIBase,
				p.ErrorInformation.ErrorClass, p.ErrorInformation.NormalizedError, p.ModelParameters)
		}
	}
}

// A hit's Messages stream goes out as LiteLLM relays it: as it is when nothing could take over from the
// attempt; else held until its text, with its pings ahead, and its message_start first when only a retry could.
func TestResponseCacheStreamOrder(t *testing.T) {
	t.Parallel()
	const (
		start = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
		block = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
		ping  = "event: ping\ndata: {\"type\":\"ping\"}\n\n"
		rest  = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	)
	for name, tc := range map[string]struct {
		extra string
		want  []string
	}{
		"nothing takes over": {`"num_retries":0`, []string{"message_start", "content_block_start", "ping"}},
		"a retry":            {`"num_retries":1`, []string{"message_start", "ping", "content_block_start"}},
		"a fallback":         {`"num_retries":0,"fallbacks":["claude-b"]`, []string{"ping", "message_start", "content_block_start"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newCacheEnvOf(t, 0, llm.NewDeployments([]llm.Deployment{
				{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-sonnet-4-5"},
				{ModelName: "claude-b", ID: "claude-b-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-haiku-4-5"},
			}))
			e.gw.reply = reply(200, "text/event-stream", start+block+ping+rest)
			body := `{"model":"claude","max_tokens":9,"stream":true,"messages":[{"role":"user","content":"hi"}],` + tc.extra + `}`
			e.callAs(t, hook.CallTypeAnthropicMessages, "/v1/messages", "k", body, nil)
			e.store.wait(t, 1)
			e.asked()
			w := e.callAs(t, hook.CallTypeAnthropicMessages, "/v1/messages", "k", body, nil)
			if got := e.asked(); got != nil {
				t.Fatalf("asked %v, want a hit", got)
			}
			var got []string
			for _, ev := range events(t, w.Body.String()) {
				got = append(got, ev["type"].(string))
			}
			if len(got) < 3 || !slices.Equal(got[:3], tc.want) {
				t.Errorf("sent %v, want first %v", got, tc.want)
			}
		})
	}
}
