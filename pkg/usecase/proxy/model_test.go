package proxy_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// upstreamReply is how the fake upstream answers a call.
type upstreamReply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)

// seenModel is a post-call hook that keeps the model of the response it sees.
type seenModel struct{ model any }

func (s *seenModel) PostCallSuccess(_ context.Context, _ *hook.Request, resp map[string]any) error {
	s.model = resp["model"]
	return nil
}

// A response names the model the client asked for, not the provider's, unless a fallback served it
// or the request asks for the raw model name; the post-call hooks see the provider's.
func TestResponseNamesTheModelAskedFor(t *testing.T) {
	t.Parallel()
	const answer = `{"id":"resp_up","object":"response","model":"gpt-4o-2024","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`
	failed := reply(500, "application/json", `{"error":{"message":"boom"}}`)
	for _, tt := range []struct {
		name, body string
		fail       bool
		want       string
	}{
		{"asked", `{"model":"gpt","input":"hi"}`, false, "gpt"},
		{"fallback", `{"model":"gpt","input":"hi","num_retries":0,"fallbacks":["gpt-b"]}`, true, "gpt-4o-2024"},
		{"raw", `{"model":"gpt","input":"hi","litellm_metadata":{"_complexity_router_return_raw_model_name":true}}`, false, "gpt-4o-2024"},
	} {
		e := routedEnv(t, router.DefaultSettings())
		seen := &seenModel{}
		e.cbs.Add(seen, callback.EventBoth)
		e.gw.reply = reply(200, "application/json", answer)
		if tt.fail {
			e.gw.reply = replies(failed, reply(200, "application/json", answer))
		}
		w, err := e.create(t, hook.CallTypeResponses, tt.body)
		if err != nil {
			t.Fatal(err)
		}
		if got := decode(t, w.Body.Bytes())["model"]; got != tt.want || seen.model != "gpt-4o-2024" {
			t.Errorf("%s: model %v, the hook saw %v", tt.name, got, seen.model)
		}
	}

	// the Messages API's and the Chat Completions API's too
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x-2025","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	if err != nil || decode(t, w.Body.Bytes())["model"] != "claude" {
		t.Errorf("messages: %v %s", err, w.Body.String())
	}
	e = routedEnv(t, router.DefaultSettings())
	chat := `{"id":"c","object":"chat.completion","created":1,"model":"gpt-4o-2024","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	e.gw.reply = replies(failed, reply(200, "application/json", chat))
	w, err = e.create(t, hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil || decode(t, w.Body.Bytes())["model"] != "gpt-4o-2024" {
		t.Errorf("chat after a fallback: %v %s", err, w.Body.String())
	}
}

// modelsOf are the models the events of a Responses stream name, and those of the responses they
// carry ("-" for an event without one).
func modelsOf(t *testing.T, stream string) (named, responses []any) {
	t.Helper()
	for _, ev := range events(t, stream) {
		named = append(named, ev["model"])
		resp, ok := ev["response"].(map[string]any)
		if !ok {
			responses = append(responses, "-")
			continue
		}
		responses = append(responses, resp["model"])
	}
	return named, responses
}

func all(v any, n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func sameAs(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Every event of a Responses stream names the model the client asked for, and so does the response
// it carries; once the proxy learns that a fallback served the stream, the fallback's group. A
// stream a fallback served before it opened says so at once, one a fallback took over when it failed
// with its response.completed.
func TestResponsesStreamNamesTheModelAskedFor(t *testing.T) {
	t.Parallel()
	completed := `{"type":"response.completed","sequence_number":5,"response":{"id":"resp_a","object":"response","created_at":1,"status":"completed","model":"gpt-4o","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	stream := sseBody(append(append(append([]string{}, responsesStart...), responsesText...), completed)...)
	cut := sseBody(append(responsesStart, responsesServerError)...)
	failed := reply(500, "application/json", `{"error":{"message":"boom"}}`)
	for _, tt := range []struct {
		name, body     string
		replies        []upstreamReply
		events, nested []any
	}{
		{"asked", `{"model":"gpt","input":"hi","stream":true}`, []upstreamReply{reply(200, "text/event-stream", stream)},
			all("gpt", 6), []any{"gpt", "gpt", "-", "-", "-", "gpt"}},
		{"fallback before the stream", `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`,
			[]upstreamReply{failed, reply(200, "text/event-stream", responsesBackup)},
			all("gpt-b", 4), []any{"gpt-b", "-", "-", "gpt-b"}},
		{"fallback of a cut stream", `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`,
			[]upstreamReply{reply(200, "text/event-stream", cut), reply(200, "text/event-stream", responsesBackup)},
			[]any{"gpt", "gpt", "gpt", "gpt-b"}, []any{"gpt", "-", "-", "gpt-b"}},
		{"raw model name", `{"model":"gpt","input":"hi","stream":true,"litellm_metadata":{"_complexity_router_return_raw_model_name":true}}`,
			[]upstreamReply{reply(200, "text/event-stream", stream)}, all(nil, 6), []any{"gpt-4o", "gpt-4o", "-", "-", "-", "gpt-4o"}},
		{"fastest_response", `{"model":"gpt","input":"hi","stream":true,"fastest_response":true}`,
			[]upstreamReply{reply(200, "text/event-stream", stream)}, all(nil, 6), []any{"gpt-4o", "gpt-4o", "-", "-", "-", "gpt-4o"}},
	} {
		e := routedEnv(t, router.DefaultSettings())
		e.gw.reply = replies(tt.replies...)
		w, err := e.create(t, hook.CallTypeResponses, tt.body)
		if err != nil {
			t.Fatal(err)
		}
		evs, nested := modelsOf(t, w.Body.String())
		if !sameAs(evs, tt.events) || !sameAs(nested, tt.nested) {
			t.Errorf("%s: events name %v, their responses %v\n%s", tt.name, evs, nested, w.Body.String())
		}
	}

	// the proxy's own response.failed is not restamped
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = reply(200, "text/event-stream", cut)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0}`)
	if err != nil {
		t.Fatal(err)
	}
	evs, nested := modelsOf(t, w.Body.String())
	if !sameAs(evs, []any{"gpt", "gpt", nil}) || !sameAs(nested, []any{"gpt", "gpt", "gpt"}) {
		t.Errorf("failed stream: events name %v, their responses %v\n%s", evs, nested, w.Body.String())
	}
}

// A Messages stream's message_start names the model the client asked for, a fallback's too.
func TestMessagesStreamNamesTheModelAskedFor(t *testing.T) {
	t.Parallel()
	s := router.DefaultSettings()
	var err error
	if s.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"claude": []any{"bedrock-claude-invoke"}}}); err != nil {
		t.Fatal(err)
	}
	e := routedEnv(t, s)
	e.gw.reply = replies(reply(500, "application/json", `{"type":"error","error":{"type":"api_error","message":"boom"}}`),
		reply(200, "text/event-stream", strings.Replace(anthropicStream, `"content":[]`, `"content":[],"model":"claude-y"`, 1)))
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"max_tokens":5,"messages":[],"num_retries":0}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := events(t, w.Body.String())[0]["message"].(map[string]any)["model"]; got != "claude" {
		t.Errorf("message_start names %v\n%s", got, w.Body.String())
	}
}

// Every chunk of a Chat Completions stream a fallback served names the fallback's group.
func TestChatStreamNamesTheFallback(t *testing.T) {
	t.Parallel()
	e := routedEnv(t, router.DefaultSettings())
	chunk := `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"gpt-4o-2024","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}` + "\n\n"
	done := `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"gpt-4o-2024","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"boom"}}`), reply(200, "text/event-stream", chunk+done))
	w, err := e.create(t, hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"hi"}],"stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := modelsOf(t, strings.TrimSuffix(w.Body.String(), "data: [DONE]\n\n"))
	if !sameAs(evs, all("gpt-b", 2)) {
		t.Errorf("chunks name %v\n%s", evs, w.Body.String())
	}
}

