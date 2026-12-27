package proxy_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// chatEvents are the parts of a stream LiteLLM reads as a chat stream, in the API of a provider.
type chatEvents struct{ start, text, finish, usage, end string }

var (
	anthropicEvents = chatEvents{
		start:  anthropicHead,
		text:   sseBody(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`),
		finish: sseBody(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`),
		end:    sseBody(`{"type":"message_stop"}`),
	}
	converseEvents = chatEvents{
		start:  "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n",
		text:   "event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"text\":\"hello\"}}\n\n",
		finish: "event: messageStop\ndata: {\"stopReason\":\"end_turn\"}\n\n",
		usage:  "event: metadata\ndata: {\"usage\":{\"inputTokens\":9,\"outputTokens\":4,\"totalTokens\":13},\"metrics\":{\"latencyMs\":1}}\n\n",
	}
	azureEvents = chatEvents{
		text:   "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello\"},\"finish_reason\":null}]}\n\n",
		finish: "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
		usage:  "data: {\"id\":\"c\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4,\"total_tokens\":13}}\n\n",
		end:    "data: [DONE]\n\n",
	}
)

// TestChatStreamEnd: a stream LiteLLM reads as a chat stream, whichever API the client called, fails
// when it ends before its finish reason, completes empty without a chunk, and is whole once it
// finished. Usage the provider did not send is counted.
func TestChatStreamEnd(t *testing.T) {
	t.Parallel()
	dep := func(group string, p llm.Provider, model string) llm.Deployment {
		return llm.Deployment{ModelName: group, ID: group, Provider: p, UpstreamModel: model}
	}
	deployments := llm.NewDeployments([]llm.Deployment{
		dep("claude", llm.ProviderAnthropic, "claude-sonnet-5-5"), dep("nova", llm.ProviderBedrock, "amazon.nova-pro-v1:0"),
		dep("azure", llm.ProviderAzure, "gpt-4o"),
	})
	dropped, stalled := &llm.ReadError{Kind: llm.ReadIncomplete}, &llm.ReadError{Kind: llm.ReadTimeout}
	const anthropicError = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n"
	for _, tt := range []struct {
		name, group string
		api         chatEvents
		events      func(chatEvents) string
		err         error
		// class is the logged failure's, "" for a success, "-" for no log of the Responses API
		class string
		calls int
	}{
		{"claude closed early", "claude", anthropicEvents, func(e chatEvents) string { return e.start + e.text }, nil, "RemoteProtocolError", 1},
		{"claude empty", "claude", anthropicEvents, func(chatEvents) string { return "" }, nil, "-", 1},
		{"claude dropped", "claude", anthropicEvents, func(e chatEvents) string { return e.start + e.text }, dropped, "ReadError", 1},
		{"claude dropped after the finish", "claude", anthropicEvents, func(e chatEvents) string { return e.start + e.finish }, dropped, "", 1},
		{"claude stalled after the finish", "claude", anthropicEvents, func(e chatEvents) string { return e.start + e.finish }, stalled, "ReadTimeout", 1},
		// the line after the finish ends the stream, whatever it says
		{"claude stalled after the end", "claude", anthropicEvents, func(e chatEvents) string { return e.start + e.finish + e.end }, stalled, "", 1},
		{"claude failed after the finish", "claude", anthropicEvents, func(e chatEvents) string { return e.start + e.finish + anthropicError }, nil, "", 1},
		{"nova closed at the start", "nova", converseEvents, func(e chatEvents) string { return e.start }, nil, "-", 1},
		{"nova closed early", "nova", converseEvents, func(e chatEvents) string { return e.start + e.text }, nil, "RemoteProtocolError", 1},
		{"nova without usage", "nova", converseEvents, func(e chatEvents) string { return e.start + e.text + e.finish }, nil, "", 1},
		{"azure closed early", "azure", azureEvents, func(e chatEvents) string { return e.text + e.end }, nil, "RemoteProtocolError", 1},
		{"azure dropped after the finish", "azure", azureEvents, func(e chatEvents) string { return e.text + e.finish }, dropped, "", 1},
		{"azure stalled", "azure", azureEvents, func(e chatEvents) string { return e.text }, stalled, "ReadTimeout", 1},
		{"azure dropped once done", "azure", azureEvents, func(e chatEvents) string { return e.text + e.finish + e.usage + e.end }, dropped, "", 1},
		{"azure without usage", "azure", azureEvents, func(e chatEvents) string { return e.text + e.finish + e.end }, nil, "", 1},
		{"azure unreadable", "azure", azureEvents, func(e chatEvents) string { return e.text + "data: {no\n\n" }, nil, "JSONDecodeError", 1},
		{"azure error with a code", "azure", azureEvents, func(e chatEvents) string {
			return e.text + "data: {\"error\":{\"message\":\"busy\",\"code\":\"server_error\"}}\n\n"
		}, nil, "APIError", 1},
		{"azure error with a status", "azure", azureEvents, func(e chatEvents) string {
			return e.text + "data: {\"error\":{\"message\":\"busy\",\"code\":\"429\"}}\n\n"
		}, nil, "APIError", 1},
		{"azure error", "azure", azureEvents, func(e chatEvents) string { return e.text + "data: {\"error\":{\"message\":\"busy\"}}\n\n" }, nil, "APIError", 1},
	} {
		for ct, body := range map[hook.CallType]string{
			hook.CallTypeResponses:         `{"model":"` + tt.group + `","input":"hi","stream":true}`,
			hook.CallTypeAnthropicMessages: `{"model":"` + tt.group + `","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"stream":true}`,
		} {
			if native := map[string]hook.CallType{"claude": hook.CallTypeAnthropicMessages, "azure": hook.CallTypeResponses}; native[tt.group] == ct {
				continue
			}
			e := newEnvOf(t, deployments)
			r, err := router.New(deployments.All(), router.DefaultSettings(), noWait)
			if err != nil {
				t.Fatal(err)
			}
			e.svc = proxy.New(deployments, e.gw, nil, e.cbs, proxy.WithRouter(r),
				proxy.WithTokenCounter(tokens.NewCounter(utf8.RuneCountInString)))
			e.gw.reply = reply(200, "text/event-stream", tt.events(tt.api))
			if tt.err != nil {
				e.gw.reply = failingAfter(tt.events(tt.api), tt.err)
			}
			w, err := e.create(t, ct, body)
			if err != nil {
				t.Fatalf("%s %s: %v", tt.name, ct, err)
			}
			e.flush(t)
			out := w.Body.String()
			failed := strings.Contains(out, "event: response.failed") || strings.Contains(out, "event: error")
			ended := strings.Contains(out, "event: response.completed") || strings.Contains(out, "event: message_stop")
			ok := tt.class == "" || tt.class == "-"
			if failed == ok || ended != ok || len(e.gw.reqs) != tt.calls {
				t.Errorf("%s %s: %d calls, answered\n%s", tt.name, ct, len(e.gw.reqs), out)
			}
			unlogged := tt.class == "-" && ct == hook.CallTypeResponses
			switch {
			case unlogged && len(e.rec.failures)+len(e.rec.successes) != 0,
				!unlogged && ok && len(e.rec.successes) != 1,
				!ok && len(e.rec.failures) != 1:
				t.Errorf("%s %s: logged %d successes, %d failures", tt.name, ct, len(e.rec.successes), len(e.rec.failures))
				continue
			case !ok:
				if got := e.rec.failures[0].Payload.ErrorInformation.ErrorClass; got != tt.class {
					t.Errorf("%s %s: logged %s", tt.name, ct, got)
				}
			}
			if strings.HasSuffix(tt.name, "without usage") {
				p := e.rec.successes[0].Payload
				if p.PromptTokens == 0 || p.CompletionTokens != len("hello") || p.Metadata.UsageObject["prompt_tokens_details"] != nil {
					t.Errorf("%s %s: logged %d/%d tokens, %v", tt.name, ct, p.PromptTokens, p.CompletionTokens, p.Metadata.UsageObject)
				}
				if strings.Contains(out, "input_tokens_details") {
					t.Errorf("%s %s: details of an estimated prompt:\n%s", tt.name, ct, out)
				}
			}
			if tt.class == "-" && !unlogged && len(e.rec.successes[0].Payload.Metadata.UsageObject) != 0 {
				t.Errorf("%s %s: logged the usage %v", tt.name, ct, e.rec.successes[0].Payload.Metadata.UsageObject)
			}
			if unlogged && !strings.Contains(out, `"output_tokens_details":{"reasoning_tokens":0,"text_tokens":0}`) {
				t.Errorf("%s %s: answered\n%s", tt.name, ct, out)
			}
			if named := strings.Contains(out, `"provider_specific_fields":{"code":"server_error"}`); named != strings.HasSuffix(tt.name, "code") {
				t.Errorf("%s %s: the provider's code relayed: %t\n%s", tt.name, ct, named, out)
			}
		}
	}
}

