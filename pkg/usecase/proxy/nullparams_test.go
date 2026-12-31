package proxy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

const (
	converseHello = `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`
	converseJSON  = `{"output":{"message":{"role":"assistant","content":[{"toolUse":{"toolUseId":"t1","name":"json_tool_call","input":{"a":"b"}}}]}},"stopReason":"tool_use","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`
	// converseJSONStream is a stream of the tool call LiteLLM asks a schema's answer as.
	converseJSONStream = "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n" +
		"event: contentBlockStart\ndata: {\"contentBlockIndex\":0,\"start\":{\"toolUse\":{\"toolUseId\":\"t1\",\"name\":\"json_tool_call\"}}}\n\n" +
		"event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"toolUse\":{\"input\":\"{\\\"a\\\":\\\"b\\\"}\"}}}\n\n" +
		"event: contentBlockStop\ndata: {\"contentBlockIndex\":0}\n\n" +
		"event: messageStop\ndata: {\"stopReason\":\"tool_use\"}\n\n" +
		"event: metadata\ndata: {\"usage\":{\"inputTokens\":1,\"outputTokens\":1,\"totalTokens\":2}}\n\n"
	jsonSchemaFormat = `"response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{"type":"object","properties":{"a":{"type":"string"}}}}}`
	chatHi           = `"messages":[{"role":"user","content":"hi"}]`
)

// The answer of a call with a null parameter is translated as that of a call without it: LiteLLM leaves
// it out of the call, so Converse, which has no equivalent of "tool_choice": null, answers it.
func TestAnswerOfACallWithNullParameters(t *testing.T) {
	t.Parallel()
	const nulls = `"tool_choice":null,"tools":null,"temperature":null,"top_p":null,"stop":null,`
	for _, tt := range []struct{ name, model, fields, ctype, reply string }{
		{"text", "bedrock-nova", "", "application/json", converseHello},
		{"json-schema", "bedrock-claude", jsonSchemaFormat + ",", "application/json", converseJSON},
		{"stream/json-schema", "bedrock-claude", jsonSchemaFormat + `,"stream":true,`, "text/event-stream", converseJSONStream},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			answer := func(fields string) string {
				e := newEnv(t)
				e.gw.reply = reply(200, tt.ctype, tt.reply)
				w, err := e.create(t, hook.CallTypeCompletion, `{"model":"`+tt.model+`",`+fields+tt.fields+chatHi+`}`)
				if err != nil {
					t.Fatalf("with %q: %v", fields, err)
				}
				return chatText(t, w.Body.String())
			}
			with, without := answer(nulls), answer("")
			if with != without || with == "" {
				t.Errorf("answered %q with nulls, %q without", with, without)
			}
		})
	}
}

// The answer of a fallback is translated for the parameters the fallback set: with its response_format,
// the client gets JSON rather than the tool call it is asked as.
func TestAnswerOfAFallbackWithItsOwnParameters(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ fields, ctype, reply string }{
		"whole":  {"", "application/json", converseJSON},
		"stream": {`"stream":true,`, "text/event-stream", converseJSONStream},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := router.DefaultSettings()
			settings.NumRetries = 0
			e := newEnvWith(t, llm.NewDeployments([]llm.Deployment{
				{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-x"},
				{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0"},
			}), settings)
			down, up := reply(500, "application/json", `{"error":{"message":"down"}}`), reply(200, tt.ctype, tt.reply)
			e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				if req.Deployment.ID == "gpt-dep" {
					return down(ctx, req)
				}
				return up(ctx, req)
			}
			w, err := e.create(t, hook.CallTypeCompletion, `{"model":"gpt",`+tt.fields+chatHi+`,"fallbacks":[{"gpt":[{"model":"claude",`+jsonSchemaFormat+`}]}]}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := chatText(t, w.Body.String()); got != `{"a": "b"}` && got != `{"a":"b"}` {
				t.Errorf("answered %q: %s", got, w.Body.String())
			}
		})
	}
}

// chatText is the text of a Chat Completions answer, whole or streamed.
func chatText(t *testing.T, body string) string {
	t.Helper()
	var text strings.Builder
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(strings.TrimPrefix(line, "data: "))
		if line == "" || line == "[DONE]" {
			continue
		}
		type part struct {
			Content string `json:"content"`
		}
		var c struct {
			Choices []struct{ Message, Delta part }
		}
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		for _, ch := range c.Choices {
			text.WriteString(ch.Message.Content + ch.Delta.Content)
		}
	}
	return text.String()
}

// LiteLLM's anthropic_messages has no default for max_tokens: a null is one, and is not sent on.
func TestMessagesWithNullMaxTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", converseHello)
	if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"bedrock-nova","max_tokens":null,`+chatHi+`}`); err != nil {
		t.Fatal(err)
	}
	if _, body := e.gw.last(t); strings.Contains(fmt.Sprint(body), "maxTokens") {
		t.Errorf("sent %v", body)
	}
	if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"bedrock-nova",`+chatHi+`}`); err == nil {
		t.Error("served without max_tokens")
	}
}

// The answer repeats the request as a during_call guardrail masked it, to the client and in the log, though the
// provider was sent the request before.
func TestAnswerRepeatsTheMaskedRequest(t *testing.T) {
	t.Parallel()
	const (
		message = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
		stream  = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-x\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	)
	for name, tt := range map[string]struct{ fields, ctype, reply string }{
		"whole":  {"", "application/json", message},
		"stream": {`"stream":true,`, "text/event-stream", stream},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{guardrail.DuringCall}}, apply: upper}
			e := newEnv(t, g)
			e.gw.reply = reply(200, tt.ctype, tt.reply)
			w, err := e.create(t, hook.CallTypeResponses, `{"model":"claude",`+tt.fields+`"instructions":"my secret","input":"hi"}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Body.String(); strings.Contains(got, "my secret") || !strings.Contains(got, "MY SECRET") {
				t.Errorf("answered %s", got)
			}
			e.flush(t)
			logged, _ := json.Marshal(e.rec.successes[0].Response)
			if strings.Contains(string(logged), "my secret") || !strings.Contains(string(logged), "MY SECRET") {
				t.Errorf("logged %s", logged)
			}
		})
	}
}