// The log names the model LiteLLM's logged response names: the one the client asked for where the
// proxy restamps the logged object (a Chat Completions or Responses API answer), the provider's for
// a Messages API answer, the deployment's for a Messages API stream, and the model LiteLLM's stream
// wrapper names for a Chat Completions stream it does not restamp; a failure logs no response.
func TestLogNamesTheModelLiteLLMLogs(t *testing.T) {
	t.Parallel()
	completed := `{"type":"response.completed","sequence_number":5,"response":{"id":"resp_a","object":"response","created_at":1,"status":"completed","model":"gpt-4o","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	responsesStream := sseBody(append(append(append([]string{}, responsesStart...), responsesText...), completed)...)
	chunk := `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"gpt-4o-2024","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}` + "\n\n"
	done := `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"gpt-4o-2024","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	for _, tt := range []struct {
		name string
		ct   hook.CallType
		body string
		r    upstreamReply
		want any
	}{
		{"responses", hook.CallTypeResponses, `{"model":"gpt","input":"hi"}`, reply(200, "application/json",
			`{"id":"resp_up","object":"response","model":"gpt-4o-2024","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`), "gpt"},
		{"responses stream", hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true}`,
			reply(200, "text/event-stream", responsesStream), "gpt"},
		{"chat", hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"hi"}]}`, reply(200, "application/json",
			`{"id":"c","object":"chat.completion","created":1,"model":"gpt-4o-2024","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`), "gpt"},
		{"chat stream with fastest_response", hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"hi"}],"stream":true,"fastest_response":true}`,
			reply(200, "text/event-stream", chunk+done), "gpt-4o"},
		{"messages", hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, reply(200, "application/json",
			`{"id":"msg_1","type":"message","role":"assistant","model":"claude-x-2025","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`), "claude-x-2025"},
		{"messages stream", hook.CallTypeAnthropicMessages, `{"model":"claude","stream":true,"max_tokens":5,"messages":[]}`,
			reply(200, "text/event-stream", strings.Replace(anthropicStream, `"content":[]`, `"content":[],"model":"claude-y"`, 1)), "claude-x"},
	} {
		e := newEnv(t)
		e.gw.reply = tt.r
		if _, err := e.create(t, tt.ct, tt.body); err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		if len(e.rec.successes) != 1 {
			t.Fatalf("%s: %d successes", tt.name, len(e.rec.successes))
		}
		if got := e.rec.successes[0].Payload.Response.(map[string]any)["model"]; got != tt.want {
			t.Errorf("%s: the log names %v, want %v", tt.name, got, tt.want)
		}
	}

	// a stream that failed after its text logs no response
	e := newEnv(t)
	e.gw.reply = reply(200, "text/event-stream", sseBody(append(responsesStart, responsesServerError)...))
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if n := len(e.rec.failures); n == 0 || len(e.rec.failures[n-1].Payload.Response.(map[string]any)) != 0 {
		t.Errorf("failures %v", e.rec.failures)
	}
}