// TestCountedToolCalls: what a chat stream generated is counted with its tool calls as JSON, and its
// reasoning apart; the count of tool calls without a reasoning is not split.
func TestCountedToolCalls(t *testing.T) {
	t.Parallel()
	const (
		thought = "event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"reasoningContent\":{\"text\":\"mmh\"}}}\n\n"
		called  = "event: contentBlockStart\ndata: {\"contentBlockIndex\":1,\"start\":{\"toolUse\":{\"toolUseId\":\"t1\",\"name\":\"f\"}}}\n\n" +
			"event: contentBlockDelta\ndata: {\"contentBlockIndex\":1,\"delta\":{\"toolUse\":{\"input\":\"{}\"}}}\n\n" +
			"event: messageStop\ndata: {\"stopReason\":\"tool_use\"}\n\n"
		call = `{"function":{"arguments":"{}","name":"f"},"id":"t1","type":"function"}`
	)
	for _, tt := range []struct {
		events    string
		reasoning int
	}{{converseEvents.start + thought + called, len("mmh")}, {converseEvents.start + called, 0}} {
		e := countedEnv(t)
		e.gw.reply = reply(200, "text/event-stream", tt.events)
		w, err := e.create(t, hook.CallTypeResponses, `{"model":"bedrock-nova","input":"hi","stream":true}`)
		if err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		p := e.rec.successes[0].Payload
		if want := tt.reasoning + len(call); p.CompletionTokens != want {
			t.Errorf("%d completion tokens, want %d", p.CompletionTokens, want)
		}
		details, split := p.Metadata.UsageObject["completion_tokens_details"].(map[string]any)
		if split != (tt.reasoning > 0) || split && details["reasoning_tokens"] != tt.reasoning {
			t.Errorf("reasoning %d: logged the details %v", tt.reasoning, details)
		}
		if answered := strings.Contains(w.Body.String(), "output_tokens_details"); answered != split {
			t.Errorf("reasoning %d: answered\n%s", tt.reasoning, w.Body)
		}
	}
}

// TestEmptyChatStreamIsNotStored: a chat stream without a chunk made no response for LiteLLM to keep in the
// cache, though the Responses API answers with an empty one.
func TestEmptyChatStreamIsNotStored(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 0)
	e.gw.reply = reply(200, "text/event-stream", "")
	for range 2 {
		w := e.call(t, "k", `{"model":"claude","input":"hi","stream":true}`, nil)
		if !strings.Contains(w.Body.String(), "event: response.completed") {
			t.Fatalf("answered\n%s", w.Body.String())
		}
	}
	e.flush(t)
	if n := e.upstreamCalls(); n != 2 {
		t.Errorf("%d upstream calls, want 2", n)
	}
	// one with an answer is
	e.gw.reply = reply(200, "text/event-stream", anthropicStream)
	e.call(t, "k", `{"model":"claude","input":"hi","stream":true}`, nil)
	e.store.wait(t, 1)
}