// The texts of a fallback's params pass no guardrail, so an answer that repeats the request shows none.
func TestAnswerLeavesOutTextsOfAFallback(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]guardrail.EventHook{"pre_call": guardrail.PreCall, "during_call": guardrail.DuringCall} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := &guard{base: guardrail.Base{Name: "d", DefaultOn: true, Mode: guardrail.Mode{mode}}, apply: upper}
			e := newEnv(t, g)
			e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				if req.Deployment.Provider != llm.ProviderAnthropic {
					return reply(500, "application/json", `{"error":{"message":"down"}}`)(ctx, req)
				}
				return reply(200, "application/json", `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)(ctx, req)
			}
			w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","instructions":"my secret","input":"hi","fallbacks":[{"gpt":[{"model":"claude","instructions":"my secret","temperature":0.5}]}]}`)
			if err != nil {
				t.Fatal(err)
			}
			got := w.Body.String()
			if strings.Contains(got, "my secret") || !strings.Contains(got, "MY SECRET") || !strings.Contains(got, `"temperature":0.5`) {
				t.Errorf("answered %s", got)
			}
			e.flush(t)
			if logged, _ := json.Marshal(e.rec.successes[0].Response); strings.Contains(string(logged), "my secret") {
				t.Errorf("logged %s", logged)
			}
		})
	}
}

// Whether a stream shows its usage is the client's to say, whatever a fallback sets.
func TestFallbackLeavesTheClientsUsageChunk(t *testing.T) {
	t.Parallel()
	const stream = "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n" +
		"event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"text\":\"hello\"}}\n\n" +
		"event: messageStop\ndata: {\"stopReason\":\"end_turn\"}\n\n" +
		"event: metadata\ndata: {\"usage\":{\"inputTokens\":1,\"outputTokens\":1,\"totalTokens\":2}}\n\n"
	for name, tt := range map[string]struct {
		client, fallback string
		want             bool
	}{
		"only the fallback asks": {"", `"stream_options":{"include_usage":true}`, false},
		"only the client asks":   {`"stream_options":{"include_usage":true},`, `"stream_options":{"include_usage":false}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				if req.Deployment.Provider != llm.ProviderBedrock {
					return reply(500, "application/json", `{"error":{"message":"down"}}`)(ctx, req)
				}
				return reply(200, "text/event-stream", stream)(ctx, req)
			}
			w, err := e.create(t, hook.CallTypeCompletion, `{"model":"gpt","stream":true,`+tt.client+chatHi+`,"fallbacks":[{"gpt":[{"model":"bedrock-nova",`+tt.fallback+`}]}]}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Body.String(); !strings.Contains(got, "hello") || strings.Contains(got, `"usage":{`) != tt.want {
				t.Errorf("answered %s", got)
			}
		})
	}
}
