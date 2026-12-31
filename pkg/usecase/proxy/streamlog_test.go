package proxy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// countedEnv is a routedEnv whose token counter counts a text's characters.
func countedEnv(t *testing.T) *env {
	t.Helper()
	e := routedEnv(t, router.DefaultSettings())
	r, err := router.New(deployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }),
		router.WithClock(time.Now, func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deployments, e.gw, nil, e.cbs, proxy.WithRouter(r),
		proxy.WithTokenCounter(tokens.NewCounter(utf8.RuneCountInString)))
	return e
}

// A Responses stream cut once it generated something is logged as LiteLLM's router logs it, fallback
// or not: MidStreamFallbackError with the status of the failure, the usage estimated from the
// request and what the stream generated (text, or a tool call's arguments), and no stream flag.
func TestStreamLogResponsesCut(t *testing.T) {
	t.Parallel()
	toolCall := []string{
		`{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"type":"function_call","id":"fc_a","call_id":"call_a","name":"f","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","sequence_number":3,"output_index":0,"item_id":"fc_a","delta":"{\"a\":1}"}`,
	}
	rateLimited := `{"type":"error","sequence_number":5,"code":"rate_limit_exceeded","message":"slow down","param":null}`
	for _, tt := range []struct {
		name             string
		events           []string
		code             string
		completionTokens int
	}{
		{"text", append(append(responsesStart, responsesText...), responsesServerError), "500", len("Hello")},
		{"rate limited", append(append(responsesStart, responsesText...), rateLimited), "429", len("Hello")},
		{"tool call", append(append(responsesStart, toolCall...), responsesServerError), "500", len(`{"a":1}`)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := countedEnv(t)
			e.gw.reply = reply(200, "text/event-stream", sseBody(tt.events...))
			if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0}`); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			p := e.rec.failures[0].Payload
			if info := p.ErrorInformation; info.ErrorClass != "MidStreamFallbackError" || info.ErrorCode != tt.code ||
				string(info.NormalizedError) != "500_ROUTER_FALLBACK_FAILURE" {
				t.Errorf("logged as %+v", info)
			}
			if p.CompletionTokens != tt.completionTokens || (tt.completionTokens > 0) != (p.PromptTokens > 0) || bool(p.Stream) || p.ModelGroup != "gpt" {
				t.Errorf("usage %d/%d, stream %v, group %s", p.PromptTokens, p.CompletionTokens, p.Stream, p.ModelGroup)
			}
		})
	}
}

// Continued twice, a Responses call logs its first cut alone, then the success of the hop that
// finished it, with the output limit of the request that hop was sent.
func TestStreamLogContinuedTwice(t *testing.T) {
	t.Parallel()
	e := countedEnv(t)
	cutAfterText := reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...))
	e.gw.reply = replies(cutAfterText, cutAfterText, reply(200, "text/event-stream", anthropicStream))
	if _, err := e.create(t, hook.CallTypeResponses,
		`{"model":"gpt","input":"hi","stream":true,"max_output_tokens":100,"num_retries":0,"fallbacks":["gpt-b","claude"]}`); err != nil {
		t.Fatal(err)
	}
	if len(e.gw.reqs) != 3 {
		t.Fatalf("upstream calls %d", len(e.gw.reqs))
	}
	_, last := e.gw.last(t)
	e.flush(t)
	if len(e.rec.failures) != 1 || len(e.rec.successes) != 1 {
		t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
	}
	if p := e.rec.failures[0].Payload; p.ModelID != "gpt-dep" || p.ErrorInformation.ErrorClass != "MidStreamFallbackError" {
		t.Errorf("cut logged as %s on %s", p.ErrorInformation.ErrorClass, p.ModelID)
	}
	p := e.rec.successes[0].Payload
	if limit := fmt.Sprint(p.ModelParameters["max_output_tokens"]); p.ModelGroup != "claude" || limit != fmt.Sprint(last["max_tokens"]) || limit == "100" {
		t.Errorf("success of %s with %v (sent max_tokens %v)", p.ModelGroup, p.ModelParameters, last["max_tokens"])
	}
}

// Each attempt of a Messages call logs its own failure: a stream cut before its content for a retry
// is an InternalServerError with the prompt tokens its start reported and the tokens it generated.
func TestStreamLogMessagesCut(t *testing.T) {
	t.Parallel()
	e := countedEnv(t)
	e.gw.reply = replies(replyApart(pingThenOverloaded), reply(200, "text/event-stream", anthropicStream))
	if _, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || len(e.rec.successes) != 1 {
		t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
	}
	p := e.rec.failures[0].Payload
	if info := p.ErrorInformation; info.ErrorClass != "InternalServerError" || info.ErrorCode != "500" {
		t.Errorf("logged as %+v", info)
	}
	details, _ := p.Metadata.UsageObject["prompt_tokens_details"].(map[string]any)
	if p.PromptTokens != 4 || p.CompletionTokens != 0 || details["text_tokens"] != 4 {
		t.Errorf("usage %v", p.Metadata.UsageObject)
	}
}

// A Messages call's attempt refused after another's stream was cut logs its failure too: the stream
// logged its own, not the attempts' (which log their first failure before a stream).
func TestStreamLogMessagesRefusedAfterCut(t *testing.T) {
	t.Parallel()
	e := countedEnv(t)
	refused := reply(500, "application/json", `{"type":"error","error":{"type":"api_error","message":"down"}}`)
	e.gw.reply = replies(replyApart(pingThenOverloaded), refused, refused)
	if _, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":2}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.gw.reqs) != 3 || len(e.rec.failures) != 2 || len(e.rec.successes) != 0 {
		t.Fatalf("logged %d failures, %d successes of %d attempts", len(e.rec.failures), len(e.rec.successes), len(e.gw.reqs))
	}
	// the stream's row has the usage its start reported; the refusal's, none
	var stream, refusal int
	for _, f := range e.rec.failures {
		p := f.Payload
		switch {
		case p.PromptTokens == 4 && p.ErrorInformation.ErrorClass == "InternalServerError" && p.ErrorInformation.ErrorCode == "500":
			stream++
		case p.PromptTokens == 0:
			refusal++
		}
	}
	if stream != 1 || refusal != 1 {
		t.Errorf("logged %d stream rows, %d refusals", stream, refusal)
	}
}

// A Messages stream translated from a Responses provider, broken after text, is logged with the
// estimate of the Responses request it answered.
func TestStreamLogTranslatedDrop(t *testing.T) {
	t.Parallel()
	e := countedEnv(t)
	e.gw.reply = failingAfter(responsesHead, incomplete)
	if _, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"gpt","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":0}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("logged %d failures", len(e.rec.failures))
	}
	p := e.rec.failures[0].Payload
	if p.ErrorInformation.ErrorClass != "ReadError" || p.PromptTokens == 0 || p.CompletionTokens != len("hel") ||
		p.Metadata.UsageObject["prompt_tokens_details"] != nil {
		t.Errorf("logged %s with %v", p.ErrorInformation.ErrorClass, p.Metadata.UsageObject)
	}
}

// A Responses stream that ends without its last event broke: a Messages client gets a message that
// starts and fails, and the log LiteLLM's APIConnectionError with no usage.
func TestStreamLogTranslatedEndedEarly(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"empty": "", "malformed": "data: {bad\n\n",
		"created": "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.gw.reply = reply(200, "text/event-stream", body)
			w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"stream":true,"num_retries":0,"messages":[{"role":"user","content":"hi"}]}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := clientTypes(t, w.Body.String()); w.Code != http.StatusOK || got != "message_start error" {
				t.Errorf("client stream %d %s", w.Code, got)
			}
			e.flush(t)
			if len(e.rec.failures) != 1 {
				t.Fatalf("logged %d failures", len(e.rec.failures))
			}
			p := e.rec.failures[0].Payload
			if p.ErrorInformation.ErrorClass != "APIConnectionError" || p.ErrorInformation.ErrorCode != "500" || len(p.Metadata.UsageObject) != 0 {
				t.Errorf("logged %+v, usage %+v", p.ErrorInformation, p.Metadata.UsageObject)
			}
		})
	}
}

// A Messages stream whose keepalive started the response, then dropped, logs its failure once,
// though it ends the client's stream after the fallback was refused.
func TestStreamLogMessagesDropAfterPing(t *testing.T) {
	t.Parallel()
	e := countedEnv(t)
	dropped := failingAfter(sseBody(`{"type":"ping"}`,
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`), incomplete)
	e.gw.reply = replies(dropped, reply(500, "application/json", `{"error":{"message":"down"}}`))
	if _, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["gpt"]}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	var classes []string
	for _, f := range e.rec.failures {
		classes = append(classes, f.Payload.ErrorInformation.ErrorClass)
	}
	// the stream's drop, then the fallback's refusal
	reads := 0
	for _, c := range classes {
		if c == "ReadError" {
			reads++
		}
	}
	if len(classes) != 2 || reads != 1 {
		t.Errorf("logged %v", classes)
	}
}

