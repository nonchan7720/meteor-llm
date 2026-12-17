package proxy_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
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
		{"before output", append(responsesStart, responsesServerError), "500", 0},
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
	e := countedEnv(t)
	e.gw.reply = replies(reply(200, "text/event-stream", pingThenOverloaded), reply(200, "text/event-stream", anthropicStream))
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
	e := countedEnv(t)
	refused := reply(500, "application/json", `{"type":"error","error":{"type":"api_error","message":"down"}}`)
	e.gw.reply = replies(reply(200, "text/event-stream", pingThenOverloaded), refused, refused)
	if _, err := e.create(t, hook.CallTypeAnthropicMessages,
		`{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":2}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.gw.reqs) != 3 || len(e.rec.failures) != 2 || len(e.rec.successes) != 0 {
		t.Fatalf("logged %d failures, %d successes of %d attempts", len(e.rec.failures), len(e.rec.successes), len(e.gw.reqs))
	}
	classes := []string{e.rec.failures[0].Payload.ErrorInformation.ErrorClass, e.rec.failures[1].Payload.ErrorInformation.ErrorClass}
	if !slices.Contains(classes, "InternalServerError") || e.rec.failures[0].Payload.ErrorInformation.ErrorCode != "500" {
		t.Errorf("logged %v", classes)
	}
}

// A Messages stream translated from a Responses provider, broken after text, is logged with the
// estimate of the Responses request it answered.
func TestStreamLogTranslatedDrop(t *testing.T) {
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