// A Chat Completions stream of Azure's that is not restamped names the models Azure names, and the
// deployment's in the chunks LiteLLM makes itself and those before Azure names one.
func TestAzureChatStreamNamesTheDeployment(t *testing.T) {
	t.Parallel()
	const (
		filter   = `{"id":"c","created":1,"model":"","choices":[],"prompt_filter_results":[{"prompt_index":0}]}`
		text     = `{"id":"c","created":1,"model":"served-1","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`
		unnamed  = `{"id":"c","created":1,"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`
		stop     = `{"id":"c","created":1,"model":"served-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
		usage    = `"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
		counted  = `{"id":"c","created":1,"model":"served-1","choices":[],` + usage
		stopUsed = `{"id":"c","created":1,"model":"served-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],` + usage
	)
	raw := `,"metadata":{"_complexity_router_return_raw_model_name":true}`
	for _, tt := range []struct {
		name, fields, upstream string
		chunks                 []string
		want                   []any
		logged                 string
	}{
		{"raw model name", raw, "dep", []string{filter, text, stop, counted}, []any{"", "served-1", "served-1", "dep"}, "served-1"},
		{"fastest_response", `,"fastest_response":true`, "dep", []string{text, unnamed, stop, counted}, []any{"served-1", "served-1", "served-1", "dep"}, "served-1"},
		{"named late", raw, "dep", []string{unnamed, stop, counted}, []any{"dep", "served-1", "dep"}, "served-1"},
		{"usage with the last choice", raw, "gpt5_series/dep", []string{text, stopUsed}, []any{"served-1", "gpt5_series/dep", "gpt5_series/dep"}, "served-1"},
		{"another model in the end", raw, "dep", []string{filter, text, strings.ReplaceAll(stop, "served-1", "served-2"), counted}, []any{"", "served-1", "served-2", "dep"}, "served-1"},
		{"another model in the usage", raw, "dep", []string{text, stop, strings.ReplaceAll(counted, "served-1", "served-2")}, []any{"served-1", "served-1", "dep"}, "served-2"},
		{"asked", "", "dep", []string{filter, text, unnamed, stopUsed}, all("azure", 5), "azure"},
	} {
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{{ModelName: "azure", ID: "az", Provider: llm.ProviderAzure, UpstreamModel: tt.upstream}}))
		e.gw.reply = reply(200, "text/event-stream", "data: "+strings.Join(tt.chunks, "\n\ndata: ")+"\n\ndata: [DONE]\n\n")
		w, err := e.create(t, hook.CallTypeCompletion, `{"model":"azure","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}`+tt.fields+`}`)
		if err != nil {
			t.Fatal(err)
		}
		evs, _ := modelsOf(t, strings.TrimSuffix(w.Body.String(), "data: [DONE]\n\n"))
		if !sameAs(evs, tt.want) {
			t.Errorf("%s: chunks name %v, want %v\n%s", tt.name, evs, tt.want, w.Body.String())
		}
		e.flush(t)
		if resp, _ := e.rec.successes[0].Payload.Response.(map[string]any); resp["model"] != tt.logged {
			t.Errorf("%s: logged %v, want %s", tt.name, resp["model"], tt.logged)
		}
	}
}