// A during_call guardrail's verdict ends the call as it is: no attempt failed, and the call alone is
// logged (a ModifyResponseException as the success it is answered with).
func TestStreamLogDuringCallVerdict(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}},
		apply: func(guardrail.Inputs, guardrail.InputType) (guardrail.Inputs, error) {
			return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "I can't help with that"}
		}}
	e := newEnv(t, g)
	e.gw.reply = func(ctx context.Context, _ llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"bad"}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.failures) != 0 || len(e.rec.successes) != 1 {
		t.Errorf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
	}
}

// slowMarshaler is a callback that reads a failure's payload for a while, as a batching logger does.
type slowMarshaler struct{}

func (slowMarshaler) LogFailureEvent(_ context.Context, ev *callback.LogEvent) error {
	for range 50 {
		_, _ = json.Marshal(ev.Payload)
		time.Sleep(100 * time.Microsecond)
	}
	return nil
}

func (slowMarshaler) LogSuccessEvent(context.Context, *callback.LogEvent) error { return nil }

// An attempt's failure is logged while the call goes on: its row holds the request as that attempt
// had it, which a later attempt's during_call guardrail does not change (nor race with, under -race).
func TestStreamLogAttemptRowIsASnapshot(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}},
		apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
			time.Sleep(2 * time.Millisecond)
			out := in
			out.Texts = nil
			for _, t := range in.Texts {
				out.Texts = append(out.Texts, t+"*")
			}
			return out, nil
		}}
	e := routedEnv(t, router.DefaultSettings())
	e.cbs.Add(slowMarshaler{}, callback.EventBoth)
	r, err := router.New(deployments.All(), router.DefaultSettings(), router.WithRandom(func() float64 { return 0 }),
		router.WithClock(time.Now, func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	e.svc = proxy.New(deployments, e.gw, []guardrail.Guardrail{g}, e.cbs, proxy.WithRouter(r))
	e.gw.reply = replies(reply(500, "application/json", `{"type":"error","error":{"type":"api_error","message":"down"}}`),
		reply(200, "application/json", `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
	if _, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"num_retries":1}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("logged %d failures", len(e.rec.failures))
	}
	if b, _ := json.Marshal(e.rec.failures[0].Payload.Messages); strings.Contains(string(b), "hi**") {
		t.Errorf("the attempt's row has a later attempt's request: %s", b)
	}
}

// A stream that drops before its first event, on the last attempt, is a dropped stream all the same.
func TestStreamLogDropBeforeAnyEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ct   hook.CallType
		body string
		rows int
	}{
		{hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`, 2},
		{hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0}`, 1},
	} {
		t.Run(string(tc.ct), func(t *testing.T) {
			e := countedEnv(t)
			e.gw.reply = failingAfter("", incomplete)
			_, _ = e.create(t, tc.ct, tc.body)
			e.flush(t)
			if len(e.rec.failures) != tc.rows {
				t.Fatalf("logged %d failures", len(e.rec.failures))
			}
			for _, f := range e.rec.failures {
				if c := f.Payload.ErrorInformation.ErrorClass; c != "ReadError" {
					t.Errorf("logged as %s", c)
				}
			}
		})
	}
}

// relayedBody is a Bedrock stream relayed as server-sent events, which failed with failed.
type relayedBody struct {
	io.Reader
	failed error
}

func (b *relayedBody) Close() error   { return nil }
func (b *relayedBody) Failure() error { return b.failed }

func relayedReply(body string, failed error) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	return func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{
			StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: &relayedBody{Reader: strings.NewReader(body), failed: failed},
		}, nil
	}
}

// A Bedrock stream that failed is logged as LiteLLM logs it, whatever event ended the client's
// stream: one whose connection broke or timed out as httpx's ReadError (ReadTimeout), with no error
// code or provider; one Bedrock ended with an exception as the BedrockError LiteLLM raises, of the
// exception's status and with no provider. The usage is the stream's so far: InvokeModel's from its
// message_start, Converse's as LiteLLM's chat stream estimates it (the prompt of the chat messages it
// sent, with the details of a chat usage).
func TestStreamLogBedrockFailure(t *testing.T) {
	t.Parallel()
	invoke := sseBody(
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
		`{"type":"error","error":{"type":"api_error","message":"reading the provider's response: the connection closed before the response was complete"}}`,
	)
	conv := func(reason string) string {
		return "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n" +
			"event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"text\":\"Hel\"}}\n\n" +
			"event: broken\ndata: {\"reason\":\"" + reason + "\",\"events\":2}\n\n"
	}
	invokeException := sseBody(
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
		`{"type":"error","error":{"type":"overloaded_error","message":"Bedrock ended the stream with serviceUnavailableException: {\"message\":\"busy\"}"}}`,
	)
	convException := "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n" +
		"event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"text\":\"Hel\"}}\n\n" +
		"event: exception\ndata: {\"exceptionType\":\"serviceUnavailableException\",\"body\":\"{\\\"message\\\":\\\"busy\\\"}\"}\n\n"
	var (
		dropped     error = &llm.ReadError{Kind: llm.ReadIncomplete}
		stalled     error = &llm.ReadError{Kind: llm.ReadTimeout, Timeout: time.Second, Err: context.DeadlineExceeded}
		unavailable error = &hook.HTTPError{StatusCode: http.StatusServiceUnavailable, Class: "BedrockError",
			Detail: `Bedrock ended the stream with serviceUnavailableException: {"message":"busy"}`}
	)
	// the chat message {"role":"user","content":"hi"}, counted in characters: 3 + 4 + 2, and the reply's 3
	const chatPrompt = 12
	for _, tt := range []struct {
		name, class, normalized string
		ct                      hook.CallType
		body, stream            string
		failed                  error
		code                    string
		prompt                  int
		// chat is whether the usage has the details of LiteLLM's chat usage
		chat bool
	}{
		{"invoke dropped", "ReadError", "500_PROVIDER_CONNECTION_ERROR", hook.CallTypeAnthropicMessages,
			`{"model":"bedrock-claude","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, invoke, dropped, "", 4, false},
		{"invoke stalled", "ReadTimeout", "408_UPSTREAM_TIMEOUT", hook.CallTypeAnthropicMessages,
			`{"model":"bedrock-claude","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, invoke, stalled, "", 4, false},
		{"converse responses dropped", "ReadError", "500_PROVIDER_CONNECTION_ERROR", hook.CallTypeResponses,
			`{"model":"bedrock-nova","input":"hi","stream":true}`, conv("incomplete"), dropped, "", chatPrompt, true},
		{"converse responses stalled", "ReadTimeout", "408_UPSTREAM_TIMEOUT", hook.CallTypeResponses,
			`{"model":"bedrock-nova","input":"hi","stream":true}`, conv("timeout"), stalled, "", chatPrompt, true},
		{"converse messages dropped", "ReadError", "500_PROVIDER_CONNECTION_ERROR", hook.CallTypeAnthropicMessages,
			`{"model":"bedrock-nova","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, conv("incomplete"), dropped, "", chatPrompt, true},
		{"invoke exception", "BedrockError", "503_PROVIDER_OVERLOADED", hook.CallTypeAnthropicMessages,
			`{"model":"bedrock-claude","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, invokeException, unavailable, "503", 4, false},
		{"converse responses exception", "BedrockError", "503_PROVIDER_OVERLOADED", hook.CallTypeResponses,
			`{"model":"bedrock-nova","input":"hi","stream":true}`, convException, nil, "503", chatPrompt, true},
		{"converse messages exception", "BedrockError", "503_PROVIDER_OVERLOADED", hook.CallTypeAnthropicMessages,
			`{"model":"bedrock-nova","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, convException, nil, "503", chatPrompt, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := countedEnv(t)
			e.gw.reply = relayedReply(tt.stream, tt.failed)
			w, err := e.create(t, tt.ct, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(w.Body.String(), "Hel") {
				t.Errorf("the client's stream lost its text:\n%s", w.Body.String())
			}
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			p := e.rec.failures[0].Payload
			if info := p.ErrorInformation; info.ErrorClass != tt.class || info.ErrorCode != tt.code || info.Provider() != "" ||
				string(info.NormalizedError) != tt.normalized {
				t.Errorf("logged as %+v", info)
			}
			if p.PromptTokens != tt.prompt || p.CompletionTokens != len("Hel") || bool(p.Stream) {
				t.Errorf("usage %d/%d, stream %v", p.PromptTokens, p.CompletionTokens, p.Stream)
			}
			details, _ := p.Metadata.UsageObject["prompt_tokens_details"].(map[string]any)
			if tt.chat && (details == nil || details["text_tokens"] != nil || details["cached_tokens"] != 0) {
				t.Errorf("prompt details %v, want a chat usage's", details)
			}
		})
	}
}

// A Bedrock stream that failed with an exception before its first event is logged as the
// BedrockError LiteLLM raises for it: unmapped, of the exception's status, with no provider.
func TestStreamLogBedrockExceptionFirst(t *testing.T) {
	t.Parallel()
	e := countedEnv(t)
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{
			StatusCode: http.StatusTooManyRequests, Header: http.Header{"Content-Type": {"application/json"}},
			Body:         io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"Bedrock ended the stream with throttlingException: {}"}}`)),
			StreamFailed: true, Class: "BedrockError",
		}, nil
	}
	_, _ = e.create(t, hook.CallTypeAnthropicMessages, `{"model":"bedrock-claude","max_tokens":10,"stream":true,"num_retries":0,"messages":[{"role":"user","content":"hi"}]}`)
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("logged %d failures", len(e.rec.failures))
	}
	if info := e.rec.failures[0].Payload.ErrorInformation; info.ErrorClass != "BedrockError" || info.ErrorCode != "429" || info.Provider() != "" {
		t.Errorf("logged as %+v", info)
	}
}

// A Messages call answered through Converse logs the total of tokens Bedrock reported, which LiteLLM's
// chat usage keeps, not the sum of the Messages usage the client gets.
func TestConverseMessagesLogsReportedTotal(t *testing.T) {
	t.Parallel()
	e := countedEnv(t)
	e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"output":{"message":{"role":"assistant","content":[{"text":"Hello"}]}},"stopReason":"end_turn",` +
				`"usage":{"inputTokens":40,"outputTokens":15,"totalTokens":55,"cacheReadInputTokens":8,"cacheWriteInputTokens":4}}`))}, nil
	}
	if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"bedrock-nova","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("logged %d successes", len(e.rec.successes))
	}
	p := e.rec.successes[0].Payload
	if p.PromptTokens != 52 || p.CompletionTokens != 15 || p.TotalTokens != 55 {
		t.Errorf("logged tokens %d + %d = %d, want 52 + 15 = 55", p.PromptTokens, p.CompletionTokens, p.TotalTokens)
	}
}
